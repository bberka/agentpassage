package quota_test

import (
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/quota"
)

func TestCascadeExhaustedAccountWideWeeklyTo5h(t *testing.T) {
	reset5h := time.Date(2026, 12, 11, 18, 0, 0, 0, time.UTC)
	resetW := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	orig := quota.Report{
		Accounts: []quota.AccountQuota{
			{
				AccountID: "codex-1",
				Backend:   "codex",
				Primary:   &quota.Window{Label: "5h", UsedPercent: 0, LeftPercent: 100, WindowMins: 300, ResetsAt: &reset5h},
				Secondary: &quota.Window{Label: "Weekly", UsedPercent: 100, LeftPercent: 0, WindowMins: 10080, ResetsAt: &resetW},
			},
		},
	}

	got := quota.CascadeExhausted(orig)
	aq := got.Accounts[0]
	if aq.Primary.LeftPercent != 0 || aq.Primary.UsedPercent != 100 {
		t.Fatalf("5h should cascade to 0%% left / 100%% used when Weekly is exhausted, got left=%.1f used=%.1f", aq.Primary.LeftPercent, aq.Primary.UsedPercent)
	}
	if aq.Primary.ResetsAt == nil || !aq.Primary.ResetsAt.Equal(reset5h) {
		t.Fatalf("5h reset time should be preserved, got %v", aq.Primary.ResetsAt)
	}
	if aq.Secondary.LeftPercent != 0 || aq.Secondary.UsedPercent != 100 {
		t.Fatalf("Weekly should remain 0%% left / 100%% used, got %+v", aq.Secondary)
	}
	// Original report must not be mutated.
	if orig.Accounts[0].Primary.LeftPercent != 100 || orig.Accounts[0].Primary.UsedPercent != 0 {
		t.Fatalf("original 5h window was mutated: %+v", orig.Accounts[0].Primary)
	}
	// Idempotent.
	again := quota.CascadeExhausted(got)
	if again.Accounts[0].Primary.LeftPercent != 0 || again.Accounts[0].Primary.UsedPercent != 100 {
		t.Fatalf("cascade is not idempotent: %+v", again.Accounts[0].Primary)
	}
}

func TestCascadeExhaustedMonthlyToWeeklyAnd5h(t *testing.T) {
	// OpenCode Go layout: 5h + Weekly in Primary/Secondary and Groups[0] (ID ""),
	// plus Monthly in Groups[1] (ID "monthly").
	orig := quota.AccountQuota{
		AccountID: "opencode-go-1",
		Backend:   "opencode-go",
		Source:    "opencode-go-live",
		Primary:   &quota.Window{Label: "5h", UsedPercent: 10, LeftPercent: 90, WindowMins: 300},
		Secondary: &quota.Window{Label: "Weekly", UsedPercent: 35, LeftPercent: 65, WindowMins: 10080},
		Groups: []quota.QuotaGroup{
			{
				ID:        "",
				Primary:   &quota.Window{Label: "5h", UsedPercent: 10, LeftPercent: 90, WindowMins: 300},
				Secondary: &quota.Window{Label: "Weekly", UsedPercent: 35, LeftPercent: 65, WindowMins: 10080},
			},
			{
				ID:      "monthly",
				Name:    "Monthly",
				Primary: &quota.Window{Label: "Monthly", UsedPercent: 100, LeftPercent: 0, WindowMins: 43200},
			},
		},
	}

	got := quota.CascadeAccountExhausted(orig)
	if got.Primary.LeftPercent != 0 || got.Primary.UsedPercent != 100 {
		t.Fatalf("top-level 5h should cascade to 0%% left when Monthly is exhausted, got %+v", got.Primary)
	}
	if got.Secondary.LeftPercent != 0 || got.Secondary.UsedPercent != 100 {
		t.Fatalf("top-level Weekly should cascade to 0%% left when Monthly is exhausted, got %+v", got.Secondary)
	}
	if got.Groups[0].Primary.LeftPercent != 0 || got.Groups[0].Secondary.LeftPercent != 0 {
		t.Fatalf("group 5h/Weekly should cascade to 0%% left when Monthly is exhausted, got primary=%+v secondary=%+v", got.Groups[0].Primary, got.Groups[0].Secondary)
	}
	if got.Groups[1].Primary.LeftPercent != 0 || got.Groups[1].Primary.UsedPercent != 100 {
		t.Fatalf("Monthly should remain exhausted, got %+v", got.Groups[1].Primary)
	}
	// Original windows must remain untouched.
	if orig.Primary.LeftPercent != 90 || orig.Secondary.LeftPercent != 65 {
		t.Fatalf("original account quota was mutated: primary=%+v secondary=%+v", orig.Primary, orig.Secondary)
	}
}

