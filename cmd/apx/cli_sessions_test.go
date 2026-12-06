package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSess(t *testing.T, dir, id, body string) {
	t.Helper()
	d := filepath.Join(dir, "sessions")
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, id+".json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSessionBackupRoundTrip(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	writeSess(t, src, "a", `{"id":"a","updated_at":"2026-01-02T00:00:00Z","agent_session":{"session_id":"x"}}`)
	file := filepath.Join(t.TempDir(), "b.json")
	if n, err := exportSessions(src, file); err != nil || n != 1 {
		t.Fatalf("export: %d %v", n, err)
	}
	raw, _ := os.ReadFile(file)
	if strings.Contains(string(raw), "agent_session") {
		t.Fatal("agent_session leaked into backup")
	}
	if added, _, err := importSessions(dst, file, false); err != nil || added != 1 {
		t.Fatalf("import: %d %v", added, err)
	}
	// A newer local copy survives a plain import, and --overwrite replaces it.
	writeSess(t, dst, "a", `{"id":"a","updated_at":"2026-02-01T00:00:00Z","title":"local"}`)
	if added, skipped, _ := importSessions(dst, file, false); added != 0 || skipped != 1 {
		t.Fatalf("want skip, got %d/%d", added, skipped)
	}
	if added, _, _ := importSessions(dst, file, true); added != 1 {
		t.Fatal("overwrite did not replace")
	}
}

func TestImportSessionsRejectsPathID(t *testing.T) {
	file := filepath.Join(t.TempDir(), "b.json")
	os.WriteFile(file, []byte(`{"version":1,"sessions":[{"id":"../evil"}]}`), 0o600)
	dst := t.TempDir()
	if _, _, err := importSessions(dst, file, false); err == nil {
		t.Fatal("path id accepted")
	}
}
