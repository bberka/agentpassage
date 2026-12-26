package main

import (
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/quota"
)

func TestFormatQuotaTableShowsAllGroups(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	resetAt := now.Add(2 * time.Hour)
	accounts := []quota.AccountQuota{
		{
			AccountName: "agy/emre",
			PlanType:    "pro",
			Source:      "agy-live",
			Local5h:     12,
			Local7d:     40,
			Primary:     &quota.Window{Label: "5h", LeftPercent: 100},
			Secondary:   &quota.Window{Label: "weekly", LeftPercent: 100},
			Groups: []quota.QuotaGroup{
				{
					ID:        "claude_gpt",
					Name:      "Claude & GPT",
					Primary:   &quota.Window{Label: "5h", LeftPercent: 100},
					Secondary: &quota.Window{Label: "weekly", LeftPercent: 100},
				},
				{
					ID:        "gemini",
					Name:      "Gemini",
					Primary:   &quota.Window{Label: "5h", LeftPercent: 51, ResetsAt: &resetAt},
					Secondary: &quota.Window{Label: "weekly", LeftPercent: 46},
				},
			},
		},
		{
			// Claude account with 5h/Weekly in Primary/Secondary and overflow Fable in Groups.
			AccountName: "claude/acct",
			PlanType:    "max",
			Source:      "claude-live",
			Local5h:     3,
			Local7d:     9,
			Primary:     &quota.Window{Label: "5h", LeftPercent: 80},
			Secondary:   &quota.Window{Label: "weekly", LeftPercent: 70},
			Groups: []quota.QuotaGroup{
				{
					ID:        "fable",
					Name:      "Fable",
					Secondary: &quota.Window{Label: "fable", LeftPercent: 40},
				},
			},
		},
		{
			AccountName: "agy/broken",
			Source:      "local-tracked",
			Error:       "agy profile has no login",
		},
	}

	out := formatQuotaTable(accounts, now)
	for _, want := range []string{
		"agy/emre · Claude & GPT",
		"agy/emre · Gemini",
		"5h: 51% left",
		"weekly: 46% left",
		"12 / 40 reqs",
		"claude/acct",
		"5h: 80% left",
		"weekly: 70% left",
		"claude/acct · Fable",
		"fable: 40% left",
		"3 / 9 reqs",
		"agy profile has no login",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("formatQuotaTable missing %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "12 / 40 reqs") != 1 {
		t.Fatalf("expected agy local counts once:\n%s", out)
	}
	if strings.Count(out, "3 / 9 reqs") != 1 {
		t.Fatalf("expected claude local counts once:\n%s", out)
	}
}
