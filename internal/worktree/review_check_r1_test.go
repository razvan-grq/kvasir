package worktree_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/worktree"
)

const reviewCanary = "r3v13w-s3cr3t-canary-9f4a"

// TestReviewCheckHelper is an isolated subprocess entrypoint for the
// adversarial RunCheck review tests. It uses only the Go standard library and
// performs no work unless arguments are passed after "--".
func TestReviewCheckHelper(*testing.T) {
	args := flag.Args()
	if len(args) == 0 {
		return
	}
	handlers := map[string]func([]string){
		"echo":        func(rest []string) { reviewHelperEcho(os.Stdout, rest) },
		"pwd":         func([]string) { reviewHelperPwd() },
		"env-digest":  func([]string) { reviewHelperEnvDigest() },
		"raw":         reviewHelperRaw,
		"stream":      reviewHelperStream,
		"exit":        func(rest []string) { os.Exit(reviewAtoi(rest[0])) },
		"sleep":       reviewHelperSleep,
		"leak-stream": reviewHelperLeakStream,
		"group-sleep": reviewHelperGroupSleep,
		"hold-write":  reviewHelperHoldWrite,
		"sigterm":     func([]string) { reviewHelperSigterm() },
		"emit-secret": reviewHelperEmitSecret,
	}
	fn, ok := handlers[args[0]]
	if !ok {
		os.Exit(98)
	}
	fn(args[1:])
	os.Exit(0)
}

func reviewHelperEmitSecret(rest []string) {
	_, _ = io.WriteString(os.Stdout, rest[0])
	_, _ = io.WriteString(os.Stderr, rest[0])
	os.Exit(reviewAtoi(rest[1]))
}

func reviewAtoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		os.Exit(97)
	}
	return n
}

func reviewHelperEcho(w io.Writer, args []string) {
	for _, arg := range args {
		_, _ = io.WriteString(w, arg)
		_, _ = io.WriteString(w, "\x00")
	}
}

func reviewHelperPwd() {
	wd, err := os.Getwd()
	if err != nil {
		os.Exit(96)
	}
	if resolved, err := filepath.EvalSymlinks(wd); err == nil {
		wd = resolved
	}
	_, _ = io.WriteString(os.Stdout, wd)
}

func reviewEnvDigest(env []string) string {
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		if strings.HasPrefix(entry, "PWD=") {
			continue
		}
		filtered = append(filtered, entry)
	}
	slices.Sort(filtered)
	h := sha256.New()
	for _, entry := range filtered {
		_, _ = io.WriteString(h, entry)
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func reviewHelperEnvDigest() {
	_, _ = io.WriteString(os.Stdout, reviewEnvDigest(os.Environ()))
}

func reviewHelperRaw(rest []string) {
	outBytes, err := hex.DecodeString(rest[0])
	if err != nil {
		os.Exit(95)
	}
	errBytes, err := hex.DecodeString(rest[1])
	if err != nil {
		os.Exit(94)
	}
	_, _ = os.Stdout.Write(outBytes)
	_, _ = os.Stderr.Write(errBytes)
	os.Exit(reviewAtoi(rest[2]))
}

func reviewStreamChunk(tag byte, size int) []byte {
	buf := make([]byte, size)
	for i := range buf {
		buf[i] = tag ^ byte(i)
	}
	return buf
}

func reviewHelperStream(rest []string) {
	outTotal := reviewAtoi(rest[0])
	errTotal := reviewAtoi(rest[1])
	exitCode := reviewAtoi(rest[2])
	outBuf := reviewStreamChunk('O', 32*1024)
	errBuf := reviewStreamChunk('E', 32*1024)
	outRem, errRem := outTotal, errTotal
	for outRem > 0 || errRem > 0 {
		if outRem > 0 {
			n := min(outRem, len(outBuf))
			_, _ = os.Stdout.Write(outBuf[:n])
			outRem -= n
		}
		if errRem > 0 {
			n := min(errRem, len(errBuf))
			_, _ = os.Stderr.Write(errBuf[:n])
			errRem -= n
		}
	}
	os.Exit(exitCode)
}

func reviewHelperSleep(rest []string) {
	_, _ = io.WriteString(os.Stdout, "r")
	if err := os.WriteFile(rest[0], nil, 0o600); err != nil {
		os.Exit(93)
	}
	time.Sleep(time.Duration(reviewAtoi(rest[1])) * time.Millisecond)
}

func reviewStartHolder(which, pidFile, survivor string) {
	exe, err := os.Executable()
	if err != nil {
		os.Exit(92)
	}
	child := exec.Command(exe, "-test.run=^TestReviewCheckHelper$", "--", "hold-write", survivor)
	switch which {
	case "stdout":
		child.Stdout = os.Stdout
	case "stderr":
		child.Stderr = os.Stderr
	case "both":
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
	default:
		os.Exit(91)
	}
	if err := child.Start(); err != nil {
		os.Exit(90)
	}
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
		os.Exit(89)
	}
}

