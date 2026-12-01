package tui

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

// renderLongAccountName is the account whose list rows must stay on one line.
// The screens shorten it, so the tests look for renderLongAccountMarker.
const (
	renderLongAccountName   = "quarterly-research-team-account-long-name"
	renderLongAccountMarker = "quarterly-"
)

type renderSize struct{ width, height int }

var renderSizes = []renderSize{{80, 24}, {160, 50}}

// renderScreen is what each full-screen view must show at every size.
type renderScreen struct {
	name        string
	key         string                // number key that opens the screen
	heading     string                // start of the title or main heading line
	footerFirst string                // a key hint that must be in the last three lines
	footerLast  string                // the hint that ends the footer
	rowTail     string                // text that must share the long account's row line; "" if the screen lists no accounts
	skip        map[renderSize]string // known failures at a size; each is listed in the PR
}

var renderScreens = []renderScreen{
	{
		name: "Dashboard", key: "1", heading: "Gateway Endpoint",
		footerFirst: "enter actions", footerLast: "q quit", rowTail: "req:",
	},
	{
		name: "Accounts", key: "2", heading: "Accounts (",
		footerFirst: "enter actions", footerLast: "q back", rowTail: "perm=",
	},
	{
		name: "Models", key: "3", heading: "Models (",
		footerFirst: "space on/off", footerLast: "q back",
	},
	{
		name: "Routing", key: "4", heading: "Routing Rules (",
		footerFirst: "enter actions", footerLast: "q back",
	},
	{
		name: "Logs", key: "5", heading: "Logs (",
		footerFirst: "j/k scroll", footerLast: "q back",
	},
	{
		name: "Usage", key: "6", heading: "◆ Usage Report Hub",
		footerFirst: "enter actions", footerLast: "q back", rowTail: "reqs",
	},
	{
		name: "Settings", key: "7", heading: "Settings",
		footerFirst: "enter edit", footerLast: "q back",
	},
}

var ansiSequence = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]")

// newRenderApp builds the App the way the other TUI tests do, with a temp
// data directory and a small fake config: three account kinds, one with a
// long name, and one route.
func newRenderApp(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.UI.OnboardingComplete = true
	cfg.UI.HostAuthPromptDismissed = true
	cfg.Accounts = []config.AccountConfig{
		{ID: "agy-main", Name: "main", Kind: config.KindACP, Backend: "agy", Enabled: true, ExposeMode: config.ExposeBoth, ModelPrefix: "a-", Models: []string{"gemini-4-neon"}},
		{ID: "deepseek-main", Name: "main", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, BaseURL: "https://api.deepseek.com/v1", Models: []string{"deepseek-chat"}},
		{ID: "codex-work", Name: "work", Kind: config.KindCLI, Backend: "codex", Enabled: true, Models: []string{"gpt-6-luna"}},
		{ID: "agy-" + renderLongAccountName, Name: renderLongAccountName, Kind: config.KindACP, Backend: "agy", Enabled: true, Models: []string{"claude-sonnet-5-5"}},
	}
	cfg.Routing = []config.RoutingRule{
		{Pattern: "agy/*", Strategy: config.StrategyFailover, AllowCrossAccountRetryOn429: true},
	}

	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	t.Cleanup(func() { _ = logs.Close() })
	srv := gateway.New(dir, cfg, sec, reg, logs)
	app := New(srv)
	t.Cleanup(app.Close)
	return app
}

func stripANSI(s string) string {
	return ansiSequence.ReplaceAllString(s, "")
}

// hasLineStarting reports whether a line starts with prefix once the card
// borders and padding are removed.
func hasLineStarting(lines []string, prefix string) bool {
	for _, l := range lines {
		if strings.HasPrefix(strings.TrimLeft(strings.Trim(l, " │╭╮╰╯─"), " "), prefix) {
			return true
		}
	}
	return false
}

// assertRenderedScreen checks one rendered screen (ANSI already stripped).
func assertRenderedScreen(t *testing.T, view string, sz renderSize, sc renderScreen) {
	t.Helper()
	lines := strings.Split(view, "\n")

	// 1. No line wider than the terminal, in display cells.
	for i, l := range lines {
		if w := lipgloss.Width(l); w > sz.width {
			t.Errorf("line %d is %d cells wide, terminal is %d: %q", i+1, w, sz.width, l)
		}
	}

	// 2. Not taller than the terminal.
	if len(lines) > sz.height {
		t.Errorf("view is %d rows tall, terminal is %d", len(lines), sz.height)
	}

	// 3. The key hints are the last non-empty lines.
	var nonEmpty []string
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			nonEmpty = append(nonEmpty, l)
		}
	}
	if len(nonEmpty) == 0 {
		t.Errorf("view is empty")
	} else {
		if last := nonEmpty[len(nonEmpty)-1]; !strings.Contains(last, sc.footerLast) {
			t.Errorf("last line should hold footer hint %q, got %q", sc.footerLast, last)
		}
		tail := nonEmpty[max(0, len(nonEmpty)-3):]
		found := false
		for _, l := range tail {
			found = found || strings.Contains(l, sc.footerFirst)
		}
		if !found {
			t.Errorf("footer hint %q not in the last three lines", sc.footerFirst)
		}
	}

	// 4. The long account's row is one line and carries its trailing cells.
	if sc.rowTail != "" {
		var rows []string
		for _, l := range lines {
			if strings.Contains(l, renderLongAccountMarker) {
				rows = append(rows, l)
			}
		}
		switch {
		case len(rows) != 1:
			t.Errorf("long account row: %d lines contain %q, want 1", len(rows), renderLongAccountMarker)
		case !strings.Contains(rows[0], sc.rowTail):
			t.Errorf("long account row wrapped: %q is not on the row line %q", sc.rowTail, rows[0])
		}
	}

	// 5. The title or main heading is shown.
	if !hasLineStarting(lines, sc.heading) {
		t.Errorf("heading %q not found", sc.heading)
	}
}

