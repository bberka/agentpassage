package bundle

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/secrets"
)

func buildImportFixture(t *testing.T) (*Bundle, string, string) {
	t.Helper()
	home, data := t.TempDir(), t.TempDir()
	writeInventoryFile(t, home, ".agents/AGENTS.md", "shared rules")
	writeInventoryFile(t, home, ".claude/CLAUDE.md", "claude rules")
	writeInventoryFile(t, home, ".codex/AGENTS.md", "codex rules")
	writeInventoryFile(t, home, ".config/opencode/AGENTS.md", "opencode rules")
	writeInventoryFile(t, home, ".claude/settings.json", `{"theme":"dark"}`)
	writeInventoryFile(t, home, ".agents/skills/alpha/SKILL.md", "alpha skill")
	writeInventoryFile(t, home, ".codex/skills/beta/SKILL.md", "beta skill")
	writeInventoryFile(t, data, "tools.json", `{"enabled":["demo"]}`)
	writeInventoryFile(t, home, ".codex/config.toml", "[mcp_servers.demo]\ncommand = \"echo\"\n")
	writeInventoryFile(t, data, "config.toml", `
[[accounts]]
id = "deepseek-main"
name = "main"
kind = "api_key"
backend = "deepseek"
default_cwd = "/work/project"

[[accounts]]
id = "claude-personal"
name = "personal"
kind = "acp"
backend = "claude"
`)
	writeInventoryFile(t, data, "profiles/claude/personal/.credentials.json", `{"token":"claude"}`)
	writeInventoryFile(t, data, "sessions/s1.json", `{"id":"s1"}`)
	writeInventoryFile(t, data, "usage.jsonl", "{\"model\":\"x\"}\n")
	writeInventoryFile(t, data, "limits.json", `{"limits":{}}`)

	if err := os.Chmod(filepath.Join(home, ".agents", "AGENTS.md"), 0o640); err != nil {
		t.Fatal(err)
	}
	b, err := Build(InventoryOptions{
		DataDir:     data,
		HomeDir:     home,
		APXVersion:  "1.2.3",
		Sections:    append([]string(nil), ValidSections...),
		Secrets:     map[string]string{"deepseek-main": "sk-test-secret-value"},
		FullProfile: true,
		Now:         fixedNow,
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return b, t.TempDir(), t.TempDir()
}

func findItem(plan *ImportPlan, logical string) *ImportItem {
	for i := range plan.Items {
		if plan.Items[i].LogicalPath == logical {
			return &plan.Items[i]
		}
	}
	return nil
}

func TestPlanImportIsReadOnly(t *testing.T) {
	b, targetConfig, targetData := buildImportFixture(t)
	plan, err := PlanImport(b, ImportOptions{ConfigDir: targetConfig, DataDir: targetData})
	if err != nil {
		t.Fatalf("PlanImport: %v", err)
	}
	for _, root := range []string{targetConfig, targetData} {
		entries, err := os.ReadDir(root)
		if err != nil {
			t.Fatalf("ReadDir %s: %v", root, err)
		}
		if len(entries) != 0 {
			t.Fatalf("PlanImport modified %s: %v", root, entries)
		}
	}
	if plan.Creates() == 0 {
		t.Fatal("expected files to create")
	}
	if plan.Secrets() != 1 {
		t.Fatalf("secrets = %d, want 1", plan.Secrets())
	}
	if plan.Manual() != 2 {
		t.Fatalf("manual = %d, want 2 (mcp/tools.json and mcp/host-servers.json)", plan.Manual())
	}
}

func TestImportRoundTripFromBuild(t *testing.T) {
	b, targetConfig, targetData := buildImportFixture(t)
	plan, err := PlanImport(b, ImportOptions{ConfigDir: targetConfig, DataDir: targetData})
	if err != nil {
		t.Fatalf("PlanImport: %v", err)
	}
	var sealed []string
	res, err := ApplyImport(b, plan, ImportOptions{
		ConfigDir: targetConfig,
		DataDir:   targetData,
		SecretSetter: func(accountID, secret string) error {
			if accountID != "deepseek-main" || secret != "sk-test-secret-value" {
				t.Fatalf("SecretSetter(%q, %q)", accountID, secret)
			}
			sealed = append(sealed, accountID)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("ApplyImport: %v", err)
	}
	if len(sealed) != 1 || sealed[0] != "deepseek-main" {
		t.Fatalf("sealed = %v", sealed)
	}
	if res.SecretsApplied != 1 || res.Applied == 0 {
		t.Fatalf("result = %+v", res)
	}
	expected := map[string]string{
		filepath.Join(targetConfig, ".agents", "AGENTS.md"):                              "shared rules",
		filepath.Join(targetConfig, ".claude", "CLAUDE.md"):                              "claude rules",
		filepath.Join(targetConfig, ".codex", "AGENTS.md"):                               "codex rules",
		filepath.Join(targetConfig, ".config", "opencode", "AGENTS.md"):                  "opencode rules",
		filepath.Join(targetConfig, ".claude", "settings.json"):                          `{"theme":"dark"}`,
		filepath.Join(targetConfig, ".agents", "skills", "alpha", "SKILL.md"):            "alpha skill",
		filepath.Join(targetConfig, ".codex", "skills", "beta", "SKILL.md"):              "beta skill",
		filepath.Join(targetData, "config.toml"):                                         string(b.Files["config/config.toml"]),
		filepath.Join(targetData, "profiles", "claude", "personal", ".credentials.json"): `{"token":"claude"}`,
		filepath.Join(targetData, "sessions", "s1.json"):                                 `{"id":"s1"}`,
		filepath.Join(targetData, "usage.jsonl"):                                         "{\"model\":\"x\"}\n",
		filepath.Join(targetData, "limits.json"):                                         `{"limits":{}}`,
	}
	for path, want := range expected {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("read %s: %v", path, err)
			continue
		}
		if string(got) != want {
			t.Errorf("%s = %q, want %q", path, string(got), want)
		}
	}
	if _, err := os.Stat(filepath.Join(targetData, "tools.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("mcp/tools.json was written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(targetData, "secrets.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("raw secrets.json was written: %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(targetData, "profiles", "claude", "personal", ".credentials.json"))
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("login mode = %#o, want 0600", perm)
		}
		docInfo, err := os.Stat(filepath.Join(targetConfig, ".agents", "AGENTS.md"))
		if err != nil {
			t.Fatal(err)
		}
		if perm := docInfo.Mode().Perm(); perm != 0o640 {
			t.Errorf("doc mode = %#o, want 0640", perm)
		}
	}
}

func TestImportConflictSkipPreservesExisting(t *testing.T) {
	b, targetConfig, targetData := buildImportFixture(t)
	existing := filepath.Join(targetData, "config.toml")
	writeInventoryFile(t, targetData, "config.toml", "existing config")

	plan, err := PlanImport(b, ImportOptions{ConfigDir: targetConfig, DataDir: targetData, Conflict: ConflictSkip})
	if err != nil {
		t.Fatalf("PlanImport: %v", err)
	}
	item := findItem(plan, "config/config.toml")
	if item == nil || item.Action != ActionSkip {
		t.Fatalf("config item = %+v, want skip", item)
	}
	if plan.Skips() != 1 {
		t.Fatalf("Skips = %d, want 1", plan.Skips())
	}
	res, err := ApplyImport(b, plan, ImportOptions{ConfigDir: targetConfig, DataDir: targetData, Conflict: ConflictSkip})
	if err != nil {
		t.Fatalf("ApplyImport: %v", err)
	}
	if res.Skipped != 1 {
		t.Fatalf("Skipped = %d, want 1", res.Skipped)
	}
	got, err := os.ReadFile(existing)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "existing config" {
		t.Fatalf("existing file changed: %q", got)
	}
}

func TestImportConflictOverwriteCreatesBackup(t *testing.T) {
	b, targetConfig, targetData := buildImportFixture(t)
	existing := filepath.Join(targetData, "config.toml")
	writeInventoryFile(t, targetData, "config.toml", "existing config")

	opts := ImportOptions{ConfigDir: targetConfig, DataDir: targetData, Conflict: ConflictOverwrite}
	plan, err := PlanImport(b, opts)
	if err != nil {
		t.Fatalf("PlanImport: %v", err)
	}
	item := findItem(plan, "config/config.toml")
	if item == nil || item.Action != ActionOverwrite {
		t.Fatalf("config item = %+v, want overwrite", item)
	}
	res, err := ApplyImport(b, plan, opts)
	if err != nil {
		t.Fatalf("ApplyImport: %v", err)
	}
	if len(res.Backups) != 1 || res.Backups[0] != existing+".apx.bak" {
		t.Fatalf("backups = %v", res.Backups)
	}
	got, err := os.ReadFile(existing)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(b.Files["config/config.toml"]) {
		t.Fatalf("config not overwritten")
	}
	bak, err := os.ReadFile(existing + ".apx.bak")
	if err != nil {
		t.Fatal(err)
	}
	if string(bak) != "existing config" {
		t.Fatalf("backup = %q", bak)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(existing + ".apx.bak")
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("backup mode = %#o, want 0600", perm)
		}
	}
}

func TestImportConflictOverwriteUsesBackupDir(t *testing.T) {
	b, targetConfig, targetData := buildImportFixture(t)
	backupDir := t.TempDir()
	existing := filepath.Join(targetData, "config.toml")
	writeInventoryFile(t, targetData, "config.toml", "existing config")

	opts := ImportOptions{
		ConfigDir: targetConfig,
		DataDir:   targetData,
		Conflict:  ConflictOverwrite,
		BackupDir: backupDir,
	}
	plan, err := PlanImport(b, opts)
	if err != nil {
		t.Fatalf("PlanImport: %v", err)
	}
	res, err := ApplyImport(b, plan, opts)
	if err != nil {
		t.Fatalf("ApplyImport: %v", err)
	}
	wantBackup := filepath.Join(backupDir, "config.toml")
	if len(res.Backups) != 1 || res.Backups[0] != wantBackup {
		t.Fatalf("backups = %v, want %s", res.Backups, wantBackup)
	}
	if _, err := os.Stat(wantBackup); err != nil {
		t.Fatalf("backup missing: %v", err)
	}
	if _, err := os.Stat(existing + ".apx.bak"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected adjacent backup: %v", err)
	}
}

func TestImportConflictFailDoesNotModify(t *testing.T) {
	b, targetConfig, targetData := buildImportFixture(t)
	existing := filepath.Join(targetData, "config.toml")
	writeInventoryFile(t, targetData, "config.toml", "existing config")

	opts := ImportOptions{ConfigDir: targetConfig, DataDir: targetData, Conflict: ConflictFail}
	plan, err := PlanImport(b, opts)
	if err != nil {
		t.Fatalf("PlanImport: %v", err)
	}
	if plan.Conflicts() != 1 {
		t.Fatalf("Conflicts = %d, want 1", plan.Conflicts())
	}
	item := findItem(plan, "config/config.toml")
	if item == nil || item.Action != ActionConflict {
		t.Fatalf("config item = %+v, want conflict", item)
	}
	if _, err := ApplyImport(b, plan, opts); !errors.Is(err, ErrImportConflict) {
		t.Fatalf("ApplyImport error = %v, want ErrImportConflict", err)
	}
	got, err := os.ReadFile(existing)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "existing config" {
		t.Fatalf("existing file changed: %q", got)
	}
	if _, err := os.Stat(filepath.Join(targetConfig, ".agents", "AGENTS.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ApplyImport wrote files before failing on conflict: %v", err)
	}
}

func TestImportSectionFilter(t *testing.T) {
	b, targetConfig, targetData := buildImportFixture(t)
	plan, err := PlanImport(b, ImportOptions{
		ConfigDir: targetConfig,
		DataDir:   targetData,
		Sections:  []string{"docs"},
	})
	if err != nil {
		t.Fatalf("PlanImport: %v", err)
	}
	for _, item := range plan.Items {
		if item.Section != "docs" {
			t.Fatalf("plan included section %q: %+v", item.Section, item)
		}
	}
	if _, err := ApplyImport(b, plan, ImportOptions{ConfigDir: targetConfig, DataDir: targetData, Sections: []string{"docs"}}); err != nil {
		t.Fatalf("ApplyImport: %v", err)
	}
	if _, err := os.Stat(filepath.Join(targetConfig, ".agents", "AGENTS.md")); err != nil {
		t.Fatalf("docs file missing: %v", err)
	}
	for _, p := range []string{
		filepath.Join(targetConfig, ".agents", "skills", "alpha", "SKILL.md"),
		filepath.Join(targetData, "config.toml"),
		filepath.Join(targetData, "usage.jsonl"),
	} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("filtered section wrote %s: %v", p, err)
		}
	}
	if _, err := PlanImport(b, ImportOptions{ConfigDir: targetConfig, DataDir: targetData, Sections: []string{"bogus"}}); !errors.Is(err, ErrInvalidBundle) {
		t.Fatalf("invalid section error = %v, want ErrInvalidBundle", err)
	}
}

