// Package watch implements Kvasir's zero-LLM polling daemon that sweeps expired
// leases (KV-12, KV-24), dispatches wake_grace_s family wake hooks asynchronously
// with bounded concurrency, independent execution deadlines, busy retention, and
// retry backoff, and fires notify_cmd alerts on halt and stimulus escalation (KV-08).
package watch

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/platform"
)

// Default timing and concurrency bounds for the watcher dispatcher.
// DefaultWakeTimeout bounds a single CLI execution independently of bus lease renewal.
const (
	DefaultPollInterval   = 2 * time.Second
	DefaultMaxConcurrent  = 8
	DefaultWakeTimeout    = 10 * time.Minute
	DefaultAlertTimeout   = 30 * time.Second
	DefaultMaxRetries     = 3
	DefaultRetryBackoff   = 10 * time.Second
	defaultWaitDelay      = 2 * time.Second
	maxRetryBackoffFactor = 16
	maxCapturedStderr     = 1024
)

// ErrBusy marks a transient busy session or full family capacity slot.
// Busy wakes remain pending and do NOT consume retry attempts.
var ErrBusy = errors.New("busy")

// WakeType classifies a machine-readable wake hint dispatched by the watcher.
type WakeType string

// Supported wake and alert types (wakes are hints; workers recheck live bus state).
const (
	WakeReady         WakeType = "ready"
	WakeDelivered     WakeType = "delivered"
	WakeDLQ           WakeType = "dlq"
	WakeReviewSettled WakeType = "review_settled"
	WakeLandReady     WakeType = "land_ready"
	WakeFailedSettle  WakeType = "failed_settle"
	WakeFailedLand    WakeType = "failed_land"
	WakeHalt          WakeType = "halt"
	WakeEscalated     WakeType = "escalated"
)

// EnvTestedCommit carries the tested head a wake was built from.
const EnvTestedCommit = "KVASIR_TESTED_COMMIT"

// WakeEvent carries legacy human reason text plus separate machine-readable fields.
type WakeEvent struct {
	Reoffers         int
	TestedCommit     model.CommitHash
	Type             WakeType
	Family           model.FamilyID
	Stm              model.StimulusID
	HandoffID        model.HandoffID
	Kind             model.HandoffKind
	Capability       model.Capability
	Round            int
	Epoch            model.ClaimEpoch
	FailedHead       model.CommitHash
	FailedLandCommit model.CommitHash
	Reason           string
	Key              string
}

// EnvVars returns legacy (KVASIR_FAMILY, KVASIR_WAKE_REASON) plus machine-readable
// env vars for subprocess wake adapters.
func (e WakeEvent) EnvVars() []string {
	vars := make([]string, 0, 12)
	if e.Family != "" {
		vars = append(vars, "KVASIR_FAMILY="+string(e.Family))
	}
	vars = append(vars, "KVASIR_WAKE_REASON="+e.Reason, "KVASIR_WAKE_TYPE="+string(e.Type))
	if e.Stm != "" {
		vars = append(vars, "KVASIR_STM="+string(e.Stm))
	}
	if e.HandoffID != "" {
		vars = append(vars, "KVASIR_HANDOFF_ID="+string(e.HandoffID))
	}
	if e.Kind != "" {
		vars = append(vars, "KVASIR_HANDOFF_KIND="+string(e.Kind))
	}
	if e.Capability != "" {
		vars = append(vars, "KVASIR_CAPABILITY="+string(e.Capability))
	}
	if e.Round > 0 {
		vars = append(vars, "KVASIR_ROUND="+strconv.Itoa(e.Round))
	}
	if e.Epoch > 0 {
		vars = append(vars, "KVASIR_EPOCH="+strconv.FormatUint(uint64(e.Epoch), 10))
	}
	for _, head := range []struct {
		name   string
		commit model.CommitHash
	}{
		{EnvTestedCommit, e.TestedCommit},
		{"KVASIR_FAILED_HEAD", e.FailedHead},
		{"KVASIR_FAILED_LAND_COMMIT", e.FailedLandCommit},
	} {
		if head.commit != "" {
			vars = append(vars, head.name+"="+string(head.commit))
		}
	}
	return vars
}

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

// StructuredNotifier is an optional extension of Notifier receiving full WakeEvent metadata.
type StructuredNotifier interface {
	WakeEvent(ctx context.Context, ev WakeEvent, cmd []string) error
	NotifyAlert(ctx context.Context, ev WakeEvent, cmd []string) error
}

// ExecNotifier executes wake_cmd and notify_cmd subprocesses directly (no shell)
// with process-group isolation and bounded stderr capture for error classification.
type ExecNotifier struct {
	Dir string
}

