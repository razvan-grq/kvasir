package bus

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/razvan-grq/kvasir/internal/model"
)

const (
	// DefaultLockWait is the bounded wait on merge.lock before returning ExitLockBusy (75) (§13.5).
	DefaultLockWait = 30 * time.Second
	// DefaultBusLockWait is the bounded wait on bus.lock for short metadata critical sections.
	DefaultBusLockWait = 5 * time.Second
	// integrationRefPrefix is the KV-05 branch prefix for Kvasir-managed refs.
	integrationRefPrefix = "refs/heads/kvasir/"
)

// Options configures a Bus instance using functional options (no boolean flags).
type Options struct {
	Clock        Clock
	Git          GitRepo
	ConfigLoader ConfigLoader
	Holdouts     HoldoutProvider
	Runner       Runner
	LockWait     time.Duration
	BusLockWait  time.Duration
	OnLockWait   LockWaitNotifier
}

// Bus coordinates Kvasir Protocol 0.1.3 state transitions against an *os.Root-confined .kvasir/ directory.
type Bus struct {
	dir     string
	store   *store
	clock   Clock
	git     GitRepo
	configs ConfigLoader
	holds   HoldoutProvider
	runner  Runner

	lockWait    time.Duration
	busLockWait time.Duration
	onLockWait  LockWaitNotifier
}

// Open attaches to an existing .kvasir/ directory (or creates subdirectories if initializing).
func Open(dir string, opts Options) (*Bus, error) {
	s, err := openStore(dir)
	if err != nil {
		return nil, err
	}
	b := &Bus{
		dir:         dir,
		store:       s,
		clock:       opts.Clock,
		git:         opts.Git,
		configs:     opts.ConfigLoader,
		holds:       opts.Holdouts,
		runner:      opts.Runner,
		lockWait:    opts.LockWait,
		busLockWait: opts.BusLockWait,
		onLockWait:  opts.OnLockWait,
	}
	if b.clock == nil {
		b.clock = SystemClock{}
	}
	if b.lockWait <= 0 {
		b.lockWait = DefaultLockWait
	}
	if b.busLockWait <= 0 {
		b.busLockWait = DefaultBusLockWait
	}
	return b, nil
}

// Close releases the underlying *os.Root handle.
func (b *Bus) Close() error {
	return b.store.close()
}

// Init writes initial bus.json for targetBranch if not yet present (idempotent on existing bus.json).
func (b *Bus) Init(ctx context.Context, targetBranch string) (model.Bus, error) {
	if targetBranch == "" {
		return model.Bus{}, errConfig("KV-06", "target_branch must not be empty")
	}
	var out model.Bus
	err := b.withBusLock(ctx, func() error {
		existing, err := b.store.loadBus()
		if err == nil {
			out = existing
			return nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		now := b.clock.NowNs()
		out = model.Bus{
			Seq:          0,
			TargetBranch: targetBranch,
			Mode:         model.ModeCruise,
			LastNowNs:    now,
			Gates:        make(map[model.Capability]model.GateState),
		}
		return b.store.saveBus(out)
	})
	return out, err
}

// Snapshot returns the current bus state, stimuli, and handoffs (including DLQ) under bus.lock.
type Snapshot struct {
	Bus      model.Bus
	Stimuli  []model.Stimulus
	Handoffs []model.Handoff
}

// Status reads a consistent snapshot of the bus state under bus.lock (after pending_head recovery).
func (b *Bus) Status(ctx context.Context) (Snapshot, error) {
	var snap Snapshot
	err := b.withBusLock(ctx, func() error {
		var err error
		snap, err = b.store.snapshot()
		return err
	})
	return snap, err
}

func (s *store) snapshot() (Snapshot, error) {
	busState, err := s.loadBus()
	if err != nil {
		return Snapshot{}, err
	}
	stimuli, err := s.listStimuli()
	if err != nil {
		return Snapshot{}, err
	}
	handoffs, err := s.listHandoffs(true)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Bus: busState, Stimuli: stimuli, Handoffs: handoffs}, nil
}

