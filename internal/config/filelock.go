package config

import (
	"fmt"
	"os"
	"path/filepath"
)

func configLockPath(dataDir string) string {
	return filepath.Join(dataDir, "config.toml.lock")
}

// lockConfig takes an exclusive lock so two apx processes cannot read-modify-write
// config.toml at the same time. The lock is a sidecar file: Save renames a temp
// file over config.toml, and a lock held on that path would stay on the old inode.
// The kernel drops the lock when this process exits, including after a crash.
func lockConfig(dataDir string) (func(), error) {
	if err := EnsureDirs(dataDir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(configLockPath(dataDir), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open config lock: %w", err)
	}
	if err := lockFile(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = unlockFile(f)
		_ = f.Close()
	}, nil
}
