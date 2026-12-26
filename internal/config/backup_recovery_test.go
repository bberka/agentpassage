package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigRollingBackupsAndNoDuplicateRotation(t *testing.T) {
	dir := t.TempDir()

	cfg := Default()
	cfg.Server.Port = 9001
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	// First save has no prior file, so no .bak yet.
	if _, err := os.Stat(ConfigPath(dir) + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("unexpected .bak after initial save: %v", err)
	}

	// Second save rotates port=9001 into .bak.
	cfg.Server.Port = 9002
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	bakData, err := os.ReadFile(ConfigPath(dir) + ".bak")
	if err != nil {
		t.Fatalf("missing .bak after second save: %v", err)
	}
	bakCfg, err := parseConfigBytes(bakData)
	if err != nil || bakCfg.Server.Port != 9001 {
		t.Fatalf(".bak port = %v (err=%v), want 9001", bakCfg, err)
	}

	// Saving the exact same config again must not push 9001 out of .bak.1 when we save again.
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	bak1Data, err := os.ReadFile(ConfigPath(dir) + ".bak.1")
	if err != nil {
		t.Fatalf("expected .bak.1 to hold 9001: %v", err)
	}
	bak1Cfg, err := parseConfigBytes(bak1Data)
	if err != nil || bak1Cfg.Server.Port != 9001 {
		t.Fatalf(".bak.1 port = %d (err=%v), want 9001", bak1Cfg.Server.Port, err)
	}
}

func TestConfigAutoRecoversFromZeroFilledCrash(t *testing.T) {
	dir := t.TempDir()

	cfg := Default()
	cfg.Accounts = []AccountConfig{{
		ID: "vercel-token-pass-main", Name: "main", Kind: KindAPIKey,
		Backend: "vercel-token-pass", Enabled: true, Models: []string{"moonshotai/kimi-k3"},
	}}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	// Second save creates .bak with the account above.
	cfg.Server.Port = 8788
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}

	// Simulate an NTFS crash leaving config.toml full of NULL bytes.
	zeros := make([]byte, 103017)
	if err := os.WriteFile(ConfigPath(dir), zeros, 0o600); err != nil {
		t.Fatal(err)
	}

	loaded, created, err := Load(dir)
	if err != nil {
		t.Fatalf("Load failed to recover from zero-filled config.toml: %v", err)
	}
	if created {
		t.Fatalf("created = true, want false (restored from backup)")
	}
	if loaded.FindAccount("vercel-token-pass-main") == nil {
		t.Fatalf("recovered config lost account: %+v", loaded.Accounts)
	}

	// Verify config.toml on disk is now valid again.
	if _, err := readConfigFile(dir); err != nil {
		t.Fatalf("restored config.toml still unreadable: %v", err)
	}

	// Verify broken copy was quarantined as config.toml.corrupt-*.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	foundCorrupt := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "config.toml.corrupt-") {
			foundCorrupt = true
			break
		}
	}
	if !foundCorrupt {
		t.Errorf("expected quarantined config.toml.corrupt-* file in %s", dir)
	}
}

func TestConfigAutoRecoversFromMissingWhenBackupExists(t *testing.T) {
	dir := t.TempDir()

	cfg := Default()
	cfg.Server.Port = 9123
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Server.Port = 9124
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(ConfigPath(dir)); err != nil {
		t.Fatal(err)
	}

	loaded, created, err := Load(dir)
	if err != nil {
		t.Fatalf("Load failed when config.toml was missing with .bak present: %v", err)
	}
	if created {
		t.Fatalf("created = true, want false (restored from .bak)")
	}
	if loaded.Server.Port != 9123 {
		t.Fatalf("recovered port = %d, want 9123", loaded.Server.Port)
	}
}

func TestConfigCorruptBackupFallsBackToOlderSlot(t *testing.T) {
	dir := t.TempDir()

	for _, port := range []int{9001, 9002, 9003} {
		cfg := Default()
		cfg.Server.Port = port
		if err := Save(dir, cfg); err != nil {
			t.Fatal(err)
		}
	}

	// Corrupt both config.toml and config.toml.bak.
	if err := os.WriteFile(ConfigPath(dir), make([]byte, 512), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml.bak"), []byte("not = [valid"), 0o600); err != nil {
		t.Fatal(err)
	}

	loaded, _, err := Load(dir)
	if err != nil {
		t.Fatalf("Load failed to fall back to .bak.1: %v", err)
	}
	if loaded.Server.Port != 9001 {
		t.Fatalf("recovered port = %d, want 9001 from .bak.1", loaded.Server.Port)
	}
}

func TestConfigNoOpUpdateSkipsRewriteAndBackup(t *testing.T) {
	dir := t.TempDir()
	cfg := Default()
	cfg.Server.Port = 9200
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(ConfigPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateCreated(dir, func(disk *Config, created bool) error { return nil }); err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Stat(ConfigPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(beforeInfo, afterInfo) {
		t.Fatalf("no-op UpdateCreated replaced config.toml inode")
	}
	if _, err := os.Stat(ConfigPath(dir) + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("no-op UpdateCreated should not create .bak, got err=%v", err)
	}

	// A real update rotates the previous file into .bak without corrupting it.
	if _, err := UpdateCreated(dir, func(disk *Config, created bool) error {
		disk.Server.Port = 9201
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	bakData, err := os.ReadFile(ConfigPath(dir) + ".bak")
	if err != nil {
		t.Fatalf("missing .bak after real update: %v", err)
	}
	bakCfg, err := parseConfigBytes(bakData)
	if err != nil || bakCfg.Server.Port != 9200 {
		t.Fatalf(".bak port = %v (err=%v), want 9200", bakCfg, err)
	}
	curCfg, err := readConfigFile(dir)
	if err != nil || curCfg.Server.Port != 9201 {
		t.Fatalf("config.toml port = %v (err=%v), want 9201", curCfg, err)
	}
}
