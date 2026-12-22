package worktree_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/worktree"
)

const checkSecret = "s3cr3t-canary"

// TestCheckHelper is the subprocess run by the RunCheck tests, so they need no
// shell or external binary. It does nothing without arguments after "--".
func TestCheckHelper(*testing.T) {
	args := flag.Args()
	if len(args) == 0 {
		return
	}
	switch mode, rest := args[0], args[1:]; mode {
	case "echo":
		for _, arg := range rest {
			fmt.Print(arg, "\x00")
		}
	case "emit": // emit <stdout chunks> <stderr chunks> <exit code>
		emitChunks(atoi(rest[0]), atoi(rest[1]))
		os.Exit(atoi(rest[2]))
	case "block": // block <ready file>
		fmt.Print("partial")
		_ = os.WriteFile(rest[0], nil, 0o600)
		time.Sleep(time.Minute)
	case "leak": // leak <pid file> <survivor file> <exit code>
		startHolder(rest[0], rest[1])
		os.Exit(atoi(rest[2]))
	case "hold": // hold <survivor file>
		time.Sleep(5 * time.Second)
		_ = os.WriteFile(rest[0], nil, 0o600)
	case "kill":
		self, err := os.FindProcess(os.Getpid())
		if err == nil {
			_ = self.Kill()
		}
		time.Sleep(time.Minute)
	}
	os.Exit(0)
}

func atoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		os.Exit(99)
	}
	return n
}

var outChunk, errChunk = strings.Repeat("o\x00\n\xff", 1024), strings.Repeat("e", 4096)

// emitChunks interleaves the two streams so both pipes must drain at once.
func emitChunks(stdout, stderr int) {
	for i := range max(stdout, stderr) {
		if i < stdout {
			_, _ = io.WriteString(os.Stdout, outChunk)
		}
		if i < stderr {
			_, _ = io.WriteString(os.Stderr, errChunk)
		}
	}
}

// startHolder leaves a descendant holding this process's output pipes.
func startHolder(pidFile, survivor string) {
	exe, err := os.Executable()
	if err != nil {
		os.Exit(99)
	}
	child := exec.Command(exe, "-test.run=^TestCheckHelper$", "--", "hold", survivor)
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	if err := child.Start(); err != nil {
		os.Exit(99)
	}
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
		os.Exit(99)
	}
}

func checkArgv(t *testing.T, args ...string) []string {
	t.Helper()
	if testing.Short() {
		t.Skip("starts a process")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return append([]string{exe, "-test.run=^TestCheckHelper$", "--"}, args...)
}

func digest(s string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(s)))
}

// assertCheck verifies the outcome invariants shared by every started check.
// A negative exit means ExitCode must be nil.
func assertCheck(t *testing.T, got worktree.CheckResult, argv []string, result string, exit int) {
	t.Helper()
	if got.Result != result {
		t.Errorf("Result = %q, want %q", got.Result, result)
	}
	switch {
	case exit < 0 && got.ExitCode != nil:
		t.Errorf("ExitCode = %d, want nil", *got.ExitCode)
	case exit >= 0 && (got.ExitCode == nil || *got.ExitCode != exit):
		t.Errorf("ExitCode = %v, want %d", got.ExitCode, exit)
	}
	if want := worktree.CheckCommandSHA256(argv); got.CommandSHA256 != want {
		t.Errorf("CommandSHA256 = %q, want %q", got.CommandSHA256, want)
	}
	if got.StartedAtNS <= 0 || got.FinishedAtNS < got.StartedAtNS {
		t.Errorf("times = %d..%d", got.StartedAtNS, got.FinishedAtNS)
	}
}

func assertStreams(t *testing.T, got worktree.CheckResult, stdout, stderr string) {
	t.Helper()
	if got.StdoutBytes != int64(len(stdout)) || got.StdoutSHA256 != digest(stdout) {
		t.Errorf("stdout = %d bytes %s, want %d bytes %s", got.StdoutBytes, got.StdoutSHA256, len(stdout), digest(stdout))
	}
	if got.StderrBytes != int64(len(stderr)) || got.StderrSHA256 != digest(stderr) {
		t.Errorf("stderr = %d bytes %s, want %d bytes %s", got.StderrBytes, got.StderrSHA256, len(stderr), digest(stderr))
	}
}

