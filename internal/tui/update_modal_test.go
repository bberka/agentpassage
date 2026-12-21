package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
	"github.com/bberka/agentpassage/internal/selfupdate"
)

func newUpdateTestApp(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.UI.OnboardingComplete = true
	cfg.UI.HostAuthPromptDismissed = true
	store := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, nil)
	t.Cleanup(func() { _ = logs.Close() })
	srv := gateway.New(dir, cfg, store, reg, logs)
	t.Cleanup(func() { _ = srv.Stop(context.Background()) })
	app := New(srv)
	t.Cleanup(app.Close)
	app.modal = modalNone
	app.width = 100
	app.height = 30
	return app
}

func TestUpdateModalOpenToggleAndRun(t *testing.T) {
	origDiscover := tuiDiscoverUpdateTools
	origSelf := tuiRunSelfUpdate
	origTool := tuiRunToolUpdate
	t.Cleanup(func() {
		tuiDiscoverUpdateTools = origDiscover
		tuiRunSelfUpdate = origSelf
		tuiRunToolUpdate = origTool
	})

	tuiDiscoverUpdateTools = func(reg *descriptors.Registry) []selfupdate.ToolTarget {
		return []selfupdate.ToolTarget{
			{ID: "registry", Name: "ACP Agent Registry", Kind: selfupdate.ToolKindRegistry, Method: "sync official registry.json", IsRegistry: true},
			{ID: "agy", Name: "Google Antigravity CLI", Kind: selfupdate.ToolKindCLI, Method: "agy update", Command: []string{"agy", "update"}},
			{ID: "claude-cli", Name: "Claude Code CLI", Kind: selfupdate.ToolKindCLI, Method: "claude update", Command: []string{"claude", "update"}},
		}
	}

	var ran []string
	tuiRunSelfUpdate = func(ctx context.Context, emit func(string)) error {
		ran = append(ran, "apx")
		emit("apx up to date")
		return nil
	}
	tuiRunToolUpdate = func(ctx context.Context, dataDir string, target selfupdate.ToolTarget, emit func(string)) error {
		ran = append(ran, target.ID)
		if target.ID == "claude-cli" {
			return errors.New("network error")
		}
		emit("updated " + target.ID)
		return nil
	}

	app := newUpdateTestApp(t)

	// Open with 'U' from Dashboard.
	m, _ := app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'U'}})
	app = m.(*App)
	if app.modal != modalUpdate || app.updater == nil {
		t.Fatalf("expected modalUpdate, got %v", app.modal)
	}
	if len(app.updater.rows) != 4 {
		t.Fatalf("rows = %d, want 4", len(app.updater.rows))
	}

	// Uncheck "agy" (row index 2) using j, j, space.
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	if app.updater.rows[2].selected {
		t.Fatal("expected row 2 (agy) to be deselected")
	}

	// Start update with enter and drain async commands.
	_, cmd := app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	for cmd != nil {
		msg := cmd()
		_, cmd = app.Update(msg)
	}

	if app.updater.running || !app.updater.finished {
		t.Fatalf("expected finished state, running=%v finished=%v", app.updater.running, app.updater.finished)
	}
	if strings.Join(ran, ",") != "apx,registry,claude-cli" {
		t.Fatalf("ran = %v, want [apx registry claude-cli]", ran)
	}
	if app.updater.rows[0].status != updateRowDone {
		t.Errorf("apx status = %v, want done", app.updater.rows[0].status)
	}
	if app.updater.rows[2].status != updateRowSkipped {
		t.Errorf("agy status = %v, want skipped", app.updater.rows[2].status)
	}
	if app.updater.rows[3].status != updateRowFailed {
		t.Errorf("claude-cli status = %v, want failed", app.updater.rows[3].status)
	}
	if app.updater.succeeded != 2 || app.updater.failed != 1 {
		t.Fatalf("succeeded=%d failed=%d, want 2/1", app.updater.succeeded, app.updater.failed)
	}

	view := app.View()
	if !strings.Contains(view, "Global Update (apx + CLIs)") {
		t.Errorf("view missing modal title:\n%s", view)
	}
	if !strings.Contains(view, "all/none") || !strings.Contains(view, "rescan") {
		t.Errorf("footer missing update modal key hints:\n%s", view)
	}
}
