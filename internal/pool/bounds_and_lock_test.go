package pool

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
)

func TestSessionPinsEvictsOldestWhenFull(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	m := NewManager([]config.AccountConfig{
		{ID: "acct-a", Name: "a", Backend: "openai", Kind: config.KindAPIKey, Enabled: true, MaxConcurrency: 4},
	})
	m.SetNowFunc(func() time.Time { return now })

	// Fill sessionPins to capacity with non-expired entries, oldest first.
	for i := range maxSessionPins {
		now = now.Add(time.Millisecond)
		m.PinSession(fmt.Sprintf("sess-%d", i), "acct-a")
	}
	if len(m.sessionPins) != maxSessionPins {
		t.Fatalf("len(sessionPins) = %d, want %d", len(m.sessionPins), maxSessionPins)
	}

	// Inserting one more must evict the oldest entry ("sess-0").
	now = now.Add(time.Millisecond)
	m.PinSession("sess-new", "acct-a")
	if len(m.sessionPins) != maxSessionPins {
		t.Fatalf("after overflow len(sessionPins) = %d, want %d", len(m.sessionPins), maxSessionPins)
	}
	if _, ok := m.sessionPins[sessionPinKey("sess-0", "openai")]; ok {
		t.Fatal("oldest entry sess-0 was not evicted")
	}
	if _, ok := m.sessionPins[sessionPinKey("sess-new", "openai")]; !ok {
		t.Fatal("new entry sess-new was not inserted")
	}
}

func TestStickyMapBoundedBySizeAndTTL(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	m := NewManager([]config.AccountConfig{
		{ID: "acct-a", Name: "a", Backend: "openai", Kind: config.KindAPIKey, Enabled: true, MaxConcurrency: 4},
		{ID: "acct-b", Name: "b", Backend: "openai", Kind: config.KindAPIKey, Enabled: true, MaxConcurrency: 4},
	})
	m.SetNowFunc(func() time.Time { return now })

	// Fill stickyMap directly to capacity with non-expired entries.
	m.mu.Lock()
	for i := range maxSessionPins {
		now = now.Add(time.Millisecond)
		setBoundedPinLocked(m.stickyMap, fmt.Sprintf("sticky-%d", i), "acct-a", now)
	}
	now = now.Add(time.Millisecond)
	setBoundedPinLocked(m.stickyMap, "sticky-new", "acct-b", now)
	if len(m.stickyMap) != maxSessionPins {
		m.mu.Unlock()
		t.Fatalf("len(stickyMap) = %d, want %d", len(m.stickyMap), maxSessionPins)
	}
	if _, ok := m.stickyMap["sticky-0"]; ok {
		m.mu.Unlock()
		t.Fatal("oldest sticky-0 was not evicted")
	}
	// Expired sticky entry must not be returned.
	if got, ok := getBoundedPinLocked(m.stickyMap, "sticky-new", now.Add(sessionPinTTL+time.Second)); ok || got != "" {
		m.mu.Unlock()
		t.Fatalf("expired sticky lookup = (%q, %v), want (\"\", false)", got, ok)
	}
	m.mu.Unlock()
}

func TestLoginCheckRunsOutsidePoolMutex(t *testing.T) {
	baseNow := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var nowUnix atomic.Int64
	nowUnix.Store(baseNow.UnixNano())
	m := NewManager([]config.AccountConfig{
		{ID: "acct-a", Name: "a", Backend: "openai", Kind: config.KindAPIKey, Enabled: true, MaxConcurrency: 4},
	})
	m.SetNowFunc(func() time.Time { return time.Unix(0, nowUnix.Load()) })

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var blockNext atomic.Bool
	m.SetLoginCheck(func(accts []config.AccountConfig) map[string]string {
		if blockNext.Load() {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
		}
		return nil
	})

	blockNext.Store(true)
	nowUnix.Store(baseNow.Add(loginRecheckEvery + time.Second).UnixNano())
	snapDone := make(chan struct{})
	go func() {
		defer close(snapDone)
		_ = m.Snapshots()
	}()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("loginCheck was not invoked by Snapshots")
	}

	// Acquire and RecordSuccess must complete while loginCheck is still blocked.
	lease, err := m.Acquire(SelectRequest{
		Strategy:     config.StrategyFailover,
		CandidateIDs: []string{"acct-a"},
	})
	if err != nil {
		close(release)
		t.Fatalf("Acquire blocked or failed during loginCheck: %v", err)
	}
	m.RecordSuccess("acct-a")
	lease.Release()

	close(release)
	select {
	case <-snapDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Snapshots did not finish after releasing loginCheck")
	}
}
