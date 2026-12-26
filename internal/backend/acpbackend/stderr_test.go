package acpbackend

import (
	"bytes"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/logbuf"
)

func TestReadStderrDrainsOversizedLine(t *testing.T) {
	logs := logbuf.New(16, "", nil)
	acct := config.AccountConfig{ID: "a1", Name: "acct1"}
	w := &worker{mgr: &Manager{logs: logs}, acct: acct}

	// Larger than bufio.Scanner's default 64 KiB token limit.
	huge := strings.Repeat("x", 200*1024) + "\nsecond line\n"
	w.readStderr(bytes.NewBufferString(huge))

	entries := logs.Entries()
	if len(entries) != 2 {
		t.Fatalf("expected 2 drained stderr entries, got %d", len(entries))
	}
	if !strings.HasSuffix(entries[0].Message, "...[truncated]") {
		t.Fatalf("expected first oversized line truncated, got len=%d", len(entries[0].Message))
	}
	if entries[1].Message != "second line" {
		t.Fatalf("expected drain to continue past oversized line, got %q", entries[1].Message)
	}
}
