package worktree

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/razvan-grq/kvasir/internal/platform"
)

const (
	maxCheckTimeout = time.Hour
	checkWaitDelay  = 2 * time.Second

	checkPassed   = "passed"
	checkFailed   = "failed"
	checkCanceled = "canceled"
	checkTimedOut = "timed_out"
	checkError    = "error"
)

// errCheckNotStarted replaces os/exec start errors, which name the command and directory.
var errCheckNotStarted = errors.New("check could not be started")

// CheckResult records a started check as fingerprints, sizes and an outcome.
// ExitCode is set only when Result is "passed" or "failed".
type CheckResult struct {
	CommandSHA256 string `json:"command_sha256"`
	StdoutSHA256  string `json:"stdout_sha256"`
	StderrSHA256  string `json:"stderr_sha256"`
	Result        string `json:"result"`
	StartedAtNS   int64  `json:"started_at_ns"`
	FinishedAtNS  int64  `json:"finished_at_ns"`
	StdoutBytes   int64  `json:"stdout_bytes"`
	StderrBytes   int64  `json:"stderr_bytes"`
	ExitCode      *int   `json:"exit_code"`
}

// RunCheck executes argv directly (no shell) in the absolute directory dir with
// the caller's environment, bounded by timeout (at most one hour). Output is
// hashed and counted as it arrives, never printed or retained.
//
// A check that never started returns an error that omits the command and dir.
// A started check returns a nil error and reports its outcome in Result.
func RunCheck(ctx context.Context, dir string, argv []string, timeout time.Duration) (CheckResult, error) {
	if err := validateCheck(dir, argv, timeout); err != nil {
		return CheckResult{}, err
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	c := exec.CommandContext(runCtx, argv[0], argv[1:]...)
	platform.KillGroupOnCancel(c)
	c.WaitDelay = checkWaitDelay
	c.Dir = dir

	// The pipes are ours because Wait drops ErrWaitDelay and copy errors after a
	// nonzero exit, which would record a partial capture as an ordinary failure.
	stdout, err := newCheckStream()
	if err != nil {
		return CheckResult{}, errCheckNotStarted
	}
	defer stdout.close()
	stderr, err := newCheckStream()
	if err != nil {
		return CheckResult{}, errCheckNotStarted
	}
	defer stderr.close()
	c.Stdout, c.Stderr = stdout.w, stderr.w

	started := time.Now()
	if err := c.Start(); err != nil {
		return CheckResult{}, checkStartError(runCtx)
	}
	complete, waitErr := waitCheck(c, stdout, stderr)

	res := CheckResult{
		CommandSHA256: CheckCommandSHA256(argv),
		StdoutSHA256:  stdout.digest.sum(),
		StderrSHA256:  stderr.digest.sum(),
		StartedAtNS:   started.UnixNano(),
		// Adding the monotonic duration keeps a clock step from reordering the times.
		FinishedAtNS: started.UnixNano() + time.Since(started).Nanoseconds(),
		StdoutBytes:  stdout.digest.size,
		StderrBytes:  stderr.digest.size,
	}
	res.Result, res.ExitCode = classifyCheck(runCtx.Err(), waitErr, complete)
	return res, nil
}

func validateCheck(dir string, argv []string, timeout time.Duration) error {
	switch {
	case !filepath.IsAbs(dir):
		return errors.New("check directory must be an absolute path")
	case len(argv) == 0 || argv[0] == "":
		return errors.New("check command must not be empty")
	case slices.ContainsFunc(argv, func(arg string) bool { return strings.ContainsRune(arg, 0) }):
		return errors.New("check arguments must not contain NUL")
	case timeout <= 0 || timeout > maxCheckTimeout:
		return errors.New("check timeout must be positive and at most 1h")
	}
	return nil
}

func checkStartError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", errCheckNotStarted, err)
	}
	return errCheckNotStarted
}

// checkStream is one output pipe of a check and the digest of what was read from it.
type checkStream struct {
	r, w    *os.File
	digest  streamDigest
	readErr error
}

func newCheckStream() (*checkStream, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	return &checkStream{r: r, w: w, digest: newStreamDigest()}, nil
}

func (s *checkStream) drain() {
	_, s.readErr = io.Copy(&s.digest, s.r)
}

func (s *checkStream) close() {
	_ = s.w.Close()
	_ = s.r.Close()
}

// waitCheck waits for the started command and drains both streams. complete is
// false unless both reached EOF within checkWaitDelay of the process exiting.
func waitCheck(c *exec.Cmd, stdout, stderr *checkStream) (complete bool, waitErr error) {
	// Only the child may hold the write ends, or the reads never reach EOF.
	_ = stdout.w.Close()
	_ = stderr.w.Close()
	var readers sync.WaitGroup
	readers.Go(stdout.drain)
	readers.Go(stderr.drain)
	drained := make(chan struct{})
	go func() {
		readers.Wait()
		close(drained)
	}()

	waitErr = c.Wait()
	select {
	case <-drained:
		return stdout.readErr == nil && stderr.readErr == nil, waitErr
	case <-time.After(checkWaitDelay):
		// A descendant still holds a pipe: kill the group and abandon the reads.
		_ = c.Cancel()
		stdout.close()
		stderr.close()
		<-drained
		return false, waitErr
	}
}

// classifyCheck reports an exit code only for a process that exited by itself,
// with its output fully captured, while the context was still live.
func classifyCheck(ctxErr, waitErr error, complete bool) (string, *int) {
	switch {
	case errors.Is(ctxErr, context.DeadlineExceeded):
		return checkTimedOut, nil
	case ctxErr != nil:
		return checkCanceled, nil
	case !complete:
		return checkError, nil
	case waitErr == nil:
		return checkPassed, new(0)
	}
	if exit, ok := errors.AsType[*exec.ExitError](waitErr); ok && exit.ExitCode() > 0 {
		return checkFailed, new(exit.ExitCode())
	}
	return checkError, nil
}
