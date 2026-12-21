package quota

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

// The usage poll must read the profile's own login: the home is set the way
// Windows reads it, and SSH_CONNECTION keeps agy off the shared keyring entry.
func TestAgyUsageRunsAgainstTheProfileLogin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the fake agy")
	}
	dataDir := t.TempDir()
	envFile := filepath.Join(dataDir, "env.txt")
	bin := filepath.Join(t.TempDir(), "agy")
	script := "#!/bin/sh\nenv > '" + envFile + "'\necho '{\"quota\":{\"gemini-5h\":{\"remaining_fraction\":0.5}}}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	acct := config.AccountConfig{Backend: "agy", Name: "bb"}
	if _, _, err := runAgyUsage(context.Background(), bin, acct, dataDir); err != nil {
		t.Fatalf("runAgyUsage: %v", err)
	}
	got, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	pdir, _ := config.ProfileDir(dataDir, "agy", "bb")
	for _, want := range []string{
		"HOME=" + pdir,
		"USERPROFILE=" + pdir,
		"SSH_CONNECTION=127.0.0.1 0 127.0.0.1 0",
		"AGY_CLI_DISABLE_AUTO_UPDATE=true",
	} {
		if !strings.Contains(string(got), want) {
			t.Errorf("agy env lacks %q", want)
		}
	}
}

func TestAgyUsageDisablesAutoUpdateOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows-only batch test")
	}
	dataDir := t.TempDir()
	pdir, err := config.EnsureProfileDir(dataDir, "agy", "bb")
	if err != nil {
		t.Fatal(err)
	}
	writeAgyLogin(t, pdir)
	envFile := filepath.Join(dataDir, "env.txt")
	bin := filepath.Join(t.TempDir(), "agy.cmd")
	script := "@echo off\r\nset > \"" + envFile + "\"\r\necho {\"quota\":{\"gemini-5h\":{\"remaining_fraction\":0.5}}}\r\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	acct := config.AccountConfig{Backend: "agy", Name: "bb"}
	if _, _, err := runAgyUsage(context.Background(), bin, acct, dataDir); err != nil {
		t.Fatalf("runAgyUsage: %v", err)
	}
	got, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "AGY_CLI_DISABLE_AUTO_UPDATE=true") {
		t.Errorf("agy usage env lacks AGY_CLI_DISABLE_AUTO_UPDATE=true:\n%s", string(got))
	}
}
