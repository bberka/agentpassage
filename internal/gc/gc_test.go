package gc

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/filelock"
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

func writeTimedJSON(t *testing.T, path, content string, modTime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modTime, modTime); err != nil {
		t.Fatal(err)
	}
}

func TestRunDryRunAndApply(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	old := now.AddDate(0, 0, -40)
	fresh := now.AddDate(0, 0, -2)

	staleBin := filepath.Join(dir, "bin", "agy.exe.123.old")
	staleBinPID := filepath.Join(dir, "bin", "apx.exe.old.9999")
	updateTmp := filepath.Join(dir, "bin", ".update_test123")
	activeBin := filepath.Join(dir, "bin", "agy.exe")
	writeTimedFile(t, staleBin, 100, fresh)
	writeTimedFile(t, staleBinPID, 25, fresh)
	writeTimedFile(t, updateTmp, 10, fresh)
	writeTimedFile(t, activeBin, 200, old)

	keepBak := filepath.Join(dir, "config.toml.bak")
	bakNew := filepath.Join(dir, "config.toml.bak-20261225")
	bakOld := filepath.Join(dir, "config.toml.bak-20261201")
	corruptNew := filepath.Join(dir, "config.toml.corrupt-20261226")
	corruptOld := filepath.Join(dir, "config.toml.corrupt-20261202")
	writeTimedFile(t, keepBak, 50, old)
	writeTimedFile(t, bakNew, 60, fresh)
	writeTimedFile(t, bakOld, 70, old)
	writeTimedFile(t, corruptNew, 45, fresh)
	writeTimedFile(t, corruptOld, 35, old)

	oldSess := filepath.Join(dir, "sessions", "old.json")
	touchedFreshSess := filepath.Join(dir, "sessions", "fresh_updated.json")
	freshSess := filepath.Join(dir, "sessions", "fresh.json")
	staleTmp := filepath.Join(dir, "sessions", "old.json.tmp")
	writeTimedJSON(t, oldSess, `{"id":"old","updated_at":"2026-11-01T00:00:00Z"}`, old)
	writeTimedJSON(t, touchedFreshSess, `{"id":"fu","updated_at":"2026-12-25T00:00:00Z"}`, old)
	writeTimedJSON(t, freshSess, `{"id":"fresh","updated_at":"2026-12-25T00:00:00Z"}`, fresh)
	writeTimedFile(t, staleTmp, 15, now.Add(-2*time.Hour))

	convDir := filepath.Join(dir, "profiles", "agy", "acct1", ".gemini", "antigravity-cli", "conversations")
	oldDB := filepath.Join(convDir, "c1.db")
	oldWAL := filepath.Join(convDir, "c1.db-wal")
	mixedDB := filepath.Join(convDir, "c2.db")
	mixedWAL := filepath.Join(convDir, "c2.db-wal")
	writeTimedFile(t, oldDB, 500, old)
	writeTimedFile(t, oldWAL, 100, old)
	writeTimedFile(t, mixedDB, 300, old)
	writeTimedFile(t, mixedWAL, 50, fresh)

	dry := Run(dir, Options{Apply: false, SessionsDays: 0, KeepBackups: 1, AgyDays: 30}, now)
	if dry.TotalFiles != 6 || dry.TotalBytes != 255 {
		t.Fatalf("dry run mismatch: %+v", dry)
	}
	if dry.SessionsHint == nil || dry.SessionsHint.Files != 1 {
		t.Fatalf("expected sessions hint (1 file), got %+v", dry.SessionsHint)
	}
	if dry.AgyHint == nil || dry.AgyHint.Files != 2 || dry.AgyHint.Bytes != 600 {
		t.Fatalf("expected agy hint (2 files, 600 B), got %+v", dry.AgyHint)
	}

	res := Run(dir, Options{Apply: true, SessionsDays: 30, KeepBackups: 1, IncludeAgy: true, AgyDays: 30}, now)
	if res.Removed != 9 || res.Failed != 0 {
		t.Fatalf("apply mismatch: %+v", res)
	}
	for _, p := range []string{staleBin, staleBinPID, updateTmp, bakOld, corruptOld, oldSess, staleTmp, oldDB, oldWAL} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed, err=%v", p, err)
		}
	}
	for _, p := range []string{activeBin, keepBak, bakNew, corruptNew, touchedFreshSess, freshSess, mixedDB, mixedWAL} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected %s preserved, err=%v", p, err)
		}
	}

	comp := Run(dir, Options{Apply: true, SessionsDays: 0, KeepBackups: 1, CompressSessions: true}, now)
	if comp.CompressedSessions != 2 {
		t.Fatalf("expected 2 compressed sessions, got %+v", comp)
	}
	for _, p := range []string{touchedFreshSess, freshSess} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected uncompressed %s removed, err=%v", p, err)
		}
		if _, err := os.Stat(p + ".gz"); err != nil {
			t.Fatalf("expected compressed %s.gz present, err=%v", p, err)
		}
	}
}

