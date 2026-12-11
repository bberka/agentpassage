package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/quota"
)

// T3 Code decodes retrieveUserQuotaSummary strictly: every bucket needs a
// non-empty bucketId, and the window must be "5h" or "weekly" to get a label.
func TestAntigravityQuotaSummaryPayload(t *testing.T) {
	reset := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	aq := quota.AccountQuota{Groups: []quota.QuotaGroup{
		{ID: quota.GroupGemini, Name: "Gemini Models",
			Primary:   &quota.Window{Label: "5h", LeftPercent: 100, WindowMins: 300},
			Secondary: &quota.Window{Label: "Weekly", LeftPercent: 0, WindowMins: 10080, ResetsAt: &reset}},
		{ID: quota.GroupClaudeGPT, Name: "Claude & GPT",
			Primary:   &quota.Window{Label: "5h", LeftPercent: 84, WindowMins: 300},
			Secondary: &quota.Window{Label: "Weekly", LeftPercent: 49, WindowMins: 10080}},
	}}
	p := buildAntigravityQuotaSummaryPayload(nil, config.AccountConfig{Backend: "agy"}, aq)
	groups := p["groups"].([]map[string]any)
	if len(groups) != 2 {
		t.Fatalf("want 2 groups, got %d", len(groups))
	}
	want := map[string]float64{"gemini-5h": 1, "gemini-weekly": 0, "3p-5h": 0.84, "3p-weekly": 0.49}
	got := map[string]float64{}
	for _, g := range groups {
		for _, b := range g["buckets"].([]map[string]any) {
			id := b["bucketId"].(string)
			got[id] = b["remainingFraction"].(float64)
			if w := b["window"]; w != "5h" && w != "weekly" {
				t.Errorf("bucket %s has window %v", id, w)
			}
		}
	}
	for id, f := range want {
		if g, ok := got[id]; !ok || g != f {
			t.Errorf("bucket %s = %v (present %v), want %v", id, g, ok, f)
		}
	}

	// Accounts without groups still report a Gemini bucket.
	flat := buildAntigravityQuotaSummaryPayload(nil, config.AccountConfig{Backend: "agy"}, quota.AccountQuota{Secondary: &quota.Window{Label: "Weekly", LeftPercent: 30}})
	if b := flat["buckets"].([]map[string]any); len(b) != 1 || b[0]["bucketId"] != "gemini-weekly" {
		t.Fatalf("flat account buckets = %v", b)
	}
}

// T3 Code reads model-specific Claude limits from weekly_scoped entries.
func TestClaudeUsagePayloadScopedLimits(t *testing.T) {
	aq := quota.AccountQuota{
		Primary:   &quota.Window{Label: "Weekly", UsedPercent: 72},
		Secondary: &quota.Window{Label: "Weekly · Fable", UsedPercent: 17},
	}
	limits := buildClaudeOAuthUsagePayload(nil, config.AccountConfig{Backend: "claude"}, aq, time.Now())["limits"].([]map[string]any)
	if len(limits) != 1 {
		t.Fatalf("want 1 scoped limit, got %v", limits)
	}
	l := limits[0]
	name := l["scope"].(map[string]any)["model"].(map[string]any)["display_name"]
	if l["kind"] != "weekly_scoped" || name != "Fable" || l["percent"] != 17.0 {
		t.Fatalf("bad scoped limit %v", l)
	}
}

