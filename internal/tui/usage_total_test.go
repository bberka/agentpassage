package tui

import (
	"context"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/quota"
)

func TestQuotaViewModesSeparateAccountsAndTotals(t *testing.T) {
	early := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	late := early.Add(48 * time.Hour)
	agy := func(id string, gemLeft, cgLeft float64, reset time.Time, req5h int) quota.AccountQuota {
		r := reset
		return quota.AccountQuota{AccountID: id, AccountName: "agy/" + id, Backend: "agy", Local5h: req5h, Groups: []quota.QuotaGroup{
			{ID: quota.GroupGemini, Name: "Gemini Models", Secondary: &quota.Window{Label: "Weekly", LeftPercent: gemLeft, UsedPercent: 100 - gemLeft}},
			{ID: quota.GroupClaudeGPT, Name: "Claude & GPT", Secondary: &quota.Window{Label: "Weekly", LeftPercent: cgLeft, UsedPercent: 100 - cgLeft, ResetsAt: &r}},
		}}
	}
	accounts := []quota.AccountQuota{
		agy("bb", 75, 50, late, 3),
		agy("zdk", 75, 0, early, 5),
		{AccountID: "c", AccountName: "claude/1", Backend: "claude", Local5h: 2, Secondary: &quota.Window{Label: "Weekly", LeftPercent: 28}},
	}

	// Account view: 4 agy group rows + 1 claude row (no pooled rows mixed in).
	acctRows := accountQuotaRows(accounts)
	if len(acctRows) != 5 {
		t.Fatalf("account view: want 5 rows, got %d", len(acctRows))
	}

	// Total view: 2 pooled agy group rows + 1 claude row.
	totRows := totalQuotaRows(accounts)
	if len(totRows) != 3 {
		t.Fatalf("total view: want 3 rows, got %d", len(totRows))
	}
	if totRows[0].name != "agy (2) · Gemini Models" || totRows[0].Secondary.LeftPercent != 75 || totRows[0].Local5h != 8 || !totRows[0].showLocal {
		t.Fatalf("unexpected Gemini total %+v", totRows[0])
	}
	cg := totRows[1]
	if cg.name != "agy (2) · Claude & GPT" || cg.Secondary.LeftPercent != 25 || cg.showLocal {
		t.Fatalf("unexpected Claude & GPT total %+v", cg)
	}
	if !cg.Secondary.ResetsAt.Equal(early) {
		t.Fatalf("total should show the soonest reset, got %v", cg.Secondary.ResetsAt)
	}
	if totRows[2].name != "claude (1)" || totRows[2].Secondary.LeftPercent != 28 || totRows[2].Local5h != 2 {
		t.Fatalf("unexpected claude total %+v", totRows[2])
	}
}

func TestUsageQuotaCascadeInAccountAndTotalViews(t *testing.T) {
	app := newMenuApp(t, "5", 0)
	t.Cleanup(func() { _ = app.srv.Stop(context.Background()) })

	// Account 1: Weekly exhausted (0% left), raw 5h reports 100% left.
	// Account 2: Weekly 60% left, 5h 80% left.
	accounts := []quota.AccountQuota{
		{
			AccountID:   "codex-1",
			AccountName: "codex/1",
			Backend:     "codex",
			Primary:     &quota.Window{Label: "5h", UsedPercent: 0, LeftPercent: 100, WindowMins: 300},
			Secondary:   &quota.Window{Label: "Weekly", UsedPercent: 100, LeftPercent: 0, WindowMins: 10080},
		},
		{
			AccountID:   "codex-2",
			AccountName: "codex/2",
			Backend:     "codex",
			Primary:     &quota.Window{Label: "5h", UsedPercent: 20, LeftPercent: 80, WindowMins: 300},
			Secondary:   &quota.Window{Label: "Weekly", UsedPercent: 40, LeftPercent: 60, WindowMins: 10080},
		},
	}

	// Default ON: per-account row for codex-1 shows 0% 5h, pooled average is (0 + 80)/2 = 40% (not 90%).
	app.usageView = usageViewAccounts
	acctRows := app.currentQuotaRows(accounts)
	if len(acctRows) != 2 || acctRows[0].Primary.LeftPercent != 0 || acctRows[1].Primary.LeftPercent != 80 {
		t.Fatalf("cascade ON account rows = (%v, %v), want (0, 80)", acctRows[0].Primary.LeftPercent, acctRows[1].Primary.LeftPercent)
	}
	app.usageView = usageViewTotal
	totRows := app.currentQuotaRows(accounts)
	if len(totRows) != 1 || totRows[0].Primary.LeftPercent != 40 || totRows[0].Secondary.LeftPercent != 30 {
		t.Fatalf("cascade ON total row = 5h:%.1f%% weekly:%.1f%%, want 40%% / 30%%", totRows[0].Primary.LeftPercent, totRows[0].Secondary.LeftPercent)
	}

	// Disable cascade: raw numbers appear unchanged, pooled 5h average is (100 + 80)/2 = 90%.
	cfg := app.srv.Config()
	off := false
	cfg.UI.CascadeExhaustedQuota = &off
	if err := app.srv.ReloadConfig(cfg); err != nil {
		t.Fatalf("ReloadConfig: %v", err)
	}

	app.usageView = usageViewAccounts
	acctRowsOff := app.currentQuotaRows(accounts)
	if acctRowsOff[0].Primary.LeftPercent != 100 || acctRowsOff[1].Primary.LeftPercent != 80 {
		t.Fatalf("cascade OFF account rows = (%v, %v), want (100, 80)", acctRowsOff[0].Primary.LeftPercent, acctRowsOff[1].Primary.LeftPercent)
	}
	app.usageView = usageViewTotal
	totRowsOff := app.currentQuotaRows(accounts)
	if totRowsOff[0].Primary.LeftPercent != 90 || totRowsOff[0].Secondary.LeftPercent != 30 {
		t.Fatalf("cascade OFF total row = 5h:%.1f%% weekly:%.1f%%, want 90%% / 30%%", totRowsOff[0].Primary.LeftPercent, totRowsOff[0].Secondary.LeftPercent)
	}
}
