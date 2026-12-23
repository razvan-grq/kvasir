package worktree

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/platform"
)

// ExecRunner implements bus.Runner by executing integration_cmd and holdout_cmd
// directly (no shell) inside the active integration worktree directory.
type ExecRunner struct {
	dirFn func() string
}

// NewExecRunner creates an ExecRunner resolving its working directory via dirFn.
func NewExecRunner(dirFn func() string) *ExecRunner {
	return &ExecRunner{dirFn: dirFn}
}

// Run executes cmd bounded by timeout. A command that ran and failed or timed out
// returns an error matching bus.ErrCheckFailed. When discardOutput is true (holdout_cmd),
// stdout and stderr are wired to io.Discard so holdout details never leak (KV-19).
func (r *ExecRunner) Run(ctx context.Context, cmd []string, timeout time.Duration, discardOutput bool) error {
	if len(cmd) == 0 {
		return errors.New("runner command must not be empty")
	}
	runCtx := ctx
	cancel := func() {}
	if timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()

	c := exec.CommandContext(runCtx, cmd[0], cmd[1:]...)
	// Isolate the subprocess group so timeout kills grandchildren too.
	platform.KillGroupOnCancel(c)
	platform.InheritLocks(ctx, c)
	c.WaitDelay = 2 * time.Second
	if r.dirFn != nil {
		c.Dir = r.dirFn()
	}
	if discardOutput {
		c.Stdout = io.Discard
		c.Stderr = io.Discard
	} else {
		// os/exec serializes writes when both streams share the same writer.
		echo := &integrationEcho{remainingBytes: 2048, remainingLines: 20}
		c.Stdout = echo
		c.Stderr = echo
	}
	return classifyRun(ctx, c.Run())
}

func classifyRun(ctx context.Context, err error) error {
	// A successful command can leave a descendant holding the output pipe.
	// WaitDelay then closes that pipe without changing the command's exit.
	if err == nil || errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", bus.ErrCheckFailed, err)
	}
	return err
}

type integrationEcho struct {
	remainingBytes int
	remainingLines int
	truncated      bool
}

// Write keeps draining both streams after truncation so a verbose command
// cannot fail with a broken pipe or change the verification outcome.
func (e *integrationEcho) Write(p []byte) (int, error) {
	if e.truncated {
		return len(p), nil
	}
	n := min(len(p), e.remainingBytes)
	for i, b := range p[:n] {
		if e.remainingLines == 0 {
			n = i
			break
		}
		if b == '\n' {
			e.remainingLines--
		}
	}
	e.remainingBytes -= n
	_, _ = os.Stderr.Write(p[:n])
	if n < len(p) {
		e.truncated = true
		_, _ = os.Stderr.WriteString("\n[integration output truncated]\n")
	}
	return len(p), nil
}