func TestRunPrunesOnlyOldOrphanedAgyUnits(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	old := now.Add(-48 * time.Hour)
	recent := now.Add(-2 * time.Hour)

	writeTimedJSON(t, filepath.Join(dir, "sessions", "s1.json"), `{"id":"s1","updated_at":"2026-12-20T00:00:00Z","agent_session":{"session_id":"keep-id"}}`, old)

	cliDir := filepath.Join(dir, "profiles", "agy", "acct1", ".gemini", "antigravity-cli")
	keepDB := filepath.Join(cliDir, "conversations", "keep-id.db")
	orphOldDB := filepath.Join(cliDir, "conversations", "orph-old.db")
	orphOldWAL := filepath.Join(cliDir, "conversations", "orph-old.db-wal")
	orphNewDB := filepath.Join(cliDir, "conversations", "orph-new.db")
	orphBrainDir := filepath.Join(cliDir, "brain", "orph-old")
	orphBrainFile := filepath.Join(orphBrainDir, "note.txt")
	keepBrainFile := filepath.Join(cliDir, "brain", "keep-id", "note.txt")

	writeTimedFile(t, keepDB, 100, old)
	writeTimedFile(t, orphOldDB, 200, old)
	writeTimedFile(t, orphOldWAL, 50, old)
	writeTimedFile(t, orphNewDB, 150, recent)
	writeTimedFile(t, orphBrainFile, 80, old)
	writeTimedFile(t, keepBrainFile, 90, old)

	dry := Run(dir, Options{Apply: false, AgyDays: 30, AgyOrphanHours: 24}, now)
	if dry.AgyOrphansHint == nil || dry.AgyOrphansHint.Files != 3 || dry.AgyOrphansHint.Bytes != 330 {
		t.Fatalf("unexpected orphan hint: %+v", dry.AgyOrphansHint)
	}

	res := Run(dir, Options{Apply: true, AgyDays: 30, PruneAgyOrphans: true, AgyOrphanHours: 24}, now)
	if res.Removed != 3 || res.Failed != 0 {
		t.Fatalf("unexpected orphan apply result: %+v", res)
	}
	for _, p := range []string{orphOldDB, orphOldWAL, orphBrainFile, orphBrainDir} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed, err=%v", p, err)
		}
	}
	for _, p := range []string{keepDB, orphNewDB, keepBrainFile} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected %s preserved, err=%v", p, err)
		}
	}
}

func TestRunSafeLockedRespectsLockAndFailsClosed(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	old := now.Add(-48 * time.Hour)

	staleBin := filepath.Join(dir, "bin", "agy.exe.123.old")
	writeTimedFile(t, staleBin, 100, old)

	// Corrupt session must make orphan pruning fail closed (keep orphaned DB).
	writeTimedJSON(t, filepath.Join(dir, "sessions", "bad.json"), `{not-json`, old)
	orphDB := filepath.Join(dir, "profiles", "agy", "acct1", ".gemini", "antigravity-cli", "conversations", "orph.db")
	writeTimedFile(t, orphDB, 200, old)

	// Active advisory lock skips the run.
	lockPath := filepath.Join(dir, lockFileName)
	release, err := filelock.Acquire(lockPath, 0)
	if err != nil {
		t.Fatalf("acquire test lock: %v", err)
	}
	if _, ok := RunSafeLocked(dir, 24, 5, now); ok {
		release()
		t.Fatal("expected RunSafeLocked to skip when lock is held")
	}
	release()

	// Once released (even with a fresh mtime on gc.lock, e.g. after a crash),
	// RunSafeLocked proceeds immediately, removes staleBin, and keeps orphDB.
	if err := os.Chtimes(lockPath, now, now); err != nil {
		t.Fatal(err)
	}
	rep, ok := RunSafeLocked(dir, 24, 5, now)
	if !ok {
		t.Fatal("expected RunSafeLocked to acquire unlocked gc.lock")
	}
	if rep.Removed != 1 {
		t.Fatalf("expected only staleBin removed, got %+v", rep)
	}
	if _, err := os.Stat(orphDB); err != nil {
		t.Fatalf("expected orphaned DB preserved when sessions unreadable, err=%v", err)
	}
}