// Inspect reads a snapshot and trace without creating files or running recovery.
// On a recovery conflict the returned snapshot is unconfirmed and may be
// incomplete. Never use it to authorize work.
func Inspect(ctx context.Context, dir string) (Snapshot, []byte, error) {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if _, parentErr := os.Stat(filepath.Dir(dir)); parentErr != nil {
			return Snapshot{}, nil, parentErr
		}
		return Snapshot{}, nil, errConfig("NOT_INITIALIZED", "repository is not initialized")
	}
	if err != nil {
		return Snapshot{}, nil, err
	}
	defer func() { _ = root.Close() }()
	s := &store{root: root}
	f, err := root.Open(busLockName)
	if err != nil {
		return Snapshot{}, nil, err
	}
	lock, err := s.lockFile(ctx, f, busLockName, DefaultBusLockWait, nil)
	if err != nil {
		return Snapshot{}, nil, err
	}
	defer releaseLock(lock)
	return s.inspect()
}

func (s *store) inspect() (Snapshot, []byte, error) {
	root := s.root
	if _, err := root.Stat(txnFileName); err == nil {
		// Files can be partway through replay. Keep the recovery error
		// even if the current snapshot cannot be decoded.
		snap, _ := s.snapshot()
		return snap, nil, errConflict("KV-03", "unfinished bus transaction requires recovery")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Snapshot{}, nil, err
	}
	snap, err := s.snapshot()
	if err != nil {
		return Snapshot{}, nil, err
	}
	for _, stm := range snap.Stimuli {
		if stm.PendingHead != nil {
			return snap, nil, errConflict("KV-03", "%s has a pending ref update requiring recovery", stm.ID)
		}
	}
	trace, err := root.ReadFile(eventsFileName)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return snap, trace, err
}

// SweepExpired runs KV-12 lease expiry under bus.lock so watch keeps expire live (KV-24).
func (b *Bus) SweepExpired(ctx context.Context) error {
	return b.withBusLock(ctx, func() error {
		state, err := b.store.loadBus()
		if err != nil {
			return err
		}
		cfg, err := b.loadConfig(ctx, state.TargetBranch)
		if err != nil {
			return err
		}
		all, err := b.store.listHandoffs(false)
		if err != nil {
			return err
		}
		return b.sweepExpiredClaims(&state, cfg, all)
	})
}

// LoadConfig reads bus.json's target branch and loads/validates kvasir.toml (KV-06).
func (b *Bus) LoadConfig(ctx context.Context) (model.Config, error) {
	var cfg model.Config
	err := b.withBusLock(ctx, func() error {
		state, err := b.store.loadBus()
		if err != nil {
			return err
		}
		cfg, err = b.loadConfig(ctx, state.TargetBranch)
		return err
	})
	return cfg, err
}

// ValidateTraceFile validates .kvasir/events.jsonl against Protocol 0.1.3 (KV-25).
func (b *Bus) ValidateTraceFile(ctx context.Context) (int, error) {
	var count int
	err := b.withBusLock(ctx, func() error {
		if _, err := b.store.eventTail(false); err != nil {
			return err
		}
		f, err := b.store.root.Open(eventsFileName)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		defer func() { _ = f.Close() }()
		if err := ValidateTrace(f); err != nil {
			return err
		}
		events, err := b.store.readEvents()
		if err != nil {
			return err
		}
		count = len(events)
		return nil
	})
	return count, err
}

// loadConfig loads and validates kvasir.toml via ConfigLoader (KV-06).
func (b *Bus) loadConfig(ctx context.Context, targetBranch string) (model.Config, error) {
	if b.configs == nil {
		return model.Config{}, errConfig("KV-06", "no ConfigLoader configured")
	}
	cfg, err := b.configs.Load(ctx, targetBranch)
	if err != nil {
		return model.Config{}, errConfig("KV-06", "load kvasir.toml: %v", err)
	}
	if err := cfg.Validate(targetBranch); err != nil {
		return model.Config{}, errConfig("KV-06", "%v", err)
	}
	return cfg, nil
}

// withBusLock acquires bus.lock, runs pending_head recovery (KV-03), and executes fn.
// Never call withBusLock from inside another withBusLock.
func (b *Bus) withBusLock(ctx context.Context, fn func() error) error {
	var checked ancestryCheck
	for {
		err := b.lockedAttempt(ctx, &checked, fn)
		if !errors.Is(err, errCheckAncestry) {
			return err
		}
		checked.applied, err = b.git.IsAncestor(ctx, checked.commit, checked.head)
		if err != nil {
			return fmt.Errorf("recover pending land: %w", err)
		}
	}
}

