package gateway

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/quota"
	"github.com/bberka/agentpassage/internal/secrets"
	"github.com/bberka/agentpassage/internal/usage"
)

func TestRuntimeConfigPropagationAcrossNewInstallAndAutoDisable(t *testing.T) {
	dir := t.TempDir()
	cascadeOn := true
	cfg := config.Default()
	cfg.Server.LocalKey = "apx_local_initial_secret"
	cfg.Server.APIKeys = []config.ClientKey{{Name: "k1", Key: "apx_client_secret_one"}}
	cfg.Alerts.Enabled = false
	cfg.Alerts.Desktop = false
	cfg.UI.CascadeExhaustedQuota = &cascadeOn
	cfg.Privacy.Enabled = true
	cfg.Privacy.RedactEmails = true
	cfg.Accounts = []config.AccountConfig{
		{ID: "sub-1", Name: "main", Kind: config.KindACP, Backend: "agy", Enabled: true, Models: []string{"claude-sonnet-4-6"}, MaxConcurrency: 2},
		{ID: "api-1", Name: "backup", Kind: config.KindAPIKey, Backend: "openai", Enabled: true, BaseURL: "http://127.0.0.1:9/v1", Models: []string{"gpt-4o"}, MaxConcurrency: 2},
	}
	if err := config.Save(dir, cfg); err != nil {
		t.Fatalf("save initial config: %v", err)
	}

	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	defer logs.Close()

	srv := New(dir, cfg, sec, reg, logs)
	defer srv.usage.Close()

	// 1. New propagated Server state and subsystems via applyRuntimeConfig.
	srv.mu.RLock()
	gotCascade := srv.cascadeExhaustedQuota
	srv.mu.RUnlock()
	if !gotCascade {
		t.Fatal("New: cascadeExhaustedQuota = false, want true")
	}
	if got := logs.Redact("leak apx_client_secret_one here"); strings.Contains(got, "apx_client_secret_one") {
		t.Fatalf("New: logs did not register API key secret: %q", got)
	}
	if priv := srv.newPrivacySession(); priv == nil || !strings.Contains(priv.RedactText("alice@example.com"), "{{APX_EMAIL_") {
		t.Fatal("New: privacy filter did not redact email")
	}
	if _, err := srv.router.Resolve("agy/claude-sonnet-4-6"); err != nil {
		t.Fatalf("New: router could not resolve enabled account model: %v", err)
	}

	// 2. installConfig propagates updated runtime settings to all subsystems.
	cascadeOff := false
	next := config.Clone(cfg)
	next.UI.CascadeExhaustedQuota = &cascadeOff
	next.Privacy.Enabled = false
	next.Server.APIKeys = append(next.Server.APIKeys, config.ClientKey{Name: "k2", Key: "apx_client_secret_two"})
	srv.installConfig(next)

	srv.mu.RLock()
	gotCascade = srv.cascadeExhaustedQuota
	srv.mu.RUnlock()
	if gotCascade {
		t.Fatal("installConfig: cascadeExhaustedQuota = true, want false")
	}
	if got := logs.Redact("leak apx_client_secret_two here"); strings.Contains(got, "apx_client_secret_two") {
		t.Fatalf("installConfig: logs did not register new API key secret: %q", got)
	}
	if priv := srv.newPrivacySession(); priv != nil && priv.RedactText("alice@example.com") != "alice@example.com" {
		t.Fatal("installConfig: disabling privacy did not take effect")
	}

	// 3. Auto-disable updates s.cfg, persists to disk, and fans out via applyRuntimeConfig.
	srv.pool.RecordError("sub-1", &backend.BackendError{
		Kind:       backend.ErrKindRestricted,
		StatusCode: 403,
		Message:    "restricted",
	}, config.RoutingRule{Strategy: config.StrategyFailover})

	if acct := srv.Config().FindAccount("sub-1"); acct == nil || acct.Enabled || acct.DisabledReason == "" {
		t.Fatalf("auto-disable did not disable sub-1 in Server config: %+v", acct)
	}
	if _, err := srv.router.Resolve("agy/claude-sonnet-4-6"); err == nil {
		t.Fatal("auto-disable: router still resolves disabled sub-1 model")
	}
	var snapDisabled bool
	for _, sn := range srv.pool.Snapshots() {
		if sn.ID == "sub-1" && !sn.Enabled && sn.Banner != "" {
			snapDisabled = true
		}
	}
	if !snapDisabled {
		t.Fatalf("auto-disable: pool snapshot for sub-1 not disabled with banner: %+v", srv.pool.Snapshots())
	}
	loaded, _, err := config.Load(dir)
	if err != nil {
		t.Fatalf("reload disk config: %v", err)
	}
	if acct := loaded.FindAccount("sub-1"); acct == nil || acct.Enabled {
		t.Fatalf("auto-disable did not persist disabled state to disk: %+v", acct)
	}
}

