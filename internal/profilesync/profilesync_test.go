package profilesync

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func requireSymlinkSupport(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "src.txt")
	dst := filepath.Join(dir, "dst.txt")
	writeFile(t, src, "hi")
	if err := os.Symlink(src, dst); err != nil {
		t.Skipf("symlinks unavailable in test environment: %v", err)
	}
}

func TestSyncAllProfilesAndCheckMode(t *testing.T) {
	requireSymlinkSupport(t)

	home := t.TempDir()
	dataDir := t.TempDir()

	agentsMD := filepath.Join(home, ".agents", "AGENTS.md")
	claudeSettings := filepath.Join(home, ".claude", "settings.json")
	agentsSkills := filepath.Join(home, ".agents", "skills")

	writeFile(t, agentsMD, "# Global Rules\n")
	writeFile(t, claudeSettings, `{"cleanupPeriodDays": 180}`)
	writeFile(t, filepath.Join(agentsSkills, "alpha", "SKILL.md"), "---\nname: alpha\n---\n")
	writeFile(t, filepath.Join(home, ".gemini", "config", "skills", "agy-own", "SKILL.md"), "---\nname: agy-own\n---\n")
	writeFile(t, filepath.Join(home, ".codex", "skills", "codex-own", "SKILL.md"), "---\nname: codex-own\n---\n")

	// Create host harness dirs (only claude and codex exist, not opencode).
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}

	// Create profiles + auth files that must never be touched.
	claudeProf := filepath.Join(dataDir, "profiles", "claude", "work")
	codexProf := filepath.Join(dataDir, "profiles", "codex", "main")
	opencodeProf := filepath.Join(dataDir, "profiles", "opencode", "oc1")
	agyProf := filepath.Join(dataDir, "profiles", "agy", "sultan")

	writeFile(t, filepath.Join(claudeProf, ".claude.json"), `{"token":"secret-claude"}`)
	writeFile(t, filepath.Join(codexProf, "auth.json"), `{"token":"secret-codex"}`)
	writeFile(t, filepath.Join(codexProf, "skills", ".system", "built-in.md"), "keep-me")
	writeFile(t, filepath.Join(dataDir, "secrets.json"), `{"k":"v"}`)
	if err := os.MkdirAll(opencodeProf, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(agyProf, 0o700); err != nil {
		t.Fatal(err)
	}

	fixedNow := func() time.Time { return time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC) }

	// 1. --check detects drift without creating any files.
	checkRes, err := SyncAll(Options{
		DataDir:     dataDir,
		Home:        home,
		Check:       true,
		CodexSkills: true,
		Now:         fixedNow,
	})
	if err != nil {
		t.Fatalf("SyncAll --check failed: %v", err)
	}
	if checkRes.Drift == 0 {
		t.Fatalf("expected drift > 0 in --check mode, got 0")
	}
	if _, err := os.Lstat(filepath.Join(claudeProf, "CLAUDE.md")); !os.IsNotExist(err) {
		t.Fatalf("--check modified filesystem: CLAUDE.md exists")
	}
	if _, err := os.Lstat(filepath.Join(opencodeProf, ".config", "opencode", "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("--check modified filesystem: opencode AGENTS.md exists")
	}

	// 2. Apply sync.
	applyRes, err := SyncAll(Options{
		DataDir:     dataDir,
		Home:        home,
		CodexSkills: true,
		Now:         fixedNow,
	})
	if err != nil {
		t.Fatalf("SyncAll apply failed: %v", err)
	}
	if applyRes.Drift != 0 {
		t.Fatalf("expected 0 drift in apply mode, got %d", applyRes.Drift)
	}

	// Verify Claude links.
	assertLinkTarget(t, filepath.Join(claudeProf, "CLAUDE.md"), agentsMD)
	assertLinkTarget(t, filepath.Join(claudeProf, "settings.json"), claudeSettings)
	assertLinkTarget(t, filepath.Join(claudeProf, "skills"), agentsSkills)

	// Verify Codex links & .system preservation.
	assertLinkTarget(t, filepath.Join(codexProf, "AGENTS.md"), agentsMD)
	assertLinkTarget(t, filepath.Join(codexProf, "skills", "codex-own"), filepath.Join(home, ".codex", "skills", "codex-own"))
	assertLinkTarget(t, filepath.Join(codexProf, "skills", "alpha"), filepath.Join(agentsSkills, "alpha"))
	if b, err := os.ReadFile(filepath.Join(codexProf, "skills", ".system", "built-in.md")); err != nil || string(b) != "keep-me" {
		t.Fatalf("codex .system was not preserved: %q, err=%v", string(b), err)
	}

	// Verify OpenCode link.
	assertLinkTarget(t, filepath.Join(opencodeProf, ".config", "opencode", "AGENTS.md"), agentsMD)

	// Verify Antigravity (agy) skills links.
	assertLinkTarget(t, filepath.Join(agyProf, ".gemini", "config", "skills", "agy-own"), filepath.Join(home, ".gemini", "config", "skills", "agy-own"))
	assertLinkTarget(t, filepath.Join(agyProf, ".gemini", "config", "skills", "alpha"), filepath.Join(agentsSkills, "alpha"))

	// Verify host links (claude + codex created, opencode skipped because ~/.config/opencode didn't exist).
	assertLinkTarget(t, filepath.Join(home, ".claude", "CLAUDE.md"), agentsMD)
	assertLinkTarget(t, filepath.Join(home, ".codex", "AGENTS.md"), agentsMD)
	if _, err := os.Lstat(filepath.Join(home, ".config", "opencode", "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("expected ~/.config/opencode/AGENTS.md not to be created when parent dir missing")
	}

	// Verify auth/secret files untouched.
	assertFileContent(t, filepath.Join(claudeProf, ".claude.json"), `{"token":"secret-claude"}`)
	assertFileContent(t, filepath.Join(codexProf, "auth.json"), `{"token":"secret-codex"}`)
	assertFileContent(t, filepath.Join(dataDir, "secrets.json"), `{"k":"v"}`)

	// 3. Re-running --check reports zero drift.
	recheck, err := SyncAll(Options{
		DataDir:     dataDir,
		Home:        home,
		Check:       true,
		CodexSkills: true,
		Now:         fixedNow,
	})
	if err != nil {
		t.Fatalf("recheck failed: %v", err)
	}
	if recheck.Drift != 0 {
		t.Fatalf("expected 0 drift after sync, got %d: %+v", recheck.Drift, recheck.Actions)
	}
}

func TestDivergedFileBackupAndIdenticalReplacement(t *testing.T) {
	requireSymlinkSupport(t)

	home := t.TempDir()
	dataDir := t.TempDir()
	agentsMD := filepath.Join(home, ".agents", "AGENTS.md")
	writeFile(t, agentsMD, "# Canonical\n")

	claudeProf := filepath.Join(dataDir, "profiles", "claude", "diverged")
	codexProf := filepath.Join(dataDir, "profiles", "codex", "identical")
	writeFile(t, filepath.Join(claudeProf, "CLAUDE.md"), "# Local Diverged Edits\n")
	writeFile(t, filepath.Join(codexProf, "AGENTS.md"), "# Canonical\n")

	fixedNow := func() time.Time { return time.Date(2026, 12, 25, 18, 30, 0, 0, time.UTC) }

	res, err := SyncAll(Options{
		DataDir:      dataDir,
		Home:         home,
		ProfilesOnly: true,
		Now:          fixedNow,
	})
	if err != nil {
		t.Fatalf("SyncAll failed: %v", err)
	}

	// Diverged file backed up and replaced with symlink.
	backupPath := filepath.Join(claudeProf, "CLAUDE.md.bak-20261225-183000")
	assertFileContent(t, backupPath, "# Local Diverged Edits\n")
	assertLinkTarget(t, filepath.Join(claudeProf, "CLAUDE.md"), agentsMD)

	// Identical file replaced with symlink without backup.
	assertLinkTarget(t, filepath.Join(codexProf, "AGENTS.md"), agentsMD)
	entries, _ := os.ReadDir(codexProf)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".bak-") {
			t.Fatalf("unexpected backup for identical file: %s", e.Name())
		}
	}

	foundBackup := false
	for _, a := range res.Actions {
		if a.Status == StatusBackedUp && samePath(a.Backup, backupPath) {
			foundBackup = true
		}
	}
	if !foundBackup {
		t.Fatalf("expected StatusBackedUp action for %s, got %+v", backupPath, res.Actions)
	}
}

