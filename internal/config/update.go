package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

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
	if errors.Is(err, os.ErrNotExist) {
		cfg = Default()
		if err := saveUnlocked(dataDir, cfg); err != nil {
			return nil, true, err
		}
		return cfg, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	return cfg, false, nil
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
	cfg := Default()
	if _, err := toml.Decode(string(data), cfg); err != nil {
		return nil, fmt.Errorf("parse config.toml: %w", err)
	}
	cfg.Normalize()
	return cfg, nil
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
	path := ConfigPath(dataDir)
	// Several apx processes save the same config, so each needs its own temp
	// file: a shared one can be renamed into place half overwritten.
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("create config temp file: %w", err)
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(buf.String())
	if err := errors.Join(err, tmp.Close()); err != nil {
		return fmt.Errorf("write config temp file: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("commit config file: %w", err)
	}
	return nil
}
