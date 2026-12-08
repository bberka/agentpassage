package acpbackend

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/backend"
)

func compactLog(t *testing.T, percent int) string {
	t.Helper()
	logFile := filepath.Join(t.TempDir(), "agent.log")
	mgr, acct := newResumeManager(t, t.TempDir(), "none", map[string]string{
		"APX_TEST_COMPACT":    "1",
		"APX_TEST_RESUME_LOG": logFile,
	})
	mgr.SetAutoCompact(percent)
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
	log := compactLog(t, 80)
	first := strings.Index(log, "prompt first")
	compact := strings.Index(log, "prompt /compact")
	second := strings.Index(log, "prompt second")
	if first < 0 || compact < first || second < compact {
		t.Fatalf("prompt order wrong:\n%s", log)
	}
}

func TestAutoCompactOffByDefault(t *testing.T) {
	if log := compactLog(t, 0); strings.Contains(log, "/compact") {
		t.Fatalf("compacted with the setting off:\n%s", log)
	}
}
