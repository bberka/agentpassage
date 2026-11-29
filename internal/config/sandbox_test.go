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
