package gateway

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/quota"
)

// Fixtures for the fields T3 Code reads, from docs/t3-code-integration.md.
// T3 Code's Limits view reads apx as a CLIProxyAPI server through
// /v0/management/* with an admin key, asks each account's upstream URL, and
// decodes the reply with its own reader per provider. The names and fields
// below are that contract: renaming or removing one breaks T3 Code's usage
// display, so this test pins the JSON on the wire.

// The provider name apx sends decides which reader T3 Code uses per account.
func TestT3CodeLimitsProviderNames(t *testing.T) {
	for backend, want := range map[string]string{
		"codex":    "codex",
		"claude":   "claude",
		"agy":      "antigravity",
		"grok":     "xai",
		"gemini":   "gemini-cli",
		"deepseek": "deepseek",
	} {
		if got := cliProxyProviderName(backend); got != want {
			t.Errorf("cliProxyProviderName(%q) = %q, want %q", backend, got, want)
		}
	}
}

// t3CodeLimitsReply runs the api-call dispatch the management endpoint uses
// and returns the reply body decoded as a T3 Code client sees it.
func t3CodeLimitsReply(t *testing.T, backend, url string, aq quota.AccountQuota) map[string]any {
	t.Helper()
	status, payload := synthesizeCLIProxyUpstreamResponse(nil, config.AccountConfig{Backend: backend}, aq, url, time.Now())
	if status != 200 {
		t.Fatalf("%s: status %d", url, status)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("%s: marshal: %v", url, err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s: decode reply: %v", url, err)
	}
	return out
}

func TestT3CodeCodexWhamUsageFields(t *testing.T) {
	reset := time.Date(2026, 11, 30, 18, 0, 0, 0, time.UTC)
	aq := quota.AccountQuota{
		PlanType:  "pro",
		Primary:   &quota.Window{Label: "5h", UsedPercent: 42, LeftPercent: 58, WindowMins: 300, ResetsAt: &reset},
		Secondary: &quota.Window{Label: "Weekly", UsedPercent: 11, LeftPercent: 89, WindowMins: 10080},
	}
	reply := t3CodeLimitsReply(t, "codex", "https://chatgpt.com/backend-api/wham/usage", aq)

	if reply["plan_type"] != "pro" {
		t.Errorf("plan_type = %v, want pro", reply["plan_type"])
	}
	rl, ok := reply["rate_limit"].(map[string]any)
	if !ok {
		t.Fatalf("rate_limit missing: %v", reply)
	}
	if rl["allowed"] != true || rl["limit_reached"] != false {
		t.Errorf("rate_limit allowed/limit_reached = %v/%v, want true/false", rl["allowed"], rl["limit_reached"])
	}
	prim, ok := rl["primary_window"].(map[string]any)
	if !ok {
		t.Fatalf("rate_limit.primary_window missing: %v", rl)
	}
	if prim["used_percent"] != float64(42) {
		t.Errorf("primary_window.used_percent = %v, want 42", prim["used_percent"])
	}
	if prim["limit_window_seconds"] != float64(18000) {
		t.Errorf("primary_window.limit_window_seconds = %v, want 18000", prim["limit_window_seconds"])
	}
	if prim["reset_at"] != float64(reset.Unix()) {
		t.Errorf("primary_window.reset_at = %v, want %d", prim["reset_at"], reset.Unix())
	}
	if _, ok := prim["reset_after_seconds"]; !ok {
		t.Errorf("primary_window.reset_after_seconds missing")
	}
	sec, ok := rl["secondary_window"].(map[string]any)
	if !ok || sec["used_percent"] != float64(11) {
		t.Errorf("secondary_window = %v, want used_percent 11", sec)
	}
	credits, ok := reply["credits"].(map[string]any)
	if !ok {
		t.Fatalf("credits missing: %v", reply)
	}
	if credits["has_credits"] != false || credits["unlimited"] != false || credits["balance"] != "" {
		t.Errorf("credits = %v, want has_credits/unlimited false and an empty balance", credits)
	}
}

func TestT3CodeClaudeOAuthUsageFields(t *testing.T) {
	reset := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	aq := quota.AccountQuota{
		Primary:   &quota.Window{Label: "5h", UsedPercent: 30, LeftPercent: 70, WindowMins: 300, ResetsAt: &reset},
		Secondary: &quota.Window{Label: "Weekly · Fable", UsedPercent: 17, LeftPercent: 83, WindowMins: 10080},
	}
	reply := t3CodeLimitsReply(t, "claude", "https://api.anthropic.com/api/oauth/usage", aq)

	fiveHour, ok := reply["five_hour"].(map[string]any)
	if !ok {
		t.Fatalf("five_hour missing: %v", reply)
	}
	if fiveHour["utilization"] != 30.0 {
		t.Errorf("five_hour.utilization = %v, want 30", fiveHour["utilization"])
	}
	if fiveHour["resets_at"] != reset.UTC().Format(time.RFC3339) {
		t.Errorf("five_hour.resets_at = %v, want %s", fiveHour["resets_at"], reset.UTC().Format(time.RFC3339))
	}
	// seven_day stays a key of the reply even when a per-model window took
	// the weekly bucket; T3 Code reads model limits from the limits entries.
	if _, present := reply["seven_day"]; !present {
		t.Errorf("seven_day key missing: %v", reply)
	}

	// Per-model weekly limits arrive as limits entries of kind weekly_scoped.
	limits, ok := reply["limits"].([]any)
	if !ok {
		t.Fatalf("limits missing: %v", reply)
	}
	if len(limits) != 1 {
		t.Fatalf("want 1 limits entry, got %v", limits)
	}
	l, ok := limits[0].(map[string]any)
	if !ok {
		t.Fatalf("limits entry = %T, want object", limits[0])
	}
	if l["kind"] != "weekly_scoped" || l["percent"] != 17.0 {
		t.Errorf("limits entry kind/percent = %v/%v, want weekly_scoped/17", l["kind"], l["percent"])
	}
	scope, ok := l["scope"].(map[string]any)
	if !ok {
		t.Fatalf("limits entry scope missing: %v", l)
	}
	model, ok := scope["model"].(map[string]any)
	if !ok || model["display_name"] != "Fable" {
		t.Errorf("limits entry scope.model = %v, want display_name Fable", scope["model"])
	}
}

func TestT3CodeAntigravityQuotaSummaryFields(t *testing.T) {
	reset := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	aq := quota.AccountQuota{Groups: []quota.QuotaGroup{
		{ID: quota.GroupGemini, Name: "Gemini Models",
			Primary:   &quota.Window{Label: "5h", UsedPercent: 15, LeftPercent: 85, WindowMins: 300, ResetsAt: &reset},
			Secondary: &quota.Window{Label: "Weekly", UsedPercent: 40, LeftPercent: 60, WindowMins: 10080}},
		{ID: quota.GroupClaudeGPT, Name: "Claude & GPT",
			Primary:   &quota.Window{Label: "5h", UsedPercent: 16, LeftPercent: 84, WindowMins: 300},
			Secondary: &quota.Window{Label: "Weekly", UsedPercent: 51, LeftPercent: 49, WindowMins: 10080}},
	}}
	reply := t3CodeLimitsReply(t, "agy", "https://daily-cloudcode-pa.googleapis.com/v1internal:retrieveUserQuotaSummary", aq)

	groups, ok := reply["groups"].([]any)
	if !ok {
		t.Fatalf("groups missing: %v", reply)
	}
	if len(groups) != 2 {
		t.Fatalf("want 2 groups, got %v", groups)
	}
	g, ok := groups[0].(map[string]any)
	if !ok || g["displayName"] != "Gemini Models" {
		t.Errorf("groups[0] = %v, want displayName Gemini Models", groups[0])
	}
	buckets, ok := g["buckets"].([]any)
	if !ok {
		t.Fatalf("groups[0].buckets missing: %v", g)
	}
	want := map[string]any{
		"gemini-5h":     map[string]any{"window": "5h", "remainingFraction": 0.85},
		"gemini-weekly": map[string]any{"window": "weekly", "remainingFraction": 0.6},
	}
	if len(buckets) != len(want) {
		t.Fatalf("groups[0].buckets = %v, want %v", buckets, want)
	}
	for _, raw := range buckets {
		b, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("bucket = %T, want object", raw)
		}
		id, _ := b["bucketId"].(string)
		w, ok := want[id]
		if !ok {
			t.Errorf("unexpected bucketId %q", id)
			continue
		}
		wantMap := w.(map[string]any)
		if b["window"] != wantMap["window"] || b["remainingFraction"] != wantMap["remainingFraction"] {
			t.Errorf("bucket %s = %v/%v, want %v/%v", id, b["window"], b["remainingFraction"], wantMap["window"], wantMap["remainingFraction"])
		}
		if id == "gemini-5h" && b["resetTime"] != reset.UTC().Format(time.RFC3339) {
			t.Errorf("bucket %s resetTime = %v, want %s", id, b["resetTime"], reset.UTC().Format(time.RFC3339))
		}
	}
	// The flat bucket list answers clients that read buckets without groups.
	if flat, ok := reply["buckets"].([]any); !ok || len(flat) != 4 {
		t.Errorf("buckets = %v, want 4 entries", reply["buckets"])
	}
}

