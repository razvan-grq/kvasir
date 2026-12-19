// Package watch implements Kvasir's zero-LLM polling daemon that sweeps expired
// leases (KV-12, KV-24), dispatches wake_grace_s family wake hooks, and fires
// notify_cmd alerts on halt and stimulus escalation (KV-08).
package watch

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

// DefaultPollInterval is the default daemon tick interval when none is specified.
const DefaultPollInterval = 2 * time.Second

// Store is the narrow consumer-owned port satisfied by *bus.Bus.
type Store interface {
	SweepExpired(ctx context.Context) error
	Status(ctx context.Context) (bus.Snapshot, error)
	LoadConfig(ctx context.Context) (model.Config, error)
}

// Notifier dispatches family wake hooks and incident/escalation alerts.
type Notifier interface {
	Wake(ctx context.Context, family model.FamilyID, cmd []string, reason string) error
	Notify(ctx context.Context, cmd []string, reason string) error
}

// ExecNotifier executes wake_cmd and notify_cmd subprocesses directly (no shell).
type ExecNotifier struct {
	Dir string
}

// Wake executes family's configured wake_cmd with reason passed via KVASIR_WAKE_REASON.
func (n ExecNotifier) Wake(ctx context.Context, family model.FamilyID, cmd []string, reason string) error {
	return n.exec(ctx, cmd, "KVASIR_FAMILY="+string(family), "KVASIR_WAKE_REASON="+reason)
}

// Notify executes notify_cmd with reason passed via KVASIR_NOTIFY_REASON.
func (n ExecNotifier) Notify(ctx context.Context, cmd []string, reason string) error {
	return n.exec(ctx, cmd, "KVASIR_NOTIFY_REASON="+reason)
}

func (n ExecNotifier) exec(ctx context.Context, cmd []string, extraEnv ...string) error {
	if len(cmd) == 0 {
		return nil
	}
	c := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
	if n.Dir != "" {
		c.Dir = n.Dir
	}
	c.Env = append(os.Environ(), extraEnv...)
	c.Stdout = os.Stderr
	c.Stderr = os.Stderr
	return c.Run()
}

// Watcher drives periodic KV-12 lease sweeps, wake_grace_s hooks, and KV-08 alerts.
type Watcher struct {
	store    Store
	notifier Notifier
	clock    bus.Clock
	interval time.Duration

	lastHaltSeq model.Seq
	escalated   map[model.StimulusID]bool
	woken       map[string]bool
	ownerWoken  map[string]bool
}

// Option configures optional Watcher dependencies.
type Option func(*Watcher)

// WithClock overrides the clock used for wake_grace_s and drain/backoff checks (GR-19).
func WithClock(clk bus.Clock) Option {
	return func(w *Watcher) {
		if clk != nil {
			w.clock = clk
		}
	}
}

// New returns a Watcher polling store every interval (defaults to DefaultPollInterval).
func New(store Store, notifier Notifier, interval time.Duration, opts ...Option) *Watcher {
	if interval <= 0 {
		interval = DefaultPollInterval
	}
	if notifier == nil {
		notifier = ExecNotifier{}
	}
	w := &Watcher{
		store:      store,
		notifier:   notifier,
		clock:      bus.SystemClock{},
		interval:   interval,
		escalated:  make(map[model.StimulusID]bool),
		woken:      make(map[string]bool),
		ownerWoken: make(map[string]bool),
	}
	for _, opt := range opts {
		opt(w)
	}
	return w
}

// Run ticks immediately, then on every interval until ctx is canceled.
func (w *Watcher) Run(ctx context.Context) error {
	if err := w.Tick(ctx); err != nil && ctx.Err() == nil {
		return err
	}
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := w.Tick(ctx); err != nil && ctx.Err() == nil {
				return err
			}
		}
	}
}

// Tick executes one sweep-and-notify pass.
func (w *Watcher) Tick(ctx context.Context) error {
	if err := w.store.SweepExpired(ctx); err != nil {
		return err
	}
	snap, err := w.store.Status(ctx)
	if err != nil {
		return err
	}
	cfg, err := w.store.LoadConfig(ctx)
	if err != nil {
		return err
	}
	w.notifyAlerts(ctx, snap, cfg)
	now := max(w.clock.NowNs(), snap.Bus.LastNowNs)
	if snap.Bus.Mode == model.ModeIncident || now < snap.Bus.DrainUntilNs {
		return nil
	}
	stmByID := indexStimuli(snap.Stimuli)
	wip := claimedCountByFamily(snap.Handoffs)
	w.wakeReadyHandoffs(ctx, snap, cfg, stmByID, wip, now)
	w.wakeOwners(ctx, snap, cfg, stmByID)
	return nil
}

func (w *Watcher) notifyAlerts(ctx context.Context, snap bus.Snapshot, cfg model.Config) {
	if len(cfg.NotifyCmd) == 0 {
		return
	}
	if snap.Bus.Mode == model.ModeIncident && snap.Bus.Halt != nil && snap.Bus.Halt.Seq > w.lastHaltSeq {
		w.lastHaltSeq = snap.Bus.Halt.Seq
		reason := fmt.Sprintf("halt by %s: %s", snap.Bus.Halt.Caller, snap.Bus.Halt.Reason)
		_ = w.notifier.Notify(ctx, cfg.NotifyCmd, reason)
	}
	for i := range snap.Stimuli {
		stm := &snap.Stimuli[i]
		if stm.Status == model.StimulusEscalated && !w.escalated[stm.ID] {
			w.escalated[stm.ID] = true
			_ = w.notifier.Notify(ctx, cfg.NotifyCmd, fmt.Sprintf("stimulus %s escalated", stm.ID))
		}
	}
}

