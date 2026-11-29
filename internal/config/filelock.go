package config

import (
	"errors"
	"path/filepath"
	"time"

	"github.com/bberka/agentpassage/internal/filelock"
)

// lockWait is how long Update and Save wait for another live process to drop
// the config lock. A test can shorten it. A crash does not need this: the
// kernel drops the lock when the process exits.
var lockWait = 10 * time.Second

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
	unlock, err := filelock.Acquire(configLockPath(dataDir), lockWait)
	if errors.Is(err, filelock.ErrBusy) {
		return nil, errors.New("another apx process is holding the config lock")
	}
	return unlock, err
}