// Wake executes family's configured wake_cmd with legacy reason env vars.
func (n ExecNotifier) Wake(ctx context.Context, family model.FamilyID, cmd []string, reason string) error {
	return n.runWake(ctx, WakeEvent{}, cmd, []string{"KVASIR_FAMILY=" + string(family), "KVASIR_WAKE_REASON=" + reason})
}

// Notify executes notify_cmd with reason passed via KVASIR_NOTIFY_REASON.
func (n ExecNotifier) Notify(ctx context.Context, cmd []string, reason string) error {
	return n.exec(ctx, cmd, "KVASIR_NOTIFY_REASON="+reason)
}

// WakeEvent implements StructuredNotifier, passing legacy and machine-readable env vars.
func (n ExecNotifier) WakeEvent(ctx context.Context, ev WakeEvent, cmd []string) error {
	return n.runWake(ctx, ev, cmd, ev.EnvVars())
}

// NotifyAlert implements StructuredNotifier for halt and escalation alert commands.
func (n ExecNotifier) NotifyAlert(ctx context.Context, ev WakeEvent, cmd []string) error {
	env := append(ev.EnvVars(), "KVASIR_NOTIFY_REASON="+ev.Reason)
	return n.exec(ctx, cmd, env...)
}

func (n ExecNotifier) exec(ctx context.Context, cmd []string, extraEnv ...string) error {
	if len(cmd) == 0 {
		return nil
	}
	c := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
	platform.KillGroupOnCancel(c)
	c.WaitDelay = defaultWaitDelay
	if n.Dir != "" {
		c.Dir = n.Dir
	}
	c.Env = append(os.Environ(), extraEnv...)
	stderrBuf := tailBuffer{limit: maxCapturedStderr}
	stdoutBuf := tailBuffer{limit: maxCapturedStdout}
	var ruleTracker stderrRuleTracker
	// Coalesce short diagnostics per stream. Long streams flush in bounded chunks.
	stdout, stderr := bufio.NewWriter(notifierOutput{}), bufio.NewWriter(notifierOutput{})
	c.Stdout = io.MultiWriter(stdout, &stdoutBuf)
	c.Stderr = io.MultiWriter(stderr, &stderrBuf, &ruleTracker)
	err := c.Run()
	_ = stdout.Flush()
	_ = stderr.Flush()
	if err == nil {
		return nil
	}
	stderrRule, hasStderrRule := ruleTracker.result()
	return newExecWakeError(err, stderrBuf.buf.Bytes(), stdoutBuf.buf.Bytes(), stderrRule, hasStderrRule)
}

type tailBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (t *tailBuffer) capLimit() int {
	if t.limit > 0 {
		return t.limit
	}
	return maxCapturedStderr
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	limit := t.capLimit()
	if n >= limit {
		t.buf.Reset()
		t.buf.Write(p[n-limit:])
		return n, nil
	}
	if t.buf.Len()+n > limit {
		drop := t.buf.Len() + n - limit
		t.buf.Next(drop)
	}
	t.buf.Write(p)
	return n, nil
}

func (t *tailBuffer) String() string { return t.buf.String() }

type wakeState struct {
	inFlight      bool
	succeeded     bool
	readySig      string
	attempts      int
	deferredCount int
	exhausted     bool
	nextRetryNs   int64
	lastErr       string
}

type dispatchJob struct {
	held     bool     // Keep the key's state without dispatching.
	after    []string // Keys whose wakes must finish first.
	ev       WakeEvent
	cmd      []string
	isAlert  bool
	readySig string
}

// Option configures optional Watcher dependencies and dispatch bounds.
type Option func(*Watcher)

// WithClock overrides the clock used for wake_grace_s, backoff, and drain checks.
func WithClock(clk bus.Clock) Option {
	return func(w *Watcher) {
		if clk != nil {
			w.clock = clk
		}
	}
}

// WithMaxConcurrent caps total concurrent worker/owner wake subprocesses (alerts run independently).
func WithMaxConcurrent(n int) Option {
	return func(w *Watcher) {
		if n > 0 {
			w.maxConcurrent = n
		}
	}
}

// WithFamilyConcurrency caps concurrent wake invocations per family (default: cfg MaxWIP).
func WithFamilyConcurrency(n int) Option {
	return func(w *Watcher) {
		if n > 0 {
			w.maxPerFamily = n
		}
	}
}

// WithWakeTimeout sets the per-invocation execution deadline (independent of bus lease renewal).
func WithWakeTimeout(d time.Duration) Option {
	return func(w *Watcher) {
		if d > 0 {
			w.wakeTimeout = d
		}
	}
}

// WithAlertTimeout sets the per-invocation timeout for notify_cmd alerts.
func WithAlertTimeout(d time.Duration) Option {
	return func(w *Watcher) {
		if d > 0 {
			w.alertTimeout = d
		}
	}
}