func TestRenderScreensAtTerminalSizes(t *testing.T) {
	for _, sc := range renderScreens {
		for _, sz := range renderSizes {
			t.Run(fmt.Sprintf("%s/%dx%d", sc.name, sz.width, sz.height), func(t *testing.T) {
				if reason, ok := sc.skip[sz]; ok {
					t.Skip(reason)
				}
				app := newRenderApp(t)
				app.Update(tea.WindowSizeMsg{Width: sz.width, Height: sz.height})
				app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(sc.key)})
				assertRenderedScreen(t, stripANSI(app.View()), sz, sc)
			})
		}
	}
}

func runes(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

// assertFits checks that a view stays inside the terminal.
func assertFits(t *testing.T, view string, sz renderSize) {
	t.Helper()
	lines := strings.Split(view, "\n")
	for i, l := range lines {
		if w := lipgloss.Width(l); w > sz.width {
			t.Errorf("line %d is %d cells wide, terminal is %d: %q", i+1, w, sz.width, l)
		}
	}
	if len(lines) > sz.height {
		t.Errorf("view is %d rows tall, terminal is %d", len(lines), sz.height)
	}
}

// The footer is one line on every screen, also while a status message shares
// it and while the action menu or the help window is open.
func TestFooterStaysOnOneLine(t *testing.T) {
	states := []struct {
		name string
		keys []tea.KeyMsg
	}{
		{"screen", nil},
		{"menu", []tea.KeyMsg{{Type: tea.KeyEnter}}},
		{"help", []tea.KeyMsg{runes("?")}},
	}
	for _, sc := range renderScreens {
		for _, sz := range renderSizes {
			for _, st := range states {
				t.Run(fmt.Sprintf("%s/%dx%d/%s", sc.name, sz.width, sz.height, st.name), func(t *testing.T) {
					app := newRenderApp(t)
					app.Update(tea.WindowSizeMsg{Width: sz.width, Height: sz.height})
					app.Update(runes(sc.key))
					for _, k := range st.keys {
						app.Update(k)
					}
					for _, status := range []string{"", "Rotated local API key (clients must use the new key)"} {
						app.setStatus(status, false)
						if h := lipgloss.Height(app.renderFooter()); h != 1 {
							t.Errorf("footer is %d lines with status %q:\n%s", h, status, stripANSI(app.renderFooter()))
						}
					}
				})
			}
		}
	}
}

// The action menu and the help window fit the terminal on every screen, and
// help lists every shortcut the screen answers to.
func TestMenuAndHelpFitTerminal(t *testing.T) {
	for _, sc := range renderScreens {
		for _, sz := range renderSizes {
			t.Run(fmt.Sprintf("%s/%dx%d", sc.name, sz.width, sz.height), func(t *testing.T) {
				app := newRenderApp(t)
				app.Update(tea.WindowSizeMsg{Width: sz.width, Height: sz.height})
				app.Update(runes(sc.key))

				app.Update(runes("?"))
				help := stripANSI(app.View())
				assertFits(t, help, sz)
				for _, k := range screenKeys[app.screen] {
					if hint := k.key + " " + k.does; !strings.Contains(help, hint) {
						t.Errorf("help does not list %q", hint)
					}
				}
				app.Update(tea.KeyMsg{Type: tea.KeyEsc})

				if sc.name == "Logs" {
					return // enter inspects a log line there
				}
				if sc.name == "Settings" {
					app.settingCursor = settingLocalKey // most rows edit at once
				}
				app.Update(tea.KeyMsg{Type: tea.KeyEnter})
				if app.modal != modalMenu {
					t.Fatalf("enter did not open the action menu, modal=%v", app.modal)
				}
				// Walk to the last item so the scrolled window is checked too,
				// and open each second list on the way.
				for range app.menu.items {
					assertMenuFits(t, app, sz)
					if app.menu.items[app.menu.cursor].sub != nil {
						app.Update(tea.KeyMsg{Type: tea.KeyEnter})
						if app.menu.parent == nil {
							t.Fatalf("enter did not open the second list")
						}
						for range app.menu.items {
							assertMenuFits(t, app, sz)
							app.Update(runes("j"))
						}
						app.Update(tea.KeyMsg{Type: tea.KeyEsc})
					}
					app.Update(runes("j"))
				}
			})
		}
	}
}

// assertMenuFits checks the open menu: the screen fits the terminal, the
// selected item is on it, and the card is exactly as tall as its rows, so no
// line wrapped. The card is two border lines, two of padding, the title and
// its rule, then one line per item and two section rules when split.
func assertMenuFits(t *testing.T, app *App, sz renderSize) {
	t.Helper()
	view := stripANSI(app.View())
	assertFits(t, view, sz)
	m := app.menu
	if sel := "> " + m.items[m.cursor].label; !strings.Contains(view, sel) {
		t.Errorf("selected item %q is not visible", sel)
	}
	rows := len(m.items)
	if m.split > 0 && m.split < len(m.items) {
		rows += 2
	}
	want := 6 + min(rows, max(sz.height-10, 5))
	card := strings.Split(stripANSI(app.viewMenu()), "\n")
	if len(card) != want {
		t.Errorf("menu %q is %d lines tall, want %d", m.title, len(card), want)
	}
	for _, line := range card {
		if w := lipgloss.Width(line); w != lipgloss.Width(card[0]) {
			t.Errorf("menu %q has a ragged line, %d cells: %q", m.title, w, line)
		}
	}
}
