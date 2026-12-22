//go:build unix

package session

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// After a cancellation the inherited guard file, not the closed pipe, tells whether the
// descendant still runs. The provider stays in the caller's process group, so the watcher's
// group kill still reaches it.
func TestOSRunnerCanceledDescendantKeepsGuardAndGroup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "guard")
	guard := openGuardFile(t, path)
	if err := lockFile(guard); err != nil {
		t.Fatal(err)
	}
	run := runWithDescendant(t, workerHang, "stdout", extraFilesForGuard(guard), func(pid int) {
		if pgid, err := syscall.Getpgid(pid); err != nil || pgid != syscall.Getpgrp() {
			t.Errorf("provider process group = %d (err=%v), want the caller's %d", pgid, err, syscall.Getpgrp())
		}
	})
	assertProviderStatus(t, run.res, workerHang)
	if run.elapsed >= runnerPromptBound {
		t.Errorf("returned after %s, want less than %s", run.elapsed, runnerPromptBound)
	}
	// Close without unlocking, as SlotGuard does, so only inherited copies keep the lock.
	if err := guard.Close(); err != nil {
		t.Fatal(err)
	}
	probe := openGuardFile(t, path)
	if locked, err := tryLockFile(probe); err != nil || locked {
		t.Fatalf("guard lock taken=%v (err=%v) while the descendant runs", locked, err)
	}
	run.release()
	if !waitUntil(func() bool { locked, err := tryLockFile(probe); return err == nil && locked }) {
		t.Error("guard lock still held after the descendant exited")
	}
}

func openGuardFile(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}