// T3 Code reads Grok usage for CLIProxyAPI accounts listed as "xai", from the
// Grok billing response shape: config.creditUsagePercent and config.currentPeriod.
func TestGrokBillingPayloadForT3Code(t *testing.T) {
	if got := cliProxyProviderName("grok"); got != "xai" {
		t.Fatalf("grok must be listed as xai, got %q", got)
	}
	reset := time.Date(2026, 11, 29, 18, 6, 54, 0, time.UTC)
	aq := quota.AccountQuota{Backend: "grok", Primary: &quota.Window{Label: "Weekly", UsedPercent: 1, LeftPercent: 99, WindowMins: 10080, ResetsAt: &reset}}
	code, body := synthesizeCLIProxyUpstreamResponse(nil, config.AccountConfig{Backend: "grok"}, aq, "https://cli-chat-proxy.grok.com/v1/billing?format=credits", reset)
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	cfg := body.(map[string]any)["config"].(map[string]any)
	if cfg["creditUsagePercent"] != 1.0 {
		t.Fatalf("creditUsagePercent = %v", cfg["creditUsagePercent"])
	}
	p := cfg["currentPeriod"].(map[string]any)
	if p["type"] != "USAGE_PERIOD_TYPE_WEEKLY" || p["end"] != "2026-11-29T18:06:54Z" || p["start"] != "2026-11-22T18:06:54Z" {
		t.Fatalf("unexpected period %v", p)
	}
}

