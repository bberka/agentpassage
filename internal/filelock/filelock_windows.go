//go:build windows

package filelock

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = kernel32.NewProc("LockFileEx")
	procUnlockFileEx = kernel32.NewProc("UnlockFileEx")
)

const (
	lockfileExclusiveLock   = 0x00000002
	lockfileFailImmediately = 0x00000001
	errorLockViolation      = 33
)

func lockFile(f *os.File) error {
	err := callLock(procLockFileEx, f, true)
	var errno syscall.Errno
	if errors.As(err, &errno) && errno == errorLockViolation {
		return ErrBusy
	}
	return err
}

func unlockFile(f *os.File) error {
	return callLock(procUnlockFileEx, f, false)
}

func callLock(proc *syscall.LazyProc, f *os.File, lock bool) error {
	var ol syscall.Overlapped
	var r uintptr
	var err error
	if lock {
		r, _, err = proc.Call(
			f.Fd(),
			uintptr(lockfileExclusiveLock|lockfileFailImmediately),
			0,
			1,
			0,
			uintptr(unsafe.Pointer(&ol)),
		)
	} else {
		r, _, err = proc.Call(
			f.Fd(),
			0,
			1,
			0,
			0,
			uintptr(unsafe.Pointer(&ol)),
		)
	}
	runtime.KeepAlive(&ol)
	if r == 0 {
		if err == nil || err == syscall.Errno(0) {
			return fmt.Errorf("lock file")
		}
		return fmt.Errorf("lock file: %w", err)
	}
	return nil
}
