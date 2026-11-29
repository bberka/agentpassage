// Package filelock takes exclusive advisory locks on files, so two apx
// processes do not change the same thing at the same moment. A lock is held
// on a plain sidecar file: a path that gets renamed over, like config.toml,
// would leave the lock on the old inode. The kernel drops the lock when the
// holder exits, including after a crash.
package filelock

import (
	"errors"
	"fmt"
	"os"
	"time"
)

// ErrBusy says another process holds the lock. It is returned, not retried
// past the wait that was asked for.
var ErrBusy = errors.New("file lock busy")

const poll = 5 * time.Millisecond

// Acquire takes an exclusive lock on path, retrying without blocking until
// waitFor has passed, and returns ErrBusy when another process still holds
// it. The file is created when missing. The returned release drops the lock.
func Acquire(path string, waitFor time.Duration) (release func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	deadline := time.Now().Add(waitFor)
	for {
		err := lockFile(f)
		if err == nil {
			return func() {
				_ = unlockFile(f)
				_ = f.Close()
			}, nil
		}
		if !errors.Is(err, ErrBusy) {
			_ = f.Close()
			return nil, err
		}
		if !time.Now().Before(deadline) {
			_ = f.Close()
			return nil, ErrBusy
		}
		time.Sleep(poll)
	}
}