func TestImportSecretsFileOnlyAndRedaction(t *testing.T) {
	t.Setenv("APX_NO_KEYRING", "1")
	b, targetConfig, targetData := buildImportFixture(t)
	secretConstant := "sk-test-secret-value"
	opts := ImportOptions{ConfigDir: targetConfig, DataDir: targetData}
	plan, err := PlanImport(b, opts)
	if err != nil {
		t.Fatalf("PlanImport: %v", err)
	}
	store := secrets.NewFileOnly(targetData)
	opts.SecretSetter = store.Set
	res, err := ApplyImport(b, plan, opts)
	if err != nil {
		t.Fatalf("ApplyImport: %v", err)
	}
	got, err := store.Get("deepseek-main")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != secretConstant {
		t.Fatalf("secret mismatch")
	}
	if res.SecretsApplied != 1 {
		t.Fatalf("SecretsApplied = %d", res.SecretsApplied)
	}
	raw, err := os.ReadFile(filepath.Join(targetData, "secrets.json"))
	if err != nil {
		t.Fatalf("read secrets.json: %v", err)
	}
	if !strings.Contains(string(raw), secretConstant) {
		t.Fatal("file-only store did not contain the re-sealed secret")
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(targetData, "secrets.json"))
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("secrets.json mode = %#o, want 0600", perm)
		}
	}

	// The default path uses secrets.New(DataDir) when SecretSetter is nil.
	t.Setenv("APX_NO_KEYRING", "1")
	defaultData := t.TempDir()
	defaultOpts := ImportOptions{ConfigDir: t.TempDir(), DataDir: defaultData}
	defaultPlan, err := PlanImport(b, defaultOpts)
	if err != nil {
		t.Fatalf("PlanImport default: %v", err)
	}
	if _, err := ApplyImport(b, defaultPlan, defaultOpts); err != nil {
		t.Fatalf("ApplyImport default: %v", err)
	}
	if got, err := secrets.NewFileOnly(defaultData).Get("deepseek-main"); err != nil || got != secretConstant {
		t.Fatalf("default re-seal failed: got present=%v err=%v", got != "", err)
	}

	// Never leak secret values in plan/result/error strings.
	var parts []string
	for _, item := range plan.Items {
		parts = append(parts, item.LogicalPath, item.Section, item.Account, item.Destination, string(item.Action), item.Note)
	}
	parts = append(parts, plan.ManualNotes...)
	parts = append(parts, res.Warnings...)
	parts = append(parts, res.ManualNotes...)
	parts = append(parts, res.Backups...)
	joined := strings.Join(parts, "\n")
	if strings.Contains(joined, secretConstant) {
		t.Fatal("secret value leaked into plan or result")
	}
	badOpts := ImportOptions{
		ConfigDir: t.TempDir(),
		DataDir:   t.TempDir(),
		SecretSetter: func(accountID, secret string) error {
			return errors.New("setter failed for " + accountID)
		},
	}
	badPlan, err := PlanImport(b, badOpts)
	if err != nil {
		t.Fatalf("PlanImport badOpts: %v", err)
	}
	_, err = ApplyImport(b, badPlan, badOpts)
	if err == nil {
		t.Fatal("expected SecretSetter error")
	}
	if strings.Contains(err.Error(), secretConstant) {
		t.Fatal("secret value leaked into error")
	}
}

