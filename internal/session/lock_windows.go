//go:build windows

package session

import (
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32       = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx = kernel32.NewProc("LockFileEx")
	procUnlockFile = kernel32.NewProc("UnlockFileEx")
)

const lockfileExclusiveLock = 0x00000002

func lockFile(f *os.File) error {
	var ov syscall.Overlapped
	r1, _, err := procLockFileEx.Call(f.Fd(), uintptr(lockfileExclusiveLock), 0, 1, 0, uintptr(unsafe.Pointer(&ov)))
	if r1 != 0 {
		return nil
	}
	return err
}

func unlockFile(f *os.File) error {
	var ov syscall.Overlapped
	r1, _, err := procUnlockFile.Call(f.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(&ov)))
	if r1 != 0 {
		return nil
	}
	return err
}

// tryLockFile always reports success because unattended descendant locking is unsupported on Windows.
func tryLockFile(*os.File) (bool, error) { return true, nil }
func extraFilesForGuard(*os.File) []*os.File {
	return nil
}
func syncDir(*os.Root) error { return nil }

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := syscall.OpenProcess(syscall.PROCESS_QUERY_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	_ = syscall.CloseHandle(h)
	return true
}