func TestT3CodeGrokBillingFields(t *testing.T) {
	reset := time.Date(2026, 11, 29, 18, 6, 54, 0, time.UTC)
	aq := quota.AccountQuota{Backend: "grok",
		Primary: &quota.Window{Label: "Weekly", UsedPercent: 1, LeftPercent: 99, WindowMins: 10080, ResetsAt: &reset}}
	reply := t3CodeLimitsReply(t, "grok", "https://cli-chat-proxy.grok.com/v1/billing?format=credits", aq)

	cfg, ok := reply["config"].(map[string]any)
	if !ok {
		t.Fatalf("config missing: %v", reply)
	}
	if cfg["creditUsagePercent"] != 1.0 {
		t.Errorf("config.creditUsagePercent = %v, want 1", cfg["creditUsagePercent"])
	}
	period, ok := cfg["currentPeriod"].(map[string]any)
	if !ok {
		t.Fatalf("config.currentPeriod missing: %v", cfg)
	}
	if period["type"] != "USAGE_PERIOD_TYPE_WEEKLY" {
		t.Errorf("config.currentPeriod.type = %v, want USAGE_PERIOD_TYPE_WEEKLY", period["type"])
	}
	if period["end"] != "2026-11-29T18:06:54Z" || period["start"] != "2026-11-22T18:06:54Z" {
		t.Errorf("config.currentPeriod start/end = %v/%v", period["start"], period["end"])
	}
}
