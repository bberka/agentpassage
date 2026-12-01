package config

import (
	"os"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, accountLines string) string {
	t.Helper()
	dir := t.TempDir()
	body := "[[accounts]]\nid = \"claude-work\"\nname = \"work\"\nkind = \"acp\"\nbackend = \"claude\"\nenabled = true\n" + accountLines
	if err := os.WriteFile(ConfigPath(dir), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A misspelt sandbox must stop the load: read as "off", the account would run
// unprotected while its owner believes otherwise.
func TestLoadRejectsAnUnknownSandbox(t *testing.T) {
	for _, value := range []string{"docker", "Landlock", "on"} {
		_, _, err := Load(writeConfig(t, "sandbox = \""+value+"\"\n"))
		if err == nil || !strings.Contains(err.Error(), "unknown sandbox") || !strings.Contains(err.Error(), value) {
			t.Errorf("sandbox = %q: err = %v, want an unknown sandbox error naming it", value, err)
		}
	}
}

func TestSandboxSettingsSurviveLoadAndSave(t *testing.T) {
	dir := writeConfig(t, "sandbox = \"landlock\"\nsandbox_folders = [\"/work/a\", \"~/src\"]\nsandbox_read_folders = [\"~/go\"]\n")
	cfg, _, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	cfg, _, err = Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.Accounts[0]
	if a.Sandbox != "landlock" || len(a.SandboxFolders) != 2 || a.SandboxFolders[1] != "~/src" || len(a.SandboxReadFolders) != 1 {
		t.Errorf("after a save: sandbox=%q folders=%v read=%v", a.Sandbox, a.SandboxFolders, a.SandboxReadFolders)
	}

	// Off is the default and writes nothing.
	dir = writeConfig(t, "")
	cfg, _, err = Load(dir)
	if err != nil || cfg.Accounts[0].Sandbox != "" {
		t.Fatalf("account without the setting: sandbox=%q err=%v", cfg.Accounts[0].Sandbox, err)
	}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(ConfigPath(dir)); strings.Contains(string(raw), "sandbox") {
		t.Errorf("an account without a sandbox got sandbox lines:\n%s", raw)
	}
}

// The sandbox fields go through the merge that saving uses: an edit made here
// and an edit another process saved must both survive, in either direction.
func TestSandboxSettingsSurviveMergeAndUpdate(t *testing.T) {
	base := &Config{Accounts: []AccountConfig{{ID: "claude-work", Name: "work", Kind: KindACP, Backend: "claude", Enabled: true}}}

	next := Clone(base)
	next.Accounts[0].Sandbox = "landlock"
	next.Accounts[0].SandboxFolders = []string{"~/src"}
	next.Accounts[0].SandboxReadFolders = []string{"~/go"}
	disk := Clone(base)
	disk.Accounts[0].MaxConcurrency = 4
	got := Merge(base, next, disk).FindAccount("claude-work")
	if got.Sandbox != "landlock" || len(got.SandboxFolders) != 1 || len(got.SandboxReadFolders) != 1 || got.MaxConcurrency != 4 {
		t.Errorf("sandbox set here, other field on disk: %+v", got)
	}

	// The other way round: another process switched the sandbox on, and a
	// save from this one must not switch it off again.
	next = Clone(base)
	next.Accounts[0].MaxConcurrency = 4
	disk = Clone(base)
	disk.Accounts[0].Sandbox = "bwrap"
	disk.Accounts[0].SandboxFolders = []string{"/work"}
	got = Merge(base, next, disk).FindAccount("claude-work")
	if got.Sandbox != "bwrap" || len(got.SandboxFolders) != 1 || got.MaxConcurrency != 4 {
		t.Errorf("sandbox set on disk, other field here: %+v", got)
	}

	dir := writeConfig(t, "sandbox = \"landlock\"\nsandbox_folders = [\"/work/a\"]\n")
	if _, err := Update(dir, func(cfg *Config) error {
		cfg.Accounts[0].MaxConcurrency = 2
		cfg.Accounts[0].SandboxReadFolders = []string{"~/go"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.Accounts[0]
	if a.Sandbox != "landlock" || len(a.SandboxFolders) != 1 || len(a.SandboxReadFolders) != 1 || a.MaxConcurrency != 2 {
		t.Errorf("after Update: %+v", a)
	}
}

// A misspelt sandbox_network must stop the load, like a misspelt sandbox:
// read as unset, the account would keep the open network.
func TestLoadRejectsAnUnknownSandboxNetwork(t *testing.T) {
	for _, value := range []string{"off", "None", "no-local", "host"} {
		_, _, err := Load(writeConfig(t, "sandbox = \"bwrap\"\nsandbox_network = \""+value+"\"\n"))
		if err == nil || !strings.Contains(err.Error(), "unknown sandbox_network") || !strings.Contains(err.Error(), value) {
			t.Errorf("sandbox_network = %q: err = %v, want an unknown sandbox_network error naming it", value, err)
		}
	}
}

func TestSandboxNetworkSurvivesLoadSaveMergeAndUpdate(t *testing.T) {
	for _, value := range []string{"proxy", "none"} {
		dir := writeConfig(t, "sandbox = \"bwrap\"\nsandbox_folders = [\"/work\"]\nsandbox_network = \""+value+"\"\n")
		cfg, _, err := Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := Save(dir, cfg); err != nil {
			t.Fatal(err)
		}
		if cfg, _, err = Load(dir); err != nil || string(cfg.Accounts[0].SandboxNetwork) != value {
			t.Errorf("after a save: sandbox_network = %q, err = %v, want %q", cfg.Accounts[0].SandboxNetwork, err, value)
		}
	}

	// Unset is the default and writes nothing, so configs that exist today
	// read and save as they did.
	dir := writeConfig(t, "sandbox = \"bwrap\"\nsandbox_folders = [\"/work\"]\n")
	cfg, _, err := Load(dir)
	if err != nil || cfg.Accounts[0].SandboxNetwork != "" {
		t.Fatalf("account without the setting: sandbox_network = %q, err = %v", cfg.Accounts[0].SandboxNetwork, err)
	}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(ConfigPath(dir)); strings.Contains(string(raw), "sandbox_network") {
		t.Errorf("an account without the setting got a sandbox_network line:\n%s", raw)
	}

	// The merge guard: set here while another process saved another field,
	// and set by another process while this one saves another field.
	base := &Config{Accounts: []AccountConfig{{ID: "claude-work", Name: "work", Kind: KindACP, Backend: "claude", Enabled: true, Sandbox: "bwrap"}}}
	next := Clone(base)
	next.Accounts[0].SandboxNetwork = "proxy"
	disk := Clone(base)
	disk.Accounts[0].MaxConcurrency = 4
	if got := Merge(base, next, disk).FindAccount("claude-work"); got.SandboxNetwork != "proxy" || got.MaxConcurrency != 4 {
		t.Errorf("set here, other field on disk: %+v", got)
	}
	next = Clone(base)
	next.Accounts[0].MaxConcurrency = 4
	disk = Clone(base)
	disk.Accounts[0].SandboxNetwork = "none"
	if got := Merge(base, next, disk).FindAccount("claude-work"); got.SandboxNetwork != "none" || got.MaxConcurrency != 4 {
		t.Errorf("a save from here opened the network another process had closed: %+v", got)
	}
	// Opened again here on purpose: that edit wins over the stale disk value.
	base.Accounts[0].SandboxNetwork = "none"
	next = Clone(base)
	next.Accounts[0].SandboxNetwork = ""
	if got := Merge(base, next, Clone(base)).FindAccount("claude-work"); got.SandboxNetwork != "" {
		t.Errorf("clearing the setting did not survive the merge: %+v", got)
	}

	dir = writeConfig(t, "sandbox = \"bwrap\"\nsandbox_folders = [\"/work\"]\n")
	if _, err := Update(dir, func(cfg *Config) error {
		cfg.Accounts[0].SandboxNetwork = "proxy"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := Update(dir, func(cfg *Config) error {
		cfg.Accounts[0].MaxConcurrency = 2
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if cfg, _, err = Load(dir); err != nil || cfg.Accounts[0].SandboxNetwork != "proxy" || cfg.Accounts[0].MaxConcurrency != 2 {
		t.Errorf("after two updates: %+v, err = %v", cfg.Accounts[0], err)
	}
}