// WithMaxRetries sets the maximum non-busy failure attempts per unchanged wake key.
func WithMaxRetries(n int) Option {
	return func(w *Watcher) {
		if n > 0 {
			w.maxRetries = n
		}
	}
}

// WithRetryBackoff sets the base exponential backoff between failed or busy wake retries.
func WithRetryBackoff(d time.Duration) Option {
	return func(w *Watcher) {
		if d > 0 {
			w.retryBackoff = d
		}
	}
}

// WithLogger directs diagnostic and actionable failure messages (defaults to os.Stderr).
func WithLogger(wtr io.Writer) Option {
	return func(w *Watcher) {
		if wtr != nil {
			w.logger = wtr
		}
	}
}

// Watcher drives periodic KV-12 lease sweeps, non-blocking bounded wake dispatch, and KV-08 alerts.
type Watcher struct {
	store         Store
	notifier      Notifier
	clock         bus.Clock
	interval      time.Duration
	maxConcurrent int
	maxPerFamily  int
	wakeTimeout   time.Duration
	alertTimeout  time.Duration
	maxRetries    int
	retryBackoff  time.Duration
	logger        io.Writer

	mu            sync.Mutex
	wg            sync.WaitGroup
	states        map[string]*wakeState
	inFlightTotal int
	inFlightFam   map[model.FamilyID]int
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
		store:         store,
		notifier:      notifier,
		clock:         bus.SystemClock{},
		interval:      interval,
		maxConcurrent: DefaultMaxConcurrent,
		wakeTimeout:   DefaultWakeTimeout,
		alertTimeout:  DefaultAlertTimeout,
		maxRetries:    DefaultMaxRetries,
		retryBackoff:  DefaultRetryBackoff,
		logger:        os.Stderr,
		states:        make(map[string]*wakeState),
		inFlightFam:   make(map[model.FamilyID]int),
	}
	for _, opt := range opts {
		opt(w)
	}
	return w
}

// Wait blocks until all currently dispatched wake and alert goroutines complete.
func (w *Watcher) Wait() {
	w.wg.Wait()
}

// LastError returns the most recent failure message recorded for key, if any.
func (w *Watcher) LastError(key string) (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	st, ok := w.states[key]
	if !ok || st.lastErr == "" {
		return "", false
	}
	return st.lastErr, true
}

// Run ticks immediately, then on every interval until ctx is canceled.
// On cancellation, in-flight wake contexts are canceled and Run waits for them to exit.
//
// Only the first tick can end Run with an error, and only for a failure other than lock
// contention: that is a setup problem (no bus, invalid kvasir.toml) the operator must see.
// Once the watcher is up, a failed tick is logged and retried on the next interval, so a
// bus.lock timeout behind a long settle or a passing git error never stops the daemon.
func (w *Watcher) Run(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		w.Wait()
	}()
	var health tickHealth
	if err := w.Tick(runCtx); runCtx.Err() == nil {
		if err != nil && bus.ExitCodeOf(err) != bus.ExitLockBusy {
			return err
		}
		health.observe(w, err)
	}
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-runCtx.Done():
			return nil
		case <-ticker.C:
			if err := w.Tick(runCtx); runCtx.Err() == nil {
				health.observe(w, err)
			}
		}
	}
}

// tickHealth tracks consecutive failed ticks in Run so a persistent failure is logged once
// per distinct message instead of once per interval, and its recovery is logged too.
type tickHealth struct {
	failed  int
	lastMsg string
}

func (h *tickHealth) observe(w *Watcher, err error) {
	if err == nil {
		if h.failed > 0 {
			w.logf("watch: tick recovered after %d failed attempt(s)\n", h.failed)
		}
		*h = tickHealth{}
		return
	}
	h.failed++
	if msg := err.Error(); msg != h.lastMsg {
		h.lastMsg = msg
		w.logf("watch: tick failed; retrying every %s: %s\n", w.interval, msg)
	}
}

// TickOnce runs one sweep-and-notify tick and waits for all dispatched jobs (bounded by
// WakeTimeout/AlertTimeout). Used by `kvasir watch --once` so subprocesses never orphan.
func (w *Watcher) TickOnce(ctx context.Context) error {
	err := w.Tick(ctx)
	w.Wait()
	return err
}

