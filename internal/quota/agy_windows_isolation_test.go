package quota

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

func writeAgyToken(t *testing.T, pdir string) {
	t.Helper()
	dir := filepath.Join(pdir, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "antigravity-oauth-token"), []byte("token"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAgyProfileSignedIn(t *testing.T) {
	pdir := t.TempDir()
	if agyProfileSignedIn(pdir) {
		t.Fatal("empty profile reported signed in")
	}
	writeAgyToken(t, pdir)
	if !agyProfileSignedIn(pdir) {
		t.Fatal("profile with antigravity-oauth-token reported signed out")
	}
}

func TestAgyUsageWindowsProfileWithoutLoginIsUnauthenticated(t *testing.T) {
	old := agyGOOS
	agyGOOS = "windows"
	defer func() { agyGOOS = old }()

	dataDir := t.TempDir()
	acct := config.AccountConfig{Backend: "agy", Name: "bb"}
	_, _, err := runAgyUsage(context.Background(), "agy-never-run", acct, dataDir)
	if err == nil || !strings.Contains(err.Error(), "not signed in") {
		t.Fatalf("err = %v, want not signed in (must not fall back to the host session)", err)
	}
}

func TestAgyUsageWindowsPassesProfileGeminiDir(t *testing.T) {
	if runtimeIsWindows() {
		t.Skip("uses a shell script as the fake agy")
	}
	old := agyGOOS
	agyGOOS = "windows"
	defer func() { agyGOOS = old }()

	dataDir := t.TempDir()
	pdir, err := config.ProfileDir(dataDir, "agy", "bb")
	if err != nil {
		t.Fatal(err)
	}
	writeAgyToken(t, pdir)

	bin := filepath.Join(t.TempDir(), "agy")
	script := "#!/bin/sh\necho \"$*\" > \"" + filepath.Join(dataDir, "args.txt") + "\"\n" +
		"echo '{\"quota\":{\"gemini-5h\":{\"remaining_fraction\":0.5}}}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	acct := config.AccountConfig{Backend: "agy", Name: "bb"}
	if _, _, err := runAgyUsage(context.Background(), bin, acct, dataDir); err != nil {
		t.Fatalf("runAgyUsage: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dataDir, "args.txt"))
	if err != nil {
		t.Fatal(err)
	}
	want := "--gemini-dir " + filepath.Join(pdir, ".gemini")
	if !strings.Contains(string(got), want) {
		t.Fatalf("args = %q, want %q", got, want)
	}
}

func runtimeIsWindows() bool { return os.PathSeparator == '\\' }