func TestManagementUsageOmitsDisabledModels(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	// 1. Claude: disabling Fable via DisabledModels or cfg.Models Hidden omits seven_day_fable and weekly_scoped Fable.
	claudeQuota := quota.AccountQuota{
		Primary:   &quota.Window{Label: "5h", UsedPercent: 25, LeftPercent: 75, WindowMins: 300},
		Secondary: &quota.Window{Label: "Weekly", UsedPercent: 40, LeftPercent: 60, WindowMins: 10080},
		Groups: []quota.QuotaGroup{
			{ID: "fable", Name: "Fable", Secondary: &quota.Window{Label: "Weekly · Fable", UsedPercent: 17, LeftPercent: 83}},
			{ID: "sonnet", Name: "Sonnet", Secondary: &quota.Window{Label: "Weekly · Sonnet", UsedPercent: 9, LeftPercent: 91}},
		},
	}
	acctDisabledFable := config.AccountConfig{
		ID:              "claude-main",
		Name:            "main",
		Backend:         "claude",
		Enabled:         true,
		AvailableModels: []string{"fable", "sonnet"},
		Models:          []string{"sonnet"},
		DisabledModels:  []string{"fable"},
	}
	res := buildClaudeOAuthUsagePayload(nil, acctDisabledFable, claudeQuota, now)
	if res["five_hour"] == nil || res["seven_day"] == nil {
		t.Fatalf("account-wide windows should remain when sonnet is enabled: %v", res)
	}
	if res["seven_day_fable"] != nil {
		t.Fatalf("disabled fable should not populate seven_day_fable: %v", res["seven_day_fable"])
	}
	if res["seven_day_sonnet"] == nil {
		t.Fatalf("enabled sonnet should populate seven_day_sonnet")
	}
	limits := res["limits"].([]map[string]any)
	if len(limits) != 1 || limits[0]["scope"].(map[string]any)["model"].(map[string]any)["display_name"] != "Sonnet" {
		t.Fatalf("expected only Sonnet in weekly_scoped limits, got %v", limits)
	}

	// Hiding Fable globally via cfg.Models (TUI Models screen) has the same effect.
	acctBoth := config.AccountConfig{
		ID:              "claude-main",
		Name:            "main",
		Backend:         "claude",
		Enabled:         true,
		AvailableModels: []string{"fable", "sonnet"},
		Models:          []string{"fable", "sonnet"},
	}
	cfgHideFable := &config.Config{Models: []config.ModelOverride{{ID: "claude/fable", Hidden: true}}}
	resHidden := buildClaudeOAuthUsagePayload(cfgHideFable, acctBoth, claudeQuota, now)
	if resHidden["seven_day_fable"] != nil {
		t.Fatalf("globally hidden fable should not populate seven_day_fable: %v", resHidden["seven_day_fable"])
	}
	limitsHidden := resHidden["limits"].([]map[string]any)
	if len(limitsHidden) != 1 || limitsHidden[0]["scope"].(map[string]any)["model"].(map[string]any)["display_name"] != "Sonnet" {
		t.Fatalf("expected only Sonnet in limits when claude/fable is hidden, got %v", limitsHidden)
	}

	// Disabling every model on Claude clears all usage windows.
	acctAllOff := config.AccountConfig{
		ID:              "claude-main",
		Name:            "main",
		Backend:         "claude",
		Enabled:         true,
		AvailableModels: []string{"fable", "sonnet"},
		DisabledModels:  []string{"fable", "sonnet"},
	}
	resAllOff := buildClaudeOAuthUsagePayload(nil, acctAllOff, claudeQuota, now)
	if resAllOff["five_hour"] != nil || resAllOff["seven_day"] != nil || len(resAllOff["limits"].([]map[string]any)) != 0 {
		t.Fatalf("expected empty Claude usage when all models disabled, got %v", resAllOff)
	}

	// 2. AGY: disabling all Claude & GPT models omits the 3p group from summary and fetchAvailableModels.
	agyQuota := quota.AccountQuota{Groups: []quota.QuotaGroup{
		{ID: quota.GroupGemini, Name: "Gemini Models",
			Primary:   &quota.Window{Label: "5h", LeftPercent: 90, WindowMins: 300},
			Secondary: &quota.Window{Label: "Weekly", LeftPercent: 70, WindowMins: 10080}},
		{ID: quota.GroupClaudeGPT, Name: "Claude & GPT",
			Primary:   &quota.Window{Label: "5h", LeftPercent: 80, WindowMins: 300},
			Secondary: &quota.Window{Label: "Weekly", LeftPercent: 50, WindowMins: 10080}},
	}}
	agyAcct := config.AccountConfig{
		ID:              "agy-bb",
		Name:            "bb",
		Backend:         "agy",
		Enabled:         true,
		AvailableModels: []string{"gemini-4-neon-low", "gemini-4-neon-high", "claude-sonnet-5-5"},
		Models:          []string{"gemini-4-neon-low", "gemini-4-neon-high", "claude-sonnet-5-5"},
	}
	cfgHideClaude := &config.Config{Models: []config.ModelOverride{{ID: "agy/claude-sonnet-5-5", Hidden: true}}}
	sum := buildAntigravityQuotaSummaryPayload(cfgHideClaude, agyAcct, agyQuota)
	groups := sum["groups"].([]map[string]any)
	if len(groups) != 1 || groups[0]["displayName"] != "Gemini Models" {
		t.Fatalf("expected only Gemini Models when claude-sonnet-5-5 is hidden, got %v", groups)
	}
	full := buildAntigravityQuotaPayload(cfgHideClaude, agyAcct, agyQuota, now)
	modelsMap := full["models"].(map[string]any)
	if _, hasClaude := modelsMap["claude-sonnet-5-5"]; hasClaude {
		t.Fatalf("hidden claude-sonnet-5-5 should not appear in fetchAvailableModels: %v", modelsMap)
	}
	if len(full["quota_summary"].(map[string]any)["groups"].([]map[string]any)) != 1 {
		t.Fatalf("expected 1 summary group in fetchAvailableModels, got %v", full["quota_summary"])
	}

	// Hiding the effort-grouped base model (agy/gemini-4-neon) hides its effort variants and Gemini group.
	cfgHideGeminiBase := &config.Config{Models: []config.ModelOverride{{ID: "agy/gemini-4-neon", Hidden: true}}}
	sumBase := buildAntigravityQuotaSummaryPayload(cfgHideGeminiBase, agyAcct, agyQuota)
	groupsBase := sumBase["groups"].([]map[string]any)
	if len(groupsBase) != 1 || groupsBase[0]["displayName"] != "Claude & GPT" {
		t.Fatalf("expected only Claude & GPT when agy/gemini-4-neon base is hidden, got %v", groupsBase)
	}

	// Disabling every model on AGY yields empty models and groups (no fallback placeholder models).
	agyAllOff := config.AccountConfig{
		ID:              "agy-bb",
		Name:            "bb",
		Backend:         "agy",
		Enabled:         true,
		AvailableModels: []string{"gemini-4-neon", "claude-sonnet-5-5"},
		DisabledModels:  []string{"gemini-4-neon", "claude-sonnet-5-5"},
	}
	fullOff := buildAntigravityQuotaPayload(nil, agyAllOff, agyQuota, now)
	if len(fullOff["models"].(map[string]any)) != 0 || len(fullOff["buckets"].([]map[string]any)) != 0 {
		t.Fatalf("expected empty models/buckets when all AGY models disabled, got %v", fullOff)
	}
	sumOff := buildAntigravityQuotaSummaryPayload(nil, agyAllOff, agyQuota)
	if len(sumOff["groups"].([]map[string]any)) != 0 || len(sumOff["buckets"].([]map[string]any)) != 0 {
		t.Fatalf("expected empty summary when all AGY models disabled, got %v", sumOff)
	}
}