// Tick executes one non-blocking sweep-and-dispatch pass.
// Slow or hung wake commands run asynchronously under bounded concurrency and timeouts
// so subsequent sweeps, alerts, and other families stay responsive.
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
	now := max(w.clock.NowNs(), snap.Bus.LastNowNs)
	alerts := w.collectAlerts(snap, cfg)
	stmByID := indexStimuli(snap.Stimuli)
	hByID := indexHandoffs(snap.Handoffs)
	wip := claimedCountByFamily(snap.Handoffs)
	readySig := computeReadySignature(snap.Handoffs)
	workJobs := w.collectReadyWakes(snap, cfg, stmByID, wip, now, readySig)
	workJobs = append(workJobs, w.collectOwnerWakes(snap, cfg, stmByID, hByID)...)
	jobs := alerts
	// Keep work dispatch paused during drain/incident while retaining still-valid
	// wake state so paused holds (e.g. exhausted rev: keys) are not cleared and replayed on resume.
	if snap.Bus.Mode != model.ModeIncident && now >= snap.Bus.DrainUntilNs {
		jobs = append(append([]dispatchJob(nil), alerts...), workJobs...)
	}
	w.pruneObsoleteStates(alerts, workJobs)
	for _, job := range jobs {
		w.tryDispatch(ctx, cfg, job, now)
	}
	return nil
}