func TestCheckCommandSHA256(t *testing.T) {
	for _, tc := range []struct {
		argv  []string
		bytes string
	}{
		{nil, ""},
		{[]string{""}, "\x00"},
		{[]string{"ab"}, "ab\x00"},
		{[]string{"a", "b"}, "a\x00b\x00"},
		{[]string{"a", ""}, "a\x00\x00"},
		{[]string{"b", "a"}, "b\x00a\x00"},
		{[]string{"é\xff", " x "}, "é\xff\x00 x \x00"},
	} {
		if got, want := worktree.CheckCommandSHA256(tc.argv), digest(tc.bytes); got != want {
			t.Errorf("CheckCommandSHA256(%q) = %s, want %s", tc.argv, got, want)
		}
	}
}

func TestRunCheckLiteralArguments(t *testing.T) {
	args := []string{"$HOME", "%PATH%", "*", "a b", "; exit 9", "`id`", `"q"`, "", "--"}
	argv := checkArgv(t, append([]string{"echo"}, args...)...)
	got, err := worktree.RunCheck(t.Context(), t.TempDir(), argv, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	assertCheck(t, got, argv, "passed", 0)
	assertStreams(t, got, strings.Join(args, "\x00")+"\x00", "")
}

func TestRunCheckStreamsAndExit(t *testing.T) {
	for _, tc := range []struct {
		name           string
		stdout, stderr int
		exit           int
		result         string
	}{
		{"empty", 0, 0, 0, "passed"},
		{"empty nonzero", 0, 0, 7, "failed"},
		{"large", 1500, 700, 0, "passed"},
		{"large nonzero", 3, 900, 2, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			argv := checkArgv(t, "emit", strconv.Itoa(tc.stdout), strconv.Itoa(tc.stderr), strconv.Itoa(tc.exit))
			got, err := worktree.RunCheck(t.Context(), t.TempDir(), argv, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			assertCheck(t, got, argv, tc.result, tc.exit)
			assertStreams(t, got, strings.Repeat(outChunk, tc.stdout), strings.Repeat(errChunk, tc.stderr))
		})
	}
}

// Checks can print far more than fits in memory, so output is hashed as it arrives.
func TestRunCheckDoesNotHoldOutput(t *testing.T) {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got, err := worktree.RunCheck(t.Context(), t.TempDir(), checkArgv(t, "emit", "8192", "0", "0"), time.Minute)
	runtime.ReadMemStats(&after)
	if err != nil || got.StdoutBytes != 32<<20 {
		t.Fatalf("read %d bytes: %v", got.StdoutBytes, err)
	}
	if used := after.TotalAlloc - before.TotalAlloc; used > 8<<20 {
		t.Fatalf("allocated %d bytes for 32 MiB of output", used)
	}
}

func TestRunCheckSignaled(t *testing.T) {
	argv := checkArgv(t, "kill")
	got, err := worktree.RunCheck(t.Context(), t.TempDir(), argv, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	assertCheck(t, got, argv, "error", -1)
}

func TestRunCheckTimeout(t *testing.T) {
	dir := t.TempDir()
	argv := checkArgv(t, "block", filepath.Join(dir, "ready"))
	got, err := worktree.RunCheck(t.Context(), dir, argv, 500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	assertCheck(t, got, argv, "timed_out", -1)
}

func TestRunCheckInterruptedWhileRunning(t *testing.T) {
	for _, tc := range []struct {
		result string
		cause  error
	}{
		{"canceled", context.Canceled},
		{"timed_out", context.DeadlineExceeded},
	} {
		t.Run(tc.result, func(t *testing.T) {
			dir := t.TempDir()
			ready := filepath.Join(dir, "ready")
			argv := checkArgv(t, "block", ready)
			ctx := &manualContext{Context: t.Context(), done: make(chan struct{})}
			go func() {
				waitForFile(ctx.Context, ready)
				ctx.err = tc.cause
				close(ctx.done)
			}()
			got, err := worktree.RunCheck(ctx, dir, argv, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			assertCheck(t, got, argv, tc.result, -1)
			assertStreams(t, got, "partial", "")
		})
	}
}

// manualContext ends with a chosen error once done closes, so a parent deadline
// can expire exactly when the helper is known to be running.
type manualContext struct {
	context.Context
	done chan struct{}
	err  error
}

func (c *manualContext) Done() <-chan struct{} { return c.done }

func (c *manualContext) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

func waitForFile(ctx context.Context, path string) {
	for ctx.Err() == nil {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A descendant that keeps the pipes open makes the capture incomplete, whatever
// the command's own exit status.
func TestRunCheckIncompleteCapture(t *testing.T) {
	for _, exit := range []string{"0", "7"} {
		t.Run("exit "+exit, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			pidFile, survivor := filepath.Join(dir, "pid"), filepath.Join(dir, "survivor")
			argv := checkArgv(t, "leak", pidFile, survivor, exit)
			start := time.Now()
			got, err := worktree.RunCheck(t.Context(), dir, argv, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			assertCheck(t, got, argv, "error", -1)
			time.Sleep(time.Until(start.Add(9 * time.Second)))
			if _, err := os.Stat(survivor); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("descendant outlived the process-group kill: %v", err)
			}
		})
	}
}

func TestRunCheckRejectedBeforeStart(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, stop := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer stop()

	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	valid := checkArgv(t, "block", marker)
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		dir     string
		argv    []string
		timeout time.Duration
		cause   error
	}{
		{"empty dir", t.Context(), "", valid, time.Second, nil},
		{"relative dir", t.Context(), checkSecret, valid, time.Second, nil},
		{"missing dir", t.Context(), filepath.Join(dir, checkSecret), valid, time.Second, nil},
		{"nil argv", t.Context(), dir, nil, time.Second, nil},
		{"empty command", t.Context(), dir, []string{"", checkSecret}, time.Second, nil},
		{"NUL command", t.Context(), dir, []string{checkSecret + "\x00"}, time.Second, nil},
		{"NUL argument", t.Context(), dir, append(valid[:len(valid):len(valid)], checkSecret+"\x00"), time.Second, nil},
		{"missing command", t.Context(), dir, []string{filepath.Join(dir, checkSecret)}, time.Second, nil},
		{"missing path command", t.Context(), dir, []string{checkSecret}, time.Second, nil},
		{"zero timeout", t.Context(), dir, valid, 0, nil},
		{"negative timeout", t.Context(), dir, valid, -time.Second, nil},
		{"long timeout", t.Context(), dir, valid, time.Hour + 1, nil},
		{"canceled", canceled, dir, valid, time.Second, context.Canceled},
		{"expired", expired, dir, valid, time.Second, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := worktree.RunCheck(tc.ctx, tc.dir, tc.argv, tc.timeout)
			if err == nil {
				t.Fatal("want error")
			}
			if got != (worktree.CheckResult{}) {
				t.Errorf("result = %+v, want zero", got)
			}
			if tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Errorf("error = %v, want %v", err, tc.cause)
			}
			if msg := err.Error(); strings.Contains(msg, checkSecret) || strings.Contains(msg, dir) {
				t.Errorf("error leaks input: %q", msg)
			}
		})
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("rejected command ran: %v", err)
	}
}

func TestRunCheckMaximumTimeout(t *testing.T) {
	argv := checkArgv(t, "echo")
	got, err := worktree.RunCheck(t.Context(), t.TempDir(), argv, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	assertCheck(t, got, argv, "passed", 0)
}

func TestRunCheckNoLeakage(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "console")
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = f, f
	defer func() { os.Stdout, os.Stderr = oldOut, oldErr; _ = f.Close() }()

	dir := namedTempDir(t)
	argv := checkArgv(t, "echo", checkSecret)
	got, err := worktree.RunCheck(t.Context(), dir, argv, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	console, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	if len(console) != 0 {
		t.Errorf("console got %q", console)
	}
	record, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{checkSecret, filepath.Base(dir), filepath.Base(argv[0]), "TestCheckHelper"} {
		if strings.Contains(string(record), raw) {
			t.Errorf("record %s contains %q", record, raw)
		}
	}
}

// namedTempDir returns a directory whose name cannot occur in a digest or
// timestamp. The base name of t.TempDir is a short number such as 002.
func namedTempDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "private-check-dir")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}