func TestCascadeExhaustedDoesNotClampPartialWindows(t *testing.T) {
	orig := quota.AccountQuota{
		AccountID: "codex-partial",
		Backend:   "codex",
		Primary:   &quota.Window{Label: "5h", UsedPercent: 20, LeftPercent: 80, WindowMins: 300},
		Secondary: &quota.Window{Label: "Weekly", UsedPercent: 60, LeftPercent: 40, WindowMins: 10080},
	}
	got := quota.CascadeAccountExhausted(orig)
	if got.Primary.LeftPercent != 80 || got.Primary.UsedPercent != 20 {
		t.Fatalf("partial Weekly (40%% left) must NOT clamp 5h (80%% left), got %+v", got.Primary)
	}
	if got.Secondary.LeftPercent != 40 || got.Secondary.UsedPercent != 60 {
		t.Fatalf("Weekly should stay 40%% left, got %+v", got.Secondary)
	}
}

func TestCascadeExhaustedIsolatesPerModelAndGroupScopes(t *testing.T) {
	// 1. agy: Gemini Weekly exhausted must clamp Gemini 5h ONLY, never Claude & GPT.
	agy := quota.AccountQuota{
		AccountID: "agy-1",
		Backend:   "agy",
		Groups: []quota.QuotaGroup{
			{
				ID:        quota.GroupGemini,
				Name:      "Gemini",
				Primary:   &quota.Window{Label: "5h", UsedPercent: 0, LeftPercent: 100, WindowMins: 300},
				Secondary: &quota.Window{Label: "Weekly", UsedPercent: 100, LeftPercent: 0, WindowMins: 10080},
			},
			{
				ID:        quota.GroupClaudeGPT,
				Name:      "Claude & GPT",
				Primary:   &quota.Window{Label: "5h", UsedPercent: 16, LeftPercent: 84, WindowMins: 300},
				Secondary: &quota.Window{Label: "Weekly", UsedPercent: 51, LeftPercent: 49, WindowMins: 10080},
			},
		},
	}
	gotAgy := quota.CascadeAccountExhausted(agy)
	if gotAgy.Groups[0].Primary.LeftPercent != 0 || gotAgy.Groups[0].Primary.UsedPercent != 100 {
		t.Fatalf("Gemini 5h should cascade to 0%% left, got %+v", gotAgy.Groups[0].Primary)
	}
	if gotAgy.Groups[1].Primary.LeftPercent != 84 || gotAgy.Groups[1].Secondary.LeftPercent != 49 {
		t.Fatalf("Claude & GPT group must NOT be affected by Gemini exhaustion, got 5h=%+v weekly=%+v", gotAgy.Groups[1].Primary, gotAgy.Groups[1].Secondary)
	}

	// 2. Claude: exhausted Fable weekly limit must NOT zero out account-wide 5h, Weekly, or Sonnet.
	claude := quota.AccountQuota{
		AccountID: "claude-1",
		Backend:   "claude",
		Primary:   &quota.Window{Label: "5h", UsedPercent: 15, LeftPercent: 85},
		Secondary: &quota.Window{Label: "Weekly", UsedPercent: 40, LeftPercent: 60},
		Groups: []quota.QuotaGroup{
			{ID: "fable", Name: "Fable", Secondary: &quota.Window{Label: "Fable", UsedPercent: 100, LeftPercent: 0}},
			{ID: "sonnet", Name: "Sonnet", Secondary: &quota.Window{Label: "Sonnet", UsedPercent: 20, LeftPercent: 80}},
		},
	}
	gotClaude := quota.CascadeAccountExhausted(claude)
	if gotClaude.Primary.LeftPercent != 85 {
		t.Fatalf("Claude account-wide 5h must NOT be zeroed by exhausted Fable, got %+v", gotClaude.Primary)
	}
	if gotClaude.Secondary.LeftPercent != 60 {
		t.Fatalf("Claude account-wide Weekly must NOT be zeroed by exhausted Fable, got %+v", gotClaude.Secondary)
	}
	if gotClaude.Groups[1].Secondary.LeftPercent != 80 {
		t.Fatalf("Claude Sonnet must NOT be zeroed by exhausted Fable, got %+v", gotClaude.Groups[1].Secondary)
	}

	// 3. Claude: exhausted account-wide Weekly DOES zero out account-wide 5h (even with WindowMins == 0),
	// while leaving model-scoped Sonnet weekly alone.
	claudeWeeklyOut := quota.AccountQuota{
		AccountID: "claude-2",
		Backend:   "claude",
		Primary:   &quota.Window{Label: "5h", UsedPercent: 0, LeftPercent: 100},
		Secondary: &quota.Window{Label: "Weekly", UsedPercent: 100, LeftPercent: 0},
		Groups: []quota.QuotaGroup{
			{ID: "sonnet", Name: "Sonnet", Secondary: &quota.Window{Label: "Sonnet", UsedPercent: 20, LeftPercent: 80}},
		},
	}
	gotClaude2 := quota.CascadeAccountExhausted(claudeWeeklyOut)
	if gotClaude2.Primary.LeftPercent != 0 || gotClaude2.Primary.UsedPercent != 100 {
		t.Fatalf("Claude 5h should cascade to 0%% left when account-wide Weekly is exhausted, got %+v", gotClaude2.Primary)
	}
	if gotClaude2.Groups[0].Secondary.LeftPercent != 80 {
		t.Fatalf("Claude Sonnet weekly should remain 80%% left, got %+v", gotClaude2.Groups[0].Secondary)
	}
}
