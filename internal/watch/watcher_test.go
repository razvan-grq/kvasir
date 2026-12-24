package watch_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

type fakeStore struct {
	mu        sync.Mutex
	sweeps    int
	statuses  int
	sweepErrs []error // returned by successive SweepExpired calls; nil once exhausted
	snap      bus.Snapshot
	cfg       model.Config
}

func (f *fakeStore) SweepExpired(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sweeps++
	if len(f.sweepErrs) == 0 {
		return nil
	}
	err := f.sweepErrs[0]
	f.sweepErrs = f.sweepErrs[1:]
	return err
}

func (f *fakeStore) Status(context.Context) (bus.Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses++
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
		Limits:       model.LimitsConfig{WakeGraceS: 15},
		Families: map[model.FamilyID]model.FamilyConfig{
			"gemini": {Vendor: "google", MaxWIP: 2, WakeCmd: []string{"gemini-wake"}},
			"claude": {Vendor: "anthropic", MaxWIP: 2, WakeCmd: []string{"claude-wake"}},
		},
		Roles: model.RolesConfig{
			Implement: []model.FamilyID{"gemini", "claude"},
			Verify:    []model.FamilyID{"claude", "gemini"},
			Tiebreak:  []model.FamilyID{"claude", "gemini"},
		},
	}
}

type fakeClock struct{ now atomic.Int64 }

func (c *fakeClock) NowNs() int64 { return c.now.Load() }

func TestWatcherWakeGraceAndOwnerAndAlerts(t *testing.T) {
	clk := &fakeClock{}
	clk.now.Store(100 * 1e9)
	fs := &fakeStore{
		cfg: sampleConfig(),
		snap: bus.Snapshot{
			Bus:     model.Bus{Mode: model.ModeCruise, LastNowNs: 100 * 1e9},
			Stimuli: []model.Stimulus{{ID: "STM-1", Owner: "claude", Status: model.StimulusActive}},
			Handoffs: []model.Handoff{{
				ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Capability: "core",
				Status: model.HandoffReady, ReadySinceNs: 100 * 1e9, ReadyAfterNs: 100 * 1e9,
			}},
		},
	}
	fn := &fakeNotifier{}
	w := watch.New(fs, fn, time.Second, watch.WithClock(clk))

	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatalf("Tick 0: %v", err)
	}
	if len(fn.wakes) != 1 || fn.wakes[0].family != "gemini" {
		t.Fatalf("at t=0 want [gemini], got %+v", fn.wakes)
	}

	// Advance ONLY Watcher's clock (bus.json LastNowNs stays stale at 100s!).
	clk.now.Store(115 * 1e9)
	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatalf("Tick 15: %v", err)
	}
	if len(fn.wakes) != 2 || fn.wakes[1].family != "claude" {
		t.Fatalf("at t=15 with stale LastNowNs want [gemini, claude], got %+v", fn.wakes)
	}

	// Incident halt notifies once per halt.Seq.
	fs.mu.Lock()
	fs.snap.Bus.Mode = model.ModeIncident
	fs.snap.Bus.Halt = &model.HaltRecord{Caller: "gemini", Reason: "flaky", Seq: 7}
	fs.snap.Stimuli[0].Status = model.StimulusEscalated
	fs.mu.Unlock()
	_ = w.TickOnce(t.Context())
	_ = w.TickOnce(t.Context())
	if len(fn.notifs) != 2 {
		t.Fatalf("expected exactly 2 deduped notifications (halt + escalated), got %+v", fn.notifs)
	}
}

// A family without a wake_cmd is never launched and does not delay the next one.
func TestWatcherPassesOverFamilyWithoutWakeCmd(t *testing.T) {
	clk := &fakeClock{}
	clk.now.Store(100 * 1e9)
	cfg := sampleConfig()
	cfg.Families["session"] = model.FamilyConfig{Vendor: "anthropic", MaxWIP: 1}
	cfg.Roles.Implement = []model.FamilyID{"session", "gemini"}
	fs := &fakeStore{cfg: cfg, snap: bus.Snapshot{
		Bus: model.Bus{Mode: model.ModeCruise, LastNowNs: 100 * 1e9},
		Stimuli: []model.Stimulus{
			{ID: "STM-1", Owner: "session", Status: model.StimulusActive},
			{ID: "STM-2", Owner: "session", Status: model.StimulusActive},
		},
		Handoffs: []model.Handoff{
			{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Capability: "core", Status: model.HandoffReady, ReadySinceNs: 100 * 1e9, ReadyAfterNs: 100 * 1e9},
			{ID: "H-2", Stm: "STM-2", Kind: model.KindImplement, Capability: "core", Status: model.HandoffDelivered, Round: 1},
		},
	}}
	fn := &fakeNotifier{}
	if err := watch.New(fs, fn, time.Second, watch.WithClock(clk)).TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(fn.wakes) != 1 || fn.wakes[0].family != "gemini" {
		t.Fatalf("want one immediate wake for gemini, got %+v", fn.wakes)
	}
}

