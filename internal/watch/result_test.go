package watch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/model"

	"github.com/razvan-grq/kvasir/internal/bus"
)

func TestWakeResultOverridesOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires sh")
	}
	job := dispatchJob{ev: WakeEvent{Type: WakeReady}}
	for _, rule := range []string{"INCOMPLETE_TURN", "INTERNAL"} {
		script := fmt.Sprintf(`if test -n "$KVASIR_WAKE_RESULT_FILE"; then echo '{"rule":"%s","exit":%d}' > "$KVASIR_WAKE_RESULT_FILE"; fi
 echo 'error [SESSION_BUSY]: /CONTEXT_MISSING
 next line' >&2
 exit %d`, rule, bus.ExitConflict, bus.ExitConflict)
		err := (ExecNotifier{}).WakeEvent(t.Context(), job.ev, []string{"sh", "-c", script})
		if err == nil || isIncompleteTurnError(job, err) != (rule == "INCOMPLETE_TURN") || isBusyError(err) || isContextMissingError(err) {
			t.Fatalf("%s misclassified: %v", rule, err)
		}
	}
}

func TestLaunchCodeStructuredFailures(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires sh")
	}
	for _, tc := range []struct {
		rule string
		exit int
		want string
	}{
		{"USAGE", bus.ExitUsage, "LAUNCH_FAILED"},
		{"KV-06", bus.ExitConfig, "LAUNCH_FAILED"},
		{"MISSING_CLI", bus.ExitConfig, "MISSING_CLI"},
		{"SESSION_BUSY", bus.ExitLockBusy, ""},
		{"CONTEXT_MISSING", bus.ExitConflict, ""},
		{"INCOMPLETE_OWNER_DECISION", bus.ExitConflict, ""},
		{"INTERNAL", bus.ExitInternal, ""},
	} {
		script := fmt.Sprintf(`echo '{"rule":"%s","exit":%d}' > "$KVASIR_WAKE_RESULT_FILE"; exit %d`, tc.rule, tc.exit, tc.exit)
		err := (ExecNotifier{}).WakeEvent(t.Context(), WakeEvent{Type: WakeReady}, []string{"sh", "-c", script})
		if got := launchCode(t.Context(), err); err == nil || got != tc.want {
			t.Errorf("%s: launch code %q, want %q (err=%v)", tc.rule, got, tc.want, err)
		}
	}
}

func TestTimeoutUsesActualClaim(t *testing.T) {
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".kvasir"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "wake")
	t.Setenv(EnvWakeResult, path)
	h := model.Handoff{Stm: "STM", ID: "B", Round: 2, ClaimEpoch: 3, ReofferCount: 1}
	if err := RecordAssignment("gemini", h); err != nil {
		t.Fatal(err)
	}
	result, err := readResult(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), -time.Second)
	defer cancel()
	n := ExecNotifier{Dir: repo}
	n.observe(ctx, WakeEvent{Type: WakeReady, Family: "gemini", Stm: "STM", HandoffID: "A"}, result, ctx.Err())
	target := HandoffTarget("claimed", "gemini", h)
	if code := target.Failure(repo); code != "WAKE_TIMEOUT" {
		t.Fatalf("missing timeout on actual claim: %s", code)
	}
	target.Epoch++
	if target.Failure(repo) != "" {
		t.Fatal("stale failure leaked across epochs")
	}
}

// os/exec reports the context error when a command exits 0 while it is being canceled.
func TestWakeTimeoutSparesCompletedCommand(t *testing.T) {
	late := context.DeadlineExceeded
	if err := classifyResult(late, late, wakeResult{Rule: "OK"}, nil); err != nil {
		t.Errorf("completed wake failed: %v", err)
	}
	for name, err := range map[string]error{
		"claimed only": classifyResult(late, late, wakeResult{Assigned: &LaunchTarget{}}, nil),
		"no result":    classifyResult(late, late, wakeResult{}, os.ErrNotExist),
	} {
		if got := launchCode(t.Context(), err); got != wakeTimeoutCode {
			t.Errorf("%s: launch code %q, want %q (err=%v)", name, got, wakeTimeoutCode, err)
		}
	}
}

func TestNotifierKeepsShortOutputsTogether(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires sh")
	}
	f, err := os.CreateTemp(t.TempDir(), "output")
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = f
	defer func() { os.Stderr = old; _ = f.Close() }()
	n := ExecNotifier{Dir: t.TempDir()}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- n.Notify(ctx, []string{"sh", "-c", "printf begin; touch ready; while ! test -f stop; do sleep .01; done; printf end"}, "")
	}()
	err = n.Notify(ctx, []string{"sh", "-c", "while ! test -f ready; do sleep .01; done; printf middle; touch stop"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(f.Name())
	if err != nil || !strings.Contains(string(data), "beginend") {
		t.Errorf("interleaved output: %q, %v", data, err)
	}
}
