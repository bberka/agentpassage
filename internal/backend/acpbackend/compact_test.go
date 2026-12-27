package acpbackend

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
)

func compactLog(t *testing.T, percent, tokens int) string {
	t.Helper()
	logFile := filepath.Join(t.TempDir(), "agent.log")
	mgr, acct := newResumeManager(t, t.TempDir(), "none", map[string]string{
		"APX_TEST_COMPACT":    "1",
		"APX_TEST_RESUME_LOG": logFile,
	})
	mgr.SetAutoCompact(percent, tokens)
	req := backend.ChatRequest{SessionKey: t.Name(), Cwd: t.TempDir(), Messages: users("first")}
	_, ref := resumeTurn(t, mgr, acct, req)
	if ref == nil {
		t.Fatal("first turn left no session")
	}
	req.Messages = users("first", "second")
	reply, _ := resumeTurn(t, mgr, acct, req)
	if strings.Contains(reply, "/compact") {
		t.Fatalf("the compact turn's output reached the caller: %q", reply)
	}
	b, _ := os.ReadFile(logFile)
	return string(b)
}

func TestAutoCompactRunsBeforeTurnNearTheLimit(t *testing.T) {
	log := compactLog(t, 80, 0)
	first := strings.Index(log, "prompt first")
	compact := strings.Index(log, "prompt /compact")
	second := strings.Index(log, "prompt second")
	if first < 0 || compact < first || second < compact {
		t.Fatalf("prompt order wrong:\n%s", log)
	}
}

func TestAutoCompactOffByDefault(t *testing.T) {
	if log := compactLog(t, 0, 0); strings.Contains(log, "/compact") {
		t.Fatalf("compacted with the setting off:\n%s", log)
	}
}

func TestAutoCompactAtATokenCount(t *testing.T) {
	// The fake agent reports 90 tokens used of a window of 100.
	if log := compactLog(t, 0, 90); !strings.Contains(log, "prompt /compact") {
		t.Fatalf("no compact at 90 tokens:\n%s", log)
	}
	if log := compactLog(t, 0, 91); strings.Contains(log, "/compact") {
		t.Fatalf("compacted below the token count:\n%s", log)
	}
}

func TestAutoCompactIdleCompactsBeforeNextTurn(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "agent.log")
	mgr, acct := newResumeManager(t, t.TempDir(), "none", map[string]string{
		"APX_TEST_COMPACT":    "1",
		"APX_TEST_RESUME_LOG": logFile,
	})
	// Fake agent reports 90/100 tokens; set token floor to 50 and short idle delay.
	mgr.SetAutoCompact(0, 50)
	mgr.SetAutoCompactIdle(40 * time.Millisecond)

	req := backend.ChatRequest{SessionKey: t.Name(), Cwd: t.TempDir(), Messages: users("first")}
	_, ref := resumeTurn(t, mgr, acct, req)
	if ref == nil {
		t.Fatal("first turn left no session")
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(logFile)
		if strings.Contains(string(b), "prompt /compact") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	b, _ := os.ReadFile(logFile)
	if !strings.Contains(string(b), "prompt /compact") {
		t.Fatalf("expected idle /compact before any second turn:\n%s", string(b))
	}

	// Next turn should reuse the same session without re-compacting immediately.
	req.Messages = users("first", "second")
	reply, _ := resumeTurn(t, mgr, acct, req)
	if strings.Contains(reply, "/compact") {
		t.Fatalf("compact output reached caller: %q", reply)
	}
	b, _ = os.ReadFile(logFile)
	if count := strings.Count(string(b), "prompt /compact"); count != 1 {
		t.Fatalf("expected 1 /compact before second turn, got %d:\n%s", count, string(b))
	}
}

func TestAutoCompactIdleOffByDefault(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "agent.log")
	mgr, acct := newResumeManager(t, t.TempDir(), "none", map[string]string{
		"APX_TEST_COMPACT":    "1",
		"APX_TEST_RESUME_LOG": logFile,
	})
	mgr.SetAutoCompact(0, 50)
	req := backend.ChatRequest{SessionKey: t.Name(), Cwd: t.TempDir(), Messages: users("first")}
	_, _ = resumeTurn(t, mgr, acct, req)
	time.Sleep(80 * time.Millisecond)
	b, _ := os.ReadFile(logFile)
	if strings.Contains(string(b), "prompt /compact") {
		t.Fatalf("idle compact fired when disabled:\n%s", string(b))
	}
}

