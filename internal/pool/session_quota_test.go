package pool

import (
	"errors"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
)

func newQuotaTestManager(t *testing.T) (*Manager, *time.Time) {
	t.Helper()
	m := NewManager([]config.AccountConfig{
		{ID: "agy-a", Name: "a", Kind: config.KindACP, Backend: "agy", Enabled: true, MaxConcurrency: 4},
		{ID: "agy-b", Name: "b", Kind: config.KindACP, Backend: "agy", Enabled: true, MaxConcurrency: 4},
	})
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	m.SetNowFunc(func() time.Time { return now })
	return m, &now
}

func acquireID(t *testing.T, m *Manager, req SelectRequest) string {
	t.Helper()
	l, err := m.Acquire(req)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	l.Release()
	return l.Account.ID
}

func TestNewSessionSkipsExhaustedAccount(t *testing.T) {
	m, now := newQuotaTestManager(t)
	req := SelectRequest{
		CandidateIDs:   []string{"agy-a", "agy-b"},
		SessionKey:     "new",
		QuotaExhausted: map[string]time.Time{"agy-a": now.Add(time.Hour)},
	}
	if got := acquireID(t, m, req); got != "agy-b" {
		t.Fatalf("new session picked %s, want agy-b", got)
	}

	// Stale quota data: when every account looks used up, still try one.
	req.QuotaExhausted["agy-b"] = time.Time{}
	if got := acquireID(t, m, req); got != "agy-a" {
		t.Fatalf("all exhausted picked %s, want agy-a", got)
	}
}

func TestExistingSessionSwitchesByDefaultAndWaitsWhenOptedIn(t *testing.T) {
	m, now := newQuotaTestManager(t)
	m.PinSession("s1", "agy-a")
	reset := now.Add(90 * time.Minute)
	req := SelectRequest{
		CandidateIDs:   []string{"agy-a", "agy-b"},
		SessionKey:     "s1",
		QuotaExhausted: map[string]time.Time{"agy-a": reset},
	}
	// Default: switch to another eligible account when the pinned one is exhausted.
	if got := acquireID(t, m, req); got != "agy-b" {
		t.Fatalf("default exhausted switch picked %s, want agy-b", got)
	}

	// Opt-in: wait for reset on the pinned account instead of switching.
	req.WaitForResetWhenExhausted = true
	_, err := m.Acquire(req)
	if !errors.Is(err, ErrSessionWaitForReset) {
		t.Fatalf("expected ErrSessionWaitForReset, got %v", err)
	}
	be, ok := backend.AsBackendError(err)
	if !ok || be.Kind != backend.ErrKindRateLimit || be.StatusCode != 429 || be.RetryAfter != 5400 {
		t.Fatalf("unexpected wait error %+v", be)
	}
}

func TestExistingSessionRateLimitCooldown(t *testing.T) {
	m, _ := newQuotaTestManager(t)
	m.PinSession("s1", "agy-a")
	rule := config.RoutingRule{Strategy: config.StrategyFailover, AllowCrossAccountRetryOn429: true}
	m.RecordErrorForGroup("agy-a", "gemini", &backend.BackendError{Kind: backend.ErrKindRateLimit, RetryAfter: 120}, rule)

	// Default: gateway retry with the failed account excluded swaps to agy-b.
	req := SelectRequest{CandidateIDs: []string{"agy-a", "agy-b"}, SessionKey: "s1", QuotaGroup: "gemini", ExcludeIDs: map[string]bool{"agy-a": true}}
	if got := acquireID(t, m, req); got != "agy-b" {
		t.Fatalf("default cooldown failover picked %s, want agy-b", got)
	}
	// Opt-in: keep the conversation on agy-a and wait out the cooldown.
	req.WaitForResetWhenExhausted = true
	if _, err := m.Acquire(req); !errors.Is(err, ErrSessionWaitForReset) {
		t.Fatalf("expected wait during cooldown when opted in, got %v", err)
	}
	// Another model group on the same account is unaffected.
	req.QuotaGroup = "claude-gpt"
	req.ExcludeIDs = nil
	if got := acquireID(t, m, req); got != "agy-a" {
		t.Fatalf("claude-gpt request picked %s, want agy-a", got)
	}
	// A new conversation fails over freely even when wait-for-reset is enabled.
	req = SelectRequest{CandidateIDs: []string{"agy-a", "agy-b"}, SessionKey: "fresh", QuotaGroup: "gemini", WaitForResetWhenExhausted: true}
	if got := acquireID(t, m, req); got != "agy-b" {
		t.Fatalf("new session picked %s, want agy-b", got)
	}
}

