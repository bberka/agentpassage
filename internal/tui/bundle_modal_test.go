package tui

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

const (
	testBundlePassphrase = "correct-horse-battery-staple-bundle-passphrase"
	testBundleSecret     = "sk-bundle-secret-value-never-printed"
)

func writeBundleTUITestFile(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeBundleTUISourceFixture(t *testing.T, home, data string) {
	t.Helper()
	writeBundleTUITestFile(t, home, ".agents/AGENTS.md", "# shared rules\n")
	writeBundleTUITestFile(t, home, ".claude/CLAUDE.md", "# claude rules\n")
	writeBundleTUITestFile(t, home, ".codex/skills/beta/SKILL.md", "beta skill\n")
	writeBundleTUITestFile(t, home, ".codex/config.toml", "[mcp_servers.demo]\ncommand = \"echo\"\n")
	writeBundleTUITestFile(t, data, "tools.json", `{"enabled":["demo"]}`)
	writeBundleTUITestFile(t, data, "config.toml", `[server]
port = 8787

[[accounts]]
id = "deepseek-main"
name = "main"
kind = "api_key"
backend = "deepseek"
enabled = true
default_cwd = "/source/machine/project"

[[accounts]]
id = "claude-main"
name = "main"
kind = "acp"
backend = "claude"
enabled = true
models = ["claude-sonnet-4-6"]
`)
	writeBundleTUITestFile(t, data, "profiles/claude/main/.credentials.json", `{"token":"claude-file-login"}`)
	writeBundleTUITestFile(t, data, "sessions/s1.json", `{"id":"s1"}`)
	writeBundleTUITestFile(t, data, "usage.jsonl", `{"model":"deepseek-chat"}`+"\n")
	writeBundleTUITestFile(t, data, "limits.json", `{"limits":{}}`)
}

func typeBundleText(t *testing.T, app *App, s string) {
	t.Helper()
	for _, r := range s {
		app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
}

func assertBundleNoSecretLeak(t *testing.T, app *App, extra ...string) {
	t.Helper()
	text := stripANSI(app.View()) + "\n" + app.statusMsg
	for _, s := range extra {
		text += "\n" + s
	}
	if strings.Contains(text, testBundlePassphrase) {
		t.Fatalf("passphrase leaked into view/status:\n%s", text)
	}
	if strings.Contains(text, testBundleSecret) {
		t.Fatalf("secret value leaked into view/status:\n%s", text)
	}
}

func TestBundleModalExportTogglesAndPassphraseMasking(t *testing.T) {
	app := newRenderApp(t)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	home := t.TempDir()
	data := app.srv.DataDir()
	writeBundleTUISourceFixture(t, home, data)
	origHome := bundleHomeDir
	bundleHomeDir = func() (string, error) { return home, nil }
	t.Cleanup(func() { bundleHomeDir = origHome })

	app.Update(runes("7"))
	pickBundleModalFromMaintenance(t, app, "Export encrypted bundle")
	if app.modal != modalBundle || app.bundleModal == nil || app.bundleModal.mode != bundleModeExport {
		t.Fatalf("export modal not opened: modal=%v state=%+v", app.modal, app.bundleModal)
	}
	st := app.bundleModal
	if st.sections["logins"] || st.fullProfile {
		t.Fatal("default export must keep logins off and full profile off")
	}
	view := stripANSI(app.View())
	if strings.Contains(view, "logins included") {
		t.Fatalf("default export showed logins warning:\n%s", view)
	}

	// Move to the logins row (path, docs, skills, mcp, config, secrets, logins).
	for range 6 {
		app.Update(tea.KeyMsg{Type: tea.KeyTab})
	}
	if st.focusedRow().kind != bundleRowSection || st.focusedRow().section != "logins" {
		t.Fatalf("focused row = %+v, want logins", st.focusedRow())
	}
	app.Update(runes(" "))
	if !st.sections["logins"] {
		t.Fatal("space did not toggle logins on")
	}
	view = stripANSI(app.View())
	if !strings.Contains(view, "Warning: logins included") || !strings.Contains(view, "tab field") {
		t.Fatalf("logins warning or footer hints missing:\n%s", view)
	}
	app.Update(runes(" "))
	if st.sections["logins"] {
		t.Fatal("space did not toggle logins off")
	}

	// Full profile implies logins and shows the warning too.
	for range 3 {
		app.Update(tea.KeyMsg{Type: tea.KeyTab})
	}
	if st.focusedRow().kind != bundleRowFullProfile {
		t.Fatalf("focused row = %+v, want full profile", st.focusedRow())
	}
	app.Update(runes(" "))
	if !st.fullProfile {
		t.Fatal("space did not toggle full profile on")
	}
	if got := bundleExportSections(st.sections, st.fullProfile); !strings.Contains(strings.Join(got, ","), "logins") {
		t.Fatalf("full profile sections = %v, want logins included", got)
	}
	view = stripANSI(app.View())
	if !strings.Contains(view, "Warning: logins included") {
		t.Fatalf("full profile warning missing:\n%s", view)
	}

	// Typing a passphrase shows bullets, never the characters.
	app.Update(tea.KeyMsg{Type: tea.KeyTab}) // passphrase
	if st.focusedRow().kind != bundleRowPassphrase {
		t.Fatalf("focused row = %+v, want passphrase", st.focusedRow())
	}
	typeBundleText(t, app, testBundlePassphrase)
	view = stripANSI(app.View())
	if strings.Contains(view, testBundlePassphrase) {
		t.Fatal("passphrase rendered in the modal view")
	}
	if !strings.Contains(view, "•") {
		t.Fatalf("passphrase was not masked with bullets:\n%s", view)
	}

	// Mismatched confirmation is rejected without writing anything.
	outPath := filepath.Join(t.TempDir(), "mismatch.apxbundle")
	st.pathInput.SetValue(outPath)
	for range 40 {
		app.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	}
	typeBundleText(t, app, "pass-one")
	app.Update(tea.KeyMsg{Type: tea.KeyTab}) // confirm
	typeBundleText(t, app, "pass-two")
	app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if st.errMsg != "Passphrases do not match." {
		t.Fatalf("mismatch errMsg = %q", st.errMsg)
	}
	if _, err := os.Stat(outPath); err == nil {
		t.Fatal("mismatch should not write a bundle")
	}

	// Esc leaves the modal and clears the passphrase fields. It returns to the
	// menu this form was opened from.
	app.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if app.bundleModal != nil || (app.modal != modalNone && app.modal != modalMenu) {
		t.Fatalf("esc left modal=%v state=%v", app.modal, app.bundleModal)
	}
	if st.passInput.Value() != "" || st.confirmInput.Value() != "" {
		t.Fatal("passphrase inputs were not cleared on cancel")
	}
}

func TestBundleModalExportInspectImportFlow(t *testing.T) {
	app := newRenderApp(t)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	home := t.TempDir()
	data := app.srv.DataDir()
	writeBundleTUISourceFixture(t, home, data)
	if err := app.srv.Secrets().Set("deepseek-main", testBundleSecret); err != nil {
		t.Fatal(err)
	}
	origHome := bundleHomeDir
	bundleHomeDir = func() (string, error) { return home, nil }
	t.Cleanup(func() { bundleHomeDir = origHome })

	bundlePath := filepath.Join(t.TempDir(), "transfer.apxbundle")

	// Export through the TUI.
	app.openBundleModal(bundleModeExport)
	st := app.bundleModal
	st.pathInput.SetValue(bundlePath)
	st.passInput.SetValue(testBundlePassphrase)
	st.confirmInput.SetValue(testBundlePassphrase)
	// Focus the last row (confirm) and press enter to export.
	st.focus = len(st.formRows()) - 1
	st.syncFocus()
	assertBundleNoSecretLeak(t, app)
	app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if st.step != bundleStepSummary || st.summaryTitle != "Bundle Export Complete" {
		t.Fatalf("export did not finish: step=%v title=%q err=%q", st.step, st.summaryTitle, st.errMsg)
	}
	if st.errMsg != "" {
		t.Fatalf("export error: %s", st.errMsg)
	}
	if _, err := os.Stat(bundlePath); err != nil {
		t.Fatalf("bundle not written: %v", err)
	}
	if st.passInput.Value() != "" || st.confirmInput.Value() != "" {
		t.Fatal("passphrase inputs were not cleared after export")
	}
	summary := stripANSI(app.View())
	for _, want := range []string{"Bundle Export Complete", "Exported encrypted bundle to", "Sections:", "Files:", "Symlinks:"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("export summary missing %q:\n%s", want, summary)
		}
	}
	if strings.Contains(summary, "Warning: logins are included") {
		t.Fatalf("default export summary warned about logins:\n%s", summary)
	}
	assertBundleNoSecretLeak(t, app)
	// Inactive summary footer only offers scroll and close.
	if !strings.Contains(stripANSI(app.renderFooter()), "j/k scroll") || !strings.Contains(stripANSI(app.renderFooter()), "esc close") {
		t.Fatalf("summary footer hints missing:\n%s", stripANSI(app.renderFooter()))
	}
	app.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if app.modal != modalNone || app.bundleModal != nil {
		t.Fatalf("export summary esc left modal=%v", app.modal)
	}

	// Inspect: wrong passphrase is rejected and clears fields.
	app.openBundleModal(bundleModeInspect)
	st = app.bundleModal
	st.pathInput.SetValue(bundlePath)
	st.passInput.SetValue("wrong-passphrase")
	st.focus = len(st.formRows()) - 1
	st.syncFocus()
	app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if st.step != bundleStepForm || st.errMsg != "Wrong passphrase." {
		t.Fatalf("wrong passphrase result: step=%v err=%q", st.step, st.errMsg)
	}
	if st.passInput.Value() != "" {
		t.Fatal("wrong passphrase was not cleared")
	}

	st.passInput.SetValue(testBundlePassphrase)
	app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if st.step != bundleStepSummary || st.errMsg != "" {
		t.Fatalf("inspect failed: step=%v err=%q", st.step, st.errMsg)
	}
	if st.passInput.Value() != "" {
		t.Fatal("inspect did not clear passphrase after reading")
	}
	summary = stripANSI(app.View())
	for _, want := range []string{
		"Bundle Inspect",
		"Schema version: 1",
		"Source: ",
		"Sections: docs, skills, mcp, config, secrets, sessions, usage",
		"Machine path warnings: 1",
		"default_cwd (deepseek-main): /source/machine/project",
		"Accounts needing re-login:",
		"claude-main (claude, file_login)",
		"Manual follow-up:",
		"MCP entries require manual follow-up",
	} {
		if !strings.Contains(summary, want) {
			t.Fatalf("inspect view missing %q:\n%s", want, summary)
		}
	}
	assertBundleNoSecretLeak(t, app)
	app.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// Import: delete two destinations so the preview has both creates and skips.
	if err := os.Remove(filepath.Join(home, ".agents", "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	app.openBundleModal(bundleModeImport)
	st = app.bundleModal
	st.pathInput.SetValue(bundlePath)
	st.passInput.SetValue(testBundlePassphrase)
	// Cycle conflict selector: skip -> overwrite -> fail.
	for range 2 {
		st.focus = -1
		for i, r := range st.formRows() {
			if r.kind == bundleRowConflict {
				st.focus = i
			}
		}
		st.syncFocus()
		app.Update(runes(" "))
	}
	if bundleConflictName(st.conflict) != "fail" {
		t.Fatalf("conflict mode = %v (%s), want fail", st.conflict, bundleConflictName(st.conflict))
	}
	// Exclude usage so the test does not overwrite the live usage file held open
	// by the embedded server (Windows denies the rename).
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
	// Return focus to the last row and preview.
	st.focus = len(st.formRows()) - 1
	st.syncFocus()
	app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if st.step != bundleStepPreview || st.errMsg != "" {
		t.Fatalf("import preview failed: step=%v err=%q", st.step, st.errMsg)
	}
	if st.passInput.Value() != "" {
		t.Fatal("preview did not clear passphrase")
	}
	preview := stripANSI(app.View())
	for _, want := range []string{
		"Bundle Import Preview",
		"Creates: ",
		"Overwrites: ",
		"Skips: ",
		"Conflicts: ",
		"Secrets to re-seal: 1 (deepseek-main)",
		"Machine path warnings: 1",
		"Accounts needing re-login:",
		"Manual MCP notes:",
	} {
		if !strings.Contains(preview, want) {
			t.Fatalf("import preview missing %q:\n%s", want, preview)
		}
	}
	for _, want := range []string{"j/k scroll", "y apply", "n cancel", "esc edit"} {
		if !strings.Contains(stripANSI(app.renderFooter()), want) {
			t.Fatalf("preview footer missing %q: %s", want, stripANSI(app.renderFooter()))
		}
	}
	assertBundleNoSecretLeak(t, app)

	// Fail mode refuses to apply conflicts.
	_, _ = app.applyBundleImport()
	if st.errMsg == "" || !strings.Contains(st.errMsg, "conflict") {
		t.Fatalf("fail mode errMsg = %q, want conflict refusal", st.errMsg)
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "AGENTS.md")); err == nil {
		t.Fatal("fail mode wrote a file despite conflicts")
	}

	// Esc returns to the form with the passphrase cleared; switch to overwrite.
	app.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if st.step != bundleStepForm || st.errMsg != "" {
		t.Fatalf("preview esc: step=%v err=%q", st.step, st.errMsg)
	}
	for i, r := range st.formRows() {
		if r.kind == bundleRowConflict {
			st.focus = i
		}
	}
	st.syncFocus()
	app.Update(tea.KeyMsg{Type: tea.KeyLeft})
	if st.conflict != 1 || bundleConflictName(st.conflict) != "overwrite" {
		t.Fatalf("left arrow conflict = %v (%s), want overwrite", st.conflict, bundleConflictName(st.conflict))
	}
	st.passInput.SetValue(testBundlePassphrase)
	st.focus = len(st.formRows()) - 1
	st.syncFocus()
	app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if st.step != bundleStepPreview || st.errMsg != "" {
		t.Fatalf("overwrite preview failed: step=%v err=%q", st.step, st.errMsg)
	}
	if !strings.Contains(stripANSI(app.View()), "Overwrites: ") {
		t.Fatal("overwrite preview missing overwrite count")
	}
	app.Update(runes("y"))
	if st.step != bundleStepSummary || st.summaryTitle != "Bundle Import Complete" || st.errMsg != "" {
		t.Fatalf("import apply failed: step=%v title=%q err=%q", st.step, st.summaryTitle, st.errMsg)
	}
	summary = stripANSI(app.View())
	for _, want := range []string{"Bundle Import Complete", "Import complete.", "Applied:", "Secrets re-sealed: 1", "Backups:", "Restart apx"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("import result missing %q:\n%s", want, summary)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "AGENTS.md")); err != nil {
		t.Fatalf("import did not recreate AGENTS.md: %v", err)
	}
	got, err := app.srv.Secrets().Get("deepseek-main")
	if err != nil || got != testBundleSecret {
		t.Fatalf("imported secret = %q, %v", got, err)
	}
	assertBundleNoSecretLeak(t, app)
	if st.passInput.Value() != "" || st.confirmInput.Value() != "" {
		t.Fatal("passphrases not cleared after import")
	}
	app.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if app.modal != modalNone || app.bundleModal != nil {
		t.Fatalf("import summary esc left modal=%v", app.modal)
	}
}

func TestBundleImportPreviewCancelLeavesFilesUnchanged(t *testing.T) {
	app := newRenderApp(t)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	home := t.TempDir()
	data := app.srv.DataDir()
	writeBundleTUISourceFixture(t, home, data)
	if err := app.srv.Secrets().Set("deepseek-main", testBundleSecret); err != nil {
		t.Fatal(err)
	}
	origHome := bundleHomeDir
	bundleHomeDir = func() (string, error) { return home, nil }
	t.Cleanup(func() { bundleHomeDir = origHome })

	bundlePath := filepath.Join(t.TempDir(), "cancel.apxbundle")
	app.openBundleModal(bundleModeExport)
	st := app.bundleModal
	st.pathInput.SetValue(bundlePath)
	st.passInput.SetValue(testBundlePassphrase)
	st.confirmInput.SetValue(testBundlePassphrase)
	st.focus = len(st.formRows()) - 1
	st.syncFocus()
	app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if st.errMsg != "" {
		t.Fatalf("export failed: %s", st.errMsg)
	}
	app.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// Import into a clean home without writing anything: cancel on preview.
	targetHome := t.TempDir()
	bundleHomeDir = func() (string, error) { return targetHome, nil }
	app.openBundleModal(bundleModeImport)
	st = app.bundleModal
	st.pathInput.SetValue(bundlePath)
	st.passInput.SetValue(testBundlePassphrase)
	st.focus = len(st.formRows()) - 1
	st.syncFocus()
	app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if st.step != bundleStepPreview {
		t.Fatalf("preview step = %v, err = %q", st.step, st.errMsg)
	}
	if _, err := os.Stat(filepath.Join(targetHome, ".agents", "AGENTS.md")); err == nil {
		t.Fatal("preview wrote files before confirmation")
	}
	app.Update(runes("n"))
	if app.modal != modalNone || app.bundleModal != nil {
		t.Fatalf("cancel left modal=%v state=%v", app.modal, app.bundleModal)
	}
	if _, err := os.Stat(filepath.Join(targetHome, ".agents", "AGENTS.md")); err == nil {
		t.Fatal("cancel wrote files")
	}
	if !strings.Contains(app.statusMsg, "cancelled") {
		t.Fatalf("cancel status = %q", app.statusMsg)
	}
}

func pickBundleModalFromMaintenance(t *testing.T, app *App, label string) {
	t.Helper()
	// Settings -> Maintenance -> Backup & transfer -> label.
	app.openMenu("Maintenance", app.maintenanceMenu)
	pickMenuItem(t, app, "Backup & transfer")
	pickMenuItem(t, app, label)
}

func TestBundleModalFitsTerminalAtEveryStep(t *testing.T) {
	app := newRenderApp(t)
	home := t.TempDir()
	data := app.srv.DataDir()
	writeBundleTUISourceFixture(t, home, data)
	origHome := bundleHomeDir
	bundleHomeDir = func() (string, error) { return home, nil }
	t.Cleanup(func() { bundleHomeDir = origHome })
	bundlePath := filepath.Join(t.TempDir(), "fit.apxbundle")
	app.bundleModal = nil

	for _, sz := range renderSizes {
		app.Update(tea.WindowSizeMsg{Width: sz.width, Height: sz.height})
		app.openBundleModal(bundleModeExport)
		st := app.bundleModal
		st.pathInput.SetValue(bundlePath)
		st.passInput.SetValue(testBundlePassphrase)
		st.confirmInput.SetValue(testBundlePassphrase)
		st.focus = len(st.formRows()) - 1
		st.syncFocus()
		assertFits(t, stripANSI(app.View()), sz)
		app.Update(tea.KeyMsg{Type: tea.KeyEnter})
		if st.step != bundleStepSummary || st.errMsg != "" {
			t.Fatalf("%dx%d export: step=%v err=%q", sz.width, sz.height, st.step, st.errMsg)
		}
		assertFits(t, stripANSI(app.View()), sz)
		app.Update(tea.KeyMsg{Type: tea.KeyEsc})

		app.openBundleModal(bundleModeInspect)
		st = app.bundleModal
		st.pathInput.SetValue(bundlePath)
		st.passInput.SetValue(testBundlePassphrase)
		st.focus = len(st.formRows()) - 1
		st.syncFocus()
		assertFits(t, stripANSI(app.View()), sz)
		app.Update(tea.KeyMsg{Type: tea.KeyEnter})
		assertFits(t, stripANSI(app.View()), sz)
		app.Update(tea.KeyMsg{Type: tea.KeyEsc})

		app.openBundleModal(bundleModeImport)
		st = app.bundleModal
		st.pathInput.SetValue(bundlePath)
		st.passInput.SetValue(testBundlePassphrase)
		st.focus = len(st.formRows()) - 1
		st.syncFocus()
		assertFits(t, stripANSI(app.View()), sz)
		app.Update(tea.KeyMsg{Type: tea.KeyEnter})
		if st.step != bundleStepPreview {
			t.Fatalf("%dx%d import preview: step=%v err=%q", sz.width, sz.height, st.step, st.errMsg)
		}
		assertFits(t, stripANSI(app.View()), sz)
		app.Update(tea.KeyMsg{Type: tea.KeyEsc})
		app.Update(tea.KeyMsg{Type: tea.KeyEsc})

		app.openBundleModal(bundleModePull)
		st = app.bundleModal
		st.urlInput.SetValue("https://host.tailnet.ts.net")
		st.focus = len(st.formRows()) - 1
		st.syncFocus()
		assertFits(t, stripANSI(app.View()), sz)
		if errMsg := st.errMsg; errMsg != "" {
			t.Fatalf("%dx%d pull form err=%q", sz.width, sz.height, errMsg)
		}
		app.Update(tea.KeyMsg{Type: tea.KeyEsc})
	}
}

func startBundlePullSourceAPX(t *testing.T, home string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	store := secrets.NewFileOnly(dir)
	if err := store.Set("deepseek-main", testBundleSecret); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Server.LocalKey = "bundle-admin-key"
	cfg.Server.APIKeys = []config.ClientKey{
		{ID: "laptop", Name: "laptop", Key: "bundle-client-key", Role: config.KeyRoleClient},
	}
	cfg.Accounts = []config.AccountConfig{
		{ID: "deepseek-main", Name: "main", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, Models: []string{"deepseek-chat"}},
		{ID: "claude-main", Name: "main", Kind: config.KindACP, Backend: "claude", Enabled: true, Models: []string{"claude-sonnet-4-6"}},
	}
	cfg.Normalize()
	writeBundleTUISourceFixture(t, home, dir)
	writeBundleTUIMCPFixture(t, home, dir)
	writeBundleTUITestFile(t, dir, "profiles/claude/main/.credentials.json", `{"token":"claude-file-login"}`)
	origHome := gateway.BundleExportHomeDir
	gateway.BundleExportHomeDir = func() (string, error) { return home, nil }
	t.Cleanup(func() { gateway.BundleExportHomeDir = origHome })
	reg, _ := descriptors.LoadRegistry(dir)
	srv := gateway.New(dir, cfg, store, reg, logbuf.New(64, "", nil))
	t.Cleanup(func() { _ = srv.Usage().Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts.URL, "bundle-admin-key"
}

func TestBundleModalPullFlowMaskingSecretsAndMenuWiring(t *testing.T) {
	app := newRenderApp(t)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	srcHome := t.TempDir()
	srcURL, adminKey := startBundlePullSourceAPX(t, srcHome)
	targetHome := t.TempDir()
	origHome := bundleHomeDir
	bundleHomeDir = func() (string, error) { return targetHome, nil }
	t.Cleanup(func() { bundleHomeDir = origHome })

	app.Update(runes("7"))
	app.settingCursor = settingMaintenance
	app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	pickMenuItem(t, app, "Backup & transfer")
	if !menuHasLabel(app, "Pull encrypted bundle") {
		t.Fatalf("Backup & transfer menu missing Pull encrypted bundle: %v", menuLabels(app))
	}
	pickMenuItem(t, app, "Pull encrypted bundle")
	if app.modal != modalBundle || app.bundleModal == nil || app.bundleModal.mode != bundleModePull {
		t.Fatalf("pull modal not opened: modal=%v state=%+v", app.modal, app.bundleModal)
	}
	st := app.bundleModal
	if st.sections["logins"] || st.fullProfile || st.applyMCP || st.syncProfiles {
		t.Fatal("pull defaults must keep logins, full profile, MCP apply and profile sync off")
	}
	if st.keyInput.EchoMode != textinput.EchoPassword || st.passInput.EchoMode != textinput.EchoPassword {
		t.Fatal("admin key and passphrase inputs must be masked")
	}

	// Reject a plain remote HTTP URL before sending the admin key or passphrase.
	st.urlInput.SetValue("http://192.168.1.9:8787")
	st.keyInput.SetValue(adminKey)
	st.passInput.SetValue(testBundlePassphrase)
	st.focus = len(st.formRows()) - 1
	st.syncFocus()
	app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if st.errMsg == "" || !strings.Contains(st.errMsg, "https://") {
		t.Fatalf("expected https error, got %q", st.errMsg)
	}
	assertBundleNoSecretLeak(t, app, adminKey)

	// A failed pull (bad admin key) clears both the admin key and passphrase.
	st.urlInput.SetValue(srcURL)
	st.keyInput.SetValue("wrong-admin-key")
	st.passInput.SetValue(testBundlePassphrase)
	st.pathInput.SetValue("")
	st.focus = len(st.formRows()) - 1
	st.syncFocus()
	_, cmd := app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected pull command for bad key")
	}
	_, _ = app.Update(cmd())
	if st.errMsg == "" || st.loading {
		t.Fatalf("bad key pull: err=%q loading=%v", st.errMsg, st.loading)
	}
	if st.keyInput.Value() != "" || st.passInput.Value() != "" {
		t.Fatal("secrets not cleared after failed pull")
	}
	assertBundleNoSecretLeak(t, app, adminKey, "wrong-admin-key")

	// Pull to disk and inspect the preview; cancel without writing files.
	outPath := filepath.Join(t.TempDir(), "pulled.apxbundle")
	st.pathInput.SetValue(outPath)
	st.urlInput.SetValue(srcURL)
	st.keyInput.SetValue(adminKey)
	st.passInput.SetValue(testBundlePassphrase)
	st.focus = len(st.formRows()) - 1
	st.syncFocus()
	view := stripANSI(app.View())
	for _, want := range []string{"Bundle Pull", "Admin keys can run ACP/CLI agents on the host"} {
		if !strings.Contains(view, want) {
			t.Fatalf("pull form missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, adminKey) || strings.Contains(view, testBundlePassphrase) {
		t.Fatalf("admin key or passphrase rendered in plaintext:\n%s", view)
	}
	_, cmd = app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected pull command")
	}
	_, _ = app.Update(cmd())
	if st.loading || st.step != bundleStepPreview || st.errMsg != "" {
		t.Fatalf("pull preview failed: loading=%v step=%v err=%q", st.loading, st.step, st.errMsg)
	}
	if st.keyInput.Value() != "" || st.passInput.Value() != "" {
		t.Fatal("secrets not cleared after pull")
	}
	if _, err := os.Stat(outPath); err != nil {
		t.Fatalf("pulled bundle not saved: %v", err)
	}
	assertBundleNoSecretLeak(t, app, adminKey)
	preview := stripANSI(app.View())
	for _, want := range []string{"Saved encrypted bundle to ", "Bundle: ", "Sections:", "MCP config apply: off", "Profile sync after import: off"} {
		if !strings.Contains(preview, want) {
			t.Fatalf("pull preview missing %q:\n%s", want, preview)
		}
	}
	app.Update(runes("n"))
	if app.bundleModal != nil || (app.modal != modalNone && app.modal != modalMenu) {
		t.Fatalf("cancel left modal=%v state=%v", app.modal, app.bundleModal)
	}
	if _, err := os.Stat(filepath.Join(targetHome, ".agents", "AGENTS.md")); err == nil {
		t.Fatal("cancel wrote imported files")
	}

	// Pull with MCP apply, profile sync, overwrite conflict and confirm.
	app.openBundleModal(bundleModePull)
	st = app.bundleModal
	for i, r := range st.formRows() {
		switch {
		case r.kind == bundleRowConflict:
			st.focus = i
		}
	}
	st.syncFocus()
	app.Update(runes(" ")) // cycle conflict mode skip -> overwrite
	if bundleConflictName(st.conflict) != "overwrite" {
		t.Fatalf("conflict = %s, want overwrite", bundleConflictName(st.conflict))
	}
	if !setBundleImportFocus(st, bundleRowApplyMCP) {
		t.Fatal("apply MCP toggle missing")
	}
	app.Update(runes(" "))
	if !setBundleImportFocus(st, bundleRowSyncProfiles) {
		t.Fatal("sync profiles toggle missing")
	}
	app.Update(runes(" "))
	// Exclude usage so the test does not rename the live usage file open on Windows.
	for i, r := range st.formRows() {
		if r.kind == bundleRowSection && r.section == "usage" {
			st.focus = i
		}
	}
	st.syncFocus()
	app.Update(runes(" "))
	st.urlInput.SetValue(srcURL)
	st.keyInput.SetValue(adminKey)
	st.passInput.SetValue(testBundlePassphrase)
	st.pathInput.SetValue("")
	st.focus = len(st.formRows()) - 1
	st.syncFocus()
	_, cmd = app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected pull+import command")
	}
	_, _ = app.Update(cmd())
	if st.step != bundleStepPreview || st.errMsg != "" {
		t.Fatalf("pull+import preview failed: step=%v err=%q", st.step, st.errMsg)
	}
	preview = stripANSI(app.View())
	for _, want := range []string{"MCP config apply: on", "servers: add: local, remote", "Profile sync after import: on"} {
		if !strings.Contains(preview, want) {
			t.Fatalf("pull+import preview missing %q:\n%s", want, preview)
		}
	}
	assertBundleNoSecretLeak(t, app, adminKey)
	if bundleFixtureExistsTUI(targetHome, ".config/opencode/opencode.json") || bundleFixtureExistsTUI(targetHome, ".codex/config.toml") {
		t.Fatal("preview wrote an MCP config")
	}
	app.Update(runes("y"))
	if st.step != bundleStepSummary || st.errMsg != "" {
		t.Fatalf("pull+import apply failed: step=%v err=%q", st.step, st.errMsg)
	}
	summary := stripANSI(app.View())
	for _, want := range []string{"Bundle Import Complete", "Import complete.", "MCP configs updated: 2 file(s)", "Profile sync: linked"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("pull+import summary missing %q:\n%s", want, summary)
		}
	}
	if !bundleFixtureExistsTUI(targetHome, ".config/opencode/opencode.json") || !bundleFixtureExistsTUI(targetHome, ".codex/config.toml") {
		t.Fatal("pull+import did not write MCP configs")
	}
	if got, err := app.srv.Secrets().Get("deepseek-main"); err != nil || got != testBundleSecret {
		t.Fatalf("pulled secret = %q, %v", got, err)
	}
	assertBundleNoSecretLeak(t, app, adminKey)
	if st.keyInput.Value() != "" || st.passInput.Value() != "" {
		t.Fatal("secrets not cleared after apply")
	}
}

func TestBundleModalFromBackupTransferMenuAndCancelClears(t *testing.T) {
	app := newRenderApp(t)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	app.Update(runes("7"))
	app.settingCursor = settingMaintenance
	app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if app.modal != modalMenu {
		t.Fatalf("settings maintenance menu did not open: modal=%v", app.modal)
	}
	pickMenuItem(t, app, "Backup & transfer")
	for _, label := range []string{"Export encrypted bundle", "Inspect encrypted bundle", "Import encrypted bundle"} {
		if !menuHasLabel(app, label) {
			t.Fatalf("Backup & transfer menu missing %q: %v", label, menuLabels(app))
		}
	}
	pickMenuItem(t, app, "Inspect encrypted bundle")
	if app.modal != modalBundle || app.bundleModal == nil || app.bundleModal.mode != bundleModeInspect {
		t.Fatalf("inspect modal not opened from menu: modal=%v", app.modal)
	}
	st := app.bundleModal
	st.passInput.SetValue(testBundlePassphrase)
	app.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if app.modal != modalMenu || app.bundleModal != nil {
		t.Fatalf("cancel should return to menu: modal=%v state=%v", app.modal, app.bundleModal)
	}
	if st.passInput.Value() != "" {
		t.Fatal("cancel did not clear passphrase")
	}
	if strings.Contains(stripANSI(app.View()), testBundlePassphrase) {
		t.Fatal("passphrase leaked after cancel")
	}
}

func menuHasLabel(app *App, label string) bool {
	if app.menu == nil {
		return false
	}
	for _, it := range app.menu.items {
		if it.label == label {
			return true
		}
	}
	return false
}
