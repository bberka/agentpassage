package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeTimedFile(t *testing.T, path string, size int, modTime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modTime, modTime); err != nil {
		t.Fatal(err)
	}
}

func TestRunGCDryRunAndApply(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	old := now.AddDate(0, 0, -40)
	fresh := now.AddDate(0, 0, -2)

	staleBin := filepath.Join(dir, "bin", "agy.exe.123.old")
	updateTmp := filepath.Join(dir, "bin", ".update_test123")
	activeBin := filepath.Join(dir, "bin", "agy.exe")
	writeTimedFile(t, staleBin, 100, fresh)
	writeTimedFile(t, updateTmp, 10, fresh)
	writeTimedFile(t, activeBin, 200, old)

	keepBak := filepath.Join(dir, "config.toml.bak")
	datedNew := filepath.Join(dir, "config.toml.bak-20261225")
	datedOld := filepath.Join(dir, "config.toml.bak-20261201")
	writeTimedFile(t, keepBak, 50, old)
	writeTimedFile(t, datedNew, 60, fresh)
	writeTimedFile(t, datedOld, 70, old)

	oldSess := filepath.Join(dir, "sessions", "old.json")
	freshSess := filepath.Join(dir, "sessions", "fresh.json")
	staleTmp := filepath.Join(dir, "sessions", "old.json.tmp")
	writeTimedFile(t, oldSess, 30, old)
	writeTimedFile(t, freshSess, 40, fresh)
	writeTimedFile(t, staleTmp, 15, now.Add(-2*time.Hour))

	oldAgy := filepath.Join(dir, "profiles", "agy", "acct1", ".gemini", "antigravity-cli", "conversations", "c1.db")
	freshAgy := filepath.Join(dir, "profiles", "agy", "acct1", ".gemini", "antigravity-cli", "brain", "b1.md")
	writeTimedFile(t, oldAgy, 500, old)
	writeTimedFile(t, freshAgy, 50, fresh)

	// Dry run without --include-agy reports safe leftovers + agy hint and deletes nothing.
	dry := runGC(dir, gcOptions{Apply: false, SessionsDays: 30, KeepBackups: 1, AgyDays: 30}, now)
	if dry.TotalFiles != 5 || dry.TotalBytes != 225 {
		t.Fatalf("dry run mismatch: %+v", dry)
	}
	if dry.AgyHint == nil || dry.AgyHint.Files != 1 || dry.AgyHint.Bytes != 500 {
		t.Fatalf("expected agy hint (1 file, 500 B), got %+v", dry.AgyHint)
	}
	for _, p := range []string{staleBin, updateTmp, datedOld, oldSess, staleTmp, oldAgy} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("dry run deleted %s: %v", p, err)
		}
	}

	// Apply with --include-agy removes stale files and preserves fresh/active ones.
	res := runGC(dir, gcOptions{Apply: true, SessionsDays: 30, KeepBackups: 1, IncludeAgy: true, AgyDays: 30}, now)
	if res.Removed != 6 || res.Failed != 0 || res.Reclaimed != 725 {
		t.Fatalf("apply mismatch: %+v", res)
	}
	for _, p := range []string{staleBin, updateTmp, datedOld, oldSess, staleTmp, oldAgy} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed, err=%v", p, err)
		}
	}
	for _, p := range []string{activeBin, keepBak, datedNew, freshSess, freshAgy} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected %s preserved, err=%v", p, err)
		}
	}
}