func TestExistingSessionStaysOnItsAccount(t *testing.T) {
	m, _ := newQuotaTestManager(t)
	// The conversation moved to agy-b earlier; failover would prefer agy-a again.
	m.PinSession("s1", "agy-b")
	req := SelectRequest{CandidateIDs: []string{"agy-a", "agy-b"}, SessionKey: "s1", QuotaThresholdPct: 50, QuotaUsedPct: map[string]float64{"agy-a": 10, "agy-b": 80}}
	if got := acquireID(t, m, req); got != "agy-b" {
		t.Fatalf("existing session picked %s, want agy-b", got)
	}
	// A pin on an account outside this route's candidates does not count.
	m.PinSession("s2", "agy-b")
	req = SelectRequest{CandidateIDs: []string{"agy-a"}, SessionKey: "s2", QuotaExhausted: map[string]time.Time{"agy-a": {}}}
	if got := acquireID(t, m, req); got != "agy-a" {
		t.Fatalf("got %s", got)
	}
}

func TestSubscriptionPrioritizesSoonestReset(t *testing.T) {
	m := NewManager([]config.AccountConfig{
		{ID: "agy-a", Name: "a", Kind: config.KindACP, Backend: "agy", Enabled: true, MaxConcurrency: 4},
		{ID: "agy-b", Name: "b", Kind: config.KindACP, Backend: "agy", Enabled: true, MaxConcurrency: 4},
		{ID: "agy-c", Name: "c", Kind: config.KindACP, Backend: "agy", Enabled: true, MaxConcurrency: 4},
		{ID: "ds-1", Name: "one", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, MaxConcurrency: 4},
		{ID: "ds-2", Name: "two", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, MaxConcurrency: 4},
	})
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	m.SetNowFunc(func() time.Time { return now })

	in1d := now.Add(24 * time.Hour)
	in5d := now.Add(5 * 24 * time.Hour)

	// Default failover picks agy-b (resets in 1d) over agy-a (5d) and agy-c (unknown).
	req := SelectRequest{
		CandidateIDs: []string{"agy-a", "agy-b", "agy-c"},
		QuotaResetsAt: map[string]time.Time{
			"agy-a": in5d,
			"agy-b": in1d,
		},
	}
	if got := acquireID(t, m, req); got != "agy-b" {
		t.Fatalf("failover picked %s, want agy-b (resets soonest)", got)
	}
	if prev, ok := m.Preview(req); !ok || prev.ID != "agy-b" {
		t.Fatalf("preview = (%q, %v), want agy-b", prev.ID, ok)
	}
	ex := m.Explain(req)
	if ex.ChosenID != "agy-b" || ex.Why != "resets soonest (24h)" {
		t.Fatalf("explain = (chosen=%q, why=%q), want agy-b / resets soonest (24h)", ex.ChosenID, ex.Why)
	}

	// Once agy-b is exhausted, failover moves to agy-a (5d) ahead of agy-c (unknown).
	req.QuotaExhausted = map[string]time.Time{"agy-b": in1d}
	if got := acquireID(t, m, req); got != "agy-a" {
		t.Fatalf("failover with agy-b exhausted picked %s, want agy-a", got)
	}

	// After agy-b resets (now 7d out) and agy-a has 4d left, agy-a becomes primary.
	req.QuotaExhausted = nil
	req.QuotaResetsAt["agy-a"] = now.Add(4 * 24 * time.Hour)
	req.QuotaResetsAt["agy-b"] = now.Add(7 * 24 * time.Hour)
	if got := acquireID(t, m, req); got != "agy-a" {
		t.Fatalf("after agy-b reset picked %s, want agy-a", got)
	}

	// Existing pinned conversation still stays on its account until exhausted.
	m.PinSession("conv-1", "agy-b")
	req.SessionKey = "conv-1"
	if got := acquireID(t, m, req); got != "agy-b" {
		t.Fatalf("pinned session picked %s, want agy-b", got)
	}

	// Sticky picks soonest-resetting account for a new session.
	stickyReq := SelectRequest{
		Strategy:     config.StrategySticky,
		CandidateIDs: []string{"agy-a", "agy-b"},
		SessionKey:   "fresh-sticky",
		QuotaResetsAt: map[string]time.Time{
			"agy-a": in5d,
			"agy-b": in1d,
		},
	}
	if got := acquireID(t, m, stickyReq); got != "agy-b" {
		t.Fatalf("sticky new session picked %s, want agy-b", got)
	}

	// Most-quota breaks equal-usage ties by soonest reset.
	mqReq := SelectRequest{
		Strategy:     config.StrategyMostQuota,
		CandidateIDs: []string{"agy-a", "agy-b"},
		QuotaUsedPct: map[string]float64{"agy-a": 20, "agy-b": 20},
		QuotaResetsAt: map[string]time.Time{
			"agy-a": in5d,
			"agy-b": in1d,
		},
	}
	if got := acquireID(t, m, mqReq); got != "agy-b" {
		t.Fatalf("most-quota tie picked %s, want agy-b", got)
	}

	// Non-subscription API-key accounts are not reordered by QuotaResetsAt.
	apiReq := SelectRequest{
		CandidateIDs: []string{"ds-1", "ds-2"},
		QuotaResetsAt: map[string]time.Time{
			"ds-1": in5d,
			"ds-2": in1d,
		},
	}
	if got := acquireID(t, m, apiReq); got != "ds-1" {
		t.Fatalf("api-key failover picked %s, want ds-1 (config order)", got)
	}
}
