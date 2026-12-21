package worktree_test

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/worktree"
)

func TestExecRunnerOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires sh")
	}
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
			f, err := os.CreateTemp(t.TempDir(), "output")
			if err != nil {
				t.Fatal(err)
			}
			old := os.Stderr
			os.Stderr = f
			defer func() { os.Stderr = old; _ = f.Close() }()
			err = worktree.NewExecRunner(nil).Run(t.Context(), []string{"sh", "-c", tc.script}, 5*time.Second, tc.discard)
			checkRunnerExit(t, err, tc.exit)
			data, err := os.ReadFile(f.Name())
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != tc.want {
				t.Errorf("got %d bytes: %.100q, want %d bytes: %.100q", len(data), data, len(tc.want), tc.want)
			}
		})
	}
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

func TestIntegrationChildHoldingOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires sh")
	}
	err := worktree.NewExecRunner(nil).Run(t.Context(), []string{"sh", "-c", "sleep 3 & exit 0"}, 10*time.Second, false)
	if err != nil {
		t.Fatalf("successful command with inherited output: %v", err)
	}
}