func reviewHelperLeakStream(rest []string) {
	// rest: <stdout|stderr|both> <pidFile> <survivor> <exitCode> <readyFile?>
	reviewStartHolder(rest[0], rest[1], rest[2])
	if len(rest) > 4 && rest[4] != "" {
		_ = os.WriteFile(rest[4], nil, 0o600)
	}
	os.Exit(reviewAtoi(rest[3]))
}

func reviewHelperGroupSleep(rest []string) {
	// rest: <pidFile> <survivor> <readyFile>
	reviewStartHolder("both", rest[0], rest[1])
	_ = os.WriteFile(rest[2], nil, 0o600)
	time.Sleep(time.Minute)
}

func reviewHelperHoldWrite(rest []string) {
	time.Sleep(5 * time.Second)
	_ = os.WriteFile(rest[0], nil, 0o600)
}

func reviewHelperSigterm() {
	if runtime.GOOS == "windows" {
		os.Exit(88)
	}
	p, err := os.FindProcess(os.Getpid())
	if err != nil {
		os.Exit(87)
	}
	_ = p.Signal(syscall.SIGTERM)
	time.Sleep(time.Minute)
}

func reviewArgv(t *testing.T, args ...string) []string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return append([]string{exe, "-test.run=^TestReviewCheckHelper$", "--"}, args...)
}

func reviewDigestBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func reviewDigestString(s string) string {
	return reviewDigestBytes([]byte(s))
}

func reviewStreamDigest(tag byte, total int) string {
	h := sha256.New()
	chunk := reviewStreamChunk(tag, 32*1024)
	rem := total
	for rem > 0 {
		n := min(rem, len(chunk))
		_, _ = h.Write(chunk[:n])
		rem -= n
	}
	return hex.EncodeToString(h.Sum(nil))
}

func reviewIsLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func reviewAssertExitCode(t *testing.T, got, want *int) {
	t.Helper()
	if want == nil && got != nil {
		t.Errorf("ExitCode = %d, want nil", *got)
		return
	}
	if want != nil && (got == nil || *got != *want) {
		t.Errorf("ExitCode = %v, want %d", got, *want)
	}
}

func reviewAssertResult(t *testing.T, got worktree.CheckResult, argv []string, wantResult string, wantExit *int) {
	t.Helper()
	if got.Result != wantResult {
		t.Errorf("Result = %q, want %q", got.Result, wantResult)
	}
	reviewAssertExitCode(t, got.ExitCode, wantExit)
	if wantCmd := worktree.CheckCommandSHA256(argv); got.CommandSHA256 != wantCmd {
		t.Errorf("CommandSHA256 = %q, want %q", got.CommandSHA256, wantCmd)
	}
	for _, field := range []string{got.CommandSHA256, got.StdoutSHA256, got.StderrSHA256} {
		if !reviewIsLowerHex64(field) {
			t.Errorf("digest %q is not 64-char lowercase hex", field)
		}
	}
	if got.StartedAtNS <= 0 || got.FinishedAtNS < got.StartedAtNS {
		t.Errorf("invalid timestamps: started=%d finished=%d", got.StartedAtNS, got.FinishedAtNS)
	}
}