func (w *Watcher) pruneObsoleteStates(groups ...[]dispatchJob) {
	live := make(map[string]struct{})
	for _, group := range groups {
		for _, j := range group {
			live[j.ev.Key] = struct{}{}
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for key, st := range w.states {
		if st.inFlight {
			continue
		}
		if _, ok := live[key]; !ok {
			delete(w.states, key)
		}
	}
}

func (w *Watcher) collectAlerts(snap bus.Snapshot, cfg model.Config) []dispatchJob {
	if len(cfg.NotifyCmd) == 0 {
		return nil
	}
	var jobs []dispatchJob
	if snap.Bus.Mode == model.ModeIncident && snap.Bus.Halt != nil {
		ev := WakeEvent{
			Type:   WakeHalt,
			Stm:    derefStm(snap.Bus.Halt.Stm),
			Reason: fmt.Sprintf("halt by %s: %s", snap.Bus.Halt.Caller, snap.Bus.Halt.Reason),
			Key:    fmt.Sprintf("alert:halt:%d", snap.Bus.Halt.Seq),
		}
		jobs = append(jobs, dispatchJob{ev: ev, cmd: cfg.NotifyCmd, isAlert: true})
	}
	for i := range snap.Stimuli {
		stm := &snap.Stimuli[i]
		if stm.Status == model.StimulusEscalated {
			ev := WakeEvent{
				Type:   WakeEscalated,
				Stm:    stm.ID,
				Reason: fmt.Sprintf("stimulus %s escalated", stm.ID),
				Key:    fmt.Sprintf("alert:escalated:%s", stm.ID),
			}
			jobs = append(jobs, dispatchJob{ev: ev, cmd: cfg.NotifyCmd, isAlert: true})
		}
	}
	return jobs
}

func (w *Watcher) collectReadyWakes(
	snap bus.Snapshot,
	cfg model.Config,
	stmByID map[model.StimulusID]model.Stimulus,
	wip map[model.FamilyID]int,
	now int64,
	readySig string,
) []dispatchJob {
	graceNs := cfg.Limits.WakeGraceS * 1e9
	var jobs []dispatchJob
	for i := range snap.Handoffs {
		h := &snap.Handoffs[i]
		stm, ok := stmByID[h.Stm]
		if !ok || stm.Status != model.StimulusActive || h.Status != model.HandoffReady || now < h.ReadyAfterNs {
			continue
		}
		elig := eligibleUnderWIP(*h, cfg, wip)
		base := max(h.ReadySinceNs, h.ReadyAfterNs, snap.Bus.DrainUntilNs, snap.Bus.ResumedAtNs)
		waitedNs := now - base
		for k, fam := range elig {
			if waitedNs < int64(k)*graceNs {
				continue
			}
			// Key omits volatile rank k so rank changes do not churn duplicate wakes.
			ev := WakeEvent{
				Type: WakeReady, Reoffers: h.ReofferCount,
				Family:     fam,
				Stm:        h.Stm,
				HandoffID:  h.ID,
				Kind:       h.Kind,
				Capability: h.Capability,
				Round:      h.Round,
				Epoch:      h.ClaimEpoch,
				Reason:     fmt.Sprintf("ready %s %s (%s)", h.Kind, h.ID, h.Capability),
				Key:        fmt.Sprintf("ready:%s:e%d:r%d:o%d:%s", h.ID, h.ClaimEpoch, h.Round, h.ReofferCount, fam),
			}
			jobs = append(jobs, dispatchJob{ev: ev, cmd: cfg.Families[fam].WakeCmd, readySig: readySig})
		}
	}
	return jobs
}

func (w *Watcher) collectOwnerWakes(
	snap bus.Snapshot,
	cfg model.Config,
	stmByID map[model.StimulusID]model.Stimulus,
	hByID map[model.HandoffID]model.Handoff,
) []dispatchJob {
	var jobs []dispatchJob
	// Landings go first. A settle ahead of them would test on a target that is about to move.
	for i := range snap.Stimuli {
		stm := &snap.Stimuli[i]
		if stm.Status != model.StimulusActive {
			continue
		}
		jobs = append(jobs, buildOwnerLandJobs(snap, *stm, cfg)...)
	}
	for i := range snap.Handoffs {
		h := &snap.Handoffs[i]
		stm, ok := stmByID[h.Stm]
		if !ok || stm.Status != model.StimulusActive {
			continue
		}
		if job, ok := buildOwnerHandoffJob(stm, *h, hByID, cfg); ok {
			jobs = append(jobs, job)
		}
	}
	return jobs
}

// buildOwnerLandJobs follows the live integration head, so a red land asks for a correction
// and a settled correction re-enables WakeLandReady. While the head is unverified neither
// wake is sent, but both keys stay live so that an earlier hold is not cleared and replayed.
func buildOwnerLandJobs(snap bus.Snapshot, stm model.Stimulus, cfg model.Config) []dispatchJob {
	if !model.ReadyToLand(stm.ID, snap.Handoffs) {
		return nil
	}
	cmd := cfg.Families[stm.Owner].WakeCmd
	state := snap.LandState(stm)
	var jobs []dispatchJob
	if state != model.LandFailed {
		jobs = append(jobs, dispatchJob{
			ev: WakeEvent{
				Type: WakeLandReady, TestedCommit: stm.TestedCommit,
				Family: stm.Owner,
				Stm:    stm.ID,
				Reason: fmt.Sprintf("ready to land %s", stm.ID),
				Key:    fmt.Sprintf("land:%s:%s", stm.ID, stm.TestedCommit),
			},
			cmd:   cmd,
			held:  state != model.LandEligible,
			after: deadSliceKeys(stm.ID, snap.Handoffs),
		})
	}
	if state != model.LandEligible && stm.FailedLandCommit != nil {
		jobs = append(jobs, dispatchJob{
			ev: WakeEvent{
				Type: WakeFailedLand, TestedCommit: stm.TestedCommit,
				Family:           stm.Owner,
				Stm:              stm.ID,
				FailedLandCommit: *stm.FailedLandCommit,
				Reason:           fmt.Sprintf("failed land %s at %s", stm.ID, *stm.FailedLandCommit),
				Key:              fmt.Sprintf("failed_land:%s:%s", stm.ID, *stm.FailedLandCommit),
			},
			cmd:  cmd,
			held: state != model.LandFailed,
		})
	}
	return jobs
}

// deadSliceKeys lists the DLQ wakes of stm's implementations. Landing closes the stimulus, so
// the owner first gets a turn to replace a dead slice. A finished turn does not block again.
func deadSliceKeys(stm model.StimulusID, all []model.Handoff) []string {
	var keys []string
	for i := range all {
		if h := &all[i]; h.Stm == stm && h.Kind == model.KindImplement && h.Status == model.HandoffDLQ {
			keys = append(keys, dlqKey(*h))
		}
	}
	return keys
}

func dlqKey(h model.Handoff) string { return fmt.Sprintf("dlq:%s:o%d", h.ID, h.ReofferCount) }

func buildOwnerHandoffJob(
	stm model.Stimulus,
	h model.Handoff,
	hByID map[model.HandoffID]model.Handoff,
	cfg model.Config,
) (dispatchJob, bool) {
	cmd := cfg.Families[stm.Owner].WakeCmd
	switch h.Status {
	case model.HandoffDelivered:
		return buildDeliveredOwnerJob(stm, h, cmd), true
	case model.HandoffDLQ:
		return dispatchJob{
			ev: WakeEvent{
				Type: WakeDLQ, Reoffers: h.ReofferCount, TestedCommit: stm.TestedCommit, Family: stm.Owner, Stm: stm.ID, HandoffID: h.ID, Kind: h.Kind,
				Capability: h.Capability, Round: h.Round, Epoch: h.ClaimEpoch,
				Reason: fmt.Sprintf("dlq %s", h.ID), Key: dlqKey(h),
			},
			cmd: cmd,
		}, true
	case model.HandoffSettled:
		return buildSettledReviewOwnerJob(stm, h, hByID, cmd)
	case model.HandoffReady, model.HandoffClaimed, model.HandoffEscalated:
		return dispatchJob{}, false
	}
	return dispatchJob{}, false
}

// buildDeliveredOwnerJob compares FailedSettleHead against current TestedCommit so moving
// integration head produces a fresh actionable WakeDelivered key.
func buildDeliveredOwnerJob(stm model.Stimulus, h model.Handoff, cmd []string) dispatchJob {
	if h.FailedSettleHead != nil && *h.FailedSettleHead == stm.TestedCommit {
		return dispatchJob{
			ev: WakeEvent{
				Type: WakeFailedSettle, Reoffers: h.ReofferCount, TestedCommit: stm.TestedCommit, Family: stm.Owner, Stm: stm.ID, HandoffID: h.ID, Kind: h.Kind,
				Capability: h.Capability, Round: h.Round, Epoch: h.ClaimEpoch, FailedHead: *h.FailedSettleHead,
				Reason: fmt.Sprintf("failed settle %s at %s", h.ID, *h.FailedSettleHead),
				Key:    fmt.Sprintf("failed_settle:%s:r%d:%s", h.ID, h.Round, *h.FailedSettleHead),
			},
			cmd: cmd,
		}
	}
	return dispatchJob{
		ev: WakeEvent{
			Type: WakeDelivered, Reoffers: h.ReofferCount, TestedCommit: stm.TestedCommit, Family: stm.Owner, Stm: stm.ID, HandoffID: h.ID, Kind: h.Kind,
			Capability: h.Capability, Round: h.Round, Epoch: h.ClaimEpoch,
			Reason: fmt.Sprintf("delivered %s", h.ID),
			Key:    fmt.Sprintf("deliv:%s:r%d:e%d:%s", h.ID, h.Round, h.ClaimEpoch, stm.TestedCommit),
		},
		cmd: cmd,
	}
}

// buildSettledReviewOwnerJob skips historical reviews of already-settled parents.
func buildSettledReviewOwnerJob(
	stm model.Stimulus,
	h model.Handoff,
	hByID map[model.HandoffID]model.Handoff,
	cmd []string,
) (dispatchJob, bool) {
	if h.Kind == model.KindImplement || h.ParentID == nil {
		return dispatchJob{}, false
	}
	parent, ok := hByID[*h.ParentID]
	if !ok || parent.Status != model.HandoffDelivered || parent.Round != h.Round {
		return dispatchJob{}, false
	}
	return dispatchJob{
		ev: WakeEvent{
			Type: WakeReviewSettled, Reoffers: h.ReofferCount, TestedCommit: stm.TestedCommit, Family: stm.Owner, Stm: stm.ID, HandoffID: h.ID, Kind: h.Kind,
			Capability: h.Capability, Round: h.Round, Epoch: h.ClaimEpoch,
			Reason: fmt.Sprintf("review settled %s", h.ID),
			Key:    fmt.Sprintf("rev:%s:r%d:e%d", h.ID, h.Round, h.ClaimEpoch),
		},
		cmd: cmd,
	}, true
}

func (w *Watcher) tryDispatch(ctx context.Context, cfg model.Config, job dispatchJob, now int64) {
	if job.held || len(job.cmd) == 0 {
		return
	}
	w.mu.Lock()
	if !w.canDispatchLocked(cfg, job, now) {
		w.mu.Unlock()
		return
	}
	st := w.getOrCreateStateLocked(job.ev.Key)
	st.inFlight = true
	if !job.isAlert {
		w.inFlightTotal++
		w.inFlightFam[job.ev.Family]++
	}
	w.wg.Add(1)
	w.mu.Unlock()

	go w.runJob(ctx, job)
}

func (w *Watcher) canDispatchLocked(cfg model.Config, job dispatchJob, now int64) bool {
	// Alerts bypass worker slot saturation so halt/escalation notifications fire promptly.
	if !job.isAlert {
		if w.inFlightTotal >= w.maxConcurrent {
			return false
		}
		famLimit := w.maxPerFamily
		if famLimit <= 0 {
			famLimit = max(cfg.Families[job.ev.Family].MaxWIP, 1)
		}
		if w.inFlightFam[job.ev.Family] >= famLimit {
			return false
		}
	}
	if slices.ContainsFunc(job.after, w.unfinishedLocked) {
		return false
	}
	st, ok := w.states[job.ev.Key]
	if !ok {
		return true
	}
	if st.inFlight || st.exhausted {
		return false
	}
	// Re-dispatch still-ready hints whenever the ready set changes (e.g. B claimed/settled).
	if st.succeeded {
		return job.ev.Type == WakeReady && job.readySig != st.readySig
	}
	return now >= st.nextRetryNs
}

func (w *Watcher) unfinishedLocked(key string) bool {
	st, ok := w.states[key]
	return !ok || !st.succeeded && !st.exhausted
}

func (w *Watcher) getOrCreateStateLocked(key string) *wakeState {
	st, ok := w.states[key]
	if !ok {
		st = &wakeState{}
		w.states[key] = st
	}
	return st
}

func (w *Watcher) runJob(parentCtx context.Context, job dispatchJob) {
	defer w.wg.Done()
	timeout := w.wakeTimeout
	if job.isAlert {
		timeout = w.alertTimeout
	}
	jobCtx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()

	err := w.invokeNotifier(jobCtx, job)
	w.finishJob(job, err)
}

func (w *Watcher) invokeNotifier(ctx context.Context, job dispatchJob) error {
	if sn, ok := w.notifier.(StructuredNotifier); ok {
		if job.isAlert {
			return sn.NotifyAlert(ctx, job.ev, job.cmd)
		}
		return sn.WakeEvent(ctx, job.ev, job.cmd)
	}
	if job.isAlert {
		return w.notifier.Notify(ctx, job.cmd, job.ev.Reason)
	}
	return w.notifier.Wake(ctx, job.ev.Family, job.cmd, job.ev.Reason)
}

func (w *Watcher) finishJob(job dispatchJob, err error) {
	now := w.clock.NowNs()
	w.mu.Lock()
	defer w.mu.Unlock()
	if !job.isAlert {
		w.inFlightTotal--
		w.inFlightFam[job.ev.Family]--
	}
	st := w.getOrCreateStateLocked(job.ev.Key)
	st.inFlight = false
	if err == nil {
		st.succeeded = true
		st.readySig = job.readySig
		st.attempts = 0
		st.deferredCount = 0
		st.lastErr = ""
		return
	}
	st.lastErr = err.Error()
	// Authoritative settled-review owner rules take precedence over broad
	// busy/context substrings that may appear inside repo or diagnostic paths.
	if reason, ok := incompleteOwnerDecisionReason(job, err); ok {
		st.exhausted = true
		w.logf("watch: %s %s: %s\n", job.ev.Key, reason, err)
		return
	}
	// Authoritative incomplete/post-check failures on ready worker wakes never retry in a loop.
	// Owner wakes, alerts, and ordinary failures quoting those strings keep normal retry behavior.
	if isIncompleteTurnError(job, err) {
		st.exhausted = true
		w.logf("watch: %s incomplete turn (no automatic retry; existing lease sweep governs reoffer): %s\n",
			job.ev.Key, err)
		return
	}
	// Busy sessions/capacity stay pending without consuming retry budget.
	if isBusyError(err) {
		st.nextRetryNs = now + int64(w.retryBackoff)
		w.logf("watch: %s deferred (busy); keeping pending without consuming retries: %s\n", job.ev.Key, err)
		return
	}
	// Pre-claim missing context stays pending with capped exponential backoff
	// so late-published briefs recover without watcher restart or premature claim.
	if isContextMissingError(err) {
		st.deferredCount++
		shift := min(st.deferredCount-1, 4)
		factor := min(1<<shift, maxRetryBackoffFactor)
		backoff := w.retryBackoff * time.Duration(factor)
		st.nextRetryNs = now + int64(backoff)
		w.logf("watch: %s deferred (context_missing); publish matching source/brief; retry in %s: %s\n",
			job.ev.Key, backoff, err)
		return
	}
	st.attempts++
	if st.attempts >= w.maxRetries {
		st.exhausted = true
		w.logf("watch: exhausted %d/%d attempts for %s (%s): %s\n",
			st.attempts, w.maxRetries, job.ev.Key, classifyWakeError(err), err)
		return
	}
	factor := min(1<<(st.attempts-1), maxRetryBackoffFactor)
	backoff := w.retryBackoff * time.Duration(factor)
	st.nextRetryNs = now + int64(backoff)
	w.logf("watch: attempt %d/%d failed for %s (%s); retry in %s: %s\n",
		st.attempts, w.maxRetries, job.ev.Key, classifyWakeError(err), backoff, err)
}

func (w *Watcher) logf(format string, args ...any) {
	outputMu.Lock()
	defer outputMu.Unlock()
	_, _ = fmt.Fprintf(w.logger, format, args...)
}

func isBusyError(err error) bool {
	if _, ok := resultRule(err); ok {
		return hasExitCode(err, bus.ExitLockBusy)
	}
	if errors.Is(err, ErrBusy) {
		return true
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == bus.ExitLockBusy {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "session_busy") ||
		strings.Contains(msg, "capacity_full") ||
		strings.Contains(msg, "already has an active invocation") ||
		strings.Contains(msg, "no free execution capacity")
}

func isContextMissingError(err error) bool {
	if rule, ok := resultRule(err); ok {
		return rule == "CONTEXT_MISSING" && hasExitCode(err, bus.ExitConflict)
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "context_missing") ||
		strings.Contains(msg, "required source or brief missing")
}

func isIncompleteTurnError(job dispatchJob, err error) bool {
	if job.isAlert || job.ev.Type != WakeReady || err == nil {
		return false
	}
	rule, ok := authoritativeCLIRule(err)
	if !ok {
		return false
	}
	return (rule == "INCOMPLETE_TURN" && hasExitCode(err, bus.ExitConflict)) ||
		(rule == "POST_CHECK_FAILED" && hasExitCode(err, bus.ExitInternal))
}

func incompleteOwnerDecisionReason(job dispatchJob, err error) (string, bool) {
	if job.isAlert || job.ev.Type == WakeReady || err == nil {
		return "", false
	}
	rule, ok := authoritativeCLIRule(err)
	if !ok {
		return "", false
	}
	switch {
	case rule == "INCOMPLETE_OWNER_DECISION" && hasExitCode(err, bus.ExitConflict):
		return "incomplete owner decision (no automatic retry; inspect status, decisions, briefs, and diagnostic before acting)", true
	case rule == "OWNER_POST_CHECK_FAILED" && hasExitCode(err, bus.ExitInternal):
		return "owner post-turn verification failed (no automatic retry; run kvasir status and inspect diagnostic before acting)", true
	default:
		return "", false
	}
}

func hasExitCode(err error, want int) bool {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode() == want
	}
	return strings.HasPrefix(err.Error(), fmt.Sprintf("exit status %d: ", want))
}

func trailingCLIRule(msg string) (string, bool) {
	lines := strings.Split(msg, "\n")
	skippedFix := false
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		if !skippedFix && strings.HasPrefix(line, "Fix: ") {
			skippedFix = true
			continue
		}
		return parseCLIRuleLine(line)
	}
	return "", false
}

func parseCLIRuleLine(line string) (string, bool) {
	if rest, ok := strings.CutPrefix(line, "exit status "); ok {
		if _, after, found := strings.Cut(rest, ": "); found {
			line = after
		}
	}
	rest, ok := strings.CutPrefix(line, "error [")
	if !ok {
		return "", false
	}
	rule, _, found := strings.Cut(rest, "]: ")
	if !found || rule == "" {
		return "", false
	}
	return rule, true
}

func classifyWakeError(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout — inspect hung command or raise --wake-timeout"
	}
	if errors.Is(err, exec.ErrNotFound) {
		return "missing CLI — check wake_cmd/notify_cmd in kvasir.toml and PATH"
	}
	if rule, ok := authoritativeCLIRule(err); ok {
		if msg, matched := classifyCLIRule(rule, err); matched {
			return msg
		}
	}
	return classifyWakeErrorMsg(strings.ToLower(err.Error()))
}

