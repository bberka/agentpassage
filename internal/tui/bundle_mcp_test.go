package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

const (
	testTUIStoreToken = "bundle-tui-bearer-secret"
	testTUIStoreEnv   = "bundle-tui-env-secret"
)

func writeBundleTUIMCPFixture(t *testing.T, home, data string) {
	t.Helper()
	writeBundleTUITestFile(t, home, ".config/opencode/opencode.json", `{
  "theme": "dark",
  "mcp": {
    "local": {"type": "local", "command": ["/bin/tui-mcp"], "environment": {"API_TOKEN": "`+testTUIStoreEnv+`"}},
    "remote": {"type": "remote", "url": "https://mcp.example.test/mcp", "headers": {"Authorization": "Bearer `+testTUIStoreToken+`"}}
  }
}`)
	writeBundleTUITestFile(t, home, ".codex/config.toml", "[mcp_servers.demo]\ncommand = \"/bin/demo-mcp\"\n")
	writeBundleTUITestFile(t, data, "tools.json", `{"mcp":{}}`)
}

func setBundleImportFocus(st *bundleModalState, kind bundleRowKind) bool {
	for i, row := range st.formRows() {
		if row.kind == kind {
			st.focus = i
			st.syncFocus()
			return true
		}
	}
	return false
}

func assertBundleTUIMCPNoLeak(t *testing.T, app *App) {
	t.Helper()
	text := stripANSI(app.View()) + "\n" + app.statusMsg
	for _, secret := range []string{testTUIStoreToken, testTUIStoreEnv} {
		if strings.Contains(text, secret) {
			t.Fatalf("MCP secret %q leaked into view/status:\n%s", secret, text)
		}
	}
}