func reviewWaitFile(ctx context.Context, path string) bool {
	for ctx.Err() == nil {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func reviewKillPIDFile(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
		if runtime.GOOS == "windows" {
			_, _ = p.Wait()
		}
	}
}

func reviewAssertNoLeak(t *testing.T, text string, forbidden ...string) {
	t.Helper()
	for _, raw := range forbidden {
		if raw != "" && strings.Contains(text, raw) {
			t.Errorf("output leaked forbidden value %q in %q", raw, text)
		}
	}
}

type reviewManualCtx struct {
	context.Context
	mu   sync.Mutex
	done chan struct{}
	err  error
}

func newReviewManualCtx(parent context.Context) *reviewManualCtx {
	return &reviewManualCtx{Context: parent, done: make(chan struct{})}
}

func (c *reviewManualCtx) Done() <-chan struct{} { return c.done }

func (c *reviewManualCtx) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *reviewManualCtx) finish(err error) {
	c.mu.Lock()
	if c.err == nil {
		c.err = err
		close(c.done)
	}
	c.mu.Unlock()
}

func TestReviewCheckCommandSHA256Boundaries(t *testing.T) {
	emptyHash := reviewDigestString("")
	if got := worktree.CheckCommandSHA256(nil); got != emptyHash {
		t.Errorf("nil hash = %s, want %s", got, emptyHash)
	}
	if got := worktree.CheckCommandSHA256([]string{}); got != emptyHash {
		t.Errorf("empty slice hash = %s, want %s", got, emptyHash)
	}
	if got := worktree.CheckCommandSHA256([]string{""}); got != reviewDigestString("\x00") {
		t.Errorf("single empty arg hash = %s", got)
	}
	if worktree.CheckCommandSHA256([]string{"a", "bc"}) == worktree.CheckCommandSHA256([]string{"ab", "c"}) {
		t.Error("arg boundary collision: [a bc] vs [ab c]")
	}
	if worktree.CheckCommandSHA256([]string{"a", ""}) == worktree.CheckCommandSHA256([]string{"a"}) {
		t.Error("trailing empty arg collision")
	}
	if worktree.CheckCommandSHA256([]string{"a", "b"}) == worktree.CheckCommandSHA256([]string{"b", "a"}) {
		t.Error("order collision")
	}
	raw := []string{"\xff\xfe", "x\x00y"}
	got := worktree.CheckCommandSHA256(raw)
	if !reviewIsLowerHex64(got) || got != reviewDigestString("\xff\xfe\x00x\x00y\x00") {
		t.Errorf("binary/NUL hash = %q", got)
	}
	// Demonstrates why RunCheck must reject embedded NUL bytes.
	if worktree.CheckCommandSHA256([]string{"a\x00b"}) != worktree.CheckCommandSHA256([]string{"a", "b"}) {
		t.Error("expected raw NUL encoding equivalence for direct CheckCommandSHA256 call")
	}
}

func reviewAssertStream(t *testing.T, label string, gotBytes int64, gotHash string, want string) {
	t.Helper()
	if gotBytes != int64(len(want)) || gotHash != reviewDigestString(want) {
		t.Errorf("%s mismatch: got %d %s, want %d %s", label, gotBytes, gotHash, len(want), reviewDigestString(want))
	}
}

