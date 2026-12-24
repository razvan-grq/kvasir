package worktree_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/worktree"
)

func TestExecRunnerOutput(t *testing.T) {
	const truncated = "\n[integration output truncated]\n"
	for _, tc := range []struct {
		name, script, want string
		discard            bool
		exit               int
	}{
		{"short", "printf out; printf err >&2", "outerr", false, 0},
		{"bytes", "printf '%06000d' 0; printf end >&2; exit 7", strings.Repeat("0", 2048) + truncated, false, 7},
		{"lines", "printf 'out\\n'; printf '" + strings.Repeat("err\\n", 70) + "' >&2", "out\n" + strings.Repeat("err\n", 19) + truncated, false, 0},
		{"holdout", "printf secret; printf private >&2; exit 7", "", true, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := captureStderr(t, func() {
				err := worktree.NewExecRunner(nil).Run(t.Context(), []string{"sh", "-c", tc.script}, 5*time.Second, tc.discard)
				checkRunnerExit(t, err, tc.exit)
			})
			if data != tc.want {
				t.Errorf("got %d bytes: %.100q, want %d bytes: %.100q", len(data), data, len(tc.want), tc.want)
			}
		})
	}
}

func captureStderr(t *testing.T, run func()) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "output")
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = f
	defer func() { os.Stderr = old; _ = f.Close() }()
	run()
	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func checkRunnerExit(t *testing.T, err error, want int) {
	t.Helper()
	if want == 0 {
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != want {
		t.Fatalf("want exit %d, got %v", want, err)
	}
}

func TestChildHoldingOutputKeepsSuccess(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for a process")
	}
	for _, holdout := range []bool{false, true} {
		err := worktree.NewExecRunner(nil).Run(t.Context(), []string{"sh", "-c", "sleep 3 & exit 0"}, 10*time.Second, holdout)
		if err != nil {
			t.Errorf("holdout=%v: successful command with inherited output: %v", holdout, err)
		}
	}
}

func TestExecRunnerSeparatesFailureFromNoResult(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct {
		name   string
		ctx    context.Context
		cmd    []string
		failed bool
	}{
		{"exit", t.Context(), []string{"sh", "-c", "exit 1"}, true},
		{"timeout", t.Context(), []string{"sleep", "5"}, true},
		{"missing", t.Context(), []string{"kvasir-no-such-command"}, false},
		{"empty", t.Context(), nil, false},
		{"canceled", canceled, []string{"sleep", "5"}, false},
	} {
		err := worktree.NewExecRunner(nil).Run(tc.ctx, tc.cmd, 200*time.Millisecond, false)
		if err == nil || errors.Is(err, bus.ErrCheckFailed) != tc.failed {
			t.Errorf("%s: ErrCheckFailed should be %v, got %v", tc.name, tc.failed, err)
		}
	}
}