func TestBundleModalImportMCPAndProfileSync(t *testing.T) {
	app := newRenderApp(t)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	srcHome := t.TempDir()
	srcData := app.srv.DataDir()
	writeBundleTUISourceFixture(t, srcHome, srcData)
	writeBundleTUIMCPFixture(t, srcHome, srcData)
	if err := app.srv.Secrets().Set("deepseek-main", testBundleSecret); err != nil {
		t.Fatal(err)
	}
	origHome := bundleHomeDir
	bundleHomeDir = func() (string, error) { return srcHome, nil }
	t.Cleanup(func() { bundleHomeDir = origHome })

	bundlePath := filepath.Join(t.TempDir(), "mcp.apxbundle")
	app.openBundleModal(bundleModeExport)
	st := app.bundleModal
	st.pathInput.SetValue(bundlePath)
	st.passInput.SetValue(testBundlePassphrase)
	st.confirmInput.SetValue(testBundlePassphrase)
	st.focus = len(st.formRows()) - 1
	st.syncFocus()
	app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if st.errMsg != "" {
		t.Fatalf("export: %s", st.errMsg)
	}
	app.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// Import with defaults: toggles off, no MCP config write and no sync.
	defaultHome := t.TempDir()
	bundleHomeDir = func() (string, error) { return defaultHome, nil }
	app.openBundleModal(bundleModeImport)
	st = app.bundleModal
	if st.applyMCP || st.syncProfiles {
		t.Fatal("import defaults must keep MCP apply and profile sync off")
	}
	st.pathInput.SetValue(bundlePath)
	st.passInput.SetValue(testBundlePassphrase)
	st.focus = len(st.formRows()) - 1
	st.syncFocus()
	app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if st.step != bundleStepPreview || st.errMsg != "" {
		t.Fatalf("default preview: step=%v err=%q", st.step, st.errMsg)
	}
	preview := stripANSI(app.View())
	if !strings.Contains(preview, "MCP config apply: off") || !strings.Contains(preview, "Profile sync after import: off") {
		t.Fatalf("default preview missing off state:\n%s", preview)
	}
	app.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// Turn both toggles on; preview lists targets, server names and .apx.bak note.
	if !setBundleImportFocus(st, bundleRowApplyMCP) {
		t.Fatal("apply MCP toggle missing")
	}
	app.Update(runes(" "))
	if !setBundleImportFocus(st, bundleRowSyncProfiles) {
		t.Fatal("sync profiles toggle missing")
	}
	app.Update(runes(" "))
	if !st.applyMCP || !st.syncProfiles {
		t.Fatal("space did not turn both toggles on")
	}
	st.passInput.SetValue(testBundlePassphrase)
	st.focus = len(st.formRows()) - 1
	st.syncFocus()
	app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if st.step != bundleStepPreview || st.errMsg != "" {
		t.Fatalf("preview failed: step=%v err=%q", st.step, st.errMsg)
	}
	preview = stripANSI(app.View())
	for _, want := range []string{
		"MCP config apply: on",
		"opencode: create ",
		"codex: create ",
		"servers: add: local, remote",
		"Profile sync after import: on",
	} {
		if !strings.Contains(preview, want) {
			t.Fatalf("preview missing %q:\n%s", want, preview)
		}
	}
	assertBundleTUIMCPNoLeak(t, app)
	// Cancel without writing.
	app.Update(runes("n"))
	if bundleFixtureExistsTUI(defaultHome, ".config/opencode/opencode.json") || bundleFixtureExistsTUI(defaultHome, ".codex/config.toml") {
		t.Fatal("cancel wrote an MCP config")
	}
	if _, err := os.Stat(filepath.Join(defaultHome, ".agents", "AGENTS.md")); err == nil {
		t.Fatal("cancel wrote a docs file")
	}

	// Confirm apply with existing config, MCP apply and real profile sync.
	applyHome := t.TempDir()
	original := `{"theme":"solarized","mcp":{"keep":{"type":"local","command":["/bin/keep"]}}}`
	writeBundleTUITestFile(t, applyHome, ".config/opencode/opencode.json", original)
	bundleHomeDir = func() (string, error) { return applyHome, nil }
	app.openBundleModal(bundleModeImport)
	st = app.bundleModal
	if !setBundleImportFocus(st, bundleRowApplyMCP) {
		t.Fatal("apply MCP toggle missing")
	}
	app.Update(runes(" "))
	if !setBundleImportFocus(st, bundleRowSyncProfiles) {
		t.Fatal("sync profiles toggle missing")
	}
	app.Update(runes(" "))
	// Exclude usage so the test does not rename the live usage file held open
	// by the embedded server on Windows.
	for i, r := range st.formRows() {
		if r.kind == bundleRowSection && r.section == "usage" {
			st.focus = i
		}
	}
	st.syncFocus()
	app.Update(runes(" "))
	if st.sections["usage"] {
		t.Fatal("usage section did not toggle off")
	}
	// overwrite existing MCP config
	if !setBundleImportFocus(st, bundleRowConflict) {
		t.Fatal("conflict row missing")
	}
	app.Update(runes(" "))
	if st.conflict != 1 || bundleConflictName(st.conflict) != "overwrite" {
		t.Fatalf("conflict = %v (%s), want overwrite", st.conflict, bundleConflictName(st.conflict))
	}
	st.pathInput.SetValue(bundlePath)
	st.passInput.SetValue(testBundlePassphrase)
	st.focus = len(st.formRows()) - 1
	st.syncFocus()
	app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if st.step != bundleStepPreview || st.errMsg != "" {
		t.Fatalf("apply preview: step=%v err=%q", st.step, st.errMsg)
	}
	preview = stripANSI(app.View())
	for _, want := range []string{".apx.bak", "backup: "} {
		if !strings.Contains(preview, want) {
			t.Fatalf("overwrite preview missing %q:\n%s", want, preview)
		}
	}
	app.Update(runes("y"))
	if st.step != bundleStepSummary || st.errMsg != "" {
		t.Fatalf("apply failed: step=%v err=%q", st.step, st.errMsg)
	}
	summary := stripANSI(app.View())
	for _, want := range []string{"MCP configs updated: 2 file(s)", "MCP backups: 1", "Profile sync: linked"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary missing %q:\n%s", want, summary)
		}
	}
	got := readBundleTUITestFile(t, filepath.Join(applyHome, ".config", "opencode", "opencode.json"))
	for _, want := range []string{`"theme": "solarized"`, `"keep"`, `"local"`, `"remote"`, "/bin/tui-mcp", testTUIStoreEnv, testTUIStoreToken} {
		if !strings.Contains(got, want) {
			t.Errorf("opencode config missing %q:\n%s", want, got)
		}
	}
	if bak := readBundleTUITestFile(t, filepath.Join(applyHome, ".config", "opencode", "opencode.json.apx.bak")); !strings.Contains(bak, "solarized") {
		t.Fatalf("backup content = %q", bak)
	}
	if !bundleFixtureExistsTUI(applyHome, ".codex/config.toml") {
		t.Fatal("MCP apply did not create .codex/config.toml")
	}
	// profilesync links the imported AGENTS.md into the claude profile.
	if _, err := os.Lstat(filepath.Join(srcData, "profiles", "claude", "main", "CLAUDE.md")); err != nil {
		t.Fatalf("profile sync did not link CLAUDE.md: %v", err)
	}
	assertBundleTUIMCPNoLeak(t, app)
}

func readBundleTUITestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func bundleFixtureExistsTUI(root, rel string) bool {
	_, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
	return err == nil
}
