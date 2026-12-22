//go:build unix

package watch_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

const envWakeLock = "KVASIR_TEST_WAKE_LOCK"

// TestWakeDescendantHelper plays a wrapper ("parent") whose provider child ("child")
// holds a file lock for as long as it lives.
func TestWakeDescendantHelper(t *testing.T) {
	switch os.Getenv(envWakeHelper) {
	case "parent":
		child := exec.Command(os.Args[0], "-test.run=^TestWakeDescendantHelper$")
		child.Env = append(os.Environ(), envWakeHelper+"=child")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Run(); err != nil {
			os.Exit(98)
		}
	case "child":
		f, err := os.OpenFile(os.Getenv(envWakeLock), os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil || !tryExclusive(f) || os.WriteFile(os.Getenv(envWakeMarker), nil, 0o600) != nil {
			os.Exit(99)
		}
		time.Sleep(time.Minute)
		_ = f.Close()
	default:
		t.Skip("subprocess helper")
	}
}

func tryExclusive(f *os.File) bool {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}

// The deadline must also stop the provider under the wrapper. Its lock shows that without
// a PID probe, which would still see an unreaped orphan in a container without an init.
func TestWakeTimeoutKillsDescendants(t *testing.T) {
	lock := filepath.Join(t.TempDir(), "lock")
	t.Setenv(envWakeLock, lock)
	ctx := &endedContext{Context: t.Context(), done: make(chan struct{}), err: context.DeadlineExceeded}
	done := startWake(ctx, t, t.TempDir(), "TestWakeDescendantHelper", "parent")

	f, err := os.OpenFile(lock, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if tryExclusive(f) {
		t.Fatal("control: the running descendant does not hold its lock")
	}
	close(ctx.done)
	if err := <-done; err == nil {
		t.Fatal("timed-out wake reported success")
	}
	pollUntil(t, "descendant to die with the wrapper", func() bool { return tryExclusive(f) })
}