func TestReviewCheckLiteralArgs(t *testing.T) {
	args := []string{
		"$(echo pwn)", "`id`", "$HOME", "%TEMP%",
		"; exit 9", "&& true", "| cat", "*", "a\nb\r\n", "-flag", "", "--",
	}
	if runtime.GOOS != "windows" { // Windows arguments are UTF-16 and cannot carry these bytes.
		args = append(args, "\xff\x80")
	}
	argv := reviewArgv(t, append([]string{"echo"}, args...)...)
	got, err := worktree.RunCheck(t.Context(), t.TempDir(), argv, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	zero := 0
	reviewAssertResult(t, got, argv, "passed", &zero)
	reviewAssertStream(t, "stdout", got.StdoutBytes, got.StdoutSHA256, strings.Join(args, "\x00")+"\x00")
	reviewAssertStream(t, "stderr", got.StderrBytes, got.StderrSHA256, "")
}

func TestReviewCheckWorkdirAndEnv(t *testing.T) {
	t.Run("binds requested workdir", func(t *testing.T) {
		dir := t.TempDir()
		wantDir := dir
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			wantDir = resolved
		}
		argv := reviewArgv(t, "pwd")
		got, err := worktree.RunCheck(t.Context(), dir, argv, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		zero := 0
		reviewAssertResult(t, got, argv, "passed", &zero)
		reviewAssertStream(t, "workdir", got.StdoutBytes, got.StdoutSHA256, wantDir)
	})

	t.Run("inherits caller env without adding entries", func(t *testing.T) {
		t.Setenv("KVASIR_REVIEW_CANARY", reviewCanary)
		wantEnvHex := reviewEnvDigest(os.Environ())
		argv := reviewArgv(t, "env-digest")
		got, err := worktree.RunCheck(t.Context(), t.TempDir(), argv, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		zero := 0
		reviewAssertResult(t, got, argv, "passed", &zero)
		reviewAssertStream(t, "env digest", got.StdoutBytes, got.StdoutSHA256, wantEnvHex)
	})
}

func TestReviewCheckIndependentBinaryStreamsAndExits(t *testing.T) {
	cases := []struct {
		name       string
		outData    []byte
		errData    []byte
		exit       int
		wantResult string
	}{
		{"empty zero", nil, nil, 0, "passed"},
		{"stdout only binary", []byte{0x00, 0x01, '\r', '\n', 0xff, 0x80}, nil, 0, "passed"},
		{"stderr only binary", nil, []byte{0xff, 0x00, 'e', '\n'}, 0, "passed"},
		{"both distinct exit 1", []byte("OUT\x00\xff"), []byte("ERR\x00\xfe"), 1, "failed"},
		{"exit 127", []byte("a"), []byte("b"), 127, "failed"},
		{"exit 255", nil, []byte("max"), 255, "failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			argv := reviewArgv(t, "raw", hex.EncodeToString(tc.outData), hex.EncodeToString(tc.errData), strconv.Itoa(tc.exit))
			got, err := worktree.RunCheck(t.Context(), t.TempDir(), argv, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			wantExit := tc.exit
			reviewAssertResult(t, got, argv, tc.wantResult, &wantExit)
			if got.StdoutBytes != int64(len(tc.outData)) || got.StdoutSHA256 != reviewDigestBytes(tc.outData) {
				t.Errorf("stdout mismatch: got %d %s, want %d %s",
					got.StdoutBytes, got.StdoutSHA256, len(tc.outData), reviewDigestBytes(tc.outData))
			}
			if got.StderrBytes != int64(len(tc.errData)) || got.StderrSHA256 != reviewDigestBytes(tc.errData) {
				t.Errorf("stderr mismatch: got %d %s, want %d %s",
					got.StderrBytes, got.StderrSHA256, len(tc.errData), reviewDigestBytes(tc.errData))
			}
		})
	}
}

func TestReviewCheckLargeStreamsConstantMemory(t *testing.T) {
	const (
		outSize = 16 * 1024 * 1024
		errSize = 8 * 1024 * 1024
	)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	argv := reviewArgv(t, "stream", strconv.Itoa(outSize), strconv.Itoa(errSize), "0")
	got, err := worktree.RunCheck(t.Context(), t.TempDir(), argv, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	runtime.ReadMemStats(&after)

	zero := 0
	reviewAssertResult(t, got, argv, "passed", &zero)
	if got.StdoutBytes != outSize || got.StdoutSHA256 != reviewStreamDigest('O', outSize) {
		t.Errorf("large stdout mismatch: %d %s", got.StdoutBytes, got.StdoutSHA256)
	}
	if got.StderrBytes != errSize || got.StderrSHA256 != reviewStreamDigest('E', errSize) {
		t.Errorf("large stderr mismatch: %d %s", got.StderrBytes, got.StderrSHA256)
	}
	// Streamed 24 MiB total; retained heap delta must stay well below 4 MiB.
	if after.HeapAlloc > before.HeapAlloc && after.HeapAlloc-before.HeapAlloc > 4*1024*1024 {
		t.Errorf("retained heap grew by %d bytes across 24 MiB output", after.HeapAlloc-before.HeapAlloc)
	}
}

type reviewRejectCase struct {
	name    string
	ctx     context.Context
	dir     string
	argv    []string
	timeout time.Duration
	cause   error
}

func reviewBuildRejectCases(t *testing.T, dir string, valid []string) []reviewRejectCase {
	t.Helper()
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, stop := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	t.Cleanup(stop)

	regularFile := filepath.Join(dir, "not-a-dir-"+reviewCanary)
	if err := os.WriteFile(regularFile, []byte("plain"), 0o600); err != nil {
		t.Fatal(err)
	}
	nonExec := filepath.Join(dir, "noexec-"+reviewCanary)
	if err := os.WriteFile(nonExec, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []reviewRejectCase{
		{"empty dir", t.Context(), "", valid, time.Second, nil},
		{"dot dir", t.Context(), ".", valid, time.Second, nil},
		{"relative dir", t.Context(), filepath.Join("rel", reviewCanary), valid, time.Second, nil},
		{"dir with NUL", t.Context(), dir + "\x00" + reviewCanary, valid, time.Second, nil},
		{"regular file dir", t.Context(), regularFile, valid, time.Second, nil},
		{"missing dir", t.Context(), filepath.Join(dir, "missing-"+reviewCanary), valid, time.Second, nil},
		{"nil argv", t.Context(), dir, nil, time.Second, nil},
		{"empty argv slice", t.Context(), dir, []string{}, time.Second, nil},
		{"empty cmd only", t.Context(), dir, []string{""}, time.Second, nil},
		{"empty cmd with arg", t.Context(), dir, []string{"", reviewCanary}, time.Second, nil},
		{"NUL in cmd", t.Context(), dir, []string{reviewCanary + "\x00x"}, time.Second, nil},
		{"NUL after invalid utf8", t.Context(), dir, append(slices.Clone(valid), "\xff\x00"+reviewCanary), time.Second, nil},
		{"NUL trailing last arg", t.Context(), dir, append(slices.Clone(valid), reviewCanary+"\x00"), time.Second, nil},
		{"missing absolute cmd", t.Context(), dir, []string{filepath.Join(dir, reviewCanary)}, time.Second, nil},
		{"missing bare cmd", t.Context(), dir, []string{reviewCanary}, time.Second, nil},
		{"zero timeout", t.Context(), dir, valid, 0, nil},
		{"negative nanosecond", t.Context(), dir, valid, -time.Nanosecond, nil},
		{"negative hour", t.Context(), dir, valid, -time.Hour, nil},
		{"above max timeout", t.Context(), dir, valid, time.Hour + time.Nanosecond, nil},
		{"canceled before start", canceled, dir, valid, time.Second, context.Canceled},
		{"expired before start", expired, dir, valid, time.Second, context.DeadlineExceeded},
		{"canceled with invalid cmd", canceled, dir, []string{}, time.Second, nil},
	}
	if runtime.GOOS != "windows" {
		cases = append(cases, reviewRejectCase{"non-executable file", t.Context(), dir, []string{nonExec}, time.Second, nil})
	}
	return cases
}

func TestReviewCheckValidationAndBeforeStartErrors(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "must-not-exist")
	valid := reviewArgv(t, "sleep", marker, "60000")

	for _, tc := range reviewBuildRejectCases(t, dir, valid) {
		t.Run(tc.name, func(t *testing.T) {
			got, err := worktree.RunCheck(tc.ctx, tc.dir, tc.argv, tc.timeout)
			if err == nil {
				t.Fatal("expected non-nil error")
			}
			if got != (worktree.CheckResult{}) {
				t.Errorf("result = %+v, want zero", got)
			}
			if tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Errorf("err = %v, want errors.Is(%v)", err, tc.cause)
			}
			reviewAssertNoLeak(t, err.Error(), reviewCanary, dir, filepath.Base(dir), valid[0])
		})
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("rejected command executed: %v", err)
	}
}

func TestReviewCheckMinimumTimeoutBoundary(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	argv := reviewArgv(t, "sleep", marker, "60000")
	got, err := worktree.RunCheck(t.Context(), dir, argv, time.Nanosecond)
	if err != nil {
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("unexpected before-start error: %v", err)
		}
		if got != (worktree.CheckResult{}) {
			t.Errorf("result = %+v, want zero", got)
		}
		reviewAssertNoLeak(t, err.Error(), dir, argv[0])
		return
	}
	reviewAssertResult(t, got, argv, "timed_out", nil)
}

func TestReviewCheckCancellationDeadlinesAndProcessGroup(t *testing.T) {
	t.Run("parent deadline shorter than timeout", func(t *testing.T) {
		dir := t.TempDir()
		argv := reviewArgv(t, "sleep", filepath.Join(dir, "ready"), "60000")
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		got, err := worktree.RunCheck(ctx, dir, argv, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		reviewAssertResult(t, got, argv, "timed_out", nil)
	})

	t.Run("process group killed on timeout", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("windows kills direct child only")
		}
		dir := t.TempDir()
		pidFile := filepath.Join(dir, "pid")
		survivor := filepath.Join(dir, "survivor")
		ready := filepath.Join(dir, "ready")
		t.Cleanup(func() { reviewKillPIDFile(pidFile) })

		argv := reviewArgv(t, "group-sleep", pidFile, survivor, ready)
		start := time.Now()
		got, err := worktree.RunCheck(t.Context(), dir, argv, 400*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		reviewAssertResult(t, got, argv, "timed_out", nil)
		time.Sleep(time.Until(start.Add(6 * time.Second)))
		if _, err := os.Stat(survivor); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("grandchild survived timeout process-group kill: %v", err)
		}
	})

	t.Run("cancel after child exit while pipe held never passes", func(t *testing.T) {
		dir := t.TempDir()
		pidFile := filepath.Join(dir, "pid")
		survivor := filepath.Join(dir, "survivor")
		ready := filepath.Join(dir, "ready")
		t.Cleanup(func() { reviewKillPIDFile(pidFile) })

		ctx := newReviewManualCtx(t.Context())
		argv := reviewArgv(t, "leak-stream", "stdout", pidFile, survivor, "0", ready)
		go func() {
			if reviewWaitFile(t.Context(), ready) {
				time.Sleep(250 * time.Millisecond)
				ctx.finish(context.Canceled)
			}
		}()
		got, err := worktree.RunCheck(ctx, dir, argv, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		reviewAssertResult(t, got, argv, "canceled", nil)
	})
}

func TestReviewCheckIncompleteCaptureSingleStreamAndSignal(t *testing.T) {
	for _, tc := range []struct {
		name  string
		which string
		exit  string
	}{
		{"stderr only exit 0", "stderr", "0"},
		{"stdout only exit 7", "stdout", "7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			pidFile := filepath.Join(dir, "pid")
			survivor := filepath.Join(dir, "survivor")
			t.Cleanup(func() { reviewKillPIDFile(pidFile) })

			argv := reviewArgv(t, "leak-stream", tc.which, pidFile, survivor, tc.exit)
			start := time.Now()
			got, err := worktree.RunCheck(t.Context(), dir, argv, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			reviewAssertResult(t, got, argv, "error", nil)
			if runtime.GOOS == "windows" {
				return
			}
			time.Sleep(time.Until(start.Add(6 * time.Second)))
			if _, err := os.Stat(survivor); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("descendant survived incomplete-capture kill: %v", err)
			}
		})
	}

	t.Run("terminated by SIGTERM", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("windows reports terminated process as exit code")
		}
		argv := reviewArgv(t, "sigterm")
		got, err := worktree.RunCheck(t.Context(), t.TempDir(), argv, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		reviewAssertResult(t, got, argv, "error", nil)
	})
}

