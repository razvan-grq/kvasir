package watch_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/watch"
)

const timeoutAdvice = "timeout — inspect hung command"

// cutOffNotifier runs real wake commands but ends their context with a chosen error only
// once the helper has written its marker, so no case depends on process start-up speed.
type cutOffNotifier struct {
	watch.ExecNotifier
	marker string
	end    error // nil lets the command exit by itself
	errs   []error
}

func (n *cutOffNotifier) WakeEvent(ctx context.Context, ev watch.WakeEvent, cmd []string) error {
	cut := &endedContext{Context: ctx, done: make(chan struct{}), err: n.end}
	done := make(chan error, 1)
	go func() { done <- n.ExecNotifier.WakeEvent(cut, ev, cmd) }()
	err := n.await(cut, done)
	n.errs = append(n.errs, err) // TickOnce runs one wake at a time here.
	return err
}

func (n *cutOffNotifier) await(cut *endedContext, done <-chan error) error {
	for {
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Millisecond):
		}
		if n.end != nil && os.Remove(n.marker) == nil {
			close(cut.done)
			return <-done
		}
	}
}

func wakeHelperCmd(t *testing.T) []string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return []string{exe, "-test.run=^TestWakeTimeoutHelper$"}
}

// setupWakeHelper selects the helper's mode and returns a repository that can hold evidence.
func setupWakeHelper(t *testing.T, mode string) (repo, marker string) {
	t.Helper()
	repo, marker = t.TempDir(), filepath.Join(t.TempDir(), "marker")
	if err := os.Mkdir(filepath.Join(repo, ".kvasir"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envWakeHelper, mode)
	t.Setenv(envWakeMarker, marker)
	return repo, marker
}

func geminiWakeStore(cmd []string) *fakeStore {
	fs, _, _ := reconcileFixture()
	gemini := fs.cfg.Families["gemini"]
	gemini.WakeCmd = cmd
	fs.cfg.Families["gemini"] = gemini
	return fs
}

func requireEvidence(t *testing.T, repo string, target watch.LaunchTarget, want string) {
	t.Helper()
	if got := target.Failure(repo); got != want {
		t.Errorf("%s handoff %s evidence = %q, want %q", target.Type, target.ID, got, want)
	}
}

// The returned error, the retry log and the evidence kvasir status reads must name the same
// cause for a real wake process, whatever the killed wrapper had already printed or published.
func TestWakeTimeoutLogAgreesWithEvidence(t *testing.T) {
	helper := wakeHelperCmd(t)
	for _, tc := range []struct {
		name, mode         string
		cmd                []string
		end                error
		wantHint, wantHeld string
		wantLog            string
		attempts           int
	}{
		{"deadline before claim", "hang", helper, context.DeadlineExceeded, "WAKE_TIMEOUT", "", timeoutAdvice, 3},
		{"deadline after claim", "claim-hang", helper, context.DeadlineExceeded, "", "WAKE_TIMEOUT", timeoutAdvice, 3},
		{"deadline after busy output", "busy-hang", helper, context.DeadlineExceeded, "WAKE_TIMEOUT", "", timeoutAdvice, 3},
		{"deadline after published rule", "claim-rule-hang", helper, context.DeadlineExceeded, "", "WAKE_TIMEOUT", timeoutAdvice, 3},
		{"shutdown", "claim-hang", helper, context.Canceled, "", "", "transient failure", 3},
		{"ordinary exit", "claim-exit", helper, nil, "", "LAUNCH_FAILED", "transient failure", 3},
		{"authoritative rule", "claim-rule-exit", helper, nil, "", "", "no automatic retry", 1},
		{"missing CLI", "", []string{"kvasir-test-no-such-cli"}, nil, "MISSING_CLI", "", "missing CLI", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, marker := setupWakeHelper(t, tc.mode)
			fs := geminiWakeStore(tc.cmd)
			n := &cutOffNotifier{ExecNotifier: watch.ExecNotifier{Dir: repo}, marker: marker, end: tc.end}
			clk := &fakeClock{}
			var logs bytes.Buffer
			w := watch.New(fs, n, time.Second, watch.WithClock(clk), watch.WithMaxRetries(3),
				watch.WithRetryBackoff(time.Second), watch.WithLogger(&logs))
			for range 4 { // One more tick than the retry ceiling.
				if err := w.TickOnce(t.Context()); err != nil {
					t.Fatal(err)
				}
				clk.now.Add(int64(time.Minute))
			}

			if len(n.errs) != tc.attempts {
				t.Errorf("wake ran %d times, want %d", len(n.errs), tc.attempts)
			}
			for _, err := range n.errs {
				requireWakeCause(t, err, tc.end)
			}
			// Each attempt logs one cause, so a full count leaves no room for another.
			if got := strings.Count(logs.String(), tc.wantLog); got != tc.attempts {
				t.Errorf("log names %q %d times, want %d:\n%s", tc.wantLog, got, tc.attempts, logs.String())
			}
			requireEvidence(t, repo, watch.HandoffTarget(watch.WakeReady, "gemini", fs.snap.Handoffs[0]), tc.wantHint)
			requireEvidence(t, repo, watch.HandoffTarget("claimed", "gemini", hungClaim()), tc.wantHeld)
		})
	}
}

