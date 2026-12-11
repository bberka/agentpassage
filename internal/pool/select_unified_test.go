package pool

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
)

func TestUnifiedSelectionEnricherAcrossAcquirePreviewExplain(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	m := NewManager([]config.AccountConfig{
		{ID: "agy-a", Name: "a", Kind: config.KindACP, Backend: "agy", Enabled: true, MaxConcurrency: 2},
		{ID: "agy-b", Name: "b", Kind: config.KindACP, Backend: "agy", Enabled: true, MaxConcurrency: 2},
		{ID: "agy-c", Name: "c", Kind: config.KindACP, Backend: "agy", Enabled: true, MaxConcurrency: 2},
		{ID: "agy-d", Name: "d", Kind: config.KindACP, Backend: "agy", Enabled: true, MaxConcurrency: 2},
	})
	m.SetNowFunc(func() time.Time { return now })

	waitForReset := false
	m.SetSelectEnricher(func(req *SelectRequest, at time.Time) {
		req.WaitForResetWhenExhausted = waitForReset
		req.QuotaUsedPct = map[string]float64{
			"agy-a": 100,
			"agy-b": 50,
			"agy-c": 20,
			"agy-d": 15,
		}
		req.QuotaExhausted = map[string]time.Time{
			"agy-a": at.Add(2 * time.Hour),
		}
		req.LimitReached = map[string]LimitBlock{
			"agy-b": {Reason: "weekly claude limit reached", Until: at.Add(6 * time.Hour)},
		}
		req.BudgetExceededIDs = map[string]bool{
			"agy-c": true,
		}
	})

	req := SelectRequest{
		RuleKey:       "agy/*",
		Strategy:      config.StrategyFailover,
		Backend:       "agy",
		UpstreamModel: "claude-sonnet-4-6",
		CandidateIDs:  []string{"agy-a", "agy-b", "agy-c", "agy-d"},
	}

	// Preview, Explain, and Acquire must all enrich and agree on agy-d.
	prevAcct, ok := m.Preview(req)
	if !ok || prevAcct.ID != "agy-d" {
		t.Fatalf("Preview = (%q, %v), want (agy-d, true)", prevAcct.ID, ok)
	}

	ex := m.Explain(req)
	if ex.ChosenID != "agy-d" || ex.Error != "" {
		t.Fatalf("Explain = (chosen=%q, err=%q), want agy-d with no error", ex.ChosenID, ex.Error)
	}
	if ex.QuotaGroup == "" {
		t.Fatalf("Explain QuotaGroup should be derived from Backend+UpstreamModel, got empty")
	}
	wantStatuses := map[string]struct {
		status string
		substr string
	}{
		"agy-a": {status: "quota used up", substr: "resets"},
		"agy-b": {status: "skipped", substr: "weekly claude limit reached"},
		"agy-c": {status: "skipped", substr: "USD budget exceeded"},
		"agy-d": {status: "eligible", substr: ""},
	}
	for _, c := range ex.Candidates {
		w, found := wantStatuses[c.AccountID]
		if !found {
			t.Fatalf("unexpected candidate %q", c.AccountID)
		}
		if c.Status != w.status || (w.substr != "" && !strings.Contains(c.Reason, w.substr)) {
			t.Fatalf("candidate %s = (status=%q, reason=%q), want (status=%q, reason containing %q)",
				c.AccountID, c.Status, c.Reason, w.status, w.substr)
		}
	}

	lease, err := m.Acquire(req)
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}
	if lease.Account.ID != "agy-d" {
		t.Fatalf("Acquire chose %q, want agy-d", lease.Account.ID)
	}
	lease.Release()

	// Pinned conversation with WaitForResetWhenExhausted=true: Preview, Explain,
	// and Acquire must all refuse when the pinned account is exhausted.
	m.PinSession("sess-1", "agy-a")
	waitForReset = true
	pinnedReq := req
	pinnedReq.SessionKey = "sess-1"

	if got, ok := m.Preview(pinnedReq); ok {
		t.Fatalf("Preview should refuse when WaitForResetWhenExhausted blocks pinned account, got %q", got.ID)
	}
	exPinned := m.Explain(pinnedReq)
	if exPinned.ChosenID != "" || !strings.Contains(exPinned.Error, "stays on that account") {
		t.Fatalf("Explain should refuse pinned exhausted account, got %+v", exPinned)
	}
	if _, err := m.Acquire(pinnedReq); !errors.Is(err, ErrSessionWaitForReset) {
		t.Fatalf("Acquire err = %v, want ErrSessionWaitForReset", err)
	}

	// Group cooldown derived automatically from Backend+UpstreamModel must skip
	// agy-d for the matching model family across Acquire, Preview, and Explain
	// (falling back to the quota-exhausted agy-a since quota data may be stale).
	waitForReset = false
	m.RecordErrorForGroup("agy-d", ex.QuotaGroup, &backend.BackendError{
		Kind:       backend.ErrKindRateLimit,
		StatusCode: 429,
		RetryAfter: 600,
	}, config.RoutingRule{Strategy: config.StrategyFailover})

	if got, ok := m.Preview(req); !ok || got.ID != "agy-a" {
		t.Fatalf("Preview after group cooldown = (%q, %v), want (agy-a, true)", got.ID, ok)
	}
	exCooled := m.Explain(req)
	if exCooled.ChosenID != "agy-a" || exCooled.Error != "" {
		t.Fatalf("Explain after group cooldown = %+v, want chosen agy-a", exCooled)
	}
	if d := exCooled.Candidates[3]; d.Status != "skipped" || !strings.Contains(d.Reason, "cooling down") {
		t.Fatalf("Explain candidate agy-d = %+v, want skipped for group cooldown", d)
	}
	cooledLease, err := m.Acquire(req)
	if err != nil || cooledLease.Account.ID != "agy-a" {
		t.Fatalf("Acquire after group cooldown = (%v, %v), want agy-a", cooledLease, err)
	}
	cooledLease.Release()

	// A different model family (Gemini) is unaffected by the Claude group cooldown.
	geminiReq := req
	geminiReq.UpstreamModel = "gemini-2.5-pro"
	if got, ok := m.Preview(geminiReq); !ok || got.ID != "agy-d" {
		t.Fatalf("Preview(gemini) = (%q, %v), want (agy-d, true)", got.ID, ok)
	}
	if exGem := m.Explain(geminiReq); exGem.ChosenID != "agy-d" || exGem.Error != "" {
		t.Fatalf("Explain(gemini) = %+v, want agy-d", exGem)
	}
	gemLease, err := m.Acquire(geminiReq)
	if err != nil || gemLease.Account.ID != "agy-d" {
		t.Fatalf("Acquire(gemini) = (%v, %v), want agy-d", gemLease, err)
	}
	gemLease.Release()
}
