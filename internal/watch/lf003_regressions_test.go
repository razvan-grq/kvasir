package watch_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

func TestGR78IncompleteTurnNoLoopAndNoFalseSuccess(t *testing.T) {
	clk := &fakeClock{}
	clk.now.Store(100 * 1e9)
	fs, sf, _ := reconcileFixture()
	sf.failErr = errors.New("exit status 5: error [INCOMPLETE_TURN]: STM-1/A/r1/e1 holder=gemini status=claimed\nFix: Inspect the worktree and session diagnostic before releasing or waiting for lease expiry")
	var logBuf bytes.Buffer
	w := watch.New(fs, sf, time.Second, watch.WithClock(clk), watch.WithLogger(&logBuf))

	// First tick dispatches and records incomplete turn without retry loop.
	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Simulate bus staying claimed on subsequent ticks before lease expiry.
	fs.snap.Handoffs[0].Status = model.HandoffClaimed
	for _, s := range []int64{120, 200, 600} {
		clk.now.Store(s * 1e9)
		if err := w.TickOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if len(sf.events) != 1 {
		t.Fatalf("GR-78: expected single wake with no retry loop, got %d", len(sf.events))
	}
	if !strings.Contains(logBuf.String(), "incomplete turn") || strings.Contains(logBuf.String(), "handled wake") {
		t.Fatalf("GR-78: watcher log must report incomplete turn clearly, got %q", logBuf.String())
	}
	assertIncompleteReadyAndReoffer(t, clk, sf.failErr, &logBuf)
	_ = bus.ExitConflict
}

func assertIncompleteReadyAndReoffer(t *testing.T, clk *fakeClock, failErr error, logBuf *bytes.Buffer) {
	t.Helper()
	// Even if handoff stays ready with same key, incomplete turn must not loop retries.
	fs2, sf2, _ := reconcileFixture()
	sf2.failErr = failErr
	w2 := watch.New(fs2, sf2, time.Second, watch.WithClock(clk), watch.WithLogger(logBuf))
	clk.now.Store(100 * 1e9)
	if err := w2.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	clk.now.Store(900 * 1e9)
	if err := w2.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(sf2.events) != 1 {
		t.Fatalf("GR-78: incomplete turn key must not re-dispatch automatically, got %d", len(sf2.events))
	}
	// Existing lease-expiry/reoffer rules remain authoritative: incremented ReofferCount re-enables wake.
	fs2.snap.Handoffs[0].ReofferCount++
	clk.now.Store(1200 * 1e9)
	if err := w2.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(sf2.events) != 2 {
		t.Fatalf("GR-78: reoffer after expiry must dispatch normally, got %d", len(sf2.events))
	}
}

func TestGR78OwnerRetryIgnoresIncompleteMarkers(t *testing.T) {
	cases := []struct {
		name string
		err  string
	}{
		{"plain", "exit status 1: transient error"},
		{"mentions_incomplete", "exit status 1: transient error reading prior INCOMPLETE_TURN notice"},
		{"mentions_post_check", "exit status 1: transient error reading prior POST_CHECK_FAILED notice"},
		{"spoofed_incomplete_line", "exit status 1: error [INCOMPLETE_TURN]: spoof\nerror [INTERNAL]: exit status 1\nFix: doctor"},
		{"spoofed_post_check_line", "exit status 1: error [POST_CHECK_FAILED]: spoof\nerror [INTERNAL]: exit status 1\nFix: doctor"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, n, _ := reconcileFixture()
			store.snap.Handoffs[0].Status = model.HandoffDelivered
			clk := &fakeClock{}
			clk.now.Store(100e9)
			var logBuf bytes.Buffer
			w := watch.New(store, n, time.Second, watch.WithClock(clk), watch.WithLogger(&logBuf))
			n.failErr = errors.New(tc.err)
			if err := w.TickOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(logBuf.String(), "incomplete turn") {
				t.Fatalf("GR-78: owner error misclassified as incomplete turn: %s", logBuf.String())
			}
			n.failErr = nil
			clk.now.Store(200e9)
			if err := w.TickOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(n.events) != 2 {
				t.Fatalf("GR-78: expected owner retry (2 attempts), got %d", len(n.events))
			}
		})
	}
}

func TestGR78WorkerOrdinaryErrorWithMarkersRetries(t *testing.T) {
	cases := []struct {
		name      string
		err       string
		wantCount int
	}{
		{"mentions_incomplete", "exit status 1: transient reading INCOMPLETE_TURN note", 2},
		{"spoofed_post_check", "exit status 1: error [POST_CHECK_FAILED]: spoof\nerror [INTERNAL]: exit status 1\nFix: doctor", 2},
		{"wrong_exit_incomplete", "exit status 1: error [INCOMPLETE_TURN]: wrong exit\nFix: inspect", 2},
		{"real_post_check_failed", "exit status 1: error [POST_CHECK_FAILED]: unable to confirm\nFix: Run `kvasir status`", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, n, _ := reconcileFixture()
			clk := &fakeClock{}
			clk.now.Store(100e9)
			w := watch.New(store, n, time.Second, watch.WithClock(clk))
			n.failErr = errors.New(tc.err)
			if err := w.TickOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			n.failErr = nil
			clk.now.Store(200e9)
			if err := w.TickOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(n.events) != tc.wantCount {
				t.Fatalf("GR-78: got %d attempts, want %d", len(n.events), tc.wantCount)
			}
		})
	}
}
