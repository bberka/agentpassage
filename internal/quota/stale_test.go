package quota

import (
	"testing"
	"time"
)

func TestKeepStaleQuotaPreservesActiveWindows(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	future := now.Add(3 * time.Hour)
	past := now.Add(-1 * time.Hour)

	prev := AccountQuota{
		AccountID:   "a1",
		AccountName: "agy/emre",
		Backend:     "agy",
		Kind:        "acp",
		Source:      "agy-live",
		PlanType:    "pro",
		Primary:     &Window{Label: "5h", UsedPercent: 100, LeftPercent: 0, ResetsAt: &future},
		CheckedAt:   now.Add(-5 * time.Minute),
	}

	// Transient error preserves active windows while recording the error.
	errCur := AccountQuota{
		AccountID:   "a1",
		AccountName: "agy/emre",
		Backend:     "agy",
		Kind:        "acp",
		Source:      "local-tracked",
		Error:       "agy /usage timed out",
		CheckedAt:   now,
	}
	got := keepStaleQuota(prev, errCur, now)
	if got.Primary == nil || got.Primary.UsedPercent != 100 || got.Source != "agy-live" {
		t.Fatalf("expected active window preserved, got %+v", got)
	}
	if got.Error != errCur.Error || !got.CheckedAt.Equal(now) {
		t.Fatalf("expected fresh error/timestamp, got %+v", got)
	}

	// "unavailable" with no windows also preserves active windows.
	unavail := errCur
	unavail.Source = "unavailable"
	unavail.Error = ""
	if got := keepStaleQuota(prev, unavail, now); got.Primary == nil || got.Source != "agy-live" {
		t.Fatalf("expected active window preserved on unavailable, got %+v", got)
	}

	// Once the prior window has reset, fall back to the new entry.
	expiredPrev := prev
	expiredPrev.Primary = &Window{Label: "5h", UsedPercent: 100, LeftPercent: 0, ResetsAt: &past}
	if got := keepStaleQuota(expiredPrev, errCur, now); got.Primary != nil || got.Source != "local-tracked" {
		t.Fatalf("expected expired window dropped, got %+v", got)
	}

	// A fresh live result always replaces stale windows.
	freshLive := AccountQuota{
		AccountID: "a1",
		Source:    "agy-live",
		Primary:   &Window{Label: "5h", UsedPercent: 10, LeftPercent: 90, ResetsAt: &future},
		CheckedAt: now,
	}
	if got := keepStaleQuota(prev, freshLive, now); got.Primary == nil || got.Primary.UsedPercent != 10 {
		t.Fatalf("expected fresh live result to win, got %+v", got)
	}
}
