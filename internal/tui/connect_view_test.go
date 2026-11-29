package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// The connect window must keep one height while the cursor moves and must not
// show a config preview, which also printed the local API key.
func TestConnectWindowKeepsItsHeightAndShowsNoPreview(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for _, sz := range renderSizes {
		app := newRenderApp(t)
		app.Update(tea.WindowSizeMsg{Width: sz.width, Height: sz.height})
		app.openConnectModal()
		if len(app.connectTargets) < 2 {
			t.Fatalf("want several connect targets, got %d", len(app.connectTargets))
		}
		want := -1
		for i := range app.connectTargets {
			app.connectCursor = i
			view := stripANSI(app.viewConnectModal())
			lines := strings.Split(view, "\n")
			if want == -1 {
				want = len(lines)
			}
			if len(lines) != want {
				t.Fatalf("%dx%d: row %d renders %d lines, row 0 renders %d", sz.width, sz.height, i, len(lines), want)
			}
			if len(lines) > sz.height {
				t.Fatalf("%dx%d: window is %d lines tall", sz.width, sz.height, len(lines))
			}
			for _, bad := range []string{"Preview", "API Key", "apx_"} {
				if strings.Contains(view, bad) {
					t.Fatalf("%dx%d: row %d shows %q", sz.width, sz.height, i, bad)
				}
			}
		}
	}
}
