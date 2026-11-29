package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// lockWait is how long Update and Save wait for another live process to drop
// the config lock. A test can shorten it. A crash does not need this: the
// kernel drops the lock when the process exits.
var lockWait = 10 * time.Second

const lockPoll = 5 * time.Millisecond

var errLockBusy = errors.New("config lock busy")

func configLockPath(dataDir string) string {
	return filepath.Join(dataDir, "config.toml.lock")
}

// lockConfig takes an exclusive lock so two apx processes cannot read-modify-write
// config.toml at the same time. The lock is a sidecar file: Save renames a temp
// file over config.toml, and a lock held on that path would stay on the old inode.
// The kernel drops the lock when this process exits, including after a crash.
// The wait is non-blocking retries, so a hung holder returns an error instead
// of stalling every other apx process.
func lockConfig(dataDir string) (func(), error) {
	if err := EnsureDirs(dataDir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(configLockPath(dataDir), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open config lock: %w", err)
	}
	deadline := time.Now().Add(lockWait)
	for {
		err := lockFile(f)
		if err == nil {
			return func() {
				_ = unlockFile(f)
				_ = f.Close()
			}, nil
		}
		if !errors.Is(err, errLockBusy) {
			_ = f.Close()
			return nil, err
		}
		if !time.Now().Before(deadline) {
			_ = f.Close()
			return nil, errors.New("another apx process is holding the config lock")
		}
		time.Sleep(lockPoll)
	}
}