func TestSyntheticAutoCompactRotatesToFreshSession(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "agent.log")
	mgr, acct := newResumeManager(t, t.TempDir(), "none", map[string]string{
		"APX_TEST_SYNTHETIC_COMPACT": "1",
		"APX_TEST_RESUME_LOG":        logFile,
	})
	// Fake agent advertises no /compact command and no usage_update; estTokens
	// from res.Usage (15 tokens) triggers threshold at 10 tokens.
	mgr.SetAutoCompact(0, 10)

	req := backend.ChatRequest{SessionKey: t.Name(), Cwd: t.TempDir(), Messages: users("first")}
	reply1, ref1 := resumeTurn(t, mgr, acct, req)
	if ref1 == nil || ref1.SessionID == "" || !strings.Contains(reply1, "sid="+ref1.SessionID+" ") {
		t.Fatalf("expected turn 1 session, got reply=%q ref=%+v", reply1, ref1)
	}
	sid1 := ref1.SessionID

	req.Messages = users("first", "second")
	reply2, ref2 := resumeTurn(t, mgr, acct, req)
	if ref2 == nil || ref2.SessionID == "" || ref2.SessionID == sid1 || !strings.Contains(reply2, "sid="+ref2.SessionID+" ") {
		t.Fatalf("expected turn 2 rotated to fresh session != %q, got reply=%q ref=%+v", sid1, reply2, ref2)
	}
	if !strings.Contains(reply2, "HANDOFF_SUMMARY_FROM_"+sid1) || !strings.Contains(reply2, "second") {
		t.Fatalf("turn 2 should include handoff summary and next prompt, got %q", reply2)
	}
	b, _ := os.ReadFile(logFile)
	if !strings.Contains(string(b), "prompt "+sid1+" Summarize the conversation so far") {
		t.Fatalf("expected synthetic compact prompt on warm %s:\n%s", sid1, string(b))
	}
}

func TestSyntheticIdleCompactBeforeCacheExpiryRotatesOnNextTurn(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "agent.log")
	mgr, acct := newResumeManager(t, t.TempDir(), "none", map[string]string{
		"APX_TEST_SYNTHETIC_COMPACT": "1",
		"APX_TEST_RESUME_LOG":        logFile,
	})
	mgr.SetAutoCompact(0, 10)
	mgr.SetAutoCompactIdle(40 * time.Millisecond)

	req := backend.ChatRequest{SessionKey: t.Name(), Cwd: t.TempDir(), Messages: users("first")}
	_, ref1 := resumeTurn(t, mgr, acct, req)
	if ref1 == nil || ref1.SessionID == "" {
		t.Fatal("first turn left no session")
	}
	sid1 := ref1.SessionID

	// Idle synthetic compaction must fire on warm sid1 before turn 2 arrives.
	wantLog := "prompt " + sid1 + " Summarize the conversation so far"
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(logFile)
		if strings.Contains(string(b), wantLog) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	b, _ := os.ReadFile(logFile)
	if !strings.Contains(string(b), wantLog) {
		t.Fatalf("expected idle synthetic compact on warm %s:\n%s", sid1, string(b))
	}

	// Next turn rotates to a fresh session seeded with the summary computed before cache expiry.
	req.Messages = users("first", "second")
	reply2, ref2 := resumeTurn(t, mgr, acct, req)
	if ref2 == nil || ref2.SessionID == "" || ref2.SessionID == sid1 || !strings.Contains(reply2, "sid="+ref2.SessionID+" ") {
		t.Fatalf("expected turn 2 in fresh session != %q, got reply=%q ref=%+v", sid1, reply2, ref2)
	}
	sid2 := ref2.SessionID
	if !strings.Contains(reply2, "HANDOFF_SUMMARY_FROM_"+sid1) || !strings.Contains(reply2, "second") {
		t.Fatalf("turn 2 should carry idle handoff summary and next prompt, got %q", reply2)
	}
	// Turn 3 continues sid2 without replaying sid1.
	mgr.SetAutoCompact(0, 0)
	mgr.SetAutoCompactIdle(0)
	req.Messages = users("first", "second", "third")
	reply3, _ := resumeTurn(t, mgr, acct, req)
	if !strings.Contains(reply3, "sid="+sid2+" ") || strings.Contains(reply3, "HANDOFF_SUMMARY_FROM_"+sid1) {
		t.Fatalf("turn 3 should continue %s cleanly, got %q", sid2, reply3)
	}
}

func TestTakeSessionKeepsSessionWithPendingIdleCompact(t *testing.T) {
	w := &worker{sessions: make(map[string]*acpSession)}
	pendingTimer := time.NewTimer(time.Hour)
	defer pendingTimer.Stop()

	stale := &acpSession{
		id:       "s-stale",
		lastUsed: time.Now().Add(-2 * time.Hour),
	}
	pending := &acpSession{
		id:        "s-pending",
		lastUsed:  time.Now().Add(-2 * time.Hour),
		idleTimer: pendingTimer,
	}
	w.sessions["stale"] = stale
	w.sessions["pending"] = pending

	w.takeSession(backend.ChatRequest{SessionKey: "other"}, "", false, nil)

	w.sessMu.Lock()
	defer w.sessMu.Unlock()
	if _, ok := w.sessions["stale"]; ok {
		t.Fatal("stale session without pending idle compact should be evicted")
	}
	if w.sessions["pending"] != pending {
		t.Fatal("session with pending idle compact timer must not be evicted before timer fires")
	}
}