// requireWakeCause checks that only a deadline reads as one, and that naming it keeps the
// process error a caller needs to see how the command ended.
func requireWakeCause(t *testing.T, err, end error) {
	t.Helper()
	timedOut := errors.Is(end, context.DeadlineExceeded)
	if errors.Is(err, context.DeadlineExceeded) != timedOut {
		t.Errorf("error reads as a deadline = %v, want %v: %v", !timedOut, timedOut, err)
	}
	if !timedOut {
		return
	}
	exit, ok := errors.AsType[*exec.ExitError](err)
	if !ok || !strings.Contains(err.Error(), exit.String()) {
		t.Errorf("timeout hides how the process ended: %v", err)
	}
	if os.Getenv(envWakeHelper) == "busy-hang" && !strings.Contains(err.Error(), busyOutput) {
		t.Errorf("timeout hides the wrapper's stderr: %v", err)
	}
}

// The watcher's own deadline, not a test context, must read the same way. It may expire at
// any point before a claim, even before the process starts, without changing the outcome.
func TestWakeTimeoutFromWatcherDeadline(t *testing.T) {
	repo, _ := setupWakeHelper(t, "hang")
	fs := geminiWakeStore(wakeHelperCmd(t))
	var logs bytes.Buffer
	w := watch.New(fs, watch.ExecNotifier{Dir: repo}, time.Second,
		watch.WithWakeTimeout(500*time.Millisecond), watch.WithMaxRetries(1), watch.WithLogger(&logs))
	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if line := logLine(logs.String(), "exhausted 1/1 attempts"); !strings.Contains(line, timeoutAdvice) {
		t.Errorf("log lacks the timeout advice: %q", logs.String())
	}
	requireEvidence(t, repo, watch.HandoffTarget(watch.WakeReady, "gemini", fs.snap.Handoffs[0]), "WAKE_TIMEOUT")
}

// expiredContext reports a deadline that passed without ever interrupting the command, as
// when it expires between the process exiting and the watcher looking at the result.
type expiredContext struct{ context.Context }

func (expiredContext) Err() error { return context.DeadlineExceeded }

func TestWakeTimeoutIgnoredAfterOwnExit(t *testing.T) {
	for _, tc := range []struct{ mode, wantErr, wantHeld string }{
		{"claim-exit", "exit status 3", "LAUNCH_FAILED"},
		{"claim-rule-exit", "error [INCOMPLETE_TURN]: exit status 5", ""},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			repo, _ := setupWakeHelper(t, tc.mode)
			ev := watch.WakeEvent{Type: watch.WakeReady, Family: "gemini", Stm: "S", HandoffID: "A"}
			err := watch.ExecNotifier{Dir: repo}.WakeEvent(expiredContext{t.Context()}, ev, wakeHelperCmd(t))
			if err == nil || !strings.HasPrefix(err.Error(), tc.wantErr) || errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("wake error = %v, want %q", err, tc.wantErr)
			}
			requireEvidence(t, repo, watch.HandoffTarget("claimed", "gemini", hungClaim()), tc.wantHeld)
		})
	}
}
