package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/platform"
)

const (
	envRunnerHelper = "KVASIR_TEST_RUNNER_HELPER"
	envRunnerHold   = "KVASIR_TEST_RUNNER_HOLD"
	envRunnerDir    = "KVASIR_TEST_RUNNER_DIR"

	runnerDescendant = "descendant"
	runnerReady      = "ready"
	runnerRelease    = "release"

	// A descendant outlives runnerPromptBound by far, so only the runner can end a wait early.
	runnerDescendantLife = time.Minute
	runnerPromptBound    = 20 * time.Second
)

// TestOSRunnerDescendantHelper is the stand-in provider and its descendant, not a test of
// its own. The provider ends like a workerTurn: with an exit code or workerHang.
func TestOSRunnerDescendantHelper(t *testing.T) {
	switch mode := os.Getenv(envRunnerHelper); mode {
	case "":
		t.Skip("subprocess helper")
	case runnerDescendant:
		playDescendant(os.Getenv(envRunnerDir))
	default:
		playProvider(mode, os.Getenv(envRunnerHold))
	}
}

func playProvider(end, hold string) {
	_, _ = fmt.Fprintf(os.Stdout, "out %d\n", os.Getpid())
	_, _ = os.Stderr.WriteString("err\n")
	if hold != "" {
		child := exec.Command(os.Args[0], "-test.run=^TestOSRunnerDescendantHelper$")
		child.Env = append(os.Environ(), envRunnerHelper+"="+runnerDescendant)
		if hold == "stdout" {
			child.Stdout = os.Stdout
		} else {
			child.Stderr = os.Stderr
		}
		if err := child.Start(); err != nil {
			os.Exit(98)
		}
		if !waitUntil(func() bool { return fileExists(filepath.Join(os.Getenv(envRunnerDir), runnerReady)) }) {
			os.Exit(97)
		}
	}
	if end == workerHang {
		time.Sleep(runnerDescendantLife) // Far past any kill.
		os.Exit(0)
	}
	code, err := strconv.Atoi(end)
	if err != nil {
		os.Exit(99)
	}
	os.Exit(code)
}

// playDescendant removes the release file to prove that it is still running, then exits.
func playDescendant(dir string) {
	if err := os.WriteFile(filepath.Join(dir, runnerReady), nil, 0o600); err != nil {
		os.Exit(99)
	}
	for deadline := time.Now().Add(runnerDescendantLife); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if os.Remove(filepath.Join(dir, runnerRelease)) == nil {
			break
		}
	}
	os.Exit(0)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func waitUntil(ok func() bool) bool {
	for deadline := time.Now().Add(30 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			return false
		}
	}
	return true
}

// descendantRun is one finished Run call over the stand-in provider.
type descendantRun struct {
	res     ExecResult
	pid     int
	elapsed time.Duration // from the running descendant, and any cancellation, to the return
	release func()        // ends the descendant and fails the test if it was already gone
}

// runWithDescendant cancels a workerHang provider once its descendant holds the hold stream.
// An empty hold starts no descendant.
func runWithDescendant(t *testing.T, end, hold string, files []*os.File, onStart func(int)) descendantRun {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	run := descendantRun{release: func() {}}
	if hold != "" {
		run.release = sync.OnceFunc(func() { releaseDescendant(t, dir) })
		t.Cleanup(run.release)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var began time.Time
	env := []string{envRunnerHelper + "=" + end, envRunnerHold + "=" + hold, envRunnerDir + "=" + dir}
	p := Process{Bin: exe, Args: []string{"-test.run=^TestOSRunnerDescendantHelper$"}, Env: env, ExtraFiles: files}
	p.OnStart = func(pid int) {
		run.pid = pid
		if onStart != nil {
			onStart(pid)
		}
		if hold != "" && !waitUntil(func() bool { return fileExists(filepath.Join(dir, runnerReady)) }) {
			t.Error("descendant did not start")
		}
		began = time.Now()
		if end == workerHang {
			cancel()
		}
	}
	run.res = OSRunner{}.Run(ctx, p)
	run.elapsed = time.Since(began)
	return run
}

func releaseDescendant(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, runnerRelease)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Error(err)
		return
	}
	if !waitUntil(func() bool { return !fileExists(path) }) {
		t.Error("descendant was not running after the runner returned")
	}
}

// A descendant that keeps an output pipe open must not hold up the runner, whether the
// provider was canceled or finished by itself. The provider's own status and output stay
// intact, and the descendant is left running: closing the pipe is not a kill.
func TestOSRunnerReturnsWhileDescendantHoldsOutput(t *testing.T) {
	for _, tc := range []struct {
		name, end, hold string
	}{
		{"canceled with stdout held", workerHang, "stdout"},
		{"canceled with stderr held", workerHang, "stderr"},
		{"success with stdout held", "0", "stdout"},
		{"success with stderr held", "0", "stderr"},
		{"failure with stdout held", "7", "stdout"},
		{"failure with stderr held", "7", "stderr"},
		{"control: success", "0", ""},
		{"control: failure", "7", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := runWithDescendant(t, tc.end, tc.hold, nil, nil)
			if run.elapsed >= runnerPromptBound {
				t.Errorf("returned after %s, want less than %s", run.elapsed, runnerPromptBound)
			}
			assertProviderStatus(t, run.res, tc.end)
			if got, want := string(run.res.Stdout), fmt.Sprintf("out %d\n", run.pid); got != want {
				t.Errorf("stdout = %q, want %q with the callback PID", got, want)
			}
			if got := string(run.res.Stderr); got != "err\n" {
				t.Errorf("stderr = %q, want %q", got, "err\n")
			}
			if platform.PIDAlive(run.pid) {
				t.Errorf("provider %d was not reaped", run.pid)
			}
			run.release()
		})
	}
}

// assertProviderStatus wants the provider's own exit code, or any unsuccessful exit after a
// cancellation.
func assertProviderStatus(t *testing.T, res ExecResult, end string) {
	t.Helper()
	if !res.Started {
		t.Fatalf("provider did not start: %v", res.Err)
	}
	if end == "0" {
		if res.Err != nil {
			t.Errorf("successful provider reported %v", res.Err)
		}
		return
	}
	exit, ok := errors.AsType[*exec.ExitError](res.Err)
	if !ok {
		t.Fatalf("Err = %v, want an exit error", res.Err)
	}
	if end != workerHang && strconv.Itoa(exit.ExitCode()) != end {
		t.Errorf("exit code = %d, want %s", exit.ExitCode(), end)
	}
}
