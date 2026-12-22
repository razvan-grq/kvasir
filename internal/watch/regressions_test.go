package watch_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

func reconcileFixture() (*fakeStore, *structuredFake, *watch.Watcher) {
	cfg := sampleConfig()
	cfg.Roles.Implement = []model.FamilyID{"gemini"}
	fs := &fakeStore{cfg: cfg, snap: bus.Snapshot{
		Bus:      model.Bus{Mode: model.ModeCruise},
		Stimuli:  []model.Stimulus{{ID: "S", Owner: "claude", Status: model.StimulusActive}},
		Handoffs: []model.Handoff{{ID: "A", Stm: "S", Kind: model.KindImplement, Status: model.HandoffReady, Capability: "core"}},
	}}
	fn := &structuredFake{}
	return fs, fn, watch.New(fs, fn, time.Second, watch.WithMaxConcurrent(1), watch.WithLogger(io.Discard))
}

func TestReconcileStillReadyAfterClaimedPeerSettles(t *testing.T) {
	fs, fn, w := reconcileFixture()
	b := fs.snap.Handoffs[0]
	b.ID = "B"
	fs.snap.Handoffs = append(fs.snap.Handoffs, b)
	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	fs.snap.Handoffs[1].Status = model.HandoffSettled
	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, e := range fn.events[1:] {
		if e.HandoffID == "A" {
			return
		}
	}
	t.Fatal("GR-46: no wake for still-ready A after B settled")
}

// A failed land asks for rework, and the reworked delivery asks for a new decision.
func TestOwnerWakesFollowDelivery(t *testing.T) {
	fs, fn, w := reconcileFixture()
	base := model.CommitHash("t1")
	h := &fs.snap.Handoffs[0]
	h.Status, h.Round, h.ClaimEpoch = model.HandoffDelivered, 1, 1
	tick := func(want ...string) {
		t.Helper()
		fn.events = nil
		if err := w.TickOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		got := make([]string, 0, len(fn.events))
		for _, e := range fn.events {
			got = append(got, e.Key)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("wakes = %v, want %v", got, want)
		}
	}
	tick("deliv:A:r1:e1")
	h.FailedLandBase = &base
	tick("failed_land:A:r1")
	// A subprocess sees only the environment, so it must carry the target that failed.
	if env := fn.events[0].EnvVars(); !slices.Contains(env, "KVASIR_FAILED_LAND_BASE=t1") {
		t.Fatalf("failed_land environment lacks its target commit: %v", env)
	}
	tick()
	h.FailedLandBase, h.Round, h.ClaimEpoch = nil, 2, 2
	tick("deliv:A:r2:e2")
	h.Status, fs.snap.Stimuli[0].Status = model.HandoffSettled, model.StimulusSettled
	tick()
}

func TestBusyOwnerWakeRemainsPendingWithoutExhaustion(t *testing.T) {
	clk := &fakeClock{}
	clk.now.Store(100 * 1e9)
	head := model.CommitHash("h-bad")
	fs := &fakeStore{
		cfg: sampleConfig(),
		snap: bus.Snapshot{
			Bus:     model.Bus{Mode: model.ModeCruise, LastNowNs: 100 * 1e9},
			Stimuli: []model.Stimulus{{ID: "STM-1", Owner: "claude", Status: model.StimulusActive}},
			Handoffs: []model.Handoff{{
				ID: "H-2", Stm: "STM-1", Kind: model.KindImplement, Capability: "core",
				Status: model.HandoffDelivered, Round: 1, FailedLandBase: &head,
			}},
		},
	}
	sf := &structuredFake{failErr: errors.New("SESSION_BUSY: session already has an active invocation")}
	w := watch.New(fs, sf, time.Second, watch.WithClock(clk), watch.WithLogger(io.Discard))
	for _, s := range []int64{100, 111, 132, 160} {
		clk.now.Store(s * 1e9)
		_ = w.TickOnce(t.Context())
	}
	sf.mu.Lock()
	sf.failErr = nil
	before := len(sf.events)
	sf.mu.Unlock()
	clk.now.Store(3600 * 1e9)
	_ = w.TickOnce(t.Context())
	sf.mu.Lock()
	after := len(sf.events)
	sf.mu.Unlock()
	if after == before {
		t.Fatalf("GR-60: busy owner wake exhausted after %d attempts", before)
	}
}

