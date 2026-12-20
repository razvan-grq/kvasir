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
	sf.failErr = errors.New("exit status 5: INCOMPLETE_TURN: STM-1/A/r1/e1 holder=gemini status=claimed")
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
