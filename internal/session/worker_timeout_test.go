package session

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/platform"
	"github.com/razvan-grq/kvasir/internal/watch"
)

const (
	hungWakeTimeout = 40 * time.Second
	hungLease       = 100 * time.Second
	hungPoll        = 10 * time.Second
)

// leaseGit supplies only the ref operations a claim and a delivery need. Any other
// call panics on the nil embedded port.
type leaseGit struct{ bus.GitRepo }

func (leaseGit) Head(context.Context, string) (model.CommitHash, error)         { return "c0", nil }
func (leaseGit) UpdateRef(context.Context, string, model.CommitHash) error      { return nil }
func (leaseGit) CreateWorktree(context.Context, string, model.CommitHash) error { return nil }
func (leaseGit) IsAncestor(context.Context, model.CommitHash, model.CommitHash) (bool, error) {
	return true, nil
}

func (leaseGit) Diff(context.Context, model.CommitHash, model.CommitHash) (bus.DiffSummary, error) {
	return bus.DiffSummary{TouchedWrite: []string{"pkg/a.go"}, AllChangedFiles: []string{"pkg/a.go"}, SliceFiles: 1, SliceLOC: 1}, nil
}

type leaseConfig struct{ cfg model.Config }

func (c leaseConfig) Load(context.Context, string) (model.Config, error) { return c.cfg, nil }

func hungWorkerConfig() model.Config {
	only := []model.FamilyID{"claude"}
	return model.Config{
		TargetBranch:   "main",
		IntegrationCmd: []string{"true"},
		Limits: model.LimitsConfig{
			MaxActiveStimuli: 1, MaxWIPPerStimulus: 2, MaxSlicesPerStimulus: 2,
			DefaultClaimTTLS: int64(hungLease / time.Second), LeaseCapS: 300, MaxRenewals: 2,
			DefaultMaxRounds: 2, HardMaxRounds: 3, MaxReoffers: 1, BaseBackoffS: 5, WakeGraceS: 10,
			IntegrationTimeoutS: 60, DrainTriggerReoffers: 6,
		},
		Gate: model.GateConfig{
			LeakNum: 1, LeakDen: 2, Threshold: 40, MaxUnverifiedLOC: 400, MaxUnverifiedFiles: 8,
			Weights: model.SeverityWeights{Low: 10, Medium: 40, High: 100},
		},
		Families: map[model.FamilyID]model.FamilyConfig{
			"claude": {MaxWIP: 1, WakeCmd: []string{"claude-wake"}},
			"codex":  {MaxWIP: 1, WakeCmd: []string{"codex-wake"}},
		},
		Roles: model.RolesConfig{Implement: only, Verify: only, Tiebreak: only},
	}
}

// hungTurn is one scripted provider process. It returns when ctx ends, like a killed child.
type hungTurn func(ctx context.Context, t *testing.T, b *bus.Bus) ExecResult

func hangTurn(ctx context.Context, _ *testing.T, _ *bus.Bus) ExecResult {
	<-ctx.Done()
	return ExecResult{Started: true, Stdout: []byte(`{"session_id":"partial","status":"running"}`), Err: ctx.Err()}
}

func renewThenHangTurn(ctx context.Context, t *testing.T, b *bus.Bus) ExecResult {
	time.Sleep(25 * time.Second) // Between polls, so nothing else wants bus.lock.
	if _, err := b.Renew(ctx, "H-A", "claude", 1); err != nil {
		t.Errorf("explicit renewal: %v", err)
	}
	return hangTurn(ctx, t, b)
}

// deliverTurn finishes the reoffered work after proving the hung epoch lost its authority.
func deliverTurn(ctx context.Context, t *testing.T, b *bus.Bus) ExecResult {
	req := bus.DeliverRequest{
		ID: "H-A", Actor: "claude", Epoch: 1, DeliveredCommit: "c1",
		Evidence: model.Evidence{Fidelity: model.FidelityReproduced, Permanence: model.PermanenceAutomated},
	}
	if _, err := b.Renew(ctx, req.ID, req.Actor, req.Epoch); err == nil {
		t.Error("hung epoch renewed after reoffer")
	}
	if _, err := b.Deliver(ctx, req); err == nil {
		t.Error("hung epoch delivered after reoffer")
	}
	req.Epoch = 2
	if _, err := b.Deliver(ctx, req); err != nil {
		t.Errorf("current epoch delivery: %v", err)
	}
	return contOK("sid-done")
}

