package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/bberka/agentpassage/internal/usage"
)

// seedKeyUsage records priced traffic for two API keys: team-alpha has one
// failure, team-beta none.
func seedKeyUsage(t *testing.T, app *App) {
	t.Helper()
	tr := app.srv.Usage()
	now := time.Now()
	records := []usage.Record{
		{Time: now, APIKey: "team-alpha", Model: "claude-sonnet-5-5", Status: 200, PromptTokens: 1000, CompletionTokens: 500, CacheReadTokens: 400, TotalTokens: 1500, DurationMs: 400},
		{Time: now, APIKey: "team-alpha", Model: "claude-sonnet-5-5", Status: 500, PromptTokens: 2000, CompletionTokens: 1000, CacheReadTokens: 1200, TotalTokens: 3000, DurationMs: 800},
		{Time: now, APIKey: "team-beta", Model: "claude-sonnet-5-5", Status: 200, PromptTokens: 500, CompletionTokens: 250, TotalTokens: 750, DurationMs: 200},
	}
	for _, rec := range records {
		tr.Record(rec)
	}
}

// toggleUsageToKeys walks the view cycle accounts -> total -> keys.
func toggleUsageToKeys(t *testing.T, app *App) {
	t.Helper()
	app.Update(runes("6"))
	app.Update(enterKey)
	pickMenuItem(t, app, "View")
	if app.usageView != usageViewTotal {
		t.Fatalf("first View gave view %v, want total", app.usageView)
	}
	app.Update(enterKey)
	if app.usageView != usageViewKeys {
		t.Fatalf("second View gave view %v, want keys", app.usageView)
	}
	app.Update(escKey)
}

func TestUsageKeyViewCyclesAndFilters(t *testing.T) {
	app := newRenderApp(t)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	toggleUsageToKeys(t, app)

	keys := []usage.KeyUsage{
		{Key: "team-alpha", Requests: 2},
		{Key: "team-beta", Requests: 1},
		{Key: "solo", Requests: 1},
	}
	if got := len(app.filteredKeyRows(keys)); got != 3 {
		t.Fatalf("unfiltered keys = %d, want 3", got)
	}

	app.filterText = "team"
	rows := app.filteredKeyRows(keys)
	if len(rows) != 2 || rows[0].Key != "team-alpha" || rows[1].Key != "team-beta" {
		t.Fatalf("filtered keys = %+v, want team-alpha and team-beta", rows)
	}

	// The third View returns to the account view.
	app.filterText = ""
	app.Update(enterKey)
	pickMenuItem(t, app, "View")
	if app.usageView != usageViewAccounts {
		t.Fatalf("third View gave view %v, want accounts", app.usageView)
	}
}

func TestUsageKeyViewListsPerKeyTotals(t *testing.T) {
	app := newRenderApp(t)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	seedKeyUsage(t, app)
	toggleUsageToKeys(t, app)

	view := stripANSI(app.View())
	var row string
	for line := range strings.SplitSeq(view, "\n") {
		if strings.Contains(line, "team-alpha") {
			row = line
		}
	}
	if row == "" {
		t.Fatalf("team-alpha row missing:\n%s", view)
	}
	fields := strings.Fields(strings.Trim(row, " │"))
	if len(fields) < 5 || fields[0] != "team-alpha" {
		t.Fatalf("team-alpha row = %q", row)
	}
	if fields[1] != "2" || fields[2] != "1" {
		t.Errorf("team-alpha requests/errors = %q/%q, want 2/1", fields[1], fields[2])
	}
	if fields[3] != "3.0k" || fields[4] != "1.5k" {
		t.Errorf("team-alpha input/output = %q/%q, want 3.0k/1.5k", fields[3], fields[4])
	}
	if fields[5] != "1.6k" || fields[6] != "53%" {
		t.Errorf("team-alpha cache = %q/%q, want 1.6k/53%%", fields[5], fields[6])
	}
	if fields[7] != "1250/s" {
		t.Errorf("team-alpha tok/s = %q, want 1250/s", fields[7])
	}
	if !strings.HasPrefix(fields[8], "~$") {
		t.Errorf("team-alpha cost = %q, want a priced estimate", fields[8])
	}
	if !strings.Contains(view, "By API Key (2)") {
		t.Errorf("heading missing from keys view")
	}
	for _, col := range []string{"KEY", "REQS", "ERR", "IN", "OUT", "CACHE", "HIT", "TOK/S", "COST", "AVG"} {
		if !strings.Contains(view, col) {
			t.Errorf("column %q missing from keys view", col)
		}
	}
}

func TestUsageKeyViewRendersAtSizes(t *testing.T) {
	for _, sz := range renderSizes {
		for _, filter := range []string{"", "beta"} {
			t.Run(fmt.Sprintf("%dx%d/%s", sz.width, sz.height, filter), func(t *testing.T) {
				app := newRenderApp(t)
				app.Update(tea.WindowSizeMsg{Width: sz.width, Height: sz.height})
				seedKeyUsage(t, app)
				toggleUsageToKeys(t, app)
				if filter != "" {
					applyFilter(t, app, filter)
				}
				view := stripANSI(app.View())
				assertFits(t, view, sz)

				lines := strings.Split(view, "\n")
				if !hasLineStarting(lines, "By API Key (") {
					t.Errorf("keys heading missing:\n%s", view)
				}
				if !hasLineStarting(lines, "◆ Usage Report Hub") {
					t.Errorf("usage heading missing:\n%s", view)
				}
				hasAlpha := strings.Contains(view, "team-alpha")
				hasBeta := strings.Contains(view, "team-beta")
				if !hasBeta || (filter == "" && !hasAlpha) || (filter != "" && hasAlpha) {
					t.Errorf("filter %q: team-alpha=%v team-beta=%v", filter, hasAlpha, hasBeta)
				}
				if h := lipgloss.Height(app.renderFooter()); h != 1 {
					t.Errorf("footer is %d lines", h)
				}
			})
		}
	}
}
