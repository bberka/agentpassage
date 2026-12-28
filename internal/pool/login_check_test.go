package pool

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
)

// An account the login check names shows as needing a login and clears again
// once the check stops naming it.
func TestLoginCheckMarksAccountsThatNeedASignIn(t *testing.T) {
	accts := []config.AccountConfig{
		{ID: "agy-a", Name: "a", Backend: "agy", Kind: config.KindACP, Enabled: true, MaxConcurrency: 1},
		{ID: "agy-b", Name: "b", Backend: "agy", Kind: config.KindACP, Enabled: true, MaxConcurrency: 1},
	}
	m := NewManager(accts)
	problems := map[string]string{"agy-b": "same Google account as agy/a; sign in with a different one"}
	m.SetLoginCheck(func([]config.AccountConfig) map[string]string { return problems })

	states := map[string]AccountSnapshot{}
	for _, s := range m.Snapshots() {
		states[s.ID] = s
	}
	if states["agy-a"].State != StateReady {
		t.Errorf("a = %v, want ready", states["agy-a"].State)
	}
	if states["agy-b"].State != StateLoginNeeded || states["agy-b"].LastError != problems["agy-b"] {
		t.Errorf("b = %v / %q, want login needed with the reason", states["agy-b"].State, states["agy-b"].LastError)
	}

	problems = map[string]string{}
	m.RefreshLogins()
	for _, s := range m.Snapshots() {
		if s.ID == "agy-b" && s.State != StateReady {
			t.Errorf("b = %v after signing in, want ready", s.State)
		}
	}
}

// A signed-out account that was also switched off still shows "login", not "off",
// so the list tells the user what to do.
func TestSignedOutAccountShowsLoginEvenWhenDisabled(t *testing.T) {
	m := NewManager([]config.AccountConfig{
		{ID: "agy-a", Name: "a", Backend: "agy", Kind: config.KindACP, Enabled: false, MaxConcurrency: 1},
		{ID: "agy-b", Name: "b", Backend: "agy", Kind: config.KindACP, Enabled: false, MaxConcurrency: 1},
	})
	m.SetLoginCheck(func([]config.AccountConfig) map[string]string {
		return map[string]string{"agy-a": "not signed in"}
	})
	for _, s := range m.Snapshots() {
		switch s.ID {
		case "agy-a":
			if s.State != StateLoginNeeded {
				t.Errorf("a = %v, want login needed", s.State)
			}
		case "agy-b":
			if s.State != StateDisabled {
				t.Errorf("b = %v, want disabled (switched off, nothing wrong with its login)", s.State)
			}
		}
	}
}

// A sign-in made in another process shows up on its own, and the account is
// probed again, without anyone calling RefreshLogins.
func TestLoginCheckRechecksByItselfAndReportsRestoredLogins(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	m := NewManager([]config.AccountConfig{
		{ID: "agy-a", Name: "a", Backend: "agy", Kind: config.KindACP, Enabled: true, MaxConcurrency: 1},
	})
	m.SetNowFunc(func() time.Time { return now })
	problems := map[string]string{"agy-a": "not signed in"}
	m.SetLoginCheck(func([]config.AccountConfig) map[string]string { return problems })
	restored := make(chan string, 1)
	m.SetLoginRestoredHook(func(a config.AccountConfig) { restored <- a.ID })

	if got := m.Snapshots()[0].State; got != StateLoginNeeded {
		t.Fatalf("before sign-in = %v, want login needed", got)
	}

	problems = map[string]string{} // the user signs in elsewhere
	now = now.Add(2 * time.Second)
	if got := m.Snapshots()[0].State; got != StateLoginNeeded {
		t.Fatalf("recheck ran too early: %v", got)
	}
	now = now.Add(10 * time.Second)
	if got := m.Snapshots()[0].State; got != StateReady {
		t.Fatalf("after sign-in = %v, want ready", got)
	}
	select {
	case id := <-restored:
		if id != "agy-a" {
			t.Fatalf("restored hook got %q", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("restored hook was not called")
	}
}

// A slow check from before a newer check or config reload must not overwrite
// the newer result or fire a restoration callback for the stale state.
func TestStaleLoginCheckResultIsDiscarded(t *testing.T) {
	m := NewManager([]config.AccountConfig{
		{ID: "agy-a", Name: "a", Backend: "agy", Kind: config.KindACP, Enabled: true, MaxConcurrency: 1},
	})
	var call atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	m.SetLoginCheck(func([]config.AccountConfig) map[string]string {
		switch call.Add(1) {
		case 1:
			return map[string]string{}
		case 2:
			entered <- struct{}{}
			<-release
			return map[string]string{} // stale check says the login is fine
		default:
			return map[string]string{"agy-a": "new failure"}
		}
	})
	restored := make(chan string, 1)
	m.SetLoginRestoredHook(func(a config.AccountConfig) { restored <- a.ID })

	slowDone := make(chan struct{})
	go func() {
		defer close(slowDone)
		m.RefreshLogins()
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("slow login check did not start")
	}

	// A newer check runs and records a real failure while the slow one blocks.
	m.RefreshLogins()
	close(release)
	select {
	case <-slowDone:
	case <-time.After(2 * time.Second):
		t.Fatal("slow login check did not finish")
	}

	var got AccountSnapshot
	for _, s := range m.Snapshots() {
		if s.ID == "agy-a" {
			got = s
		}
	}
	if got.State != StateLoginNeeded || got.LastError != "new failure" {
		t.Fatalf("state = %v / %q, want login needed with new failure", got.State, got.LastError)
	}
	select {
	case id := <-restored:
		t.Fatalf("stale check fired restored hook for %q", id)
	default:
	}
}