type structuredFake struct {
	mu      sync.Mutex
	events  []watch.WakeEvent
	blockCh chan struct{}
	failErr error
}

func (s *structuredFake) Wake(context.Context, model.FamilyID, []string, string) error { return nil }

func (s *structuredFake) Notify(context.Context, []string, string) error { return nil }

func (s *structuredFake) NotifyAlert(_ context.Context, ev watch.WakeEvent, _ []string) error {
	s.mu.Lock()
	s.events = append(s.events, ev)
	s.mu.Unlock()
	return nil
}

func (s *structuredFake) WakeEvent(ctx context.Context, ev watch.WakeEvent, _ []string) error {
	s.mu.Lock()
	s.events = append(s.events, ev)
	block := s.blockCh
	failErr := s.failErr
	s.mu.Unlock()
	if ev.Family == "gemini" && block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return failErr
}

func TestWatcherAsyncNonBlockingRetryAndOwnerRecovery(t *testing.T) {
	clk := &fakeClock{}
	clk.now.Store(100 * 1e9)
	head := model.CommitHash("h-bad")
	fs := &fakeStore{
		cfg: sampleConfig(),
		snap: bus.Snapshot{
			Bus: model.Bus{Mode: model.ModeCruise, LastNowNs: 100 * 1e9},
			Stimuli: []model.Stimulus{
				{ID: "STM-1", Owner: "claude", Status: model.StimulusActive},
				{ID: "STM-2", Owner: "claude", Status: model.StimulusActive},
				{ID: "STM-3", Owner: "claude", Status: model.StimulusActive},
			},
			Handoffs: []model.Handoff{
				{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Capability: "core", Status: model.HandoffReady, ReadySinceNs: 100 * 1e9, ReadyAfterNs: 100 * 1e9},
				{ID: "H-2", Stm: "STM-2", Kind: model.KindImplement, Capability: "core", Status: model.HandoffDelivered, Round: 1, FailedLandBase: &head},
				{ID: "H-3", Stm: "STM-3", Kind: model.KindImplement, Capability: "core", Status: model.HandoffDelivered, Round: 1},
			},
		},
	}
	sf := &structuredFake{blockCh: make(chan struct{})}
	var logs bytes.Buffer
	w := watch.New(fs, sf, time.Second,
		watch.WithClock(clk),
		watch.WithMaxRetries(2),
		watch.WithRetryBackoff(5*time.Second),
		watch.WithLogger(&logs),
	)

	// Tick must NOT block on hung gemini wake; claude owner wakes (failed_land + delivered) still dispatch!
	if err := w.Tick(t.Context()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	// Sweeps stay responsive while gemini is hung.
	if err := w.Tick(t.Context()); err != nil {
		t.Fatalf("second Tick while hung: %v", err)
	}
	close(sf.blockCh)
	w.Wait()

	sf.mu.Lock()
	types := make([]watch.WakeType, 0, len(sf.events))
	for _, ev := range sf.events {
		types = append(types, ev.Type)
	}
	sf.mu.Unlock()
	if len(types) != 3 {
		t.Fatalf("expected 3 unique events (ready, failed_land, delivered), got %v", types)
	}

	// Retry exhaustion logs actionable message.
	sf2 := &structuredFake{failErr: errors.New("auth login required")}
	fs.snap.Handoffs = fs.snap.Handoffs[:1]
	fs.snap.Stimuli = fs.snap.Stimuli[:1]
	w2 := watch.New(fs, sf2, time.Second,
		watch.WithClock(clk), watch.WithMaxRetries(2), watch.WithRetryBackoff(5*time.Second), watch.WithLogger(&logs),
	)
	_ = w2.TickOnce(t.Context())
	clk.now.Store(106 * 1e9)
	_ = w2.TickOnce(t.Context())
	clk.now.Store(200 * 1e9)
	_ = w2.TickOnce(t.Context()) // exhausted; must not dispatch 3rd time
	geminiAttempts := 0
	for _, ev := range sf2.events {
		if ev.Family == "gemini" {
			geminiAttempts++
		}
	}
	if geminiAttempts != 2 {
		t.Fatalf("expected exactly 2 failed gemini attempts before exhaustion, got %d (all=%+v)", geminiAttempts, sf2.events)
	}
	if !bytes.Contains(logs.Bytes(), []byte("exhausted 2/2")) {
		t.Fatalf("expected exhausted diagnostic in logs, got %s", logs.String())
	}
}

func TestWatcherRunDeterministicSynctest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fs := &fakeStore{cfg: sampleConfig(), snap: bus.Snapshot{Bus: model.Bus{Mode: model.ModeCruise}}}
		fn := &fakeNotifier{}
		w := watch.New(fs, fn, 5*time.Second)

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- w.Run(ctx) }()

		synctest.Wait()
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

