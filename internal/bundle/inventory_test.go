package bundle

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeInventoryFile(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func makeSymlink(t *testing.T, oldname, newname string) {
	t.Helper()
	if err := os.Symlink(oldname, newname); err != nil {
		t.Skip("symlinks not available:", err)
	}
}

func fixedNow() time.Time {
	return time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
}

func TestBuildInventoryRoundTrip(t *testing.T) {
	home, data := t.TempDir(), t.TempDir()
	writeInventoryFile(t, home, ".agents/AGENTS.md", "shared rules")
	writeInventoryFile(t, home, ".claude/CLAUDE.md", "claude rules")
	writeInventoryFile(t, home, ".codex/AGENTS.md", "codex rules")
	writeInventoryFile(t, home, ".config/opencode/AGENTS.md", "opencode rules")
	writeInventoryFile(t, home, ".claude/settings.json", `{"theme":"dark"}`)
	writeInventoryFile(t, home, ".agents/skills/alpha/SKILL.md", "alpha skill")
	writeInventoryFile(t, home, ".codex/skills/beta/SKILL.md", "beta skill")
	writeInventoryFile(t, home, ".codex/config.toml", "[mcp_servers.demo]\ncommand = \"echo\"\n")
	writeInventoryFile(t, home, ".gemini/antigravity-cli/cache/onboarding.json", `{"done":true}`)
	writeInventoryFile(t, data, "tools.json", `{"enabled":["demo"]}`)
	writeInventoryFile(t, data, "config.toml", `
[acp]
api_key_harness_dir = "/opt/harness"

[[accounts]]
id = "deepseek-main"
name = "main"
kind = "api_key"
backend = "deepseek"
default_cwd = "/work/project"
sandbox_folders = ["/work/one", "/work/two"]
sandbox_read_folders = ["/read/only"]

[[accounts]]
id = "claude-personal"
name = "personal"
kind = "acp"
backend = "claude"

[[accounts]]
id = "web-chat"
name = "chat"
kind = "webchat"
backend = "webchat"

[[accounts]]
id = "agy-main"
name = "main"
kind = "acp"
backend = "agy"
`)
	writeInventoryFile(t, data, "profiles/claude/personal/.credentials.json", `{"token":"claude"}`)
	writeInventoryFile(t, data, "sessions/s1.json", `{"id":"s1"}`)
	writeInventoryFile(t, data, "usage.jsonl", "{\"model\":\"x\"}\n")
	writeInventoryFile(t, data, "limits.json", `{"limits":{}}`)

	b, err := Build(InventoryOptions{
		DataDir:    data,
		HomeDir:    home,
		APXVersion: "1.2.3",
		Sections:   []string{"docs", "skills", "mcp", "config", "secrets", "sessions", "usage"},
		Secrets:    map[string]string{"deepseek-main": "sk-test"},
		Now:        fixedNow,
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got := b.Manifest.CreatedAt; !got.Equal(fixedNow()) {
		t.Fatalf("CreatedAt = %v, want %v", got, fixedNow())
	}
	if b.Manifest.APXVersion != "1.2.3" {
		t.Fatalf("APXVersion = %q", b.Manifest.APXVersion)
	}
	expected := map[string]string{
		"docs/agents/AGENTS.md":        "shared rules",
		"docs/claude/CLAUDE.md":        "claude rules",
		"docs/codex/AGENTS.md":         "codex rules",
		"docs/opencode/AGENTS.md":      "opencode rules",
		"docs/claude/settings.json":    `{"theme":"dark"}`,
		"skills/agents/alpha/SKILL.md": "alpha skill",
		"skills/codex/beta/SKILL.md":   "beta skill",
		"mcp/tools.json":               `{"enabled":["demo"]}`,
		"sessions/s1.json":             `{"id":"s1"}`,
		"usage/usage.jsonl":            "{\"model\":\"x\"}\n",
		"usage/limits.json":            `{"limits":{}}`,
	}
	for path, want := range expected {
		got, ok := b.Files[path]
		if !ok {
			t.Errorf("missing file %q", path)
			continue
		}
		if string(got) != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	if _, ok := b.Files["config/config.toml"]; !ok {
		t.Errorf("missing config/config.toml")
	}
	if !strings.Contains(string(b.Files["mcp/host-servers.json"]), "demo") {
		t.Errorf("host MCP snapshot missing demo: %s", b.Files["mcp/host-servers.json"])
	}
	var secrets map[string]string
	if err := json.Unmarshal(b.Files["secrets/secrets.json"], &secrets); err != nil {
		t.Fatalf("secrets json: %v", err)
	}
	if secrets["deepseek-main"] != "sk-test" {
		t.Fatalf("secrets = %+v", secrets)
	}

	fields := map[string]bool{}
	for _, mp := range b.Manifest.MachinePaths {
		fields[mp.Field+"|"+mp.Account+"|"+mp.Value] = true
	}
	for _, key := range []string{
		"default_cwd|deepseek-main|/work/project",
		"sandbox_folders|deepseek-main|/work/one",
		"sandbox_folders|deepseek-main|/work/two",
		"sandbox_read_folders|deepseek-main|/read/only",
		"acp.api_key_harness_dir||/opt/harness",
	} {
		if !fields[key] {
			t.Errorf("missing machine path %s (all=%v)", key, fields)
		}
	}
	kinds := map[string]string{}
	for _, item := range b.Manifest.AuthItems {
		kinds[item.Account] = item.Kind
	}
	for account, want := range map[string]string{
		"deepseek-main":   "portable_api_key",
		"claude-personal": "file_login",
		"web-chat":        "browser_extension_re_pair",
		"agy-main":        "keyring_only_re_login",
	} {
		if kinds[account] != want {
			t.Errorf("auth item %s = %q, want %q (all=%v)", account, kinds[account], want, kinds)
		}
	}

	manifestJSON, err := json.Marshal(b.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	for _, secretPath := range []string{home, data} {
		if strings.Contains(string(manifestJSON), secretPath) {
			t.Fatalf("manifest leaked absolute path %q: %s", secretPath, manifestJSON)
		}
	}
	if strings.Contains(string(manifestJSON), filepath.ToSlash(home)) {
		t.Fatalf("manifest leaked slash home path: %s", manifestJSON)
	}

	encoded, err := Encode(b, "a strong passphrase")
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	decoded, err := Decode(encoded, "a strong passphrase")
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if len(decoded.Files) != len(b.Files) {
		t.Fatalf("decoded files = %d, want %d", len(decoded.Files), len(b.Files))
	}
	for path, want := range b.Files {
		if got := decoded.Files[path]; !bytes.Equal(got, want) {
			t.Fatalf("decoded %s = %q, want %q", path, got, want)
		}
	}
	if len(decoded.Manifest.MachinePaths) != len(b.Manifest.MachinePaths) ||
		len(decoded.Manifest.AuthItems) != len(b.Manifest.AuthItems) {
		t.Fatalf("manifest metadata did not round-trip: %+v", decoded.Manifest)
	}
}

func TestBuildInventoryDereferencesSymlinks(t *testing.T) {
	home, data := t.TempDir(), t.TempDir()
	realSkill := filepath.Join(t.TempDir(), "real-skill")
	writeInventoryFile(t, realSkill, "SKILL.md", "linked skill")
	writeInventoryFile(t, home, ".agents/AGENTS.md", "shared rules")
	if err := os.MkdirAll(filepath.Join(home, ".claude", "skills"), 0o700); err != nil {
		t.Fatal(err)
	}
	makeSymlink(t, filepath.Join(home, ".agents", "AGENTS.md"), filepath.Join(home, ".claude", "CLAUDE.md"))
	makeSymlink(t, realSkill, filepath.Join(home, ".claude", "skills", "linked"))

	b, err := Build(InventoryOptions{
		DataDir:  data,
		HomeDir:  home,
		Sections: []string{"docs", "skills"},
		Now:      fixedNow,
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got := string(b.Files["docs/claude/CLAUDE.md"]); got != "shared rules" {
		t.Fatalf("dereferenced doc = %q", got)
	}
	if got := string(b.Files["skills/claude/linked/SKILL.md"]); got != "linked skill" {
		t.Fatalf("dereferenced skill = %q", got)
	}
	links := map[string]bool{}
	for _, s := range b.Manifest.Symlinks {
		links[s.Link] = true
		for _, value := range []string{s.Link, s.Target, s.DereferencedFrom} {
			if filepath.IsAbs(value) || strings.Contains(value, "\\") {
				t.Errorf("symlink metadata is not logical/relative: %+v", s)
			}
		}
	}
	for _, want := range []string{"docs/claude/CLAUDE.md", "skills/claude/linked"} {
		if !links[want] {
			t.Errorf("missing symlink entry for %q: %+v", want, b.Manifest.Symlinks)
		}
	}
	raw, _ := json.Marshal(b.Manifest)
	for _, p := range []string{home, realSkill} {
		if strings.Contains(string(raw), p) {
			t.Fatalf("symlink metadata leaked absolute path %q: %s", p, raw)
		}
	}
}

func TestBuildInventoryDetectsSymlinkCycle(t *testing.T) {
	home, data := t.TempDir(), t.TempDir()
	skillsDir := filepath.Join(home, ".claude", "skills")
	writeInventoryFile(t, home, ".claude/skills/real/SKILL.md", "skill")
	makeSymlink(t, skillsDir, filepath.Join(skillsDir, "loop"))

	_, err := Build(InventoryOptions{
		DataDir:  data,
		HomeDir:  home,
		Sections: []string{"skills"},
		Now:      fixedNow,
	})
	if err == nil {
		t.Fatal("Build accepted a symlink cycle")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "cycle") {
		t.Fatalf("error = %v, want cycle error", err)
	}
}

func TestBuildInventoryLoginsOnlyWhenRequested(t *testing.T) {
	home, data := t.TempDir(), t.TempDir()
	writeInventoryFile(t, data, "profiles/opencode/main/.local/share/opencode/auth.json", `{"oc":"token"}`)
	writeInventoryFile(t, data, "profiles/claude/work/.credentials.json", `{"claude":"token"}`)

	b, err := Build(InventoryOptions{
		DataDir: data,
		HomeDir: home,
		Now:     fixedNow,
	})
	if err != nil {
		t.Fatalf("Build default: %v", err)
	}
	for path := range b.Files {
		if strings.HasPrefix(path, "logins/") {
			t.Fatalf("default build included login file %q", path)
		}
	}

	b, err = Build(InventoryOptions{
		DataDir:  data,
		HomeDir:  home,
		Sections: []string{"logins"},
		Now:      fixedNow,
	})
	if err != nil {
		t.Fatalf("Build logins: %v", err)
	}
	for path, want := range map[string]string{
		"logins/opencode/main/.local/share/opencode/auth.json": `{"oc":"token"}`,
		"logins/claude/work/.credentials.json":                 `{"claude":"token"}`,
	} {
		if got := string(b.Files[path]); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	if len(b.Manifest.Sections) != 1 || b.Manifest.Sections[0] != "logins" {
		t.Fatalf("sections = %v", b.Manifest.Sections)
	}
}

func TestBuildInventorySkipsMissingOptionalSources(t *testing.T) {
	home, data := t.TempDir(), t.TempDir()
	b, err := Build(InventoryOptions{
		DataDir:  data,
		HomeDir:  home,
		Sections: append([]string(nil), ValidSections...),
		Now:      fixedNow,
	})
	if err != nil {
		t.Fatalf("Build empty: %v", err)
	}
	if len(b.Files) != 0 || len(b.Manifest.Files) != 0 {
		t.Fatalf("expected no files, got %v", b.Files)
	}
	if len(b.Manifest.Sections) != len(ValidSections) {
		t.Fatalf("sections = %v", b.Manifest.Sections)
	}
}

func TestBuildInventoryLimits(t *testing.T) {
	home, data := t.TempDir(), t.TempDir()
	writeInventoryFile(t, data, "sessions/a.json", "12345")
	writeInventoryFile(t, data, "sessions/b.json", "67890")

	if _, err := Build(InventoryOptions{
		DataDir:  data,
		HomeDir:  home,
		Sections: []string{"sessions"},
		MaxBytes: 4,
		Now:      fixedNow,
	}); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("MaxBytes error = %v, want ErrPayloadTooLarge", err)
	}
	if _, err := Build(InventoryOptions{
		DataDir:    data,
		HomeDir:    home,
		Sections:   []string{"sessions"},
		MaxEntries: 2, // one slot is the manifest
		Now:        fixedNow,
	}); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("MaxEntries error = %v, want ErrPayloadTooLarge", err)
	}
}
