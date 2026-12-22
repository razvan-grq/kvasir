package session

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/razvan-grq/kvasir/internal/watch"
)

// providerWaitDelay bounds the wait for a canceled or exited provider's output pipes.
const providerWaitDelay = 2 * time.Second

// Process describes one provider launch.
type Process struct {
	Bin        string
	Args       []string
	Dir        string
	Env        []string   // added to the caller's environment
	ExtraFiles []*os.File // inherited, so the slot lock stays held until the child exits
	OnStart    func(pid int)
}

// Runner starts a provider process and waits for it.
type Runner interface {
	Run(ctx context.Context, p Process) ExecResult
}

// OSRunner starts the provider binary directly, without a shell.
type OSRunner struct{}

// Run cancels only the provider itself, which stays in the caller's process group so that
// the watcher's group kill reaches it. A descendant may survive and keep an output pipe
// open. The pipes are closed after providerWaitDelay, and later output is dropped.
func (OSRunner) Run(ctx context.Context, p Process) ExecResult {
	cmd := exec.CommandContext(ctx, p.Bin, p.Args...)
	cmd.Dir = p.Dir
	cmd.Env = slices.DeleteFunc(append(os.Environ(), p.Env...), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return strings.EqualFold(key, watch.EnvWakeResult)
	})
	cmd.ExtraFiles = p.ExtraFiles
	cmd.WaitDelay = providerWaitDelay
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = io.MultiWriter(os.Stderr, &stderr)
	if err := cmd.Start(); err != nil {
		return ExecResult{Started: false, Stderr: stderr.Bytes(), Err: err}
	}
	if p.OnStart != nil {
		p.OnStart(cmd.Process.Pid)
	}
	err := cmd.Wait()
	// Only a provider that succeeded without being canceled yields ErrWaitDelay. A
	// descendant holding its output does not change that exit.
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	return ExecResult{Started: true, Stdout: stdout.Bytes(), Stderr: stderr.Bytes(), Err: err}
}
