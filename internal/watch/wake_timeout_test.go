package watch_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

const (
	envWakeHelper = "KVASIR_TEST_WAKE_HELPER"
	envWakeMarker = "KVASIR_TEST_WAKE_MARKER"
	busyOutput    = "error [SESSION_BUSY]: stand-in output"
)

type timedNotifier struct {
	*structuredFake
	begin  time.Time
	starts map[model.FamilyID][]time.Duration
}

func (n *timedNotifier) WakeEvent(ctx context.Context, ev watch.WakeEvent, cmd []string) error {
	n.mu.Lock()
	n.starts[ev.Family] = append(n.starts[ev.Family], time.Since(n.begin))
	n.mu.Unlock()
	return n.structuredFake.WakeEvent(ctx, ev, cmd)
}

// A wake that hangs before claiming is cut off at its deadline, retried with backoff up
// to the limit and then left alone, while another family's wake still goes out at once.
func TestHungWakeRetriesAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fs, sf, _ := reconcileFixture()
		fs.snap.Handoffs = append(fs.snap.Handoffs, model.Handoff{
			ID: "D", Stm: "S", Kind: model.KindImplement, Status: model.HandoffDelivered, Round: 1,
		})
		// Never closed, so only the deadline ends a gemini wake. The fake then returns the
		// context error. TestWakeTimeoutLogAgreesWithEvidence covers killed subprocesses.
		sf.blockCh = make(chan struct{})
		tn := &timedNotifier{structuredFake: sf, begin: time.Now(), starts: map[model.FamilyID][]time.Duration{}}
		var logs bytes.Buffer
		w := watch.New(fs, tn, time.Second,
			watch.WithWakeTimeout(10*time.Second), watch.WithMaxRetries(3),
			watch.WithRetryBackoff(5*time.Second), watch.WithLogger(&logs))

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
		defer cancel()
		if err := w.Run(ctx); err != nil {
			t.Fatal(err)
		}
		// 10s per attempt, then 5s and 10s of backoff.
		if want := []time.Duration{0, 15 * time.Second, 35 * time.Second}; !slices.Equal(tn.starts["gemini"], want) {
			t.Errorf("hung wake attempts at %v, want %v", tn.starts["gemini"], want)
		}
		if want := []time.Duration{0}; !slices.Equal(tn.starts["claude"], want) {
			t.Errorf("healthy owner wakes at %v, want %v", tn.starts["claude"], want)
		}
		for _, want := range []string{"attempt 1/3 failed", "attempt 2/3 failed", "exhausted 3/3 attempts"} {
			line := logLine(logs.String(), want)
			if !strings.Contains(line, "timeout — inspect hung command") {
				t.Errorf("log for %q lacks the timeout advice: %q", want, line)
			}
		}
	})
}

func logLine(logs, want string) string {
	for line := range strings.Lines(logs) {
		if strings.Contains(line, want) {
			return line
		}
	}
	return ""
}

// endedContext ends on demand with a chosen error, so a test can expire a deadline only
// once the subprocess is known to be hanging.
type endedContext struct {
	context.Context
	done chan struct{}
	err  error
}

func (c *endedContext) Done() <-chan struct{} { return c.done }

func (c *endedContext) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

func hungClaim() model.Handoff {
	return model.Handoff{ID: "B", Stm: "S", Round: 2, ClaimEpoch: 3, ReofferCount: 1}
}

// TestWakeTimeoutHelper is the stand-in wake command, not a test of its own.
func TestWakeTimeoutHelper(t *testing.T) {
	mode := os.Getenv(envWakeHelper)
	if mode == "" {
		t.Skip("subprocess helper")
	}
	if strings.HasPrefix(mode, "claim") {
		if err := watch.RecordAssignment("gemini", hungClaim()); err != nil {
			os.Exit(98)
		}
	}
	exit := 3
	if strings.Contains(mode, "rule") {
		exit = bus.ExitConflict
		if err := watch.WriteWakeResult("INCOMPLETE_TURN", exit); err != nil {
			os.Exit(97)
		}
	}
	if strings.HasPrefix(mode, "busy") {
		_, _ = fmt.Fprintln(os.Stderr, busyOutput)
	}
	if err := os.WriteFile(os.Getenv(envWakeMarker), nil, 0o600); err != nil {
		os.Exit(99)
	}
	if strings.HasSuffix(mode, "hang") {
		time.Sleep(time.Minute) // Far past any kill. A surviving helper exits 0 and fails the caller.
		os.Exit(0)
	}
	os.Exit(exit)
}

// startWake runs this binary's helper test as a wake command and returns once the
// helper has written its marker.
func startWake(ctx context.Context, t *testing.T, repo, helper, mode string) <-chan error {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "marker")
	t.Setenv(envWakeHelper, mode)
	t.Setenv(envWakeMarker, marker)
	done := make(chan error, 1)
	go func() {
		ev := watch.WakeEvent{Type: watch.WakeReady, Family: "gemini", Stm: "S", HandoffID: "A", Round: 1}
		done <- watch.ExecNotifier{Dir: repo}.WakeEvent(ctx, ev, []string{exe, "-test.run=^" + helper + "$"})
	}()
	pollUntil(t, "helper marker", func() bool {
		_, err := os.Stat(marker)
		return err == nil
	})
	return done
}

func pollUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// The evidence that kvasir status reads must blame a deadline on the handoff the killed
// wrapper actually held, and must not call a watcher shutdown or plain exit a timeout.
func TestWakeTimeoutEvidenceFromRealProcess(t *testing.T) {
	for _, tc := range []struct {
		name, mode         string
		end                error // nil lets the helper exit by itself
		wantHint, wantHeld string
	}{
		{"deadline before claim", "hang", context.DeadlineExceeded, "WAKE_TIMEOUT", ""},
		{"deadline after claim", "claim-hang", context.DeadlineExceeded, "", "WAKE_TIMEOUT"},
		{"shutdown after claim", "claim-hang", context.Canceled, "", ""},
		{"exit before claim", "exit", nil, "LAUNCH_FAILED", ""},
		{"exit after claim", "claim-exit", nil, "", "LAUNCH_FAILED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			if err := os.Mkdir(filepath.Join(repo, ".kvasir"), 0o700); err != nil {
				t.Fatal(err)
			}
			ctx := &endedContext{Context: t.Context(), done: make(chan struct{}), err: tc.end}
			done := startWake(ctx, t, repo, "TestWakeTimeoutHelper", tc.mode)
			if tc.end != nil {
				close(ctx.done)
			}
			if err := <-done; err == nil {
				t.Fatal("failed wake reported success")
			}
			hint := watch.HandoffTarget(watch.WakeReady, "gemini", model.Handoff{ID: "A", Stm: "S", Round: 1})
			held := watch.HandoffTarget("claimed", "gemini", hungClaim())
			if got := hint.Failure(repo); got != tc.wantHint {
				t.Errorf("hinted handoff evidence = %q, want %q", got, tc.wantHint)
			}
			if got := held.Failure(repo); got != tc.wantHeld {
				t.Errorf("held handoff evidence = %q, want %q", got, tc.wantHeld)
			}
			held.Epoch++
			if got := held.Failure(repo); got != "" {
				t.Errorf("evidence %q leaked into the next epoch", got)
			}
		})
	}
}