func TestImportMCPItemsAreManual(t *testing.T) {
	b, targetConfig, targetData := buildImportFixture(t)
	opts := ImportOptions{ConfigDir: targetConfig, DataDir: targetData}
	plan, err := PlanImport(b, opts)
	if err != nil {
		t.Fatalf("PlanImport: %v", err)
	}
	mcpItems := 0
	for i := range plan.Items {
		item := &plan.Items[i]
		if item.Section != "mcp" {
			continue
		}
		mcpItems++
		if item.Action != ActionManual {
			t.Fatalf("mcp item %q action = %q, want manual", item.LogicalPath, item.Action)
		}
		if item.Destination != "" {
			t.Fatalf("mcp item %q has destination %q", item.LogicalPath, item.Destination)
		}
		if !strings.Contains(strings.ToLower(item.Note), "separately") {
			t.Fatalf("mcp item note = %q", item.Note)
		}
	}
	if mcpItems != 2 {
		t.Fatalf("mcp items = %d, want 2", mcpItems)
	}
	if len(plan.ManualNotes) != mcpItems {
		t.Fatalf("ManualNotes = %v", plan.ManualNotes)
	}
	if _, err := ApplyImport(b, plan, opts); err != nil {
		t.Fatalf("ApplyImport: %v", err)
	}
	for _, p := range []string{
		filepath.Join(targetData, "tools.json"),
		filepath.Join(targetConfig, ".codex", "config.toml"),
	} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("mcp import wrote %s: %v", p, err)
		}
	}
	existingHost := filepath.Join(targetConfig, ".codex", "config.toml")
	writeInventoryFile(t, targetConfig, ".codex/config.toml", "[mcp_servers.keep]\n")
	plan2, err := PlanImport(b, opts)
	if err != nil {
		t.Fatalf("PlanImport existing host mcp: %v", err)
	}
	if _, err := ApplyImport(b, plan2, opts); err != nil {
		t.Fatalf("ApplyImport existing host mcp: %v", err)
	}
	got, err := os.ReadFile(existingHost)
	if err != nil {
		t.Fatalf("host mcp config missing: %v", err)
	}
	if string(got) != "[mcp_servers.keep]\n" {
		t.Fatalf("host mcp config changed: %q", got)
	}
}

