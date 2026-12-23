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
	"github.com/razvan-grq/kvasir/internal/platform"
)

// DefaultBusLockWait is the bounded wait on bus.lock for short metadata critical sections.
const DefaultBusLockWait = 5 * time.Second

// Options configures a Bus instance using functional options (no boolean flags).
type Options struct {
	Clock        Clock
	Git          GitRepo
	ConfigLoader ConfigLoader
	Holdouts     HoldoutProvider
	Runner       Runner
	LockWait     time.Duration // on merge.lock; 0 means limits.integration_timeout_s
	BusLockWait  time.Duration
	OnLockWait   LockWaitNotifier
}

// Bus coordinates Kvasir Protocol 0.2.0 state transitions against an *os.Root-confined .kvasir/ directory.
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

// Status reads a consistent snapshot of the bus state under bus.lock, after pending_head recovery.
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

// ValidateTraceFile validates .kvasir/events.jsonl against Protocol 0.2.0 (KV-25).
func (b *Bus) ValidateTraceFile(ctx context.Context) (int, error) {
	var count int
	err := b.withBusLock(ctx, func() error {
		ts, err := b.store.replayEvents()
		if err != nil {
			return err
		}
		count = int(ts.lastSeq())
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
	return b.withInheritedBusLock(ctx, func(context.Context) error { return fn() })
}

// withInheritedBusLock is withBusLock for a verb that writes a ref. Git commands run with fn's
// context keep bus.lock until they exit, so recovery never runs before a late ref update.
func (b *Bus) withInheritedBusLock(ctx context.Context, fn func(context.Context) error) error {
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

func (b *Bus) lockedAttempt(ctx context.Context, checked *ancestryCheck, fn func(context.Context) error) error {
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
	return fn(platform.HoldLock(ctx, f))
}

// mergeLockWait defaults to one full check run, because the land ahead holds merge.lock that long.
func (b *Bus) mergeLockWait(ctx context.Context) (time.Duration, error) {
	if b.lockWait > 0 {
		return b.lockWait, nil
	}
	state, err := b.store.loadBus()
	if err != nil {
		return 0, err
	}
	cfg, err := b.loadConfig(ctx, state.TargetBranch)
	return time.Duration(cfg.Limits.IntegrationTimeoutS) * time.Second, err
}

// withMergeLock runs fn holding merge.lock. It gives up with ExitLockBusy (75) after a bounded wait.
// Enforces KV-03 total lock order: merge.lock is always acquired BEFORE bus.lock.
// Commands run with fn's context keep the lock until they exit, even if this process is killed.
func (b *Bus) withMergeLock(ctx context.Context, fn func(context.Context) error) error {
	wait, err := b.mergeLockWait(ctx)
	if err != nil {
		return err
	}
	f, err := b.store.acquireLock(ctx, mergeLockName, wait, b.onLockWait)
	if ctx.Err() == nil && ExitCodeOf(err) == ExitLockBusy {
		return errLockBusy("KV-03", "%s still belongs to another land after %s, or to the checks of one that was killed; run `kvasir land` again (`lsof .kvasir/%s` names the process)", mergeLockName, wait, mergeLockName)
	}
	if err != nil {
		return err
	}
	defer releaseLock(f)
	return fn(platform.HoldLock(ctx, f))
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
	if !applied {
		if checked.commit != ph.Commit || checked.head != head {
			checked.commit, checked.head = ph.Commit, head
			return errCheckAncestry
		}
		applied = checked.applied
	}
	if applied {
		if err := b.completePendingLand(txn, stm, ph); err != nil {
			return err
		}
	}
	stm.PendingHead = nil
	if err := txn.putStimulus(*stm); err != nil {
		return err
	}
	return b.store.commitTxn(txn)
}

func (b *Bus) completePendingLand(txn *txnRecord, stm *model.Stimulus, ph *model.PendingHead) error {
	state, err := b.store.loadBus()
	if err != nil {
		return err
	}
	all, err := b.store.listHandoffs(false)
	if err != nil {
		return err
	}
	h, err := b.store.loadHandoff(ph.HandoffID)
	if err != nil {
		return err
	}
	markLanded(stm, &h, ph.Commit)
	replaceInSlice(all, h)
	ev := b.landEvent(&state, h, all, model.ActorBus, true)
	ev.Recovered = true
	ev.LandBase = ph.Base
	if err := txn.putHandoff(h); err != nil {
		return err
	}
	if err := txn.putBus(state); err != nil {
		return err
	}
	txn.setEvent(ev)
	return nil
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

// newEvent completes ev with the next sequence number, the bus clock and mode, and h's fields if h is set.
func (b *Bus) newEvent(state *model.Bus, h *model.Handoff, ev model.Event) model.Event {
	ev.Seq, ev.TsNs = b.nextClock(state)
	ev.Mode = state.Mode
	if h != nil {
		ev.HandoffID = new(h.ID)
		ev.Kind = new(h.Kind)
		ev.Capability = new(h.Capability)
		ev.Round = new(h.Round)
		ev.ClaimEpoch = new(h.ClaimEpoch)
		ev.ReofferCount = new(h.ReofferCount)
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

func evStatus[T ~string](s T) *model.EventStatus {
	v := model.EventStatus(s)
	return &v
}
