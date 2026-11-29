//go:build unix

package filelock

import (
	"fmt"
	"os"
	"syscall"
)

func lockFile(f *os.File) error {
	fd := int(f.Fd())
	for {
		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == syscall.EINTR {
			continue
		}
		if err == syscall.EAGAIN || err == syscall.EWOULDBLOCK {
			return ErrBusy
		}
		if err != nil {
			return fmt.Errorf("lock file: %w", err)
		}
		return nil
	}
}

func unlockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}
