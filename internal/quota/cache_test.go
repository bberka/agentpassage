package quota

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
)

func TestSharedQuotaCacheAndSweepLock(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	accts := []config.AccountConfig{{
		ID: "acct-1", Name: "one", Backend: "agy", Kind: config.KindACP, Enabled: true,
	}}
	getAccts := func() []config.AccountConfig { return accts }

	f1 := New(dir, getAccts, nil, nil)
	f1.mu.Lock()
	f1.cache["acct-1"] = AccountQuota{
		AccountID:   "acct-1",
		AccountName: "agy/one",
		Backend:     "agy",
		Kind:        config.KindACP,
		Source:      "agy-live",
		Primary:     &Window{Label: "5h", UsedPercent: 80, LeftPercent: 20},
		CheckedAt:   now,
	}
	f1.updatedAt = now
	f1.mu.Unlock()
	f1.saveSharedCache()

	// A second Fetcher in the same dataDir loads the cached quota on startup.
	f2 := New(dir, getAccts, nil, nil)
	rep := f2.Report()
	if len(rep.Accounts) != 1 || rep.Accounts[0].Source != "agy-live" || rep.Accounts[0].Primary == nil || rep.Accounts[0].Primary.UsedPercent != 80 {
		t.Fatalf("expected f2 to load shared quota cache, got %+v", rep.Accounts)
	}

	// refreshAllShared skips a sweep when quota.json is fresh.
	freshRep := f2.refreshAllShared(context.Background(), time.Minute)
	if len(freshRep.Accounts) != 1 || freshRep.Accounts[0].Source != "agy-live" {
		t.Fatalf("expected fresh shared report, got %+v", freshRep.Accounts)
	}

	// Lock contention prevents a concurrent sweep and removes stale locks.
	lockPath := filepath.Join(dir, sharedQuotaLockFile)
	rel, ok := f1.tryAcquireSweepLock()
	if !ok {
		t.Fatal("expected first lock acquire to succeed")
	}
	if _, ok := f2.tryAcquireSweepLock(); ok {
		t.Fatal("expected second lock acquire to fail while held")
	}
	rel()

	// A stale lock older than sharedQuotaLockStale is reclaimed.
	if err := os.WriteFile(lockPath, []byte("999 old"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := now.Add(-sharedQuotaLockStale - time.Minute)
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatal(err)
	}
	rel2, ok := f2.tryAcquireSweepLock()
	if !ok {
		t.Fatal("expected stale lock to be reclaimed")
	}
	rel2()
}
