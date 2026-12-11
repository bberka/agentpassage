package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
	"github.com/bberka/agentpassage/internal/sharing"
)

func TestNewMCPServerIsReviewedOnStart(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	if err := sharing.Save(dir, sharing.Choices{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"mcpServers":{"browse":{"command":"node"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.UI.OnboardingComplete = true
	cfg.UI.HostAuthPromptDismissed = true
	cfg.Accounts = []config.AccountConfig{{ID: "claude-a", Name: "a", Kind: config.KindACP, Backend: "claude", Enabled: true}}
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(20, dir, sec.KnownSecrets)
	defer logs.Close()
	app := New(gateway.New(dir, cfg, sec, reg, logs))
	defer app.Close()
	app.Update(tea.WindowSizeMsg{Width: 80, Height: 24})

	view := app.View()
	if app.modal != modalTools || !strings.Contains(view, "1 new tool to review") || !strings.Contains(view, "[ ] MCP    browse") || !strings.Contains(view, "on/off") {
		t.Fatalf("modal %v:\n%s", app.modal, view)
	}
	app.Update(tea.KeyMsg{Type: tea.KeySpace, Runes: []rune(" ")})
	app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	_, items, err := app.srv.SharedTools("")
	if err != nil || app.modal != modalNone || len(items) != 2 ||
		items[0].Name != "browse" || items[0].State != sharing.On ||
		items[1].Name != "apx" || items[1].State != sharing.Off {
		t.Fatalf("modal %v, items %+v, %v", app.modal, items, err)
	}
}

func TestSharedToolsModalSearchWidthAndReopen(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	if err := sharing.Save(dir, sharing.Choices{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"mcpServers":{"browse":{"command":"node"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Long Codex cached plugin names that previously truncated at 24 characters.
	longPlugins := []struct {
		mkt, name, ver string
	}{
		{"openai-primary-runtime", "documents", "26.1020.11127"},
		{"openai-bundled", "unified-computer-use", "26.1013.40934"},
	}
	for _, p := range longPlugins {
		pdir := filepath.Join(home, ".codex", "plugins", "cache", p.mkt, p.name, p.ver)
		if err := os.MkdirAll(pdir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Default()
	cfg.UI.OnboardingComplete = true
	cfg.UI.HostAuthPromptDismissed = true
	cfg.Accounts = []config.AccountConfig{
		{ID: "claude-a", Name: "a", Kind: config.KindACP, Backend: "claude", Enabled: true},
		{ID: "codex-a", Name: "a", Kind: config.KindACP, Backend: "codex", Enabled: true},
	}
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(20, dir, sec.KnownSecrets)
	defer logs.Close()
	app := New(gateway.New(dir, cfg, sec, reg, logs))
	defer app.Close()

	// Wide terminal: full plugin names must be visible without truncation.
	app.Update(tea.WindowSizeMsg{Width: 160, Height: 50})
	if app.modal != modalTools {
		t.Fatalf("modal = %v, want modalTools", app.modal)
	}
	wideView := stripANSI(app.View())
	for _, want := range []string{
		"documents@openai-primary-runtime",
		"unified-computer-use@openai-bundled",
		"/ search",
	} {
		if !strings.Contains(wideView, want) {
			t.Fatalf("wide view missing %q:\n%s", want, wideView)
		}
	}

	// Filter with '/' for "unified", toggle it on, and save.
	app.Update(runes("/"))
	for _, r := range "unified" {
		app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	app.Update(tea.KeyMsg{Type: tea.KeyEnter}) // exit search input
	filteredView := stripANSI(app.View())
	if !strings.Contains(filteredView, "unified-computer-use@openai-bundled") || strings.Contains(filteredView, "documents@openai-primary-runtime") {
		t.Fatalf("filtered view did not narrow list:\n%s", filteredView)
	}
	app.Update(tea.KeyMsg{Type: tea.KeySpace, Runes: []rune(" ")})
	app.Update(tea.KeyMsg{Type: tea.KeyEnter}) // save all items
	if app.modal != modalNone {
		t.Fatalf("modal after save = %v, want modalNone", app.modal)
	}

	// Verify saved state: only unified-computer-use@openai-bundled is on.
	_, items, err := app.srv.SharedTools("")
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]string{}
	for _, it := range items {
		states[it.Name] = it.State
	}
	if states["unified-computer-use@openai-bundled"] != sharing.On {
		t.Fatalf("unified-computer-use state = %q, want on", states["unified-computer-use@openai-bundled"])
	}
	if states["documents@openai-primary-runtime"] != sharing.Off {
		t.Fatalf("documents state = %q, want off", states["documents@openai-primary-runtime"])
	}

	// Reopen the exact same all-accounts menu later from Dashboard's Enter menu.
	app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	pickMenuItem(t, app, "Shared tools")
	if app.modal != modalTools || app.toolTitle != "all accounts" {
		t.Fatalf("reopened modal = %v title = %q, want modalTools / all accounts", app.modal, app.toolTitle)
	}
	reopenedView := stripANSI(app.View())
	if !strings.Contains(reopenedView, "browse") || !strings.Contains(reopenedView, "unified-computer-use@openai-bundled") {
		t.Fatalf("reopened view missing cross-agent tools:\n%s", reopenedView)
	}

	// Narrow 80x24 terminal: modal must still fit cleanly without overflowing width.
	app.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	narrowView := stripANSI(app.View())
	for line := range strings.SplitSeq(narrowView, "\n") {
		if len([]rune(line)) > 80 {
			t.Fatalf("narrow view line exceeds 80 cols (%d): %q", len([]rune(line)), line)
		}
	}
}