func TestAgyPrunesDanglingSkillSymlinks(t *testing.T) {
	requireSymlinkSupport(t)

	home := t.TempDir()
	dataDir := t.TempDir()
	skillDir := filepath.Join(home, ".agents", "skills", "temp-skill")
	writeFile(t, filepath.Join(skillDir, "SKILL.md"), "---\nname: temp-skill\n---\n")

	agyProf := filepath.Join(dataDir, "profiles", "agy", "sultan")
	if err := os.MkdirAll(agyProf, 0o700); err != nil {
		t.Fatal(err)
	}

	if _, err := SyncProfile(Options{Home: home}, "agy", agyProf); err != nil {
		t.Fatalf("initial SyncProfile failed: %v", err)
	}
	link := filepath.Join(agyProf, ".gemini", "config", "skills", "temp-skill")
	assertLinkTarget(t, link, skillDir)

	// Add a foreign symlink that apx does not manage.
	foreign := filepath.Join(agyProf, ".gemini", "config", "skills", "foreign")
	if err := os.Symlink(filepath.Join(home, "nonexistent-foreign"), foreign); err != nil {
		t.Fatal(err)
	}

	// Delete the skill from ~/.agents/skills.
	if err := os.RemoveAll(skillDir); err != nil {
		t.Fatal(err)
	}

	// --check detects the dangling managed symlink without removing it.
	checkRes, err := SyncProfile(Options{Home: home, Check: true}, "agy", agyProf)
	if err != nil {
		t.Fatalf("check failed: %v", err)
	}
	if checkRes.Drift != 1 {
		t.Fatalf("expected 1 drift for dangling skill, got %d: %+v", checkRes.Drift, checkRes.Actions)
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("--check removed dangling symlink")
	}

	// Apply prunes the dangling managed symlink, leaves foreign symlink intact.
	res, err := SyncProfile(Options{Home: home}, "agy", agyProf)
	if err != nil {
		t.Fatalf("apply prune failed: %v", err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("expected dangling skill symlink to be pruned, got err=%v", err)
	}
	if _, err := os.Lstat(foreign); err != nil {
		t.Fatalf("foreign symlink was removed: %v", err)
	}
	pruned := false
	for _, a := range res.Actions {
		if a.Status == StatusPruned && samePath(a.Path, link) {
			pruned = true
		}
	}
	if !pruned {
		t.Fatalf("expected StatusPruned action, got %+v", res.Actions)
	}
}

func TestProtectedFilesRefused(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	writeFile(t, target, "x")

	for _, name := range []string{"auth.json", ".claude.json", "secrets.json"} {
		res := &Result{}
		err := syncFileLink(Options{Home: dir}, res, "test", filepath.Join(dir, name), target)
		if err == nil {
			t.Fatalf("expected error refusing to modify protected file %s", name)
		}
	}
}

func TestSyncFileLinkRestoresOnSymlinkFailure(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "AGENTS.md")
	link := filepath.Join(dir, "CLAUDE.md")
	writeFile(t, target, "shared content")
	writeFile(t, link, "shared content")

	orig := createFileSymlink
	createFileSymlink = func(oldname, newname string) error {
		return errors.New("privilege not held")
	}
	t.Cleanup(func() { createFileSymlink = orig })

	res := &Result{}
	err := syncFileLink(Options{Home: dir}, res, "test", link, target)
	if err == nil {
		t.Fatal("expected symlink failure error")
	}
	assertFileContent(t, link, "shared content")

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".swap-") {
			t.Fatalf("leftover temp backup %s found", e.Name())
		}
	}
}

func assertLinkTarget(t *testing.T, linkPath, wantTarget string) {
	t.Helper()
	got, ok := readLinkResolved(linkPath)
	if !ok {
		t.Fatalf("%s is not a symlink", linkPath)
	}
	if !samePath(got, wantTarget) {
		t.Fatalf("%s -> %s, want %s", linkPath, got, wantTarget)
	}
}

func assertFileContent(t *testing.T, path, want string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if string(b) != want {
		t.Fatalf("%s = %q, want %q", path, string(b), want)
	}
}
