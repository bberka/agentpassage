package pool

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
)

func TestActiveHoursBlocksPeakAndAllowsOffPeak(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC) // peak time (16:30-00:30 UTC is off-peak)
	mgr := NewManager(nil)
	mgr.now = func() time.Time { return now }

	mgr.SyncAccounts([]config.AccountConfig{
		{
			ID:             "deepseek-offpeak",
			Name:           "offpeak",
			Kind:           config.KindAPIKey,
			Backend:        "deepseek",
			Enabled:        true,
			MaxConcurrency: 4,
			ActiveHours:    "16:30-00:30 UTC",
		},
	})

	// 1. At 12:00 UTC (peak): blocked, error reports time left until 16:30 UTC.
	if _, err := mgr.Acquire(SelectRequest{
		CandidateIDs: []string{"deepseek-offpeak"},
		Strategy:     config.StrategyFailover,
	}); !errors.Is(err, ErrNoAvailableAccount) {
		t.Fatalf("expected ErrNoAvailableAccount during peak, got %v", err)
	} else if !strings.Contains(err.Error(), "outside active hours, opens in 4h 30m") {
		t.Fatalf("expected opens-in duration in error, got %q", err.Error())
	}

	// Snapshot shows StateOffHours and NextActiveAt = 16:30 UTC.
	snaps := mgr.Snapshots()
	if len(snaps) != 1 {
		t.Fatalf("expected 1 snapshot, got %d", len(snaps))
	}
	if snaps[0].State != StateOffHours {
		t.Fatalf("expected StateOffHours, got %q", snaps[0].State)
	}
	wantNext := time.Date(2026, 6, 15, 16, 30, 0, 0, time.UTC)
	if snaps[0].NextActiveAt == nil || !snaps[0].NextActiveAt.Equal(wantNext) {
		t.Fatalf("expected NextActiveAt=%v, got %v", wantNext, snaps[0].NextActiveAt)
	}

	// Explain reports the skip reason.
	ex := mgr.Explain(SelectRequest{
		CandidateIDs: []string{"deepseek-offpeak"},
		Strategy:     config.StrategyFailover,
	})
	if len(ex.Candidates) != 1 || ex.Candidates[0].Status != "skipped" || !strings.Contains(ex.Candidates[0].Reason, "opens in 4h 30m") {
		t.Fatalf("unexpected explain result: %+v", ex.Candidates)
	}

	// 2. At 17:00 UTC (off-peak): allowed and StateReady.
	now = time.Date(2026, 6, 15, 17, 0, 0, 0, time.UTC)
	lease, err := mgr.Acquire(SelectRequest{
		CandidateIDs: []string{"deepseek-offpeak"},
		Strategy:     config.StrategyFailover,
	})
	if err != nil {
		t.Fatalf("expected acquire to succeed during off-peak, got %v", err)
	}
	lease.Release()

	snaps = mgr.Snapshots()
	if snaps[0].State != StateReady || snaps[0].NextActiveAt != nil {
		t.Fatalf("expected StateReady with nil NextActiveAt during active window, got state=%q next=%v", snaps[0].State, snaps[0].NextActiveAt)
	}

	// 3. At 00:15 UTC next day (still inside overnight wrap 16:30-00:30 UTC): allowed.
	now = time.Date(2026, 6, 16, 0, 15, 0, 0, time.UTC)
	lease, err = mgr.Acquire(SelectRequest{
		CandidateIDs: []string{"deepseek-offpeak"},
		Strategy:     config.StrategyFailover,
	})
	if err != nil {
		t.Fatalf("expected acquire to succeed at 00:15 UTC, got %v", err)
	}
	lease.Release()
}

func TestActiveHoursFailsOverToAlwaysOnAccount(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	mgr := NewManager(nil)
	mgr.now = func() time.Time { return now }

	mgr.SyncAccounts([]config.AccountConfig{
		{
			ID:             "deepseek-offpeak",
			Name:           "offpeak",
			Kind:           config.KindAPIKey,
			Backend:        "deepseek",
			Enabled:        true,
			MaxConcurrency: 4,
			ActiveHours:    "16:30-00:30 UTC",
		},
		{
			ID:             "deepseek-backup",
			Name:           "backup",
			Kind:           config.KindAPIKey,
			Backend:        "deepseek",
			Enabled:        true,
			MaxConcurrency: 4,
		},
	})

	lease, err := mgr.Acquire(SelectRequest{
		CandidateIDs: []string{"deepseek-offpeak", "deepseek-backup"},
		Strategy:     config.StrategyFailover,
	})
	if err != nil {
		t.Fatalf("expected failover to backup account, got %v", err)
	}
	defer lease.Release()
	if lease.Account.ID != "deepseek-backup" {
		t.Fatalf("expected deepseek-backup during peak, got %s", lease.Account.ID)
	}
}