func reviewAssertJSONOutcome(t *testing.T, name, dir string, argv []string, timeout time.Duration, want string, exit *int, wantKeys []string) {
	t.Helper()
	got, err := worktree.RunCheck(t.Context(), dir, argv, timeout)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	reviewAssertResult(t, got, argv, want, exit)
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("%s marshal: %v", name, err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("%s unmarshal: %v", name, err)
	}
	if keys := slices.Sorted(maps.Keys(obj)); !slices.Equal(keys, wantKeys) {
		t.Errorf("%s keys = %v, want %v", name, keys, wantKeys)
	}
	if exit == nil && obj["exit_code"] != nil {
		t.Errorf("%s exit_code JSON = %v, want null", name, obj["exit_code"])
	}
	reviewAssertNoLeak(t, string(raw), reviewCanary, dir, filepath.Base(dir), argv[0], "TestReviewCheckHelper")
}

func TestReviewCheckJSONSchemaAndNoLeakage(t *testing.T) {
	t.Setenv("KVASIR_REVIEW_ENV_SECRET", reviewCanary)

	capture, err := os.CreateTemp(t.TempDir(), "console")
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = capture, capture
	defer func() {
		os.Stdout, os.Stderr = oldOut, oldErr
		_ = capture.Close()
	}()

	dir := namedTempDir(t)
	wantKeys := []string{
		"command_sha256", "exit_code", "finished_at_ns", "result",
		"started_at_ns", "stderr_bytes", "stderr_sha256", "stdout_bytes", "stdout_sha256",
	}
	reviewAssertJSONOutcome(t, "passed", dir, reviewArgv(t, "emit-secret", reviewCanary, "0"), time.Minute, "passed", new(0), wantKeys)
	reviewAssertJSONOutcome(t, "failed", dir, reviewArgv(t, "emit-secret", reviewCanary, "5"), time.Minute, "failed", new(5), wantKeys)
	reviewAssertJSONOutcome(t, "timed_out", dir, reviewArgv(t, "sleep", filepath.Join(dir, "r-"+reviewCanary), "60000"), 250*time.Millisecond, "timed_out", nil, wantKeys)
	if runtime.GOOS != "windows" {
		reviewAssertJSONOutcome(t, "error", dir, reviewArgv(t, "sigterm"), time.Minute, "error", nil, wantKeys)
	}

	console, err := os.ReadFile(capture.Name())
	if err != nil {
		t.Fatal(err)
	}
	if len(console) != 0 {
		t.Errorf("RunCheck wrote %d bytes to process stdout/stderr", len(console))
	}
}

