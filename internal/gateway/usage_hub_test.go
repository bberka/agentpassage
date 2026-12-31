package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/assets"
	"github.com/bberka/agentpassage/internal/usage"
)

func TestFaviconEndpointsAndUsageHubLink(t *testing.T) {
	now := time.Now()
	srv := mediaGatewayServer(t, t.TempDir(), &now)
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/favicon.svg", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /favicon.svg status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "image/svg+xml") {
		t.Fatalf("GET /favicon.svg Content-Type = %q, want image/svg+xml", ct)
	}
	if !strings.Contains(rec.Body.String(), "<svg") {
		t.Fatalf("GET /favicon.svg body missing <svg: %q", rec.Body.String())
	}

	if rec.Body.String() != string(assets.LogoSVG) {
		t.Errorf("GET /favicon.svg differs from assets.LogoSVG")
	}

	ico := httptest.NewRecorder()
	h.ServeHTTP(ico, httptest.NewRequest(http.MethodGet, "/favicon.ico", nil))
	if ico.Code != http.StatusFound || ico.Header().Get("Location") != "/favicon.svg" {
		t.Fatalf("GET /favicon.ico = %d (%q), want 302 to /favicon.svg", ico.Code, ico.Header().Get("Location"))
	}

	hub := httptest.NewRecorder()
	h.ServeHTTP(hub, httptest.NewRequest(http.MethodGet, "/usage", nil))
	if hub.Code != http.StatusOK {
		t.Fatalf("GET /usage status = %d, want 200", hub.Code)
	}
	if !strings.Contains(hub.Body.String(), `<link rel="icon" type="image/svg+xml" href="/favicon.svg">`) {
		t.Errorf("GET /usage missing favicon link tag")
	}
}

// TestUsageHubShowsSeparatedTokensAndCacheHits checks the dashboard keeps
// input, output and cache-hit tokens apart in its cards and every table, and
// that /admin/usage carries the same split for clients.
func TestUsageHubShowsSeparatedTokensAndCacheHits(t *testing.T) {
	now := time.Now()
	srv := mediaGatewayServer(t, t.TempDir(), &now)
	for _, rec := range []usage.Record{
		{Time: now, Account: "agy/a", Backend: "agy", Model: "claude-sonnet-5-5", APIKey: "team", Project: "apx", Status: 200, DurationMs: 2000, PromptTokens: 1000, CompletionTokens: 200, CacheReadTokens: 400, CacheWriteTokens: 50},
		{Time: now, Account: "agy/a", Backend: "agy", Model: "claude-sonnet-5-5", APIKey: "team", Project: "apx", Status: 200, DurationMs: 1000, PromptTokens: 500, CompletionTokens: 100, CacheReadTokens: 500},
	} {
		srv.Usage().Record(rec)
	}
	h := srv.Handler()

	hub := httptest.NewRecorder()
	h.ServeHTTP(hub, httptest.NewRequest(http.MethodGet, "/usage", nil))
	html := hub.Body.String()
	for _, want := range []string{
		`id="kIn"`, `id="kOut"`, `id="kCache"`, `id="kTps"`, `id="kLiveTps"`,
		`<th class="num">In</th>`, `<th class="num">Out</th>`,
		`<th class="num">Cache</th>`, `<th class="num">Hit</th>`, `<th class="num">Tok/s</th>`,
		"tokenCells", "cache_hit_rate", "avg_tok_per_sec", "live_tok_per_sec",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("GET /usage missing %q", want)
		}
	}
	if strings.Contains(html, `id="kTok"`) {
		t.Errorf("GET /usage still shows one combined token card")
	}

	req := httptest.NewRequest(http.MethodGet, "/admin/usage", nil)
	req.Header.Set("Authorization", "Bearer admin-key")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin/usage status = %d, want 200", rec.Code)
	}
	var sum usage.Summary
	if err := json.Unmarshal(rec.Body.Bytes(), &sum); err != nil {
		t.Fatalf("decode /admin/usage: %v", err)
	}
	if sum.PromptTokens != 1500 || sum.CompletionTokens != 300 || sum.CacheReadTokens != 900 || sum.CacheWriteTokens != 50 {
		t.Errorf("summary tokens = %d/%d/%d/%d, want 1500/300/900/50", sum.PromptTokens, sum.CompletionTokens, sum.CacheReadTokens, sum.CacheWriteTokens)
	}
	if sum.TotalTokens != 1800 {
		t.Errorf("summary total = %d, want 1800", sum.TotalTokens)
	}
	if sum.CacheHitRate < 59.9 || sum.CacheHitRate > 60.1 {
		t.Errorf("summary cache hit rate = %v, want 60", sum.CacheHitRate)
	}
	if sum.AvgTokPerSec < 99.9 || sum.AvgTokPerSec > 100.1 {
		t.Errorf("summary avg tok/s = %v, want 100", sum.AvgTokPerSec)
	}
	for name, row := range map[string][4]int{
		"account": {sum.ByAccount[0].PromptTokens, sum.ByAccount[0].CompletionTokens, sum.ByAccount[0].CacheReadTokens, sum.ByAccount[0].CacheWriteTokens},
		"model":   {sum.ByModel[0].PromptTokens, sum.ByModel[0].CompletionTokens, sum.ByModel[0].CacheReadTokens, sum.ByModel[0].CacheWriteTokens},
		"key":     {sum.ByKey[0].PromptTokens, sum.ByKey[0].CompletionTokens, sum.ByKey[0].CacheReadTokens, sum.ByKey[0].CacheWriteTokens},
		"project": {sum.ByProject[0].PromptTokens, sum.ByProject[0].CompletionTokens, sum.ByProject[0].CacheReadTokens, sum.ByProject[0].CacheWriteTokens},
	} {
		if row != [4]int{1500, 300, 900, 50} {
			t.Errorf("%s tokens = %v, want [1500 300 900 50]", name, row)
		}
	}
	if !strings.Contains(rec.Body.String(), `"cache_hit_rate":60`) {
		t.Errorf("/admin/usage JSON missing cache_hit_rate: 60")
	}
	if !strings.Contains(rec.Body.String(), `"avg_tok_per_sec":100`) {
		t.Errorf("/admin/usage JSON missing avg_tok_per_sec: 100")
	}
	if !strings.Contains(rec.Body.String(), `"live_tok_per_sec":`) {
		t.Errorf("/admin/usage JSON missing live_tok_per_sec")
	}
}

