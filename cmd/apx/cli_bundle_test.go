package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/bundle"
	"github.com/bberka/agentpassage/internal/secrets"
)

const (
	testBundlePassphrase = "correct-horse-battery-staple-bundle-passphrase"
	testBundleSecret     = "sk-bundle-secret-value-never-print-0123456789"
)

func writeBundleFixtureFile(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func bundleFixtureExists(root, rel string) bool {
	_, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
	return err == nil
}

func newBundleTestDeps(in, passphrase string) (bundleCLIDeps, *bytes.Buffer, *bytes.Buffer) {
	var out, errBuf bytes.Buffer
	deps := bundleCLIDeps{
		stdin:  strings.NewReader(in),
		stdout: &out,
		stderr: &errBuf,
		readPassphrase: func(out io.Writer) (string, error) {
			if passphrase == "" {
				return "", errors.New("unexpected interactive passphrase prompt")
			}
			return passphrase, nil
		},
		newSecretStore: func(dir string) *secrets.Store { return secrets.NewFileOnly(dir) },
		buildVersion:   func() string { return "test-version" },
	}
	return deps, &out, &errBuf
}

func writeBundleSourceFixture(t *testing.T) (home, data string) {
	t.Helper()
	home, data = t.TempDir(), t.TempDir()
	writeBundleFixtureFile(t, home, ".agents/AGENTS.md", "# shared rules\n")
	writeBundleFixtureFile(t, home, ".claude/CLAUDE.md", "# claude rules\n")
	writeBundleFixtureFile(t, home, ".codex/skills/beta/SKILL.md", "beta skill\n")
	writeBundleFixtureFile(t, home, ".codex/config.toml", "[mcp_servers.demo]\ncommand = \"echo\"\n")
	writeBundleFixtureFile(t, data, "tools.json", `{"enabled":["demo"]}`)
	writeBundleFixtureFile(t, data, "config.toml", `[server]
port = 8787

[[accounts]]
id = "deepseek-main"
name = "main"
kind = "api_key"
backend = "deepseek"
enabled = true
default_cwd = "/source/machine/project"
sandbox_folders = ["/source/machine/work"]

[[accounts]]
id = "claude-main"
name = "main"
kind = "acp"
backend = "claude"
enabled = true
models = ["claude-sonnet-4-6"]
`)
	writeBundleFixtureFile(t, data, "profiles/claude/main/.credentials.json", `{"token":"claude-file-login"}`)
	writeBundleFixtureFile(t, data, "sessions/s1.json", `{"id":"s1"}`)
	writeBundleFixtureFile(t, data, "usage.jsonl", `{"model":"deepseek-chat"}`+"\n")
	writeBundleFixtureFile(t, data, "limits.json", `{"limits":{}}`)
	store := secrets.NewFileOnly(data)
	if err := store.Set("deepseek-main", testBundleSecret); err != nil {
		t.Fatal(err)
	}
	return home, data
}

func assertBundleNoLeak(t *testing.T, out, errBuf *bytes.Buffer, err error) {
	t.Helper()
	text := out.String() + "\n" + errBuf.String()
	if err != nil {
		text += "\n" + err.Error()
	}
	if strings.Contains(text, testBundlePassphrase) {
		t.Fatalf("passphrase leaked into output/error:\n%s", text)
	}
	if strings.Contains(text, testBundleSecret) {
		t.Fatalf("secret value leaked into output/error:\n%s", text)
	}
}

func TestBundleExportInspectImportEndToEnd(t *testing.T) {
	t.Setenv("APX_HOME", t.TempDir())
	t.Setenv("APX_NO_KEYRING", "1")

	srcHome, srcData := writeBundleSourceFixture(t)
	bundlePath := filepath.Join(t.TempDir(), "transfer.apxbundle")

	// Use --passphrase-env for export and inspect to exercise both sources.
	t.Setenv("APX_BUNDLE_TEST_PASSPHRASE", testBundlePassphrase)
	deps, out, errBuf := newBundleTestDeps("", "")
	if err := runBundleCommand([]string{
		"export",
		"--out", bundlePath,
		"--data-dir", srcData,
		"--home-dir", srcHome,
		"--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE",
	}, deps); err != nil {
		t.Fatalf("bundle export: %v", err)
	}
	assertBundleNoLeak(t, out, errBuf, nil)
	if !strings.Contains(out.String(), "Exported encrypted bundle") {
		t.Fatalf("expected export summary, got:\n%s", out.String())
	}
	if strings.Contains(out.String(), "Warning: logins are included") {
		t.Fatalf("default export should not warn about logins:\n%s", out.String())
	}
	if _, err := os.Stat(bundlePath); err != nil {
		t.Fatalf("bundle not written: %v", err)
	}

	// Inspect via env.
	out.Reset()
	errBuf.Reset()
	if err := runBundleCommand([]string{
		"inspect", bundlePath,
		"--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE",
	}, deps); err != nil {
		t.Fatalf("bundle inspect: %v", err)
	}
	assertBundleNoLeak(t, out, errBuf, nil)
	inspectOut := out.String()
	for _, want := range []string{
		"Schema version: 1",
		"APX version: test-version",
		"Source: " + runtime.GOOS + "/" + runtime.GOARCH,
		"Files:",
		"Machine path warnings:",
		"/source/machine/project",
		"Accounts needing re-login:",
		"claude-main",
		"Manual follow-up:",
		"MCP entries require manual follow-up",
	} {
		if !strings.Contains(inspectOut, want) {
			t.Errorf("inspect output missing %q:\n%s", want, inspectOut)
		}
	}

	// Inspect --json via passphrase file.
	passFile := filepath.Join(t.TempDir(), "passphrase.txt")
	if err := os.WriteFile(passFile, []byte(testBundlePassphrase+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if err := runBundleCommand([]string{
		"inspect", bundlePath,
		"--passphrase-file", passFile,
		"--json",
	}, deps); err != nil {
		t.Fatalf("bundle inspect --json: %v", err)
	}
	assertBundleNoLeak(t, out, errBuf, nil)
	var summary bundleInspectSummary
	if err := json.Unmarshal(out.Bytes(), &summary); err != nil {
		t.Fatalf("inspect --json invalid JSON: %v\n%s", err, out.String())
	}
	if summary.SchemaVersion != 1 || summary.FileCount == 0 || len(summary.Sections) == 0 {
		t.Fatalf("unexpected inspect JSON summary: %+v", summary)
	}
	if len(summary.MCPFiles) == 0 || len(summary.ManualNotes) == 0 {
		t.Fatalf("expected MCP manual notes in summary: %+v", summary)
	}

	dstHome, dstData := t.TempDir(), t.TempDir()
	writeBundleFixtureFile(t, dstHome, "unrelated.txt", "keep me\n")

	// Dry-run must preview and write nothing.
	out.Reset()
	errBuf.Reset()
	if err := runBundleCommand([]string{
		"import", bundlePath,
		"--passphrase-file", passFile,
		"--config-dir", dstHome,
		"--data-dir", dstData,
		"--dry-run",
	}, deps); err != nil {
		t.Fatalf("bundle import --dry-run: %v", err)
	}
	assertBundleNoLeak(t, out, errBuf, nil)
	if !strings.Contains(out.String(), "Dry run: no files changed.") {
		t.Fatalf("expected dry-run notice:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "Secrets to re-seal: 1 (deepseek-main)") {
		t.Fatalf("expected account-only secret preview:\n%s", out.String())
	}
	if bundleFixtureExists(dstHome, ".agents/AGENTS.md") {
		t.Fatal("dry-run wrote a docs file")
	}
	if _, err := os.Stat(filepath.Join(dstData, "config.toml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry-run wrote config.toml: %v", err)
	}
	if bundleFixtureExists(dstHome, ".claude/CLAUDE.md") {
		t.Fatal("dry-run wrote a docs file")
	}

	// Declining the confirmation leaves files untouched.
	out.Reset()
	errBuf.Reset()
	deps.stdin = strings.NewReader("n\n")
	if err := runBundleCommand([]string{
		"import", bundlePath,
		"--passphrase-file", passFile,
		"--config-dir", dstHome,
		"--data-dir", dstData,
	}, deps); err != nil {
		t.Fatalf("bundle import decline: %v", err)
	}
	assertBundleNoLeak(t, out, errBuf, nil)
	if !strings.Contains(out.String(), "Cancelled.") {
		t.Fatalf("expected Cancelled output:\n%s", out.String())
	}
	if bundleFixtureExists(dstHome, ".agents/AGENTS.md") {
		t.Fatal("declined import wrote files")
	}

	// --yes applies files and re-seals secrets without leaking them.
	out.Reset()
	errBuf.Reset()
	if err := runBundleCommand([]string{
		"import", bundlePath,
		"--passphrase-file", passFile,
		"--config-dir", dstHome,
		"--data-dir", dstData,
		"--yes",
	}, deps); err != nil {
		t.Fatalf("bundle import --yes: %v", err)
	}
	assertBundleNoLeak(t, out, errBuf, nil)
	if !strings.Contains(out.String(), "Import complete.") || !strings.Contains(out.String(), "Secrets re-sealed: 1") {
		t.Fatalf("expected applied summary:\n%s", out.String())
	}
	if got := readFileString(t, filepath.Join(dstHome, ".agents", "AGENTS.md")); got != "# shared rules\n" {
		t.Fatalf("imported AGENTS.md = %q", got)
	}
	if got := readFileString(t, filepath.Join(dstHome, ".codex", "skills", "beta", "SKILL.md")); got != "beta skill\n" {
		t.Fatalf("imported skill = %q", got)
	}
	if got := readFileString(t, filepath.Join(dstHome, "unrelated.txt")); got != "keep me\n" {
		t.Fatalf("unrelated file changed to %q", got)
	}
	if bundleFixtureExists(dstData, "tools.json") {
		t.Fatal("mcp/tools.json was written automatically")
	}
	if bundleFixtureExists(dstData, "profiles/claude/main/.credentials.json") {
		t.Fatal("logins were imported even though the bundle excluded them")
	}
	store := secrets.NewFileOnly(dstData)
	got, err := store.Get("deepseek-main")
	if err != nil || got != testBundleSecret {
		t.Fatalf("re-sealed secret mismatch (present=%v, err=%v)", got == testBundleSecret, err)
	}
	if got := readFileString(t, filepath.Join(dstData, "config.toml")); !strings.Contains(got, `id = "deepseek-main"`) {
		t.Fatalf("imported config missing account:\n%s", got)
	}

	// --yes skips the prompt, including when stdin is empty.
	yesHome, yesData := t.TempDir(), t.TempDir()
	yesDeps, yesOut, yesErr := newBundleTestDeps("", testBundlePassphrase)
	if err := runBundleCommand([]string{
		"import", bundlePath,
		"--yes",
		"--config-dir", yesHome,
		"--data-dir", yesData,
	}, yesDeps); err != nil {
		t.Fatalf("bundle import --yes: %v", err)
	}
	assertBundleNoLeak(t, yesOut, yesErr, nil)
	if !strings.Contains(yesOut.String(), "Import complete.") || !strings.Contains(yesOut.String(), "Secrets re-sealed: 1") {
		t.Fatalf("expected --yes import summary:\n%s", yesOut.String())
	}
	if !bundleFixtureExists(yesHome, ".agents/AGENTS.md") {
		t.Fatal("--yes import did not write files")
	}
	if got, err := secrets.NewFileOnly(yesData).Get("deepseek-main"); err != nil || got != testBundleSecret {
		t.Fatalf("--yes import did not re-seal secret (present=%v, err=%v)", got == testBundleSecret, err)
	}
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func TestBundleIncludeLoginsExcludedByDefault(t *testing.T) {
	t.Setenv("APX_HOME", t.TempDir())
	t.Setenv("APX_NO_KEYRING", "1")
	srcHome, srcData := writeBundleSourceFixture(t)
	t.Setenv("APX_BUNDLE_TEST_PASSPHRASE", testBundlePassphrase)

	// Default export: no logins files.
	defaultPath := filepath.Join(t.TempDir(), "default.apxbundle")
	deps, out, errBuf := newBundleTestDeps("", "")
	if err := runBundleCommand([]string{
		"export", "-o", defaultPath,
		"--data-dir", srcData, "--home-dir", srcHome,
		"--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE",
	}, deps); err != nil {
		t.Fatalf("default export: %v", err)
	}
	assertBundleNoLeak(t, out, errBuf, nil)
	b, err := bundle.ReadFile(defaultPath, testBundlePassphrase)
	if err != nil {
		t.Fatal(err)
	}
	if bundleHasSection(b.Manifest.Sections, "logins") {
		t.Fatalf("default export included logins: %v", b.Manifest.Sections)
	}
	for _, f := range b.Manifest.Files {
		if f.Section == "logins" {
			t.Fatalf("default export includes login file %q", f.Path)
		}
	}

	// --include-logins includes logins and warns.
	loginPath := filepath.Join(t.TempDir(), "logins.apxbundle")
	out.Reset()
	errBuf.Reset()
	if err := runBundleCommand([]string{
		"export", "-o", loginPath,
		"--data-dir", srcData, "--home-dir", srcHome,
		"--include-logins",
		"--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE",
	}, deps); err != nil {
		t.Fatalf("logins export: %v", err)
	}
	assertBundleNoLeak(t, out, errBuf, nil)
	if !strings.Contains(out.String(), "Warning: logins are included") {
		t.Fatalf("expected logins warning:\n%s", out.String())
	}
	b, err = bundle.ReadFile(loginPath, testBundlePassphrase)
	if err != nil {
		t.Fatal(err)
	}
	if !bundleHasSection(b.Manifest.Sections, "logins") {
		t.Fatalf("--include-logins did not add section: %v", b.Manifest.Sections)
	}
	foundLogin := false
	for _, f := range b.Manifest.Files {
		if f.Path == "logins/claude/main/.credentials.json" {
			foundLogin = true
			break
		}
	}
	if !foundLogin {
		t.Fatalf("expected profile login file in bundle, files=%v", bundlePaths(b))
	}

	// --full-profile also implies logins.
	fullPath := filepath.Join(t.TempDir(), "full.apxbundle")
	if err := runBundleCommand([]string{
		"export", "-o", fullPath,
		"--data-dir", srcData, "--home-dir", srcHome,
		"--full-profile",
		"--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE",
	}, deps); err != nil {
		t.Fatalf("full-profile export: %v", err)
	}
	b, err = bundle.ReadFile(fullPath, testBundlePassphrase)
	if err != nil {
		t.Fatal(err)
	}
	if !bundleHasSection(b.Manifest.Sections, "logins") {
		t.Fatalf("--full-profile did not add logins section: %v", b.Manifest.Sections)
	}
}

func bundlePaths(b *bundle.Bundle) []string {
	out := make([]string, 0, len(b.Manifest.Files))
	for _, f := range b.Manifest.Files {
		out = append(out, f.Path)
	}
	return out
}

func TestBundleConflictModes(t *testing.T) {
	t.Setenv("APX_HOME", t.TempDir())
	t.Setenv("APX_NO_KEYRING", "1")
	srcHome, srcData := writeBundleSourceFixture(t)
	passFile := filepath.Join(t.TempDir(), "pass.txt")
	if err := os.WriteFile(passFile, []byte(testBundlePassphrase+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bundlePath := filepath.Join(t.TempDir(), "conflict.apxbundle")
	deps, out, errBuf := newBundleTestDeps("", "")
	if err := runBundleCommand([]string{
		"export", "-o", bundlePath,
		"--data-dir", srcData, "--home-dir", srcHome,
		"--passphrase-file", passFile,
	}, deps); err != nil {
		t.Fatalf("export: %v", err)
	}
	assertBundleNoLeak(t, out, errBuf, nil)

	// skip keeps the existing file and creates the rest.
	skipHome, skipData := t.TempDir(), t.TempDir()
	writeBundleFixtureFile(t, skipHome, ".agents/AGENTS.md", "existing local rules\n")
	out.Reset()
	errBuf.Reset()
	if err := runBundleCommand([]string{
		"import", bundlePath, "--yes",
		"--passphrase-file", passFile,
		"--config-dir", skipHome, "--data-dir", skipData,
		"--conflict", "skip",
	}, deps); err != nil {
		t.Fatalf("import skip: %v", err)
	}
	assertBundleNoLeak(t, out, errBuf, nil)
	if got := readFileString(t, filepath.Join(skipHome, ".agents", "AGENTS.md")); got != "existing local rules\n" {
		t.Fatalf("skip mode overwrote file: %q", got)
	}
	if !bundleFixtureExists(skipHome, ".claude/CLAUDE.md") {
		t.Fatal("skip mode did not create other files")
	}
	if !strings.Contains(out.String(), "Skipped: 1 file(s)") {
		t.Fatalf("expected skip count:\n%s", out.String())
	}

	// overwrite replaces and backs up.
	owHome, owData, backupDir := t.TempDir(), t.TempDir(), t.TempDir()
	writeBundleFixtureFile(t, owHome, ".agents/AGENTS.md", "existing local rules\n")
	out.Reset()
	errBuf.Reset()
	if err := runBundleCommand([]string{
		"import", bundlePath, "--yes",
		"--passphrase-file", passFile,
		"--config-dir", owHome, "--data-dir", owData,
		"--conflict", "overwrite", "--backup-dir", backupDir,
	}, deps); err != nil {
		t.Fatalf("import overwrite: %v", err)
	}
	assertBundleNoLeak(t, out, errBuf, nil)
	if got := readFileString(t, filepath.Join(owHome, ".agents", "AGENTS.md")); got != "# shared rules\n" {
		t.Fatalf("overwrite mode did not replace file: %q", got)
	}
	if got := readFileString(t, filepath.Join(backupDir, ".agents", "AGENTS.md")); got != "existing local rules\n" {
		t.Fatalf("backup content = %q", got)
	}
	if !strings.Contains(out.String(), "Overwrites: 1") || !strings.Contains(out.String(), "Backups: 1") {
		t.Fatalf("expected overwrite summary:\n%s", out.String())
	}

	// fail refuses and touches nothing.
	failHome, failData := t.TempDir(), t.TempDir()
	writeBundleFixtureFile(t, failHome, ".agents/AGENTS.md", "existing local rules\n")
	out.Reset()
	errBuf.Reset()
	err := runBundleCommand([]string{
		"import", bundlePath, "--yes",
		"--passphrase-file", passFile,
		"--config-dir", failHome, "--data-dir", failData,
		"--conflict", "fail",
	}, deps)
	if err == nil || !errors.Is(err, bundle.ErrImportConflict) {
		t.Fatalf("import fail error = %v, want ErrImportConflict", err)
	}
	assertBundleNoLeak(t, out, errBuf, err)
	if got := readFileString(t, filepath.Join(failHome, ".agents", "AGENTS.md")); got != "existing local rules\n" {
		t.Fatalf("fail mode changed existing file: %q", got)
	}
	if bundleFixtureExists(failHome, ".claude/CLAUDE.md") {
		t.Fatal("fail mode wrote another file before refusing")
	}
	if _, err := os.Stat(filepath.Join(failData, "config.toml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fail mode wrote config.toml: %v", err)
	}
}

func TestBundlePassphrasePromptNonInteractive(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	var out bytes.Buffer
	pass, err := readBundlePassphraseFromTerminal(r.Fd(), &out)
	if err == nil {
		t.Fatal("expected non-interactive passphrase prompt to fail")
	}
	if pass != "" || !strings.Contains(err.Error(), "not a terminal") {
		t.Fatalf("unexpected non-interactive prompt result pass=%q err=%v", pass, err)
	}
}

func TestBundleImportSectionFilter(t *testing.T) {
	t.Setenv("APX_HOME", t.TempDir())
	t.Setenv("APX_NO_KEYRING", "1")
	srcHome, srcData := writeBundleSourceFixture(t)
	t.Setenv("APX_BUNDLE_TEST_PASSPHRASE", testBundlePassphrase)
	bundlePath := filepath.Join(t.TempDir(), "sections.apxbundle")
	deps, out, errBuf := newBundleTestDeps("", "")
	if err := runBundleCommand([]string{
		"export", "-o", bundlePath,
		"--data-dir", srcData, "--home-dir", srcHome,
		"--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE",
	}, deps); err != nil {
		t.Fatalf("export: %v", err)
	}
	assertBundleNoLeak(t, out, errBuf, nil)

	dstHome, dstData := t.TempDir(), t.TempDir()
	out.Reset()
	errBuf.Reset()
	if err := runBundleCommand([]string{
		"import", bundlePath, "--yes",
		"--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE",
		"--config-dir", dstHome, "--data-dir", dstData,
		"--sections", "docs",
	}, deps); err != nil {
		t.Fatalf("import docs: %v", err)
	}
	assertBundleNoLeak(t, out, errBuf, nil)
	if !bundleFixtureExists(dstHome, ".agents/AGENTS.md") {
		t.Fatal("docs section was not imported")
	}
	if bundleFixtureExists(dstHome, ".codex/skills/beta/SKILL.md") {
		t.Fatal("skills section was imported despite --sections docs")
	}
	if _, err := os.Stat(filepath.Join(dstData, "config.toml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("config section was imported despite --sections docs: %v", err)
	}
	if _, err := secrets.NewFileOnly(dstData).Get("deepseek-main"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("secrets were imported despite --sections docs: %v", err)
	}
}

func TestBundlePassphraseValidation(t *testing.T) {
	t.Setenv("APX_HOME", t.TempDir())
	srcHome, srcData := writeBundleSourceFixture(t)
	bundlePath := filepath.Join(t.TempDir(), "x.apxbundle")
	passFile := filepath.Join(t.TempDir(), "pass.txt")
	if err := os.WriteFile(passFile, []byte(testBundlePassphrase+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APX_BUNDLE_TEST_PASSPHRASE", testBundlePassphrase)

	deps, out, errBuf := newBundleTestDeps("", "")
	cases := []struct {
		name    string
		args    []string
		wantSub string
	}{
		{
			name:    "passphrase argv rejected",
			args:    []string{"export", "-o", bundlePath, "--data-dir", srcData, "--home-dir", srcHome, "--passphrase", "secret"},
			wantSub: "--passphrase is not supported",
		},
		{
			name:    "passphrase=value argv rejected",
			args:    []string{"inspect", bundlePath, "--passphrase=secret"},
			wantSub: "--passphrase is not supported",
		},
		{
			name:    "both passphrase sources rejected",
			args:    []string{"export", "-o", bundlePath, "--data-dir", srcData, "--home-dir", srcHome, "--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE", "--passphrase-file", passFile},
			wantSub: "cannot use both --passphrase-env and --passphrase-file",
		},
		{
			name:    "missing export output rejected",
			args:    []string{"export", "--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE"},
			wantSub: "usage: apx bundle export",
		},
		{
			name:    "unknown section rejected",
			args:    []string{"export", "-o", bundlePath, "--data-dir", srcData, "--home-dir", srcHome, "--sections", "nope", "--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE"},
			wantSub: "unknown section",
		},
		{
			name:    "unknown conflict mode rejected",
			args:    []string{"import", bundlePath, "--conflict", "replace", "--passphrase-file", passFile},
			wantSub: "unknown --conflict",
		},
		{
			name:    "empty env passphrase rejected",
			args:    []string{"export", "-o", bundlePath, "--data-dir", srcData, "--home-dir", srcHome, "--passphrase-env", "APX_BUNDLE_UNSET_VAR"},
			wantSub: "is not set or empty",
		},
		{
			name:    "import passphrase argv rejected",
			args:    []string{"import", bundlePath, "--passphrase", "secret"},
			wantSub: "--passphrase is not supported",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out.Reset()
			errBuf.Reset()
			err := runBundleCommand(tc.args, deps)
			assertBundleNoLeak(t, out, errBuf, err)
			if err == nil {
				t.Fatalf("expected error")
			}
			if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantSub)
			}
			if tc.name == "passphrase argv rejected" || tc.name == "passphrase=value argv rejected" || tc.name == "import passphrase argv rejected" {
				if strings.Contains(err.Error(), "secret") {
					t.Fatalf("rejected passphrase value echoed in error: %v", err)
				}
			}
		})
	}

	// Non-interactive stdin without a passphrase source fails clearly.
	out.Reset()
	errBuf.Reset()
	if err := runBundleCommand([]string{
		"export", "-o", bundlePath,
		"--data-dir", srcData, "--home-dir", srcHome,
	}, deps); err != nil {
		assertBundleNoLeak(t, out, errBuf, err)
		if !strings.Contains(err.Error(), "passphrase") {
			t.Fatalf("non-interactive passphrase error = %v", err)
		}
	} else {
		t.Fatal("expected error in non-interactive passphrase mode")
	}
}

func TestBundleWrongPassphraseDoesNotLeak(t *testing.T) {
	t.Setenv("APX_HOME", t.TempDir())
	t.Setenv("APX_NO_KEYRING", "1")
	srcHome, srcData := writeBundleSourceFixture(t)
	bundlePath := filepath.Join(t.TempDir(), "wrong-pass.apxbundle")
	goodPass := filepath.Join(t.TempDir(), "good.txt")
	if err := os.WriteFile(goodPass, []byte(testBundlePassphrase+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deps, out, errBuf := newBundleTestDeps("", "")
	if err := runBundleCommand([]string{
		"export", "-o", bundlePath,
		"--data-dir", srcData, "--home-dir", srcHome,
		"--passphrase-file", goodPass,
	}, deps); err != nil {
		t.Fatalf("export: %v", err)
	}
	assertBundleNoLeak(t, out, errBuf, nil)

	badPassphrase := "wrong-bundle-passphrase-value"
	badPass := filepath.Join(t.TempDir(), "bad.txt")
	if err := os.WriteFile(badPass, []byte(badPassphrase+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	err := runBundleCommand([]string{"inspect", bundlePath, "--passphrase-file", badPass}, deps)
	if !errors.Is(err, bundle.ErrWrongPassphrase) {
		t.Fatalf("inspect wrong passphrase error = %v, want ErrWrongPassphrase", err)
	}
	assertBundleNoLeak(t, out, errBuf, err)
	if strings.Contains(out.String()+errBuf.String()+err.Error(), badPassphrase) {
		t.Fatalf("wrong passphrase leaked into output/error")
	}
}
