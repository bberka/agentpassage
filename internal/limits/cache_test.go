package limits

import (
	"encoding/json"
	"os"
	"path/filepath"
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

func writeLimitsData(t *testing.T, spent float64, at time.Time) []byte {
	t.Helper()
	key := "deepseek-a|balance||USD"
	e := &entry{
		Account: "deepseek-a",
		Class:   quota.ClassBalance,
		Label:   "USD",
		Start:   midnight(at),
		Spent:   spent,
		Last:    spent,
		At:      at,
	}
	data, err := json.Marshal(map[string]*entry{key: e})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func balanceUsed(t *testing.T, tr *Tracker, cfg *config.Config, now time.Time) float64 {
	t.Helper()
	list, err := tr.Statuses(cfg, now)
	if err != nil {
		t.Fatalf("Statuses: %v", err)
	}
	for _, s := range list {
		if s.Class == quota.ClassBalance {
			return s.Used
		}
	}
	t.Fatalf("no balance status in %+v", list)
	return 0
}

func cacheTestConfig() *config.Config {
	cfg := config.Default()
	cfg.Limits.Balance = 100
	cfg.Accounts = []config.AccountConfig{
		{ID: "deepseek-a", Name: "a", Backend: "deepseek", Kind: config.KindAPIKey, Enabled: true},
	}
	return cfg
}

// Replacing limits.json with a different file of the same size and mtime must
// invalidate the cache, even though size and mtime look unchanged.
func TestTrackerCacheInvalidatesOnSameSizeSameMtimeReplacement(t *testing.T) {
	dir := t.TempDir()
	tr := New(dir)
	cfg := cacheTestConfig()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	mtime := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	oldData := writeLimitsData(t, 10, now)
	newData := writeLimitsData(t, 20, now)
	if len(oldData) != len(newData) {
		t.Fatalf("test data size differs: %d vs %d", len(oldData), len(newData))
	}

	path := tr.path
	if err := os.WriteFile(path, oldData, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	if got := balanceUsed(t, tr, cfg, now); got != 10 {
		t.Fatalf("used before replacement = %v, want 10", got)
	}

	tmp := filepath.Join(dir, "replacement.json")
	if err := os.WriteFile(tmp, newData, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tmp, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	if got := balanceUsed(t, tr, cfg, now); got != 20 {
		t.Fatalf("used after same-size same-mtime replacement = %v, want 20", got)
	}
}

// A write through the tracker must not leave the cache trusting the old or
// freshly renamed file when another writer replaces it afterwards.
func TestTrackerCacheInvalidatedAfterWrite(t *testing.T) {
	dir := t.TempDir()
	tr := New(dir)
	cfg := cacheTestConfig()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	mtime := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)

	oldData := writeLimitsData(t, 10, now)
	if err := os.WriteFile(tr.path, oldData, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := tr.save(map[string]*entry{
		"deepseek-a|balance||USD": {
			Account: "deepseek-a", Class: quota.ClassBalance, Label: "USD",
			Start: midnight(now), Spent: 10, Last: 10, At: now,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tr.path, mtime, mtime); err != nil {
		t.Fatal(err)
	}

	newData := writeLimitsData(t, 20, now)
	if len(newData) != len(oldData) {
		t.Fatalf("test data size differs: %d vs %d", len(newData), len(oldData))
	}
	tmp := filepath.Join(dir, "replacement.json")
	if err := os.WriteFile(tmp, newData, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tmp, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, tr.path); err != nil {
		t.Fatal(err)
	}
	if got := balanceUsed(t, tr, cfg, now); got != 20 {
		t.Fatalf("used after write and external replacement = %v, want 20", got)
	}
}
