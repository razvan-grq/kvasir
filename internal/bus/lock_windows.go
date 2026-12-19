//go:build windows

package bus

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32        = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx  = kernel32.NewProc("LockFileEx")
	procUnlockFile  = kernel32.NewProc("UnlockFileEx")
	errLockViolated = syscall.Errno(33) // ERROR_LOCK_VIOLATION
)

const (
	lockfileExclusiveLock   = 0x00000002
	lockfileFailImmediately = 0x00000001
)

func tryFlock(f *os.File) (bool, error) {
	var ov syscall.Overlapped
	r1, _, err := procLockFileEx.Call(
		f.Fd(),
		uintptr(lockfileExclusiveLock|lockfileFailImmediately),
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&ov)),
	)
	if r1 != 0 {
		return true, nil
	}
	if errors.Is(err, errLockViolated) {
		return false, nil
	}
	return false, err
}

func unlockFlock(f *os.File) error {
	var ov syscall.Overlapped
	r1, _, err := procUnlockFile.Call(
		f.Fd(),
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&ov)),
	)
	if r1 != 0 {
		return nil
	}
	return err
}