func classifyCLIRule(rule string, err error) (string, bool) {
	switch {
	case rule == "INCOMPLETE_TURN" && hasExitCode(err, bus.ExitConflict):
		return "incomplete worker turn — inspect worktree, bus status, and session diagnostic", true
	case rule == "POST_CHECK_FAILED" && hasExitCode(err, bus.ExitInternal):
		return "post-turn bus check failed — inspect kvasir status and session diagnostic", true
	case rule == "INCOMPLETE_OWNER_DECISION" && hasExitCode(err, bus.ExitConflict):
		return "incomplete owner decision — inspect status, decisions, briefs, and session diagnostic", true
	case rule == "OWNER_POST_CHECK_FAILED" && hasExitCode(err, bus.ExitInternal):
		return "owner post-turn check failed — run kvasir status and inspect session diagnostic", true
	default:
		return "", false
	}
}

func classifyWakeErrorMsg(msg string) string {
	switch {
	case strings.Contains(msg, "missing_cli") || strings.Contains(msg, "not found"):
		return "missing CLI — check wake_cmd/notify_cmd in kvasir.toml and PATH"
	case strings.Contains(msg, "context_missing"):
		return "missing/stale context — publish matching source.json and brief before delegating"
	case strings.Contains(msg, "auth_failure") || strings.Contains(msg, "permission") || strings.Contains(msg, "auth") || strings.Contains(msg, "login"):
		return "auth/permission failure — re-authenticate provider CLI or check permissions"
	default:
		return "transient failure"
	}
}

func computeReadySignature(list []model.Handoff) string {
	parts := make([]string, 0, len(list))
	for i := range list {
		if list[i].Status == model.HandoffReady {
			parts = append(parts, fmt.Sprintf("%s:%d:%d", list[i].ID, list[i].ClaimEpoch, list[i].ReofferCount))
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

func derefStm(p *model.StimulusID) model.StimulusID {
	if p == nil {
		return ""
	}
	return *p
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

func indexHandoffs(list []model.Handoff) map[model.HandoffID]model.Handoff {
	m := make(map[model.HandoffID]model.Handoff, len(list))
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

var outputMu sync.Mutex

type notifierOutput struct{}

func (notifierOutput) Write(p []byte) (int, error) {
	outputMu.Lock()
	defer outputMu.Unlock()
	return os.Stderr.Write(p)
}