func TestUsageHubUXControlsAndResilience(t *testing.T) {
	now := time.Now()
	srv := mediaGatewayServer(t, t.TempDir(), &now)
	h := srv.Handler()

	hub := httptest.NewRecorder()
	h.ServeHTTP(hub, httptest.NewRequest(http.MethodGet, "/usage", nil))
	if hub.Code != http.StatusOK {
		t.Fatalf("GET /usage status = %d, want 200", hub.Code)
	}
	html := hub.Body.String()

	for _, want := range []string{
		// Visual hierarchy, cache-hit bar, share bars
		`class="kpi-primary"`,
		`id="kCacheBar"`,
		`shareCell`,
		`class="share-bg"`,
		// Search, filters, empty-state reset, sortable tables
		`id="breakdownSearch"`,
		`id="acctStateFilter"`,
		`id="breakdownReset"`,
		`id="recentSearch"`,
		`id="recentFilter"`,
		`id="recentReset"`,
		`emptyFilterRow`,
		`initSortableHeaders`,
		`aria-sort`,
		// Switch breakdown and metric hints
		`id="switchSummary"`,
		`renderSwitchSummary`,
		`filterDropsBtn`,
		`COL_HINTS`,
		`Metric guide (Hit, Tok/s, Est. cost, Switches)`,
		// Responsive sticky table and accessibility
		`position: sticky;`,
		`:focus-visible`,
		// Live refresh resilience
		`id="refreshBtn"`,
		`id="toggleAuto"`,
		`aria-busy`,
		`bannerRetryBtn`,
		`Showing last known data.`,
		`updateConnectionStatus`,
		// Reset shown as time left
		`resets in `,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("GET /usage missing %q", want)
		}
	}
}