type ancestryCheck struct {
	commit, head model.CommitHash
	applied      bool
}

var errCheckAncestry = errors.New("pending land requires ancestry check")

func (b *Bus) lockedAttempt(ctx context.Context, checked *ancestryCheck, fn func() error) error {
	f, err := b.store.acquireLock(ctx, busLockName, b.busLockWait, nil)
	if err != nil {
		return err
	}
	defer releaseLock(f)
	if err := b.store.replayTxnIfPresent(); err != nil {
		return err
	}
	if err := b.recoverPendingHeads(ctx, checked); err != nil {
		return err
	}
	return fn()
}

// withMergeLock acquires merge.lock with bounded wait (§13.5) and returns a release closure.
// Enforces KV-03 total lock order: merge.lock is always acquired BEFORE bus.lock.
func (b *Bus) withMergeLock(ctx context.Context, fn func() error) error {
	f, err := b.store.acquireLock(ctx, mergeLockName, b.lockWait, b.onLockWait)
	if err != nil {
		return err
	}
	defer releaseLock(f)
	return fn()
}

// recoverPendingHeads completes or clears any non-null stm.pending_head on entering bus.lock (KV-03).
func (b *Bus) recoverPendingHeads(ctx context.Context, checked *ancestryCheck) error {
	if b.git == nil {
		return nil
	}
	stimuli, err := b.store.listStimuli()
	if err != nil {
		return err
	}
	for i := range stimuli {
		if stimuli[i].PendingHead == nil {
			continue
		}
		if err := b.recoverOneStimulus(ctx, &stimuli[i], checked); err != nil {
			return err
		}
	}
	return nil
}

func (b *Bus) recoverOneStimulus(ctx context.Context, stm *model.Stimulus, checked *ancestryCheck) error {
	ph := stm.PendingHead
	head, err := b.git.Head(ctx, ph.Ref)
	if err != nil {
		return fmt.Errorf("recover pending_head for %s (%s): %w", stm.ID, ph.Ref, err)
	}
	txn := newTxn()
	applied := head == ph.Commit
	if !applied && ph.Ref != integrationRef(stm.ID) && ph.HandoffID == nil {
		if checked.commit != ph.Commit || checked.head != head {
			checked.commit, checked.head = ph.Commit, head
			return errCheckAncestry
		}
		applied = checked.applied
	}
	if applied {
		if err := b.completePendingCommit(txn, stm, ph); err != nil {
			return err
		}
	}
	stm.PendingHead = nil
	if err := txn.putStimulus(*stm); err != nil {
		return err
	}
	return b.store.commitTxn(txn)
}

func (b *Bus) completePendingCommit(txn *txnRecord, stm *model.Stimulus, ph *model.PendingHead) error {
	state, err := b.store.loadBus()
	if err != nil {
		return err
	}
	all, err := b.store.listHandoffs(false)
	if err != nil {
		return err
	}
	if ph.HandoffID != nil {
		return b.completePendingSettle(txn, &state, stm, ph, all)
	}
	return b.completePendingLand(txn, &state, stm, ph, all)
}

func (b *Bus) completePendingSettle(txn *txnRecord, state *model.Bus, stm *model.Stimulus, ph *model.PendingHead, all []model.Handoff) error {
	stm.TestedCommit = ph.Commit
	h, err := b.store.loadHandoff(*ph.HandoffID)
	if err != nil {
		return err
	}
	h.Status = model.HandoffSettled
	replaceInSlice(all, h)
	wip, famWIP := computeWIP(stm.ID, all)
	ev := b.baseEvent(state, model.VerbSettle, model.ActorBus, &stm.ID, &h, evStatus(string(model.HandoffDelivered)), evStatus(string(model.HandoffSettled)), intPtr(wip), famWIP)
	populateDeliveryEvent(&ev, &h)
	ev.EvidenceStale = boolPtr(false)
	ev.IntegrationPassed = boolPtr(true)
	ev.FirstPass = boolPtr(h.Round == 1)
	ev.Recovered = true
	if err := txn.putHandoff(h); err != nil {
		return err
	}
	if err := txn.putBus(*state); err != nil {
		return err
	}
	txn.setEvent(ev)
	return nil
}

