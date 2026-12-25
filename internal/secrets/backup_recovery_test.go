package secrets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretsRollingBackupsAndAutoRecoveryFromZeroBytes(t *testing.T) {
	dir := t.TempDir()
	store := NewFileOnly(dir)

	if err := store.Set("acct-1", "sk-first-secret"); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("acct-2", "sk-second-secret"); err != nil {
		t.Fatal(err)
	}

	secretsPath := filepath.Join(dir, "secrets.json")
	if _, err := os.Stat(secretsPath + ".bak"); err != nil {
		t.Fatalf("expected secrets.json.bak after second write: %v", err)
	}

	// Simulate crash leaving secrets.json full of NULL bytes.
	if err := os.WriteFile(secretsPath, make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}

	recovered := NewFileOnly(dir)
	got, err := recovered.Get("acct-1")
	if err != nil || got != "sk-first-secret" {
		t.Fatalf("recovered acct-1 = %q (err=%v), want sk-first-secret", got, err)
	}

	// Verify secrets.json on disk is valid JSON again.
	raw, err := os.ReadFile(secretsPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseSecretsBytes(raw); err != nil {
		t.Fatalf("restored secrets.json invalid: %v", err)
	}

	// Verify quarantined corrupt copy exists.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	foundCorrupt := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "secrets.json.corrupt-") {
			foundCorrupt = true
			break
		}
	}
	if !foundCorrupt {
		t.Errorf("expected quarantined secrets.json.corrupt-* file in %s", dir)
	}
}

func TestSecretsAutoRecoversWhenMissing(t *testing.T) {
	dir := t.TempDir()
	store := NewFileOnly(dir)

	if err := store.Set("acct-1", "sk-keep-me"); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("acct-2", "sk-second"); err != nil {
		t.Fatal(err)
	}

	secretsPath := filepath.Join(dir, "secrets.json")
	if err := os.Remove(secretsPath); err != nil {
		t.Fatal(err)
	}

	recovered := NewFileOnly(dir)
	got, err := recovered.Get("acct-1")
	if err != nil || got != "sk-keep-me" {
		t.Fatalf("recovered acct-1 = %q (err=%v), want sk-keep-me", got, err)
	}
}