func (w *Watcher) wakeReadyHandoffs(
	ctx context.Context,
	snap bus.Snapshot,
	cfg model.Config,
	stmByID map[model.StimulusID]model.Stimulus,
	wip map[model.FamilyID]int,
	now int64,
) {
	graceNs := cfg.Limits.WakeGraceS * 1e9
	for i := range snap.Handoffs {
		h := &snap.Handoffs[i]
		stm, ok := stmByID[h.Stm]
		if !ok || stm.Status != model.StimulusActive || h.Status != model.HandoffReady || now < h.ReadyAfterNs {
			continue
		}
		elig := eligibleUnderWIP(*h, cfg, wip)
		base := max(h.ReadySinceNs, h.ReadyAfterNs, snap.Bus.DrainUntilNs, snap.Bus.ResumedAtNs)
		w.wakeEligibleList(ctx, *h, cfg, elig, now-base, graceNs)
	}
}

func (w *Watcher) wakeEligibleList(
	ctx context.Context,
	h model.Handoff,
	cfg model.Config,
	elig []model.FamilyID,
	waitedNs int64,
	graceNs int64,
) {
	for k, fam := range elig {
		if waitedNs < int64(k)*graceNs {
			continue
		}
		key := fmt.Sprintf("%s:e%d:r%d:%s", h.ID, h.ClaimEpoch, h.ReofferCount, fam)
		if w.woken[key] {
			continue
		}
		w.woken[key] = true
		reason := fmt.Sprintf("ready %s %s (%s)", h.Kind, h.ID, h.Capability)
		_ = w.notifier.Wake(ctx, fam, cfg.Families[fam].WakeCmd, reason)
	}
}

func (w *Watcher) wakeOwners(
	ctx context.Context,
	snap bus.Snapshot,
	cfg model.Config,
	stmByID map[model.StimulusID]model.Stimulus,
) {
	for i := range snap.Handoffs {
		h := &snap.Handoffs[i]
		stm, ok := stmByID[h.Stm]
		if !ok || stm.Status != model.StimulusActive {
			continue
		}
		w.maybeWakeOwnerForHandoff(ctx, stm, *h, cfg)
	}
	for i := range snap.Stimuli {
		stm := &snap.Stimuli[i]
		if stm.Status == model.StimulusActive && readyToLand(*stm, snap.Handoffs) {
			key := fmt.Sprintf("land:%s:%s", stm.ID, stm.TestedCommit)
			w.emitOwnerWake(ctx, key, stm.Owner, cfg, fmt.Sprintf("ready to land %s", stm.ID))
		}
	}
}

func (w *Watcher) maybeWakeOwnerForHandoff(ctx context.Context, stm model.Stimulus, h model.Handoff, cfg model.Config) {
	switch h.Status {
	case model.HandoffDelivered:
		key := fmt.Sprintf("deliv:%s:r%d", h.ID, h.Round)
		w.emitOwnerWake(ctx, key, stm.Owner, cfg, fmt.Sprintf("delivered %s", h.ID))
	case model.HandoffDLQ:
		key := fmt.Sprintf("dlq:%s:o%d", h.ID, h.ReofferCount)
		w.emitOwnerWake(ctx, key, stm.Owner, cfg, fmt.Sprintf("dlq %s", h.ID))
	case model.HandoffSettled:
		if h.Kind != model.KindImplement {
			key := fmt.Sprintf("rev:%s:r%d", h.ID, h.Round)
			w.emitOwnerWake(ctx, key, stm.Owner, cfg, fmt.Sprintf("review settled %s", h.ID))
		}
	case model.HandoffReady, model.HandoffClaimed, model.HandoffEscalated:
	}
}

func (w *Watcher) emitOwnerWake(ctx context.Context, key string, owner model.FamilyID, cfg model.Config, reason string) {
	if w.ownerWoken[key] {
		return
	}
	w.ownerWoken[key] = true
	_ = w.notifier.Wake(ctx, owner, cfg.Families[owner].WakeCmd, reason)
}

func eligibleUnderWIP(h model.Handoff, cfg model.Config, wip map[model.FamilyID]int) []model.FamilyID {
	ranked := cfg.Ranked(h.Capability, h.Kind)
	out := make([]model.FamilyID, 0, len(ranked))
	add := func(f model.FamilyID) {
		if slices.Contains(h.ExcludeFamilies, f) || slices.Contains(h.TriedFamilies, f) {
			return
		}
		if wip[f] >= cfg.Families[f].MaxWIP || slices.Contains(out, f) {
			return
		}
		out = append(out, f)
	}
	if h.PreferFamily != nil && slices.Contains(ranked, *h.PreferFamily) {
		add(*h.PreferFamily)
	}
	for _, f := range ranked {
		add(f)
	}
	return out
}

func indexStimuli(list []model.Stimulus) map[model.StimulusID]model.Stimulus {
	m := make(map[model.StimulusID]model.Stimulus, len(list))
	for i := range list {
		m[list[i].ID] = list[i]
	}
	return m
}

func claimedCountByFamily(list []model.Handoff) map[model.FamilyID]int {
	m := make(map[model.FamilyID]int)
	for i := range list {
		if list[i].Status == model.HandoffClaimed && list[i].ClaimedBy != nil {
			m[*list[i].ClaimedBy]++
		}
	}
	return m
}

func readyToLand(stm model.Stimulus, list []model.Handoff) bool {
	hasSettledImpl := false
	for i := range list {
		h := &list[i]
		if h.Stm != stm.ID {
			continue
		}
		if h.Status.IsActive() {
			return false
		}
		if h.Kind == model.KindImplement && h.Status == model.HandoffSettled {
			hasSettledImpl = true
		}
	}
	return hasSettledImpl
}
