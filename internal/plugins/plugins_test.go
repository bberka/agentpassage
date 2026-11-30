package plugins

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/BurntSushi/toml"
)

func TestDiscoverAndShareClaude(t *testing.T) {
	home := t.TempDir()
	profile := t.TempDir()

	// Installed plugin in cache referenced by installed_plugins.json.
	cacheDir := filepath.Join(home, ".claude", "plugins", "cache", "official", "linter", "1.2.0")
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	installedJSON := map[string]any{
		"version": 2,
		"plugins": map[string]any{
			"linter@official": []map[string]any{
				{"scope": "user", "installPath": cacheDir, "version": "1.2.0"},
			},
			"missing@official": []map[string]any{
				{"scope": "user", "installPath": filepath.Join(home, "does-not-exist"), "version": "0.1.0"},
			},
		},
	}
	data, _ := json.Marshal(installedJSON)
	if err := os.WriteFile(filepath.Join(home, ".claude", "plugins", "installed_plugins.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}

	// Direct plugin directory with .claude-plugin/plugin.json.
	directDir := filepath.Join(home, ".claude", "plugins", "local-helper")
	if err := os.MkdirAll(filepath.Join(directDir, ".claude-plugin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directDir, ".claude-plugin", "plugin.json"), []byte(`{"version":"0.5.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Non-plugin directory should be ignored.
	if err := os.MkdirAll(filepath.Join(home, ".claude", "plugins", "not-a-plugin"), 0o700); err != nil {
		t.Fatal(err)
	}

	found, err := Discover(home, "claude")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(found) != 2 {
		t.Fatalf("got %d plugins, want 2: %+v", len(found), found)
	}
	if found[0].Name != "linter@official" || found[0].Version != "1.2.0" {
		t.Fatalf("unexpected first plugin: %+v", found[0])
	}
	if found[1].Name != "local-helper" || found[1].Version != "0.5.0" {
		t.Fatalf("unexpected second plugin: %+v", found[1])
	}

	// Seed profile settings.json with an unrelated setting to ensure it is preserved.
	if err := os.WriteFile(filepath.Join(profile, "settings.json"), []byte(`{"theme":"dark"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Approve both plugins.
	allowAll := func(name, fp string) bool { return true }
	if err := ShareWithProfile("claude", home, profile, allowAll); err != nil {
		t.Fatalf("ShareWithProfile: %v", err)
	}

	// Direct plugin should be symlinked.
	target, err := os.Readlink(filepath.Join(profile, "plugins", "local-helper"))
	if err != nil || target != directDir {
		t.Fatalf("direct link = %q, %v; want %q", target, err, directDir)
	}

	// installed_plugins.json should contain linter@official.
	instData, err := os.ReadFile(filepath.Join(profile, "plugins", "installed_plugins.json"))
	if err != nil {
		t.Fatalf("read installed_plugins.json: %v", err)
	}
	var inst claudeInstalledFile
	if err := json.Unmarshal(instData, &inst); err != nil {
		t.Fatalf("unmarshal installed_plugins.json: %v", err)
	}
	if _, ok := inst.Plugins["linter@official"]; !ok {
		t.Fatalf("linter@official missing from profile installed_plugins.json")
	}

	// settings.json should preserve theme and enable linter@official.
	var settings map[string]any
	sData, err := os.ReadFile(filepath.Join(profile, "settings.json"))
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	if err := json.Unmarshal(sData, &settings); err != nil {
		t.Fatalf("unmarshal settings.json: %v", err)
	}
	if settings["theme"] != "dark" {
		t.Fatalf("theme lost: %+v", settings)
	}
	enabled, _ := settings["enabledPlugins"].(map[string]any)
	if enabled["linter@official"] != true {
		t.Fatalf("enabledPlugins missing linter@official: %+v", enabled)
	}

	// Revoke all plugins and verify cleanup.
	allowNone := func(name, fp string) bool { return false }
	if err := ShareWithProfile("claude", home, profile, allowNone); err != nil {
		t.Fatalf("ShareWithProfile revoke: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(profile, "plugins", "local-helper")); !os.IsNotExist(err) {
		t.Fatalf("expected direct symlink removed, got err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(profile, "plugins", "installed_plugins.json")); !os.IsNotExist(err) {
		t.Fatalf("expected installed_plugins.json removed, got err=%v", err)
	}
	sData, err = os.ReadFile(filepath.Join(profile, "settings.json"))
	if err != nil {
		t.Fatalf("read settings.json after revoke: %v", err)
	}
	settings = nil
	if err := json.Unmarshal(sData, &settings); err != nil {
		t.Fatalf("unmarshal settings.json after revoke: %v", err)
	}
	if settings["theme"] != "dark" {
		t.Fatalf("theme lost after revoke: %+v", settings)
	}
	if _, has := settings["enabledPlugins"]; has {
		t.Fatalf("expected enabledPlugins removed, got %+v", settings["enabledPlugins"])
	}
}

func TestDiscoverAndShareCodex(t *testing.T) {
	home := t.TempDir()
	profile := t.TempDir()

	// Cached plugin with two versions (should pick latest: 2.0.0).
	v1 := filepath.Join(home, ".codex", "plugins", "cache", "openai", "reviewer", "1.0.0")
	v2 := filepath.Join(home, ".codex", "plugins", "cache", "openai", "reviewer", "2.0.0")
	for _, d := range []string{v1, v2} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// Direct plugin directory.
	directDir := filepath.Join(home, ".codex", "plugins", "my-tool")
	if err := os.MkdirAll(filepath.Join(directDir, ".codex-plugin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directDir, ".codex-plugin", "plugin.json"), []byte(`{"version":"0.1.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	found, err := Discover(home, "codex")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(found) != 2 {
		t.Fatalf("got %d plugins, want 2: %+v", len(found), found)
	}
	if found[0].Name != "my-tool" {
		t.Fatalf("unexpected first plugin: %+v", found[0])
	}
	if found[1].Name != "reviewer@openai" || found[1].Version != "2.0.0" {
		t.Fatalf("unexpected second plugin: %+v", found[1])
	}

	// Seed profile config.toml with an unrelated key.
	if err := os.WriteFile(filepath.Join(profile, "config.toml"), []byte("model = \"gpt-5\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Approve both plugins.
	if err := ShareWithProfile("codex", home, profile, func(name, fp string) bool { return true }); err != nil {
		t.Fatalf("ShareWithProfile: %v", err)
	}

	// Check symlinks.
	if target, err := os.Readlink(filepath.Join(profile, "plugins", "my-tool")); err != nil || target != directDir {
		t.Fatalf("direct link = %q, %v; want %q", target, err, directDir)
	}
	cacheLink := filepath.Join(profile, "plugins", "cache", "openai", "reviewer", "2.0.0")
	if target, err := os.Readlink(cacheLink); err != nil || target != v2 {
		t.Fatalf("cache link = %q, %v; want %q", target, err, v2)
	}

	// Check config.toml preserves model and enables both plugins.
	var cfg map[string]any
	if _, err := toml.DecodeFile(filepath.Join(profile, "config.toml"), &cfg); err != nil {
		t.Fatalf("decode config.toml: %v", err)
	}
	if cfg["model"] != "gpt-5" {
		t.Fatalf("model lost: %+v", cfg)
	}
	pm, _ := cfg["plugins"].(map[string]any)
	for _, name := range []string{"my-tool", "reviewer@openai"} {
		entry, _ := pm[name].(map[string]any)
		if entry["enabled"] != true {
			t.Fatalf("plugin %q not enabled in config.toml: %+v", name, pm)
		}
	}

	// Revoke all and verify cleanup.
	if err := ShareWithProfile("codex", home, profile, func(name, fp string) bool { return false }); err != nil {
		t.Fatalf("ShareWithProfile revoke: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(profile, "plugins", "my-tool")); !os.IsNotExist(err) {
		t.Fatalf("expected direct link removed, err=%v", err)
	}
	if _, err := os.Lstat(cacheLink); !os.IsNotExist(err) {
		t.Fatalf("expected cache link removed, err=%v", err)
	}
	cfg = nil
	if _, err := toml.DecodeFile(filepath.Join(profile, "config.toml"), &cfg); err != nil {
		t.Fatalf("decode config.toml after revoke: %v", err)
	}
	if cfg["model"] != "gpt-5" {
		t.Fatalf("model lost after revoke: %+v", cfg)
	}
	if _, has := cfg["plugins"]; has {
		t.Fatalf("expected plugins table removed, got %+v", cfg["plugins"])
	}
}

func TestUnsupportedAgent(t *testing.T) {
	home := t.TempDir()
	profile := t.TempDir()
	found, err := Discover(home, "gemini")
	if err != nil || len(found) != 0 {
		t.Fatalf("got %v, %v; want nil, nil", found, err)
	}
	if err := ShareWithProfile("gemini", home, profile, func(string, string) bool { return true }); err != nil {
		t.Fatalf("ShareWithProfile: %v", err)
	}
}