// A tick that fails after startup (bus.lock held past the wait, a passing git or I/O error)
// must not end the daemon: Run logs it once per distinct message and keeps ticking.
func TestWatcherRunSurvivesFailedTicks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lockBusy := &bus.Error{Kind: bus.KindLockBusy, Rule: "KV-03", Msg: "bus.lock busy"}
		gitDown := errors.New("git status: exit status 128")
		fs := &fakeStore{
			cfg:       sampleConfig(),
			snap:      bus.Snapshot{Bus: model.Bus{Mode: model.ModeCruise}},
			sweepErrs: []error{lockBusy, nil, gitDown, gitDown, nil},
		}
		var logs bytes.Buffer
		w := watch.New(fs, &fakeNotifier{}, 5*time.Second, watch.WithLogger(&logs))

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- w.Run(ctx) }()

		synctest.Wait()
		time.Sleep(22 * time.Second)
		synctest.Wait()
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Run returned %v after transient tick failures, want nil on cancel", err)
		}
		if fs.sweeps != 5 || fs.statuses != 2 {
			t.Fatalf("got %d sweeps and %d completed ticks, want 5 and 2", fs.sweeps, fs.statuses)
		}
		for want, n := range map[string]int{
			"tick failed; retrying every 5s: KV-03: bus.lock busy":        1,
			"tick failed; retrying every 5s: git status: exit status 128": 1,
			"tick recovered after 1 failed attempt(s)":                    1,
			"tick recovered after 2 failed attempt(s)":                    1,
		} {
			if got := bytes.Count(logs.Bytes(), []byte(want)); got != n {
				t.Errorf("log line %q appears %d times, want %d\n%s", want, got, n, logs.String())
			}
		}
	})
}

// A first tick that fails for anything but lock contention is a setup problem, so Run still
// reports it instead of retrying forever.
func TestWatcherRunReturnsFirstTickSetupError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		noBus := &bus.Error{Kind: bus.KindConfig, Rule: "KV-06", Msg: "no kvasir.toml on main"}
		fs := &fakeStore{cfg: sampleConfig(), sweepErrs: []error{noBus}}
		w := watch.New(fs, &fakeNotifier{}, 5*time.Second, watch.WithLogger(&bytes.Buffer{}))

		if err := w.Run(t.Context()); !errors.Is(err, noBus) {
			t.Fatalf("Run = %v, want the first tick's setup error", err)
		}
		if fs.sweeps != 1 {
			t.Fatalf("sweeps = %d, want 1 (no retry after a setup error)", fs.sweeps)
		}
	})
}