func TestCLIProxyAndAdminQuotaCascadeSetting(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	reset := now.Add(48 * time.Hour)

	cfgOn := config.Default()
	off := false
	cfgOff := config.Default()
	cfgOff.UI.CascadeExhaustedQuota = &off

	// 1. Antigravity: Gemini Weekly exhausted cascades Gemini 5h to 0, leaving Claude & GPT untouched.
	agyAcct := config.AccountConfig{ID: "agy-1", Name: "1", Backend: "agy", Enabled: true}
	agyQuota := quota.AccountQuota{
		AccountID: agyAcct.ID,
		Backend:   "agy",
		Groups: []quota.QuotaGroup{
			{ID: quota.GroupGemini, Name: "Gemini Models",
				Primary:   &quota.Window{Label: "5h", UsedPercent: 0, LeftPercent: 100, WindowMins: 300},
				Secondary: &quota.Window{Label: "Weekly", UsedPercent: 100, LeftPercent: 0, WindowMins: 10080, ResetsAt: &reset}},
			{ID: quota.GroupClaudeGPT, Name: "Claude & GPT",
				Primary:   &quota.Window{Label: "5h", UsedPercent: 16, LeftPercent: 84, WindowMins: 300},
				Secondary: &quota.Window{Label: "Weekly", UsedPercent: 51, LeftPercent: 49, WindowMins: 10080}},
		},
	}

	_, bodyOn := synthesizeCLIProxyUpstreamResponse(cfgOn, agyAcct, agyQuota, "https://cloudcode-pa.googleapis.com/v1internal:retrieveUserQuotaSummary", now)
	gotOn := map[string]float64{}
	for _, b := range bodyOn.(map[string]any)["buckets"].([]map[string]any) {
		gotOn[b["bucketId"].(string)] = b["remainingFraction"].(float64)
	}
	if gotOn["gemini-5h"] != 0 || gotOn["gemini-weekly"] != 0 || gotOn["3p-5h"] != 0.84 || gotOn["3p-weekly"] != 0.49 {
		t.Fatalf("cascade ON agy buckets = %v, want gemini-5h=0 gemini-weekly=0 3p-5h=0.84 3p-weekly=0.49", gotOn)
	}

	_, bodyOff := synthesizeCLIProxyUpstreamResponse(cfgOff, agyAcct, agyQuota, "https://cloudcode-pa.googleapis.com/v1internal:retrieveUserQuotaSummary", now)
	gotOff := map[string]float64{}
	for _, b := range bodyOff.(map[string]any)["buckets"].([]map[string]any) {
		gotOff[b["bucketId"].(string)] = b["remainingFraction"].(float64)
	}
	if gotOff["gemini-5h"] != 1 || gotOff["gemini-weekly"] != 0 {
		t.Fatalf("cascade OFF agy buckets = %v, want gemini-5h=1 gemini-weekly=0", gotOff)
	}

	// 2. Codex wham/usage: exhausted Weekly cascades primary 5h to used_percent=100 when ON, raw 0 when OFF.
	codexAcct := config.AccountConfig{ID: "codex-1", Name: "1", Backend: "codex", Enabled: true}
	codexQuota := quota.AccountQuota{
		AccountID: codexAcct.ID,
		Backend:   "codex",
		Primary:   &quota.Window{Label: "5h", UsedPercent: 0, LeftPercent: 100, WindowMins: 300},
		Secondary: &quota.Window{Label: "Weekly", UsedPercent: 100, LeftPercent: 0, WindowMins: 10080, ResetsAt: &reset},
	}
	_, codexOn := synthesizeCLIProxyUpstreamResponse(cfgOn, codexAcct, codexQuota, "https://chatgpt.com/backend-api/wham/usage", now)
	if used := codexOn.(map[string]any)["rate_limit"].(map[string]any)["primary_window"].(map[string]any)["used_percent"]; used != 100 {
		t.Fatalf("cascade ON codex primary used_percent = %v, want 100", used)
	}
	_, codexOff := synthesizeCLIProxyUpstreamResponse(cfgOff, codexAcct, codexQuota, "https://chatgpt.com/backend-api/wham/usage", now)
	if used := codexOff.(map[string]any)["rate_limit"].(map[string]any)["primary_window"].(map[string]any)["used_percent"]; used != 0 {
		t.Fatalf("cascade OFF codex primary used_percent = %v, want 0", used)
	}

	// 3. Server.LiveQuota() and GET /admin/quota respect installConfig hot-toggling.
	dir := t.TempDir()
	srvCfg := config.Default()
	srv := New(dir, srvCfg, nil, nil, nil)
	t.Cleanup(func() { _ = srv.Stop(context.Background()) })
	srv.mu.Lock()
	srv.attached = true
	srv.remoteQuota = &quota.Report{Accounts: []quota.AccountQuota{codexQuota}}
	srv.mu.Unlock()

	if got := srv.LiveQuota().Accounts[0].Primary.LeftPercent; got != 0 {
		t.Fatalf("Server.LiveQuota() cascade ON: 5h LeftPercent = %v, want 0", got)
	}
	rec := httptest.NewRecorder()
	srv.handleAdminQuota(rec, httptest.NewRequest(http.MethodGet, "/admin/quota", nil))
	var adminOn quota.Report
	if err := json.Unmarshal(rec.Body.Bytes(), &adminOn); err != nil {
		t.Fatalf("decode /admin/quota ON: %v", err)
	}
	if adminOn.Accounts[0].Primary.LeftPercent != 0 {
		t.Fatalf("GET /admin/quota cascade ON: 5h LeftPercent = %v, want 0", adminOn.Accounts[0].Primary.LeftPercent)
	}

	srvCfgOff := config.Clone(srvCfg)
	srvCfgOff.UI.CascadeExhaustedQuota = &off
	srv.installConfig(srvCfgOff)
	if got := srv.LiveQuota().Accounts[0].Primary.LeftPercent; got != 100 {
		t.Fatalf("Server.LiveQuota() after installConfig(off): 5h LeftPercent = %v, want 100", got)
	}
	recOff := httptest.NewRecorder()
	srv.handleAdminQuota(recOff, httptest.NewRequest(http.MethodGet, "/admin/quota", nil))
	var adminOff quota.Report
	if err := json.Unmarshal(recOff.Body.Bytes(), &adminOff); err != nil {
		t.Fatalf("decode /admin/quota OFF: %v", err)
	}
	if adminOff.Accounts[0].Primary.LeftPercent != 100 {
		t.Fatalf("GET /admin/quota cascade OFF: 5h LeftPercent = %v, want 100", adminOff.Accounts[0].Primary.LeftPercent)
	}
}