func (b *Bus) completePendingLand(txn *txnRecord, state *model.Bus, stm *model.Stimulus, ph *model.PendingHead, all []model.Handoff) error {
	wip, famWIP := computeWIP(stm.ID, all)
	toStatus := model.StimulusSettled
	passed := true
	if ph.Ref == integrationRef(stm.ID) {
		c := ph.Commit
		stm.FailedLandCommit = &c
		toStatus = model.StimulusActive
		passed = false
	} else {
		stm.Status = model.StimulusSettled
	}
	ev := b.baseEvent(state, model.VerbLand, model.ActorBus, &stm.ID, nil, evStatus(string(model.StimulusActive)), evStatus(string(toStatus)), intPtr(wip), famWIP)
	ev.IntegrationPassed = boolPtr(passed)
	ev.BranchAgeS = int64Ptr(0)
	ev.Evidence = &model.Evidence{Fidelity: model.FidelityReproduced, Permanence: model.PermanenceAutomated}
	ev.Recovered = true
	if err := txn.putBus(*state); err != nil {
		return err
	}
	txn.setEvent(ev)
	return nil
}

func integrationRef(stmID model.StimulusID) string {
	return integrationRefPrefix + string(stmID) + "/integration"
}

func targetRef(branch string) string {
	return "refs/heads/" + branch
}

func worktreeBranch(stmID model.StimulusID, hid model.HandoffID, epoch model.ClaimEpoch) string {
	return fmt.Sprintf("kvasir/%s/%s/e%d", stmID, hid, epoch)
}

// busNow refreshes and returns bus_now_ns = max(utc_now_ns, bus.last_now_ns) (KV-04), so drain checks
// and backoffs use the current time rather than the previous event's.
func (b *Bus) busNow(state *model.Bus) int64 {
	now := b.clock.NowNs()
	if now > state.LastNowNs {
		state.LastNowNs = now
	}
	return state.LastNowNs
}

// nextClock advances bus.Seq and refreshes bus.LastNowNs via busNow (KV-04).
func (b *Bus) nextClock(state *model.Bus) (model.Seq, int64) {
	state.Seq++
	return state.Seq, b.busNow(state)
}

func (b *Bus) baseEvent(
	state *model.Bus,
	verb model.Verb,
	actor model.Actor,
	stmID *model.StimulusID,
	h *model.Handoff,
	fromStatus, toStatus *model.EventStatus,
	stmWIP *int,
	familyWIP map[model.FamilyID]int,
) model.Event {
	seq, ts := b.nextClock(state)
	ev := model.Event{
		Seq:        seq,
		TsNs:       ts,
		Verb:       verb,
		Stm:        stmID,
		Actor:      actor,
		FromStatus: fromStatus,
		ToStatus:   toStatus,
		Mode:       state.Mode,
		StmWIP:     stmWIP,
		FamilyWIP:  familyWIP,
	}
	if h != nil {
		id := h.ID
		kind := h.Kind
		capTag := h.Capability
		round := h.Round
		epoch := h.ClaimEpoch
		reoffers := h.ReofferCount
		ev.HandoffID = &id
		ev.Kind = &kind
		ev.Capability = &capTag
		ev.Round = &round
		ev.ClaimEpoch = &epoch
		ev.ReofferCount = &reoffers
	}
	return ev
}

func computeWIP(stmID model.StimulusID, all []model.Handoff) (int, map[model.FamilyID]int) {
	stmWIP := 0
	famWIP := make(map[model.FamilyID]int)
	for i := range all {
		h := &all[i]
		if h.Stm == stmID && h.Kind == model.KindImplement && h.Status.IsActive() {
			stmWIP++
		}
		if h.Status == model.HandoffClaimed && h.ClaimedBy != nil {
			famWIP[*h.ClaimedBy]++
		}
	}
	return stmWIP, famWIP
}

func evStatus(s string) *model.EventStatus {
	v := model.EventStatus(s)
	return &v
}

func intPtr(i int) *int { return &i }

func int64Ptr(i int64) *int64 { return &i }

func boolPtr(b bool) *bool { return &b }

func famPtr(f model.FamilyID) *model.FamilyID { return &f }
