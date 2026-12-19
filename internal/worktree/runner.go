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
		c.Stdout = os.Stderr
		c.Stderr = os.Stderr
	}
	return c.Run()
}
