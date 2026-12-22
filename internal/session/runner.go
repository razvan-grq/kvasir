package session

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/razvan-grq/kvasir/internal/watch"
)

// OSRunner invokes provider binaries directly (no shell), recording child PID on Start.
type OSRunner struct{}

// Run executes bin with args inside dir.
func (r OSRunner) Run(ctx context.Context, bin string, args []string, dir string, extraEnv []string) ExecResult {
	return r.RunWithGuard(ctx, bin, args, dir, extraEnv, nil, nil)
}

// RunWithPID starts bin directly and invokes onStart(pid) immediately after Start succeeds.
func (r OSRunner) RunWithPID(ctx context.Context, bin string, args []string, dir string, extraEnv []string, onStart func(int)) ExecResult {
	return r.RunWithGuard(ctx, bin, args, dir, extraEnv, nil, onStart)
}

// RunWithGuard starts bin directly with optional extraFiles inherited across exec so a kernel
// slot flock stays held by the child from fork until exit.
func (OSRunner) RunWithGuard(ctx context.Context, bin string, args []string, dir string, extraEnv []string, extraFiles []*os.File, onStart func(int)) ExecResult {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = slices.DeleteFunc(append(os.Environ(), extraEnv...), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return strings.EqualFold(key, watch.EnvWakeResult)
	})
	cmd.ExtraFiles = extraFiles
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = io.MultiWriter(os.Stderr, &stderr)
	if err := cmd.Start(); err != nil {
		return ExecResult{Started: false, Stderr: stderr.Bytes(), Err: err}
	}
	if onStart != nil && cmd.Process != nil {
		onStart(cmd.Process.Pid)
	}
	err := cmd.Wait()
	return ExecResult{Started: true, Stdout: stdout.Bytes(), Stderr: stderr.Bytes(), Err: err}
}
