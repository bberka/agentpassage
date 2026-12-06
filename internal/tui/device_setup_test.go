package tui

import (
	"net/http/httptest"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

func startTestRemoteAPX(t *testing.T) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	store := secrets.NewFileOnly(dir)
	_ = store.Set("openai-main", "sk-tui-test-secret")
	cfg := config.Default()
	cfg.Server.LocalKey = "tui-admin-key"
	cfg.Server.APIKeys = []config.ClientKey{
		{ID: "laptop", Name: "laptop", Key: "tui-client-key", Role: config.KeyRoleClient},
	}
	cfg.Accounts = []config.AccountConfig{
		{
			ID:           "openai-main",
			Name:         "main",
			Kind:         config.KindAPIKey,
			Backend:      "openai",
			Enabled:      true,
			Models:       []string{"gpt-4o"},
			StartCommand: []string{"llama-server", "--port", "8080"},
		},
		{
			ID:         "claude-main",
			Name:       "main",
			Kind:       config.KindACP,
			Backend:    "claude-acp",
			Enabled:    true,
			DefaultCwd: "/nonexistent/tui/path",
			Models:     []string{"claude-sonnet-4-6"},
		},
	}
	cfg.Normalize()
	reg, _ := descriptors.LoadRegistry(dir)
	srv := gateway.New(dir, cfg, store, reg, logbuf.New(64, "", nil))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts.URL, "tui-admin-key", "tui-client-key"
}

func TestDeviceSetupModalFromWelcomeCopyFlow(t *testing.T) {
	srcURL, adminKey, _ := startTestRemoteAPX(t)

	dir := t.TempDir()
	cfg := config.Default()
	store := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	srv := gateway.New(dir, cfg, store, reg, logbuf.New(64, "", nil))
	app := New(srv)
	app.width = 110
	app.height = 34

	if app.modal != modalWelcome {
		t.Fatalf("expected modalWelcome on fresh install, got %v", app.modal)
	}
	if !strings.Contains(app.View(), "existing apx") {
		t.Fatalf("expected welcome modal to mention existing apx")
	}

	// Press 'e' to open device setup choice.
	_, _ = app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}})
	if app.modal != modalDeviceSetup {
		t.Fatalf("expected modalDeviceSetup after 'e', got %v", app.modal)
	}
	view := app.View()
	if !strings.Contains(view, "Copy the setup and run here") || !strings.Contains(view, "Use the other apx as a remote API") {
		t.Fatalf("expected both setup modes in choice view:\n%s", view)
	}

	// Choose Option 1 (Copy).
	_, _ = app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	if app.deviceSetup.step != dsStepForm || app.deviceSetup.mode != dsModeCopy {
		t.Fatalf("expected copy form step")
	}

	// Reject plain remote HTTP URL before sending key.
	app.deviceSetup.urlInput.SetValue("http://192.168.1.9:8787")
	app.deviceSetup.keyInput.SetValue(adminKey)
	app.deviceSetup.focus = 1
	_, cmd := app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || !strings.Contains(app.deviceSetup.errMsg, "https://") {
		t.Fatalf("expected https error on plain remote HTTP, got err=%q cmd=%v", app.deviceSetup.errMsg, cmd)
	}

	// Connect to loopback test apx.
	app.deviceSetup.urlInput.SetValue(srcURL)
	app.deviceSetup.keyInput.SetValue(adminKey)
	_, cmd = app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatalf("expected async fetch command")
	}
	msg := cmd()
	_, _ = app.Update(msg)
	if app.deviceSetup.step != dsStepPreview {
		t.Fatalf("expected preview step, got %v (err=%q)", app.deviceSetup.step, app.deviceSetup.errMsg)
	}

	preview := app.View()
	if !strings.Contains(preview, "account sharing") {
		t.Errorf("expected subscription warning in preview:\n%s", preview)
	}
	if !strings.Contains(preview, "llama-server") {
		t.Errorf("expected start command preview:\n%s", preview)
	}
	if !strings.Contains(preview, "/nonexistent/tui/path") {
		t.Errorf("expected missing folder path warning:\n%s", preview)
	}

	// All 3 toggles should default to OFF (safe defaults).
	for _, tg := range app.deviceSetup.toggles {
		if tg.on {
			t.Errorf("expected toggle %q to default OFF", tg.label)
		}
	}

	// Toggle API keys ON (index 1: subs=0, apikeys=1, cmds=2) and apply.
	app.deviceSetup.cursor = 1
	_, _ = app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	_, cmd = app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatalf("expected async key-fetch command when API key toggle is on")
	}
	_, _ = app.Update(cmd())

	if app.modal != modalNone {
		t.Fatalf("expected modal closed after apply, got %v (err=%q)", app.modal, app.deviceSetup.errMsg)
	}
	gotCfg := srv.Config()
	if gotCfg.FindAccount("openai-main") == nil || gotCfg.FindAccount("claude-main") == nil {
		t.Fatalf("expected imported accounts in config")
	}
	if gotCfg.FindAccount("claude-main").Enabled {
		t.Fatalf("expected subscription account disabled when toggle left OFF")
	}
	if len(gotCfg.FindAccount("openai-main").StartCommand) != 0 {
		t.Fatalf("expected start command stripped when toggle left OFF")
	}
	if got, err := store.Get("openai-main"); err != nil || got != "sk-tui-test-secret" {
		t.Fatalf("expected API key copied into store, got %q err=%v", got, err)
	}
}

func TestDeviceSetupModalRemoteAPIFlow(t *testing.T) {
	srcURL, _, clientKey := startTestRemoteAPX(t)

	dir := t.TempDir()
	cfg := config.Default()
	store := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	srv := gateway.New(dir, cfg, store, reg, logbuf.New(64, "", nil))
	app := New(srv)
	app.width = 110
	app.height = 34

	app.openDeviceSetup()
	_, _ = app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	app.deviceSetup.urlInput.SetValue(srcURL)
	app.deviceSetup.keyInput.SetValue(clientKey)
	app.deviceSetup.nameInput.SetValue("home-box")
	app.deviceSetup.focus = 2

	_, cmd := app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatalf("expected remote probe command")
	}
	_, _ = app.Update(cmd())

	if app.modal != modalNone {
		t.Fatalf("expected modal closed after remote setup, got %v", app.modal)
	}
	acct := srv.Config().FindAccount("custom-home-box")
	if acct == nil || acct.BaseURL != srcURL+"/v1" || len(acct.Models) == 0 {
		t.Fatalf("unexpected remote account: %+v", acct)
	}
	if got, err := store.Get(acct.ID); err != nil || got != clientKey {
		t.Fatalf("expected remote API key stored, got %q err=%v", got, err)
	}
}