func reviewRunConcurrentWorker(ctx context.Context, dir string, argv []string, out, errData string, exit int) error {
	wantResult := "failed"
	if exit == 0 {
		wantResult = "passed"
	}
	got, err := worktree.RunCheck(ctx, dir, argv, time.Minute)
	if err != nil {
		return err
	}
	if got.Result != wantResult || got.ExitCode == nil || *got.ExitCode != exit {
		return fmt.Errorf("result=%q exit=%v, want %q %d", got.Result, got.ExitCode, wantResult, exit)
	}
	if got.StdoutSHA256 != reviewDigestString(out) || got.StderrSHA256 != reviewDigestString(errData) {
		return errors.New("stream digest mismatch")
	}
	if got.CommandSHA256 != worktree.CheckCommandSHA256(argv) {
		return errors.New("command digest mismatch")
	}
	return nil
}

func TestReviewCheckConcurrentRace(t *testing.T) {
	const workers = 8
	errs := make([]error, workers)
	var wg sync.WaitGroup
	dir := t.TempDir()
	for i := range workers {
		wg.Go(func() {
			out := fmt.Sprintf("out-%d-%s", i, reviewCanary)
			errData := fmt.Sprintf("err-%d", i)
			argv := reviewArgv(t, "raw", hex.EncodeToString([]byte(out)), hex.EncodeToString([]byte(errData)), strconv.Itoa(i%4))
			errs[i] = reviewRunConcurrentWorker(t.Context(), dir, argv, out, errData, i%4)
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
}
