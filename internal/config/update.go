package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// maxConfigBackups is the number of rolling verified config.toml backups kept
// alongside config.toml (.bak, .bak.1, ..., .bak.4).
const maxConfigBackups = 5

// Update reloads config.toml under a cross-process lock, applies mutate to that
// copy, and saves it. Callers that loaded a config, changed it, and called Save
// could overwrite a change another process stored in between. mutate sees the
// bytes currently on disk, so both changes are kept.
//
// A non-nil error from mutate leaves the file unchanged.
func Update(dataDir string, mutate func(*Config) error) (*Config, error) {
	if mutate == nil {
		return nil, fmt.Errorf("update config: nil function")
	}
	return update(dataDir, func(cfg *Config, _ bool) error {
		return mutate(cfg)
	})
}

// UpdateCreated is Update with a created flag. created is true when this call
// is the one that made the file: cfg is then the defaults, not a config another
// process saved. Callers that merge a long-lived snapshot must write that
// snapshot through on create, or the empty file looks like a deletion.
func UpdateCreated(dataDir string, mutate func(cfg *Config, created bool) error) (*Config, error) {
	if mutate == nil {
		return nil, fmt.Errorf("update config: nil function")
	}
	return update(dataDir, mutate)
}

func update(dataDir string, mutate func(*Config, bool) error) (*Config, error) {
	unlock, err := lockConfig(dataDir)
	if err != nil {
		return nil, err
	}
	defer unlock()

	cfg, created, err := loadUnlocked(dataDir)
	if err != nil {
		return nil, err
	}
	if err := mutate(cfg, created); err != nil {
		return nil, err
	}
	if err := saveUnlocked(dataDir, cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

func loadUnlocked(dataDir string) (*Config, bool, error) {
	cfg, err := readConfigFile(dataDir)
	if err == nil {
		return cfg, false, nil
	}
	if recovered, ok := recoverConfigUnlocked(dataDir, err); ok {
		return recovered, false, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		cfg = Default()
		if err := saveUnlocked(dataDir, cfg); err != nil {
			return nil, true, err
		}
		return cfg, true, nil
	}
	return nil, false, err
}

// readConfigFile reads an existing config. It does not create the file and
// does not take the lock.
func readConfigFile(dataDir string) (*Config, error) {
	if err := EnsureDirs(dataDir); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(ConfigPath(dataDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return nil, fmt.Errorf("read config: %w", err)
	}
	return parseConfigBytes(data)
}

func parseConfigBytes(data []byte) (*Config, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, fmt.Errorf("parse config.toml: file is empty")
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, fmt.Errorf("parse config.toml: file contains NULL bytes (likely corrupted by a crash)")
	}
	cfg := Default()
	if _, err := toml.Decode(string(data), cfg); err != nil {
		return nil, fmt.Errorf("parse config.toml: %w", err)
	}
	cfg.Normalize()
	return cfg, nil
}

// recoverConfigLocked takes the config lock and attempts to restore config.toml
// from the newest valid rolling backup.
func recoverConfigLocked(dataDir string, origErr error) (*Config, bool) {
	unlock, err := lockConfig(dataDir)
	if err != nil {
		return nil, false
	}
	defer unlock()
	// Another process may have already restored config.toml while we waited.
	if cfg, err := readConfigFile(dataDir); err == nil {
		return cfg, true
	}
	return recoverConfigUnlocked(dataDir, origErr)
}

// recoverConfigUnlocked searches rolling backups (.bak, .bak.1, ...) for the
// newest valid config.toml. When found, it quarantines any corrupted config.toml
// and atomically restores the backup.
func recoverConfigUnlocked(dataDir string, origErr error) (*Config, bool) {
	path := ConfigPath(dataDir)
	for _, bak := range backupPaths(path, maxConfigBackups) {
		data, err := os.ReadFile(bak)
		if err != nil {
			continue
		}
		cfg, err := parseConfigBytes(data)
		if err != nil {
			continue
		}
		corruptCopy := ""
		if _, statErr := os.Stat(path); statErr == nil {
			corruptCopy = fmt.Sprintf("%s.corrupt-%s", path, time.Now().Format("20060102-150405"))
			if err := os.Rename(path, corruptCopy); err != nil {
				corruptCopy = ""
			}
		}
		if err := writeFileAtomic(path, data, 0o600); err != nil {
			return nil, false
		}
		if corruptCopy != "" {
			fmt.Fprintf(os.Stderr, "apx: config.toml was corrupted (%v); restored from %s (broken copy saved to %s)\n", origErr, filepath.Base(bak), corruptCopy)
		} else {
			fmt.Fprintf(os.Stderr, "apx: config.toml was missing (%v); restored from %s\n", origErr, filepath.Base(bak))
		}
		return cfg, true
	}
	return nil, false
}

// createIfAbsent writes defaults only when the file is still missing after the
// lock is taken. Two processes starting together then share one file.
func createIfAbsent(dataDir string) (*Config, bool, error) {
	unlock, err := lockConfig(dataDir)
	if err != nil {
		return nil, false, err
	}
	defer unlock()
	cfg, err := readConfigFile(dataDir)
	if err == nil {
		return cfg, false, nil
	}
	if recovered, ok := recoverConfigUnlocked(dataDir, err); ok {
		return recovered, false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}
	cfg = Default()
	if err := saveUnlocked(dataDir, cfg); err != nil {
		return nil, true, err
	}
	return cfg, true, nil
}

func saveUnlocked(dataDir string, cfg *Config) error {
	if cfg == nil {
		return fmt.Errorf("save config: nil config")
	}
	if err := EnsureDirs(dataDir); err != nil {
		return err
	}
	cfg.Normalize()
	// Omit permission_mode on disk for accounts that did not explicitly set an
	// override so reloading preserves PermissionModeExplicit == false and keeps
	// host permission ownership intact.
	toEncode := *cfg
	toEncode.Accounts = append([]AccountConfig(nil), cfg.Accounts...)
	for i := range toEncode.Accounts {
		if !toEncode.Accounts[i].PermissionModeExplicit {
			toEncode.Accounts[i].PermissionMode = ""
		}
	}
	var buf strings.Builder
	enc := toml.NewEncoder(&buf)
	if err := enc.Encode(&toEncode); err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	encoded := []byte(buf.String())
	if len(encoded) == 0 {
		return fmt.Errorf("encode config: empty output")
	}
	path := ConfigPath(dataDir)
	rotateConfigBackup(path)
	if err := writeFileAtomic(path, encoded, 0o600); err != nil {
		return fmt.Errorf("commit config file: %w", err)
	}
	return nil
}

func backupPaths(path string, count int) []string {
	out := make([]string, 0, count)
	for i := 0; i < count; i++ {
		if i == 0 {
			out = append(out, path+".bak")
		} else {
			out = append(out, fmt.Sprintf("%s.bak.%d", path, i))
		}
	}
	return out
}

// rotateConfigBackup saves the current config.toml into the rolling backup set
// before it is replaced. Corrupted or empty files are never rotated into backups,
// and identical consecutive saves skip rotation so older distinct states survive.
func rotateConfigBackup(path string) {
	prev, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if _, err := parseConfigBytes(prev); err != nil {
		return
	}
	slots := backupPaths(path, maxConfigBackups)
	if curBak, err := os.ReadFile(slots[0]); err == nil && bytes.Equal(curBak, prev) {
		return
	}
	for i := len(slots) - 1; i >= 1; i-- {
		if _, err := os.Stat(slots[i-1]); err == nil {
			_ = os.Rename(slots[i-1], slots[i])
		}
	}
	_ = writeFileAtomic(slots[0], prev, 0o600)
}

// writeFileAtomic writes data to a unique temp file in path's directory, calls
// Sync() before Close() so power loss or a kernel crash cannot leave a
// zero-filled file behind, and atomically renames it over path.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename temp file: %w", err)
	}
	syncDirBestEffort(dir)
	return nil
}

func syncDirBestEffort(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}
