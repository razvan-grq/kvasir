package watch_test

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

type fakeStore struct {
	mu     sync.Mutex
	sweeps int
	snap   bus.Snapshot
	cfg    model.Config
}

func (f *fakeStore) SweepExpired(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sweeps++
	return nil
}

func (f *fakeStore) Status(context.Context) (bus.Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snap, nil
}

func (f *fakeStore) LoadConfig(context.Context) (model.Config, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cfg, nil
}

type wakeCall struct {
	family model.FamilyID
	reason string
}

type fakeNotifier struct {
	mu     sync.Mutex
	wakes  []wakeCall
	notifs []string
}

func (n *fakeNotifier) Wake(_ context.Context, family model.FamilyID, _ []string, reason string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.wakes = append(n.wakes, wakeCall{family: family, reason: reason})
	return nil
}

func (n *fakeNotifier) Notify(_ context.Context, _ []string, reason string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.notifs = append(n.notifs, reason)
	return nil
}

func sampleConfig() model.Config {
	return model.Config{
		TargetBranch: "main",
		NotifyCmd:    []string{"notify"},
		Limits: model.LimitsConfig{
			WakeGraceS: 15,
		},
		Families: map[model.FamilyID]model.FamilyConfig{
			"gemini": {MaxWIP: 2, WakeCmd: []string{"gemini-wake"}},
			"claude": {MaxWIP: 2, WakeCmd: []string{"claude-wake"}},
		},
		Roles: model.RolesConfig{
			Implement: []model.FamilyID{"gemini", "claude"},
			Verify:    []model.FamilyID{"claude", "gemini"},
			Tiebreak:  []model.FamilyID{"claude", "gemini"},
		},
	}
}

type fakeClock struct{ now int64 }

func (c *fakeClock) NowNs() int64 { return c.now }

func TestWatcherWakeGraceAndOwnerAndAlerts(t *testing.T) {
	clk := &fakeClock{now: 100 * 1e9}
	fs := &fakeStore{
		cfg: sampleConfig(),
		snap: bus.Snapshot{
			Bus: model.Bus{Mode: model.ModeCruise, LastNowNs: 100 * 1e9},
			Stimuli: []model.Stimulus{
				{ID: "STM-1", Owner: "claude", Status: model.StimulusActive},
			},
			Handoffs: []model.Handoff{
				{
					ID:           "H-1",
					Stm:          "STM-1",
					Kind:         model.KindImplement,
					Capability:   "core",
					Status:       model.HandoffReady,
					ReadySinceNs: 100 * 1e9,
					ReadyAfterNs: 100 * 1e9,
				},
			},
		},
	}
	fn := &fakeNotifier{}
	w := watch.New(fs, fn, time.Second, watch.WithClock(clk))

	// At t = 0s: only rank 0 (gemini) wakes.
	if err := w.Tick(t.Context()); err != nil {
		t.Fatalf("Tick 0: %v", err)
	}
	if len(fn.wakes) != 1 || fn.wakes[0].family != "gemini" {
		t.Fatalf("at t=0 want [gemini], got %+v", fn.wakes)
	}

	// GR-19: advance ONLY Watcher's clock (bus.json LastNowNs stays stale at 100s!).
	clk.now = 115 * 1e9
	if err := w.Tick(t.Context()); err != nil {
		t.Fatalf("Tick 15: %v", err)
	}
	if len(fn.wakes) != 2 || fn.wakes[1].family != "claude" {
		t.Fatalf("GR-19: at t=15 with stale LastNowNs want [gemini, claude], got %+v", fn.wakes)
	}

	// Incident halt notifies once per halt.Seq.
	fs.mu.Lock()
	fs.snap.Bus.Mode = model.ModeIncident
	fs.snap.Bus.Halt = &model.HaltRecord{Caller: "gemini", Reason: "flaky", Seq: 7}
	fs.snap.Stimuli[0].Status = model.StimulusEscalated
	fs.mu.Unlock()
	if err := w.Tick(t.Context()); err != nil {
		t.Fatalf("Tick incident 1: %v", err)
	}
	if err := w.Tick(t.Context()); err != nil {
		t.Fatalf("Tick incident 2: %v", err)
	}
	if len(fn.notifs) != 2 {
		t.Fatalf("expected exactly 2 deduped notifications (halt + escalated), got %+v", fn.notifs)
	}
}

func TestWatcherRunDeterministicSynctest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fs := &fakeStore{
			cfg:  sampleConfig(),
			snap: bus.Snapshot{Bus: model.Bus{Mode: model.ModeCruise}},
		}
		fn := &fakeNotifier{}
		w := watch.New(fs, fn, 5*time.Second)

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- w.Run(ctx)
		}()

		synctest.Wait()
		// Immediate tick + 3 interval ticks across 15 virtual seconds = 4 sweeps.
		time.Sleep(15 * time.Second)
		synctest.Wait()
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Run returned error: %v", err)
		}

		fs.mu.Lock()
		got := fs.sweeps
		fs.mu.Unlock()
		if got != 4 {
			t.Fatalf("sweeps = %d, want 4", got)
		}
	})
}