// hungFixture joins the real watcher, adapter and bus around scripted provider turns.
// It is the Runner and the watcher's Notifier.
type hungFixture struct {
	t      *testing.T
	ad     *WorkerAdapter
	bus    *bus.Bus
	turns  []hungTurn
	begin  time.Time
	starts []time.Duration // provider launches
	ends   []time.Duration // worker wakes returned to the watcher
	errs   []error
}

func (f *hungFixture) Run(ctx context.Context, _ string, _ []string, _ string, _ []string) ExecResult {
	f.starts = append(f.starts, time.Since(f.begin))
	if len(f.starts) > len(f.turns) {
		f.t.Errorf("unexpected provider launch %d", len(f.starts))
		return ExecResult{Err: errors.New("unexpected launch")}
	}
	return f.turns[len(f.starts)-1](ctx, f.t, f.bus)
}

func (f *hungFixture) Wake(context.Context, model.FamilyID, []string, string) error { return nil }
func (f *hungFixture) Notify(context.Context, []string, string) error               { return nil }

func (f *hungFixture) NotifyAlert(context.Context, watch.WakeEvent, []string) error { return nil }

func (f *hungFixture) WakeEvent(ctx context.Context, ev watch.WakeEvent, _ []string) error {
	if ev.Type != watch.WakeReady {
		return nil
	}
	err := f.ad.HandleWake(ctx, ev)
	f.ends = append(f.ends, time.Since(f.begin))
	f.errs = append(f.errs, err)
	return err
}

// newHungFixture must run inside a synctest bubble, so that bus.SystemClock, the watcher
// and the wake deadline all follow one fake clock.
func newHungFixture(t *testing.T, turns []hungTurn) (*hungFixture, *Registry) {
	t.Helper()
	ad, _, reg := setupAdapter(t, &fakeBus{}, &fakeRunner{}, "claude")
	b, err := bus.Open(filepath.Join(ad.primaryRepo, ".kvasir"), bus.Options{
		Git: leaseGit{}, ConfigLoader: leaseConfig{hungWorkerConfig()},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	if _, err := b.Init(t.Context(), "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.OpenStimulus(t.Context(), "STM-1", "codex"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Delegate(t.Context(), bus.DelegateRequest{
		ID: "H-A", Stm: "STM-1", Actor: "codex", DedupeKey: "k", Kind: model.KindImplement, Capability: "core",
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("pkg/**")},
		Priority:   model.Priority{CostOfDelay: 1, DurationEst: 1},
	}); err != nil {
		t.Fatal(err)
	}
	fx := &hungFixture{t: t, ad: ad, bus: b, turns: turns, begin: time.Now()}
	ad.bus, ad.runner = b, fx
	return fx, reg
}

func (f *hungFixture) watch(d time.Duration) {
	f.t.Helper()
	w := watch.New(f.bus, f, hungPoll, watch.WithWakeTimeout(hungWakeTimeout), watch.WithLogger(io.Discard))
	ctx, cancel := context.WithTimeout(f.t.Context(), d)
	defer cancel()
	if err := w.Run(ctx); err != nil {
		f.t.Fatalf("watch: %v", err)
	}
}

type leaseEvent struct {
	verb  model.Verb
	epoch model.ClaimEpoch
	at    time.Duration
}

// leaseEvents reads the bus trace for H-A after its delegation.
func (f *hungFixture) leaseEvents() []leaseEvent {
	f.t.Helper()
	_, trace, err := bus.Inspect(f.t.Context(), filepath.Join(f.ad.primaryRepo, ".kvasir"))
	if err != nil {
		f.t.Fatal(err)
	}
	var out []leaseEvent
	for line := range strings.Lines(string(trace)) {
		var ev model.Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			f.t.Fatal(err)
		}
		if ev.HandoffID != nil && ev.Verb != model.VerbDelegate {
			out = append(out, leaseEvent{ev.Verb, *ev.ClaimEpoch, time.Duration(ev.TsNs - f.begin.UnixNano())})
		}
	}
	return out
}

