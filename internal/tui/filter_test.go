package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/bberka/agentpassage/internal/quota"
)

// applyFilter types a filter into the current screen and closes the input.
func applyFilter(t *testing.T, app *App, text string) {
	t.Helper()
	app.Update(runes("/"))
	if !app.filtering {
		t.Fatalf("filter did not start on the screen")
	}
	app.Update(runes(text))
	app.Update(enterKey)
	if app.filtering || app.filterText != text {
		t.Fatalf("filter = %q, filtering=%v", app.filterText, app.filtering)
	}
}

// The settings rows keep their real indices while filtered, so enter reaches
// the row the user sees rather than the same position in the full list.
func TestSettingsFilterMapsToRealRow(t *testing.T) {
	app := newMenuApp(t, "7", 0)
	applyFilter(t, app, "alert")

	var idx []int
	for _, r := range app.filteredSettings() {
		idx = append(idx, r.idx)
	}
	if want := []int{12, 13, 14, 15}; len(idx) != len(want) || idx[0] != want[0] || idx[3] != want[3] {
		t.Fatalf("filtered alert rows = %v, want %v", idx, want)
	}

	// The second filtered row is Alerts Webhook (real index 13).
	app.Update(runes("j"))
	if app.settingCursor != 1 {
		t.Fatalf("cursor = %d, want 1", app.settingCursor)
	}
	app.Update(enterKey)
	if app.modal != modalEditText || app.editTitle != "Alerts Webhook URL" {
		t.Fatalf("enter opened modal %v %q, want the webhook editor", app.modal, app.editTitle)
	}
}

// A narrow filter clamps a cursor left over from the full list.
func TestSettingsFilterClampsCursor(t *testing.T) {
	app := newMenuApp(t, "7", 0)
	app.settingCursor = settingsCount - 1
	applyFilter(t, app, "theme")

	app.Update(runes("j"))
	if app.settingCursor != 0 {
		t.Fatalf("cursor = %d after clamping, want 0", app.settingCursor)
	}
	before := app.srv.Config().UI.Theme
	app.Update(enterKey)
	if got := app.srv.Config().UI.Theme; got == before {
		t.Fatalf("enter on filtered Theme row did not change the theme (%q)", got)
	}
	if app.modal != modalNone {
		t.Fatalf("theme row opened modal %v, want an immediate toggle", app.modal)
	}
}

// Usage rows filter by account name instead of only scrolling the full list.
func TestUsageFilterNarrowsQuotaRows(t *testing.T) {
	accounts := []quota.AccountQuota{
		{AccountName: "agy-main", Backend: "agy", PlanType: "max"},
		{AccountName: "codex-work", Backend: "codex", PlanType: "plus"},
	}
	app := &App{}
	if got := len(app.currentQuotaRows(accounts)); got != 2 {
		t.Fatalf("unfiltered rows = %d, want 2", got)
	}
	app.filterText = "agy"
	rows := app.currentQuotaRows(accounts)
	if len(rows) != 1 || !strings.Contains(rows[0].name, "agy-main") {
		t.Fatalf("filtered rows = %+v, want only agy-main", rows)
	}
}

// Filtered lists still fit the terminal and keep a one-line footer.
func TestFilteredScreensRenderAtSizes(t *testing.T) {
	cases := []struct {
		name, screen, filter, heading string
	}{
		{"Settings", "7", "alert", "Settings"},
		{"Usage", "6", "agy", "◆ Usage Report Hub"},
	}
	for _, tc := range cases {
		for _, sz := range renderSizes {
			t.Run(tc.name+"/"+tc.filter, func(t *testing.T) {
				app := newRenderApp(t)
				app.Update(tea.WindowSizeMsg{Width: sz.width, Height: sz.height})
				app.Update(runes(tc.screen))
				applyFilter(t, app, tc.filter)
				view := stripANSI(app.View())
				assertFits(t, view, sz)
				if !hasLineStarting(strings.Split(view, "\n"), tc.heading) {
					t.Errorf("heading %q missing with filter %q", tc.heading, tc.filter)
				}
				if h := lipgloss.Height(app.renderFooter()); h != 1 {
					t.Errorf("footer is %d lines with filter %q", h, tc.filter)
				}
			})
		}
	}
}