func TestImportCopiesMachinePathsAndAuthItems(t *testing.T) {
	b, targetConfig, targetData := buildImportFixture(t)
	plan, err := PlanImport(b, ImportOptions{ConfigDir: targetConfig, DataDir: targetData})
	if err != nil {
		t.Fatalf("PlanImport: %v", err)
	}
	if len(plan.MachinePaths) != len(b.Manifest.MachinePaths) || len(plan.MachinePaths) == 0 {
		t.Fatalf("MachinePaths = %+v, want %+v", plan.MachinePaths, b.Manifest.MachinePaths)
	}
	var fields []string
	for _, mp := range plan.MachinePaths {
		fields = append(fields, mp.Field)
	}
	sort.Strings(fields)
	if !strings.Contains(strings.Join(fields, ","), "default_cwd") {
		t.Fatalf("MachinePaths missing default_cwd: %v", fields)
	}
	if len(plan.AuthItems) != len(b.Manifest.AuthItems) || len(plan.AuthItems) == 0 {
		t.Fatalf("AuthItems = %+v, want %+v", plan.AuthItems, b.Manifest.AuthItems)
	}
}

func TestImportRejectsSymlinkInDestination(t *testing.T) {
	b, targetConfig, targetData := buildImportFixture(t)

	// Symlinked ancestor directory.
	realDir := t.TempDir()
	linkDir := filepath.Join(targetConfig, ".agents")
	makeSymlink(t, realDir, linkDir)
	if _, err := PlanImport(b, ImportOptions{
		ConfigDir: targetConfig,
		DataDir:   targetData,
		Sections:  []string{"docs"},
	}); !errors.Is(err, ErrUnsafeImportTarget) {
		t.Fatalf("PlanImport symlinked ancestor error = %v, want ErrUnsafeImportTarget", err)
	}

	// Symlinked target file.
	otherConfig := t.TempDir()
	if err := os.MkdirAll(filepath.Join(otherConfig, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "real-settings.json")
	if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	makeSymlink(t, target, filepath.Join(otherConfig, ".claude", "settings.json"))
	if _, err := PlanImport(b, ImportOptions{
		ConfigDir: otherConfig,
		DataDir:   targetData,
		Sections:  []string{"docs"},
	}); !errors.Is(err, ErrUnsafeImportTarget) {
		t.Fatalf("PlanImport symlinked target error = %v, want ErrUnsafeImportTarget", err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "{}" {
		t.Fatalf("symlink target modified: %q, %v", got, err)
	}

	// Symlink introduced between plan and apply (TOCTOU guard).
	applyConfig := t.TempDir()
	opts := ImportOptions{ConfigDir: applyConfig, DataDir: targetData, Sections: []string{"docs"}}
	plan, err := PlanImport(b, opts)
	if err != nil {
		t.Fatalf("PlanImport: %v", err)
	}
	makeSymlink(t, t.TempDir(), filepath.Join(applyConfig, ".agents"))
	if _, err := ApplyImport(b, plan, opts); !errors.Is(err, ErrUnsafeImportTarget) {
		t.Fatalf("ApplyImport symlink error = %v, want ErrUnsafeImportTarget", err)
	}
}

func TestImportRejectsTamperedContent(t *testing.T) {
	b, targetConfig, targetData := buildImportFixture(t)
	opts := ImportOptions{ConfigDir: targetConfig, DataDir: targetData, Sections: []string{"docs"}}
	plan, err := PlanImport(b, opts)
	if err != nil {
		t.Fatalf("PlanImport: %v", err)
	}

	hashTampered := cloneBundle(b)
	hashTampered.Files["docs/agents/AGENTS.md"] = []byte("tampered rules")
	if _, err := ApplyImport(hashTampered, plan, opts); !errors.Is(err, ErrInvalidBundle) {
		t.Fatalf("ApplyImport hash tamper error = %v, want ErrInvalidBundle", err)
	}
	if _, err := os.Stat(filepath.Join(targetConfig, ".agents", "AGENTS.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("tampered bundle wrote file: %v", err)
	}

	sizeTampered := cloneBundle(b)
	sizeTampered.Manifest.Files[0].Size++
	if _, err := ApplyImport(sizeTampered, plan, opts); !errors.Is(err, ErrInvalidBundle) {
		t.Fatalf("ApplyImport size tamper error = %v, want ErrInvalidBundle", err)
	}
	if _, err := os.Stat(filepath.Join(targetConfig, ".agents", "AGENTS.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("size-tampered bundle wrote file: %v", err)
	}
}

func TestImportRejectsUnsafePaths(t *testing.T) {
	_, targetConfig, targetData := buildImportFixture(t)
	_, err := PlanImport(&Bundle{
		Manifest: Manifest{
			SchemaVersion: SchemaVersion,
			CreatedAt:     fixedNow(),
			Sections:      []string{"config"},
			Files: []FileEntry{
				testFileEntry("config/config.toml", "config", 0o600, []byte("x")),
			},
		},
		Files: map[string][]byte{"config/config.toml": []byte("x")},
	}, ImportOptions{ConfigDir: targetConfig, DataDir: targetData})
	if err != nil {
		t.Fatalf("sanity PlanImport: %v", err)
	}

	cases := []struct {
		name    string
		path    string
		section string
	}{
		{"traversal", "config/../../escape.toml", "config"},
		{"absolute", "/etc/passwd", "config"},
		{"backslash", `config\config.toml`, "config"},
		{"drive", "C:/config.toml", "config"},
		{"unsupported docs path", "docs/unknown/AGENTS.md", "docs"},
		{"unsupported skills map", "skills/unknown/x/SKILL.md", "skills"},
		{"unsupported config", "config/other.toml", "config"},
		{"unsupported logins", "logins/claude", "logins"},
		{"unsupported sessions", "sessions", "sessions"},
		{"unsupported usage", "usage/other.json", "usage"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte("x")
			b := &Bundle{
				Manifest: Manifest{
					SchemaVersion: SchemaVersion,
					CreatedAt:     fixedNow(),
					Sections:      []string{tc.section},
					Files:         []FileEntry{testFileEntry(tc.path, tc.section, 0o600, data)},
				},
				Files: map[string][]byte{tc.path: data},
			}
			b.Manifest.Files[0].Path = tc.path
			b.Files = map[string][]byte{tc.path: data}
			if _, err := PlanImport(b, ImportOptions{ConfigDir: targetConfig, DataDir: targetData}); err == nil {
				t.Fatal("PlanImport accepted unsafe path")
			}
		})
	}

	if _, err := PlanImport(&Bundle{Manifest: Manifest{SchemaVersion: SchemaVersion}}, ImportOptions{}); !errors.Is(err, ErrInvalidBundle) {
		t.Fatalf("invalid manifest error = %v, want ErrInvalidBundle", err)
	}
	if _, err := PlanImport(nil, ImportOptions{}); !errors.Is(err, ErrInvalidBundle) {
		t.Fatalf("nil bundle error = %v, want ErrInvalidBundle", err)
	}
	if _, err := ApplyImport(nil, &ImportPlan{}, ImportOptions{}); !errors.Is(err, ErrInvalidBundle) {
		t.Fatalf("nil bundle apply error = %v, want ErrInvalidBundle", err)
	}
}

func cloneBundle(b *Bundle) *Bundle {
	out := &Bundle{
		Manifest: b.Manifest,
		Files:    make(map[string][]byte, len(b.Files)),
	}
	out.Manifest.Files = append([]FileEntry(nil), b.Manifest.Files...)
	out.Manifest.Sections = append([]string(nil), b.Manifest.Sections...)
	out.Manifest.Symlinks = append([]SymlinkEntry(nil), b.Manifest.Symlinks...)
	out.Manifest.MachinePaths = append([]MachinePath(nil), b.Manifest.MachinePaths...)
	out.Manifest.AuthItems = append([]AuthItem(nil), b.Manifest.AuthItems...)
	for k, v := range b.Files {
		out.Files[k] = append([]byte(nil), v...)
	}
	return out
}
