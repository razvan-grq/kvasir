package worktree

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"time"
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

// Run executes cmd bounded by timeout. When discardOutput is true (holdout_cmd),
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
	// GR-27: isolate subprocess group so timeout kills grandchildren too.
	configureProcessGroup(c)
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
	err := c.Run()
	// A successful verifier can leave a descendant holding the echo pipe.
	// WaitDelay then closes that pipe without changing the verifier's exit.
	if !discardOutput && errors.Is(err, exec.ErrWaitDelay) {
		return nil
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