// TestUsageHubSeparatesLoadedPeriodAndGuardsStaleFetches ensures the dashboard
// labels data with the period that actually loaded and ignores responses from
// superseded fetch requests.
func TestUsageHubSeparatesLoadedPeriodAndGuardsStaleFetches(t *testing.T) {
	now := time.Now()
	srv := mediaGatewayServer(t, t.TempDir(), &now)
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/usage", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /usage status = %d, want 200", rec.Code)
	}
	html := rec.Body.String()

	for _, want := range []string{
		"let periodMode = 'all';",
		"let loadedPeriodMode = 'all';",
		"let usageFetchSeq = 0;",
		"$('periodSel').onchange = e => { periodMode = e.target.value; fetchData({ replace: true }); };",
		"const requestSeq = ++usageFetchSeq;",
		"const stale = () => request.signal.aborted || requestSeq !== usageFetchSeq;",
		"loadedPeriodMode = period;",
		"periodLabels[loadedPeriodMode]",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("GET /usage missing %q", want)
		}
	}
	if strings.Contains(html, "periodLabels[periodMode]") {
		t.Error("dashboard subtitle uses the pending period instead of the loaded period")
	}

	fetchAt := strings.Index(html, "async function fetchData")
	if fetchAt < 0 {
		t.Fatal("GET /usage missing fetchData")
	}
	fetchBlock := html[fetchAt:]
	if endAt := strings.Index(fetchBlock, "\n}\n"); endAt >= 0 {
		fetchBlock = fetchBlock[:endAt]
	}
	if strings.Contains(fetchBlock, "if (request.signal.aborted)") || strings.Contains(fetchBlock, "if (!request.signal.aborted)") {
		t.Error("fetchData still handles an abort without checking the request sequence")
	}
	jsonAt := strings.Index(fetchBlock, "const [usage, state, health, quota]")
	loadAt := strings.Index(fetchBlock, "loadedPeriodMode = period;")
	if loadAt < 0 {
		t.Fatal("fetchData does not update loadedPeriodMode after a successful load")
	}
	if n := strings.Count(fetchBlock, "loadedPeriodMode = "); n != 1 {
		t.Errorf("fetchData updates loadedPeriodMode %d times, want once after the load succeeds", n)
	}
	if jsonAt < 0 || loadAt < jsonAt {
		t.Error("fetchData updates loadedPeriodMode before the usage payload loads")
	}
	if jsonAt >= 0 && !strings.Contains(fetchBlock[jsonAt:loadAt], "if (stale()) return;") {
		t.Error("fetchData does not guard stale responses before updating loadedPeriodMode")
	}
	if !strings.Contains(fetchBlock[loadAt:], "render();") {
		t.Error("fetchData does not render after updating loadedPeriodMode")
	}
}

func TestUsageHubCustomDropdowns(t *testing.T) {
	now := time.Now()
	srv := mediaGatewayServer(t, t.TempDir(), &now)
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/usage", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /usage status = %d, want 200", rec.Code)
	}
	html := rec.Body.String()

	for _, want := range []string{
		`wrap.className = 'dd';`,
		`trigger.className = 'dd-trigger';`,
		`menu.className = 'dd-menu';`,
		`setAttribute('role', 'listbox')`,
		`setAttribute('role', 'option')`,
		`appearance: none;`,
		`initCustomSelects()`,
		`syncCustomSelects()`,
		`closeOpenDropdown`,
		`placeDropdownMenu`,
		`focusSelect('periodSel')`,
		`scrollbar-width: thin;`,
		`scrollbar-color: var(--line-strong) transparent;`,
		`::-webkit-scrollbar-thumb`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("GET /usage missing custom dropdown piece %q", want)
		}
	}
}

func TestUsageHubLayoutControlsAndQuotaRows(t *testing.T) {
	now := time.Now()
	srv := mediaGatewayServer(t, t.TempDir(), &now)
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/usage", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /usage status = %d, want 200", rec.Code)
	}
	html := rec.Body.String()

	for _, want := range []string{
		"const QUOTA_PAGE_SIZE = 10;",
		"function quotaGridCols()",
		"function quotaPageSize()",
		"const pageSize = quotaPageSize();",
		".quota-actions { display: flex; flex-wrap: nowrap;",
		".table-toolbar {\n    display: flex;\n    flex-wrap: nowrap;",
		"flex: 0 1 14rem;",
		".glossary {\n    display: block;",
		"border-top: 1px solid var(--line);",
		"window.addEventListener('resize'",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("GET /usage missing layout piece %q", want)
		}
	}
	if strings.Contains(html, "width: min(100%, 14rem);") {
		t.Error("GET /usage still uses width: min(100%, 14rem) inside flex toolbars")
	}
	if strings.Contains(html, "const QUOTA_PAGE_SIZE = 8;") {
		t.Error("GET /usage still hardcodes QUOTA_PAGE_SIZE = 8")
	}
}
