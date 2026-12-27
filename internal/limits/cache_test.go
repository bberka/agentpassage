package limits

import (
	"os"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/quota"
)

func TestTrackerCacheInvalidatesOnSaveAndExternalChange(t *testing.T) {
	dir := t.TempDir()
	tr := New(dir)
	cfg := config.Default()
	cfg.Limits.Balance = 1
	cfg.Accounts = []config.AccountConfig{
		{ID: "deepseek-a", Name: "a", Backend: "deepseek", Kind: config.KindAPIKey, Enabled: true},
	}

	now := time.Now()
	rep1 := quota.Report{
		Accounts: []quota.AccountQuota{{
			AccountID: "deepseek-a",
			Backend:   "deepseek",
			Source:    "deepseek-live",
			CheckedAt: now,
			Balances:  []quota.Balance{{Currency: "USD", Amount: 10}},
		}},
	}
	if err := tr.Observe(cfg, rep1, now); err != nil {
		t.Fatalf("Observe(rep1): %v", err)
	}

	// Second observation triggers save and updates the in-memory cache.
	rep2 := quota.Report{
		Accounts: []quota.AccountQuota{{
			AccountID: "deepseek-a",
			Backend:   "deepseek",
			Source:    "deepseek-live",
			CheckedAt: now.Add(time.Second),
			Balances:  []quota.Balance{{Currency: "USD", Amount: 8.5}},
		}},
	}
	if err := tr.Observe(cfg, rep2, now.Add(time.Second)); err != nil {
		t.Fatalf("Observe(rep2): %v", err)
	}

	st, err := tr.Statuses(cfg, now.Add(time.Second))
	if err != nil {
		t.Fatalf("Statuses: %v", err)
	}
	if len(st) != 1 || !st[0].Reached {
		t.Fatalf("Statuses = %+v, want 1 reached status", st)
	}

	// Deleting limits.json externally must invalidate the cache.
	if err := os.Remove(tr.path); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	st, err = tr.Statuses(cfg, now.Add(2*time.Second))
	if err != nil {
		t.Fatalf("Statuses after remove: %v", err)
	}
	if len(st) != 0 {
		t.Fatalf("Statuses after remove = %+v, want empty", st)
	}
}
