package platform

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"syscall"
)

// Lock waits for an exclusive lock on f.
func Lock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
}

// TryLock reports false when another open file holds the lock.
func TryLock(f *os.File) (bool, error) {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return false, nil
	}
	return err == nil, err
}

// Unlock releases the lock, including for children that inherited f.
func Unlock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}

type heldLocks struct{}

// HoldLock returns a context that carries the lock on f to the commands given to InheritLocks.
func HoldLock(ctx context.Context, f *os.File) context.Context {
	held, _ := ctx.Value(heldLocks{}).([]*os.File)
	return context.WithValue(ctx, heldLocks{}, append(slices.Clip(held), f))
}

// InheritLocks makes cmd share the locks held in ctx. If this process is killed, they stay
// held until cmd exits, so nobody else starts while it can still write.
func InheritLocks(ctx context.Context, cmd *exec.Cmd) {
	held, _ := ctx.Value(heldLocks{}).([]*os.File)
	cmd.ExtraFiles = append(cmd.ExtraFiles, held...)
}

// KillGroupOnCancel runs cmd in its own process group and kills the whole group
// when its context ends.
func KillGroupOnCancel(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
}

// PIDAlive reports whether a process with this ID exists.
func PIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
