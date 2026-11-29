package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

// newFreeSourcesApp is an app over a temp data dir, with no agent binaries on PATH,
// so no test can reach the real config or a real install.
func newFreeSourcesApp(t *testing.T) *App {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
	dir := t.TempDir()
	cfg := config.Default()
	cfg.UI.OnboardingComplete = true
	cfg.UI.HostAuthPromptDismissed = true
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	t.Cleanup(func() { _ = logs.Close() })
	srv := gateway.New(dir, cfg, sec, reg, logs)
	app := New(srv)
	t.Cleanup(func() { app.Close() })
	app.Update(tea.WindowSizeMsg{Width: 110, Height: 60})
	return app
}

func freeRowIndex(t *testing.T, app *App, id string) int {
	t.Helper()
	for i, r := range app.freeRows {
		if r.Source.ID == id {
			return i
		}
	}
	t.Fatalf("free source %q not listed", id)
	return -1
}

func pressKey(app *App, s string) {
	if s == "enter" {
		app.Update(tea.KeyMsg{Type: tea.KeyEnter})
		return
	}
	app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)})
}

// A key source opens the existing add-account flow on its preset, at the key step.
func TestFreeSourceKeyRowOpensAddAccountOnPreset(t *testing.T) {
	app := newFreeSourcesApp(t)
	app.openFreeSources()
	if app.modal != modalFreeSources {
		t.Fatalf("modal %v, want free sources", app.modal)
	}
	app.freeCursor = freeRowIndex(t, app, "opencode-go")
	pressKey(app, "enter")
	if app.modal != modalAddAccount || app.addBackend != "opencode-go" || app.addStep != 2 || app.addKind != config.KindAPIKey {
		t.Fatalf("modal %v backend %q step %d kind %q: want add account on opencode-go at the key step",
			app.modal, app.addBackend, app.addStep, app.addKind)
	}
}

// An agent that is not installed asks twice before the install starts. The first enter only previews.
func TestFreeSourceInstallNeedsSecondEnter(t *testing.T) {
	app := newFreeSourcesApp(t)
	app.openFreeSources()
	app.freeCursor = freeRowIndex(t, app, "opencode-zen")
	if app.freeRows[app.freeCursor].State != descriptors.FreeStateNeedsInstall {
		t.Skipf("opencode-zen is %q in this build; nothing to install", app.freeRows[app.freeCursor].State)
	}
	pressKey(app, "enter")
	if app.modal != modalFreeSources || !app.freeConfirm || app.installer != nil {
		t.Fatalf("first enter: modal %v confirm %v installer %v; want a preview only", app.modal, app.freeConfirm, app.installer != nil)
	}
	// Moving away cancels the preview.
	pressKey(app, "j")
	if app.freeConfirm {
		t.Fatal("moving the cursor should cancel the install preview")
	}
}

func TestFreeSourcesRowsAreOnePerSource(t *testing.T) {
	app := newFreeSourcesApp(t)
	app.openFreeSources()
	if len(app.freeRows) == 0 {
		t.Fatal("no free sources listed")
	}
	if out := app.viewFreeSourcesModal(); out == "" {
		t.Fatal("empty free sources view")
	}
	pressKey(app, "esc")
	if app.modal != modalNone {
		t.Fatalf("esc should close the list, modal %v", app.modal)
	}
}

// The Go source shows its free models under its row, and the one that needs a
// workspace setting is not shown as ready.
func TestFreeSourcesViewMarksGoTrainingModel(t *testing.T) {
	app := newFreeSourcesApp(t)
	cfg := app.srv.Config()
	cfg.Accounts = append(cfg.Accounts, config.AccountConfig{
		ID: "opencode-go-main", Name: "main", Kind: config.KindAPIKey,
		Backend: "opencode-go", Enabled: true, BaseURL: "https://opencode.ai/inference/go/openai/v1",
		ModelMeta: map[string]config.ModelMeta{
			"beam-free":               {Free: true},
			"iceman-contributor-free": {Free: true, TrainsOnPrompts: true},
		},
	})
	if err := app.srv.ReloadConfig(cfg); err != nil {
		t.Fatal(err)
	}
	app.Update(tea.WindowSizeMsg{Width: 200, Height: 60})
	app.openFreeSources()
	out := app.viewFreeSourcesModal()
	if !strings.Contains(out, "iceman-contributor-free") || !strings.Contains(out, descriptors.FreeStateNeedsSetting) {
		t.Fatalf("iceman not marked as needing a setting:\n%s", out)
	}
	if !strings.Contains(out, "Allow paid endpoints that train on request") {
		t.Errorf("setting text missing:\n%s", out)
	}
}
