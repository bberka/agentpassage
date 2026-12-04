package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/service"
)

func TestConfirmRevokeAPIKeyModal(t *testing.T) {
	app := newMenuApp(t, "1", 0)
	cfg := app.srv.Config()
	if _, err := cfg.AddAPIKey("laptop", config.KeyRoleClient, nil); err != nil {
		t.Fatal(err)
	}
	if err := app.srv.ReloadConfig(cfg); err != nil {
		t.Fatal(err)
	}

	app.openKeysModal()
	// Move from primary (0) to "laptop" (1)
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})

	// Pressing 'x' must ask for confirmation, not delete immediately.
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	if app.modal != modalConfirm {
		t.Fatalf("expected modalConfirm after x, got %v", app.modal)
	}
	if app.srv.Config().FindAPIKey("laptop") == nil {
		t.Fatal("API key was deleted before confirmation")
	}

	// Cancelling with 'n' keeps the key and returns to the API keys modal.
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if app.modal != modalAPIKeys {
		t.Fatalf("expected return to modalAPIKeys on cancel, got %v", app.modal)
	}
	if app.srv.Config().FindAPIKey("laptop") == nil {
		t.Fatal("API key was deleted after cancel")
	}

	// Confirming with 'y' deletes the key and returns to the API keys modal.
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	if app.modal != modalConfirm {
		t.Fatalf("expected modalConfirm on second x, got %v", app.modal)
	}
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if app.modal != modalAPIKeys {
		t.Fatalf("expected return to modalAPIKeys on confirm, got %v", app.modal)
	}
	if app.srv.Config().FindAPIKey("laptop") != nil {
		t.Fatal("API key was not deleted after confirmation")
	}
	if !strings.Contains(app.statusMsg, "Revoked API key laptop") {
		t.Errorf("unexpected status: %q", app.statusMsg)
	}
}

func TestConfirmRotateLocalKey(t *testing.T) {
	app := newMenuApp(t, "1", 0)
	oldKey := app.srv.Config().Server.LocalKey

	// Navigate to Settings (screen 7)
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'7'}})

	// Pressing 'g' must open confirmation without rotating yet.
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'g'}})
	if app.modal != modalConfirm {
		t.Fatalf("expected modalConfirm on rotate key, got %v", app.modal)
	}
	if app.srv.Config().Server.LocalKey != oldKey {
		t.Fatal("local key rotated before confirmation")
	}

	// Cancel keeps old key.
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if app.modal != modalNone {
		t.Fatalf("expected modalNone after cancel, got %v", app.modal)
	}
	if app.srv.Config().Server.LocalKey != oldKey {
		t.Fatal("local key rotated after cancel")
	}

	// Confirm rotates key.
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'g'}})
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if app.modal != modalNone {
		t.Fatalf("expected modalNone after confirm, got %v", app.modal)
	}
	if app.srv.Config().Server.LocalKey == oldKey {
		t.Fatal("local key did not rotate after confirmation")
	}
}

func TestConfirmUninstallServiceModal(t *testing.T) {
	testUninstalls = 0
	app := newMenuApp(t, "1", 0)
	app.svcStatus = service.StatusInfo{Installed: true, Running: true, Manager: "systemd"}
	app.modal = modalService

	// Pressing 'u' must ask for confirmation, not uninstall immediately.
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'u'}})
	if app.modal != modalConfirm {
		t.Fatalf("expected modalConfirm after u, got %v", app.modal)
	}
	if testUninstalls != 0 {
		t.Fatalf("service uninstalled before confirmation: %d", testUninstalls)
	}

	// Cancel returns to service modal without uninstalling.
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if app.modal != modalService {
		t.Fatalf("expected return to modalService on cancel, got %v", app.modal)
	}
	if testUninstalls != 0 {
		t.Fatalf("service uninstalled after cancel: %d", testUninstalls)
	}

	// Confirm uninstalls and returns to service modal.
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'u'}})
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if app.modal != modalService {
		t.Fatalf("expected return to modalService on confirm, got %v", app.modal)
	}
	if testUninstalls != 1 {
		t.Fatalf("expected 1 service uninstall after confirmation, got %d", testUninstalls)
	}
}