// The owner gets the first chance to answer. A person is asked once, when the owner's turn has
// ended and the question is still open, or right away when the owner cannot be launched.
func TestWatcherAsksOwnerThenPerson(t *testing.T) {
	type step struct{ wakes, alerts int } // totals after each pass
	for _, tc := range []struct {
		name          string
		ownerLaunched bool
		mode          model.Mode
		once, restart bool // single passes, each in a new process
		ownerErr      error
		want          []step
	}{
		{"running watcher", true, model.ModeCruise, false, false, nil, []step{{1, 0}, {1, 1}, {1, 1}}},
		{"restarted watcher", true, model.ModeCruise, false, true, nil, []step{{1, 0}, {1, 1}, {1, 1}}},
		{"single passes", true, model.ModeCruise, true, true, nil, []step{{1, 1}, {1, 1}, {1, 1}}},
		{"single passes with a failing owner", true, model.ModeCruise, true, true, errors.New("quota"), []step{{1, 1}, {2, 1}, {3, 1}}},
		{"owner is not launched", false, model.ModeCruise, false, true, nil, []step{{0, 1}, {0, 1}, {0, 1}}},
		{"incident", true, model.ModeIncident, false, false, nil, []step{{0, 1}, {0, 1}, {0, 1}}},
		{"single passes during an incident", true, model.ModeIncident, true, true, nil, []step{{0, 1}, {0, 1}, {0, 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := &fakeClock{}
			clk.now.Store(100 * 1e9)
			cfg := sampleConfig()
			if !tc.ownerLaunched {
				cfg.Families["claude"] = model.FamilyConfig{Vendor: "anthropic", MaxWIP: 1}
			}
			fs := &fakeStore{cfg: cfg, snap: bus.Snapshot{
				Bus:     model.Bus{Mode: tc.mode, LastNowNs: 100 * 1e9},
				Stimuli: []model.Stimulus{{ID: "STM-1", Owner: "claude", Status: model.StimulusActive}},
				Handoffs: []model.Handoff{{
					ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Capability: "core", Status: model.HandoffAsked, Round: 1, ClaimEpoch: 1,
					Questions: []model.Question{{ClaimEpoch: 1, Family: "gemini", Question: "json or toml?"}},
				}},
			}}
			fn := &questionNotifier{ownerErr: tc.ownerErr}
			dir := t.TempDir()
			start := func() *watch.Watcher {
				return watch.New(fs, fn, time.Second, watch.WithClock(clk), watch.WithQuestionLog(dir), watch.WithLogger(io.Discard))
			}
			w := start()
			pass := func(want step) {
				t.Helper()
				if tc.restart {
					w = start()
				}
				tick := w.Tick
				if tc.once {
					tick = w.TickOnce
				}
				if err := tick(t.Context()); err != nil {
					t.Fatal(err)
				}
				w.Wait()
				if got := (step{len(fn.wakes), len(fn.notifs)}); got != want {
					t.Fatalf("got %+v, want %+v: %+v and %+v", got, want, fn.wakes, fn.notifs)
				}
			}
			for _, want := range tc.want {
				pass(want)
			}
			if !strings.Contains(fn.notifs[0], "json or toml?") {
				t.Errorf("the alert does not show the question: %q", fn.notifs[0])
			}
			if tc.mode == model.ModeIncident {
				return
			}
			// The next question on the same handoff is new to both.
			fn.wakes, fn.notifs = nil, nil
			fs.mu.Lock()
			fs.snap.Handoffs[0].ClaimEpoch = 2
			fs.snap.Handoffs[0].Questions = append(fs.snap.Handoffs[0].Questions, model.Question{ClaimEpoch: 2, Family: "gemini", Question: "tabs?"})
			fs.mu.Unlock()
			pass(tc.want[0])
		})
	}
}

func openQuestion() bus.Snapshot {
	return bus.Snapshot{
		Bus:      model.Bus{Mode: model.ModeCruise},
		Stimuli:  []model.Stimulus{{ID: "STM-1", Owner: "claude", Status: model.StimulusActive}},
		Handoffs: []model.Handoff{{ID: "H-1", Stm: "STM-1", Status: model.HandoffAsked, Round: 1, ClaimEpoch: 1}},
	}
}

// An answer that arrives during the owner's turn leaves nothing to alert anybody about.
func TestWatcherDoesNotAlertAnsweredQuestion(t *testing.T) {
	fs := &fakeStore{cfg: sampleConfig(), snap: openQuestion()}
	fn := &questionNotifier{onWake: func() {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		fs.snap.Handoffs = []model.Handoff{{ID: "H-1", Stm: "STM-1", Status: model.HandoffClaimed, Round: 1, ClaimEpoch: 2}}
	}}
	if err := watch.New(fs, fn, time.Second).TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(fn.wakes) != 1 || len(fn.notifs) != 0 {
		t.Errorf("got %+v and %+v, want one wake and no alert", fn.wakes, fn.notifs)
	}
}

// A pass can read the bus just before the owner answers and see the owner's turn end after it.
func TestWatcherChecksQuestionAgainBeforeAlert(t *testing.T) {
	for name, change := range map[string]func(*bus.Snapshot){
		"answered":    func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffReady },
		"asked again": func(s *bus.Snapshot) { s.Handoffs[0].ClaimEpoch = 2 },
		"escalated":   func(s *bus.Snapshot) { s.Stimuli[0].Status = model.StimulusEscalated },
	} {
		t.Run(name, func(t *testing.T) {
			fs := &lateStore{fakeStore: fakeStore{cfg: sampleConfig(), snap: openQuestion()}}
			turn := make(chan struct{})
			fn := &questionNotifier{onWake: func() { <-turn }}
			w := watch.New(fs, fn, time.Second)
			if err := w.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			fs.afterStatus = func() {
				fs.afterStatus = nil
				after := openQuestion()
				change(&after)
				fs.mu.Lock()
				fs.snap = after
				fs.mu.Unlock()
				close(turn)
				w.Wait()
			}
			if err := w.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			w.Wait()
			if len(fn.wakes) != 1 || len(fn.notifs) != 0 {
				t.Errorf("got %+v and %+v, want one wake and no alert", fn.wakes, fn.notifs)
			}
		})
	}
}