// A hung provider is stopped at the wake deadline, but its lease is neither renewed nor
// released: the work comes back only through lease expiry, once per epoch, and ends in
// the DLQ. The trace is compared whole, so any extra renew, claim or delivery fails.
func TestHungWorkerLeavesLeaseToSweep(t *testing.T) {
	const s = time.Second
	for _, tc := range []struct {
		name   string
		turns  []hungTurn
		starts []time.Duration
		events []leaseEvent
		status model.HandoffStatus
	}{
		{
			name: "every turn hangs", turns: []hungTurn{hangTurn, hangTurn},
			starts: []time.Duration{0, 110 * s},
			events: []leaseEvent{
				{model.VerbClaim, 1, 0},
				{model.VerbExpire, 1, 100 * s},
				{model.VerbClaim, 2, 110 * s},
				{model.VerbExpire, 2, 210 * s},
			},
			status: model.HandoffDLQ,
		},
		{
			name: "control: explicit renewal then recovery", turns: []hungTurn{renewThenHangTurn, deliverTurn},
			starts: []time.Duration{0, 140 * s},
			events: []leaseEvent{
				{model.VerbClaim, 1, 0},
				{model.VerbRenew, 1, 25 * s},
				{model.VerbExpire, 1, 130 * s},
				{model.VerbClaim, 2, 140 * s},
				{model.VerbDeliver, 2, 140 * s},
			},
			status: model.HandoffDelivered,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fx, reg := newHungFixture(t, tc.turns)
				fx.watch(10 * time.Minute)
				if !slices.Equal(fx.starts, tc.starts) {
					t.Errorf("provider launches at %v, want %v", fx.starts, tc.starts)
				}
				if got := fx.leaseEvents(); !slices.Equal(got, tc.events) {
					t.Errorf("lease events = %v, want %v", got, tc.events)
				}
				snap, err := fx.bus.Status(t.Context())
				if err != nil || snap.Handoffs[0].Status != tc.status {
					t.Errorf("final handoff = %+v (err=%v), want %s", snap.Handoffs, err, tc.status)
				}
				assertHungFirstTurn(t, fx, reg)
			})
		})
	}
}

func assertHungFirstTurn(t *testing.T, fx *hungFixture, reg *Registry) {
	t.Helper()
	if len(fx.ends) == 0 || fx.ends[0] != hungWakeTimeout || !errors.Is(fx.errs[0], context.DeadlineExceeded) {
		t.Fatalf("hung wake ended at %v with %v, want the %s deadline", fx.ends, fx.errs, hungWakeTimeout)
	}
	assertSessionAndSlotReleased(t, reg, "claude")
	for _, id := range listExecutionIDs(t, fx.ad.primaryRepo) {
		if _, err := execution.ReadAttempt(fx.ad.primaryRepo, id, 2); !errors.Is(err, execution.ErrStartNotFound) {
			t.Errorf("hung turn was replayed in the same invocation: %v", err)
		}
		d := readAttemptDiagnostic(t, filepath.Join(reg.DiagnosticsDir(), id+"-a1.json"))
		if d.Epoch != 1 {
			continue
		}
		got := [6]any{d.HandoffID, d.Started, d.DurationMs, d.BusOutcome, d.ProcessError, d.ProviderStatus}
		want := [6]any{model.HandoffID("H-A"), true, hungWakeTimeout.Milliseconds(), execution.ResultProviderError, context.DeadlineExceeded.Error(), "running"}
		if got != want {
			t.Errorf("hung diagnostic = %v, want %v", got, want)
		}
		return
	}
	t.Error("no diagnostic for the hung epoch")
}

// The same bound holds for a real child: cancellation kills and reaps it, and the
// adapter reports the kill instead of unfinished or completed work.
func TestHungProviderProcessIsKilled(t *testing.T) {
	ad, sb, reg := newClaimedFixture(t, "claude")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pr := newProcessRunner(t, workerTurn{end: workerHang})
	pr.started = cancel
	ad.runner = pr

	err := wakeWorker(ctx, ad, "claude")
	if err == nil || errors.Is(err, ErrIncompleteTurn) {
		t.Fatalf("HandleWake = %v, want the killed process error", err)
	}
	if len(pr.pids) != 1 || platform.PIDAlive(pr.pids[0]) {
		t.Fatalf("provider pids %v: want one, reaped", pr.pids)
	}
	d, _ := readLatestDiag(t, reg)
	if !d.Started || d.SessionLost || d.BusOutcome != execution.ResultProviderError || d.ProcessError == "" {
		t.Errorf("killed provider diagnostic = %+v", d)
	}
	assertHeldClaim(t, sb, reg, "claude", workerSID)
}