func TestGatewayPoolSelectionAgreementAcrossAcquirePreviewExplain(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Alerts.Enabled = false
	cfg.Alerts.Desktop = false
	cfg.Accounts = []config.AccountConfig{
		{ID: "oa-1", Name: "first", Kind: config.KindAPIKey, Backend: "openai", Enabled: true, BaseURL: "http://127.0.0.1:9/v1", Models: []string{"gpt-4o"}, MaxConcurrency: 2, DailyBudgetUSD: 1.0},
		{ID: "oa-2", Name: "second", Kind: config.KindAPIKey, Backend: "openai", Enabled: true, BaseURL: "http://127.0.0.1:9/v1", Models: []string{"gpt-4o"}, MaxConcurrency: 2},
	}
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	defer logs.Close()

	srv := New(dir, cfg, sec, reg, logs)
	defer srv.usage.Close()

	// Push oa-1 over its $1.00 24h budget via the usage tracker.
	srv.usage.Record(usage.Record{
		Time:             time.Now(),
		Account:          "openai/first",
		Backend:          "openai",
		Model:            "gpt-4o",
		Status:           200,
		PromptTokens:     1_000_000,
		CompletionTokens: 100_000,
	})

	plan, err := srv.router.Resolve("openai/gpt-4o")
	if err != nil {
		t.Fatalf("router.Resolve: %v", err)
	}
	req := srv.poolSelectRequest(context.Background(), plan, "", nil)

	prevAcct, ok := srv.pool.Preview(req)
	if !ok || prevAcct.ID != "oa-2" {
		t.Fatalf("Preview = (%q, %v), want (oa-2, true)", prevAcct.ID, ok)
	}

	ex := srv.pool.Explain(req)
	if ex.ChosenID != "oa-2" || ex.Error != "" {
		t.Fatalf("Explain = (chosen=%q, err=%q), want oa-2", ex.ChosenID, ex.Error)
	}
	if len(ex.Candidates) != 2 || ex.Candidates[0].Status != "skipped" || !strings.Contains(ex.Candidates[0].Reason, "USD budget exceeded") {
		t.Fatalf("Explain candidates = %+v, want oa-1 skipped for USD budget exceeded", ex.Candidates)
	}

	lease, err := srv.pool.Acquire(req)
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}
	defer lease.Release()
	if lease.Account.ID != "oa-2" {
		t.Fatalf("Acquire chose %q, want oa-2", lease.Account.ID)
	}
}

func TestGatewayPrioritizesSoonestResetSubscription(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Alerts.Enabled = false
	cfg.Alerts.Desktop = false
	cfg.Accounts = []config.AccountConfig{
		{ID: "agy-1", Name: "five-day", Kind: config.KindACP, Backend: "agy", Enabled: true, Models: []string{"gemini-4-neon"}, MaxConcurrency: 2},
		{ID: "agy-2", Name: "one-day", Kind: config.KindACP, Backend: "agy", Enabled: true, Models: []string{"gemini-4-neon"}, MaxConcurrency: 2},
	}
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	defer logs.Close()

	srv := New(dir, cfg, sec, reg, logs)
	defer srv.usage.Close()
	srv.pool.SetLoginRestoredHook(nil)
	srv.pool.SetLoginCheck(func([]config.AccountConfig) map[string]string { return nil })

	now := time.Now()
	in2h := now.Add(2 * time.Hour)
	in4h := now.Add(4 * time.Hour)
	in1d := now.Add(24 * time.Hour)
	in5d := now.Add(5 * 24 * time.Hour)

	// agy-1 has a shorter 5h reset (2h) but a 5-day weekly reset; agy-2 has a 1-day weekly reset.
	rep := quota.Report{
		UpdatedAt: now,
		Accounts: []quota.AccountQuota{
			{
				AccountID: "agy-1",
				Backend:   "agy",
				Source:    "agy-live",
				Groups: []quota.QuotaGroup{{
					ID:        quota.GroupGemini,
					Primary:   &quota.Window{Label: "5h", UsedPercent: 10, LeftPercent: 90, ResetsAt: &in2h},
					Secondary: &quota.Window{Label: "Weekly", UsedPercent: 20, LeftPercent: 80, ResetsAt: &in5d},
				}},
			},
			{
				AccountID: "agy-2",
				Backend:   "agy",
				Source:    "agy-live",
				Groups: []quota.QuotaGroup{{
					ID:        quota.GroupGemini,
					Primary:   &quota.Window{Label: "5h", UsedPercent: 10, LeftPercent: 90, ResetsAt: &in4h},
					Secondary: &quota.Window{Label: "Weekly", UsedPercent: 20, LeftPercent: 80, ResetsAt: &in1d},
				}},
			},
		},
	}
	srv.mu.Lock()
	srv.remoteQuota = &rep
	srv.mu.Unlock()

	plan, err := srv.router.Resolve("agy/gemini-4-neon")
	if err != nil {
		t.Fatalf("router.Resolve: %v", err)
	}
	req := srv.poolSelectRequest(context.Background(), plan, "", nil)

	if prev, ok := srv.pool.Preview(req); !ok || prev.ID != "agy-2" {
		t.Fatalf("Preview = (%q, %v), want (agy-2, true)", prev.ID, ok)
	}
	ex := srv.pool.Explain(req)
	if ex.ChosenID != "agy-2" || !strings.Contains(ex.Why, "resets soonest") {
		t.Fatalf("Explain = (chosen=%q, why=%q), want agy-2 / resets soonest", ex.ChosenID, ex.Why)
	}
	lease, err := srv.pool.Acquire(req)
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}
	defer lease.Release()
	if lease.Account.ID != "agy-2" {
		t.Fatalf("Acquire chose %q, want agy-2", lease.Account.ID)
	}
}