// lateStore changes the bus right after a pass has read it.
type lateStore struct {
	fakeStore
	afterStatus func()
}

func (s *lateStore) Status(ctx context.Context) (bus.Snapshot, error) {
	snap, err := s.fakeStore.Status(ctx)
	if s.afterStatus != nil {
		s.afterStatus()
	}
	return snap, err
}

// With one slot, a wake that sorts first must not keep a question from its owner and from a
// person for good, even when every pass is a new process.
func TestWatcherOnceReachesQuestionBehindOtherWakes(t *testing.T) {
	for _, review := range []model.HandoffID{"A-1", "V-1"} { // before and after its parent
		t.Run(string(review), func(t *testing.T) {
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				cfg := sampleConfig()
				cfg.Families["claude"] = model.FamilyConfig{Vendor: "anthropic", MaxWIP: 1, WakeCmd: []string{"claude-wake"}}
				parent := model.HandoffID("H-1")
				handoffs := []model.Handoff{
					{ID: "S-1", Stm: "STM-2", Kind: model.KindImplement, Status: model.HandoffDelivered, Round: 1, ClaimEpoch: 1},
					{ID: parent, Stm: "STM-1", Kind: model.KindImplement, Status: model.HandoffDelivered, Round: 1, ClaimEpoch: 1},
					{ID: "R-1", Stm: "STM-1", ParentID: &parent, Kind: model.KindVerify, Status: model.HandoffSettled, Round: 1, ClaimEpoch: 1},
					{ID: review, Stm: "STM-1", ParentID: &parent, Kind: model.KindTiebreak, Status: model.HandoffAsked, Round: 1, ClaimEpoch: 1},
					{ID: "Z-1", Stm: "STM-2", Kind: model.KindImplement, Status: model.HandoffAsked, Round: 1, ClaimEpoch: 1},
				}
				slices.SortFunc(handoffs, func(a, b model.Handoff) int { return strings.Compare(string(a.ID), string(b.ID)) })
				fs := &fakeStore{cfg: cfg, snap: bus.Snapshot{
					Bus: model.Bus{Mode: model.ModeCruise},
					Stimuli: []model.Stimulus{
						{ID: "STM-1", Owner: "claude", Status: model.StimulusActive},
						{ID: "STM-2", Owner: "claude", Status: model.StimulusActive},
					},
					Handoffs: handoffs,
				}}
				fn := &questionNotifier{onWake: func() { time.Sleep(time.Second) }}
				for range 3 {
					if err := watch.New(fs, fn, time.Second, watch.WithQuestionLog(dir)).TickOnce(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				count := map[string]int{}
				for _, wake := range fn.wakes {
					count[wake.reason]++
				}
				if count["question on "+string(review)] != 1 || count["question on Z-1"] != 1 || len(fn.notifs) != 2 {
					t.Errorf("got %v and %v, want one wake and one alert for each question", count, fn.notifs)
				}
				if count["delivered S-1"] == 0 || count["delivered H-1"]+count["review settled R-1"] != 0 {
					t.Errorf("got %v, want no wake for the change whose review waits for an answer", count)
				}
			})
		})
	}
}

// A process that is being started holds a copy of every open file for a moment.
func TestReleasedLockIsFreeDespiteCopies(t *testing.T) {
	dir := t.TempDir()
	release, err := watch.Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	var lock, open syscall.Stat_t
	if err := syscall.Stat(filepath.Join(dir, "watch.lock"), &lock); err != nil {
		t.Fatal(err)
	}
	copies := 0
	for fd := range 256 {
		if syscall.Fstat(fd, &open) != nil || open.Ino != lock.Ino || open.Dev != lock.Dev {
			continue
		}
		if held, err := syscall.Dup(fd); err == nil {
			copies++
			defer func() { _ = syscall.Close(held) }()
		}
	}
	if err := release(); err != nil || copies == 0 {
		t.Fatalf("release: %v with %d copies", err, copies)
	}
	if release, err = watch.Lock(dir); err != nil {
		t.Fatalf("the lock is still held: %v", err)
	}
	_ = release()
}

// questionNotifier lets the owner's turn fail or change the bus.
type questionNotifier struct {
	fakeNotifier
	ownerErr error
	onWake   func()
}

func (n *questionNotifier) Wake(ctx context.Context, family model.FamilyID, cmd []string, reason string) error {
	if n.onWake != nil {
		n.onWake()
	}
	return errors.Join(n.fakeNotifier.Wake(ctx, family, cmd, reason), n.ownerErr)
}
