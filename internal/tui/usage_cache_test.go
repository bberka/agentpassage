package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bberka/agentpassage/internal/usage"
)

// seedCacheUsage records one priced request whose prompt tokens are 40% cache
// reads and which also writes 50 tokens to the prompt cache.
func seedCacheUsage(t *testing.T, app *App) {
	t.Helper()
	app.srv.Usage().Record(usage.Record{
		Time: time.Now(), Account: "agy/cache", Backend: "agy", Model: "claude-sonnet-5-5",
		APIKey: "team-alpha", Project: "apx", Status: 200, DurationMs: 400,
		PromptTokens: 1000, CompletionTokens: 200, CacheReadTokens: 400, CacheWriteTokens: 50,
	})
}

// rowWith returns the first rendered line containing want.
func rowWith(view, want string) string {
	for _, line := range strings.Split(view, "\n") {
		if strings.Contains(line, want) {
			return line
		}
	}
	return ""
}

// TestUsageScreenSeparatesTokensAndCacheHits checks the header and the By
// Account rows keep input, output and cache-hit tokens apart.
func TestUsageScreenSeparatesTokensAndCacheHits(t *testing.T) {
	for _, sz := range renderSizes {
		t.Run(fmt.Sprintf("%dx%d", sz.width, sz.height), func(t *testing.T) {
			app := newRenderApp(t)
			// App.Close does not close the usage tracker; close it here so
			// Windows can remove the temp directory.
			t.Cleanup(func() { _ = app.srv.Usage().Close() })
			app.Update(tea.WindowSizeMsg{Width: sz.width, Height: sz.height})
			seedCacheUsage(t, app)
			view := stripANSI(app.viewUsage(sz.height - 6))
			assertFits(t, view, sz)

			for _, want := range []string{"In: 1.0k", "Out: 200", "Cache: 400", "(40% hit)", "Write: 50", "500/s"} {
				if !strings.Contains(view, want) {
					t.Errorf("usage header missing %q:\n%s", want, view)
				}
			}
			for _, col := range []string{"IN", "OUT", "CACHE", "HIT", "TOK/S"} {
				if !strings.Contains(view, col) {
					t.Errorf("usage table missing %q column:\n%s", col, view)
				}
			}
			if sz.width < 160 {
				return // the account table has no rows at 80x24
			}
			row := rowWith(view, "agy/cache")
			if row == "" {
				t.Fatalf("account row missing:\n%s", view)
			}
			for _, want := range []string{"1.0k", "200", "400", "40%", "500/s"} {
				if !strings.Contains(row, want) {
					t.Errorf("account row %q missing %q", row, want)
				}
			}
		})
	}
}

// TestUsageKeyCardSeparatesTokensAndCache checks the API-key table keeps one
// line per key on an 80-col terminal and shows each token kind separately.
func TestUsageKeyCardSeparatesTokensAndCache(t *testing.T) {
	app := newRenderApp(t)
	// App.Close does not close the usage tracker; close it here so Windows can
	// remove the temp directory.
	t.Cleanup(func() { _ = app.srv.Usage().Close() })
	app.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	seedCacheUsage(t, app)
	app.usageView = usageViewKeys
	card := stripANSI(app.renderKeyCard(app.filteredKeyRows(app.srv.LiveUsagePeriod("all").ByKey), 1, 78, 10))
	assertFits(t, card, renderSize{width: 80, height: 24})

	for _, col := range []string{"KEY", "REQS", "ERR", "IN", "OUT", "CACHE", "HIT", "TOK/S", "COST", "AVG"} {
		if !strings.Contains(card, col) {
			t.Errorf("key card missing %q column:\n%s", col, card)
		}
	}
	row := rowWith(card, "team-alpha")
	if row == "" {
		t.Fatalf("key row missing:\n%s", card)
	}
	for _, want := range []string{"1.0k", "200", "400", "40%", "500/s"} {
		if !strings.Contains(row, want) {
			t.Errorf("key row %q missing %q", row, want)
		}
	}
}

func TestUsageScreenShowsSwitchCacheDropsOnlyWhenPresent(t *testing.T) {
	for _, sz := range renderSizes {
		t.Run(fmt.Sprintf("%dx%d", sz.width, sz.height), func(t *testing.T) {
			app := newRenderApp(t)
			t.Cleanup(func() { _ = app.srv.Usage().Close() })
			app.Update(tea.WindowSizeMsg{Width: sz.width, Height: sz.height})
			seedCacheUsage(t, app)

			before := stripANSI(app.viewUsage(sz.height - 6))
			if strings.Contains(before, "Switches:") {
				t.Errorf("usage view should hide Switches when count is 0:\n%s", before)
			}

			app.srv.Usage().Record(usage.Record{
				Time: time.Now(), Account: "agy/backup", Backend: "agy", Model: "claude-sonnet-5-5",
				APIKey: "team-alpha", Project: "apx", Status: 200, DurationMs: 500,
				PromptTokens: 12000, CompletionTokens: 100, CacheReadTokens: 0,
				AccountSwitched: true, PrevAccount: "agy/cache",
			})

			after := stripANSI(app.viewUsage(sz.height - 6))
			assertFits(t, after, sz)
			if !strings.Contains(after, "Switches: 1") {
				t.Errorf("usage view missing switch count:\n%s", after)
			}
			if !strings.Contains(after, "drop") {
				t.Errorf("usage view missing cache drop indicator:\n%s", after)
			}
		})
	}
}