func TestAlertsBypassSaturatedWorkerSlots(t *testing.T) {
	fs, sf, _ := reconcileFixture()
	sf.blockCh = make(chan struct{})
	fs.snap.Bus.Mode = model.ModeIncident
	fs.snap.Bus.Halt = &model.HaltRecord{Caller: "gemini", Reason: "stop", Seq: 1}
	fs.snap.Stimuli[0].Status = model.StimulusEscalated
	w := watch.New(fs, sf, time.Second, watch.WithMaxConcurrent(1), watch.WithLogger(io.Discard))
	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	close(sf.blockCh)
	if len(sf.events) < 2 {
		t.Fatalf("GR-61: expected both halt and escalated alerts despite cap=1, got %+v", sf.events)
	}
}

func TestHistoricalSettledReviewSkipped(t *testing.T) {
	fs, fn, w := reconcileFixture()
	parentID := model.HandoffID("P-1")
	fs.snap.Handoffs = []model.Handoff{
		{ID: parentID, Stm: "S", Kind: model.KindImplement, Status: model.HandoffSettled, Round: 1},
		{ID: "R-1", Stm: "S", ParentID: &parentID, Kind: model.KindVerify, Status: model.HandoffSettled, Round: 1},
	}
	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, e := range fn.events {
		if e.Type == watch.WakeReviewSettled {
			t.Fatalf("GR-62: historical review of settled parent should not wake owner: %+v", e)
		}
	}
}

func TestRealExecNotifierTimeoutKillsSubprocess(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "hang.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs, _, _ := reconcileFixture()
	fs.cfg.Families["gemini"] = model.FamilyConfig{MaxWIP: 1, WakeCmd: []string{script}}
	w := watch.New(fs, watch.ExecNotifier{Dir: dir}, time.Second,
		watch.WithWakeTimeout(150*time.Millisecond),
		watch.WithMaxRetries(1),
		watch.WithLogger(io.Discard),
	)
	start := time.Now()
	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("GR-63: ExecNotifier timeout did not terminate promptly (%s)", elapsed)
	}
}

func TestContextMissingReadyWakeRecoversAfterBriefPublished(t *testing.T) {
	clk := &fakeClock{}
	clk.now.Store(100 * 1e9)
	cfg := sampleConfig()
	cfg.Roles.Implement = []model.FamilyID{"gemini"}
	fs := &fakeStore{cfg: cfg, snap: bus.Snapshot{
		Bus:     model.Bus{Mode: model.ModeCruise, LastNowNs: 100 * 1e9},
		Stimuli: []model.Stimulus{{ID: "S", Owner: "claude", Status: model.StimulusActive}},
		Handoffs: []model.Handoff{{
			ID: "A", Stm: "S", Kind: model.KindImplement, Capability: "core",
			Status: model.HandoffReady, Round: 1, ReadySinceNs: 100 * 1e9, ReadyAfterNs: 100 * 1e9,
		}},
	}}
	sf := &structuredFake{failErr: errors.New("exit status 5: CONTEXT_MISSING: required source or brief missing")}
	w := watch.New(fs, sf, time.Second, watch.WithClock(clk), watch.WithLogger(io.Discard))

	// Three+ missing-brief refusals must NOT exhaust A permanently, and backoff stays bounded.
	for _, s := range []int64{100, 105, 111, 132, 200} {
		clk.now.Store(s * 1e9)
		_ = w.TickOnce(t.Context())
	}
	sf.mu.Lock()
	attemptsWhileMissing := len(sf.events)
	sf.mu.Unlock()
	if attemptsWhileMissing < 3 || attemptsWhileMissing >= 5 {
		t.Fatalf("GR-64: expected bounded backoff retries (3-4 attempts), got %d", attemptsWhileMissing)
	}
	sf.mu.Lock()
	sf.failErr = nil // brief now published
	before := len(sf.events)
	sf.mu.Unlock()
	clk.now.Store(3600 * 1e9)
	_ = w.TickOnce(t.Context())
	sf.mu.Lock()
	after := len(sf.events)
	sf.mu.Unlock()
	if after != before+1 {
		t.Fatalf("GR-64: expected pending handoff A to wake once after brief published (before=%d after=%d)", before, after)
	}
}
