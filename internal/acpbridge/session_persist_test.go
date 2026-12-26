package acpbridge

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/secrets"
)

func TestSessionPersistToolCallMetadata(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	gw := gateway.New(dir, cfg, sec, reg, nil)
	t.Cleanup(func() { _ = gw.Usage().Close() })

	want := []backend.Message{
		{Role: "user", Content: "check main.go"},
		{
			Role:    "assistant",
			Content: "Let me read it.",
			ToolCalls: []backend.ToolCall{
				{ID: "call_1", Name: "read_file", Arguments: `{"path":"main.go"}`},
			},
		},
		{Role: "tool", ToolCallID: "call_1", Content: "package main"},
		{Role: "assistant", Content: "Looks good."},
	}

	srv := New(gw)
	srv.saveSession(&bridgeSession{
		id:      "tool-sess",
		cwd:     dir,
		model:   "deepseek/deepseek-chat",
		history: want,
	})

	raw, err := os.ReadFile(filepath.Join(dir, "sessions", "tool-sess.json"))
	if err != nil {
		t.Fatalf("read persisted session: %v", err)
	}
	for _, needle := range []string{`"tool_calls"`, `"tool_call_id": "call_1"`, `"read_file"`} {
		if !strings.Contains(string(raw), needle) {
			t.Fatalf("persisted JSON missing %s:\n%s", needle, raw)
		}
	}

	reloaded, ok := New(gw).loadOrGetSession("tool-sess")
	if !ok {
		t.Fatal("expected reloaded session")
	}
	if !reflect.DeepEqual(reloaded.history, want) {
		t.Fatalf("reloaded history mismatch\ngot:  %+v\nwant: %+v", reloaded.history, want)
	}
}

func TestSessionLoadDropsLegacyAndOrphanedToolMessages(t *testing.T) {
	dir := t.TempDir()
	sessDir := filepath.Join(dir, "sessions")
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Legacy session saved before tool_calls/tool_call_id were persisted, plus
	// an unmatched tool_call_id and a partial crash leaving an unanswered call.
	legacyJSON := `{
		"id": "legacy-tools",
		"model": "deepseek/deepseek-chat",
		"updated_at": "2026-12-26T00:00:00Z",
		"history": [
			{"role": "user", "content": "hi"},
			{"role": "assistant", "content": "reading"},
			{"role": "tool", "content": "stripped id output"},
			{"role": "tool", "tool_call_id": "orphan_99", "content": "wrong id output"},
			{"role": "assistant", "content": "", "tool_calls": [
				{"id": "call_ok", "name": "ls", "arguments": "{}"},
				{"id": "call_lost", "name": "cat", "arguments": "{}"}
			]},
			{"role": "tool", "tool_call_id": "call_ok", "content": "a.go"},
			{"role": "assistant", "content": "", "tool_calls": [
				{"id": "call_crash", "name": "run", "arguments": "{}"}
			]},
			{"role": "assistant", "content": "done"}
		]
	}`
	if err := os.WriteFile(filepath.Join(sessDir, "legacy-tools.json"), []byte(legacyJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	gw := gateway.New(dir, cfg, sec, reg, nil)
	t.Cleanup(func() { _ = gw.Usage().Close() })

	reloaded, ok := New(gw).loadOrGetSession("legacy-tools")
	if !ok {
		t.Fatal("expected legacy session to load")
	}

	want := []backend.Message{
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "reading"},
		{
			Role: "assistant",
			ToolCalls: []backend.ToolCall{
				{ID: "call_ok", Name: "ls", Arguments: "{}"},
			},
		},
		{Role: "tool", ToolCallID: "call_ok", Content: "a.go"},
		{Role: "assistant", Content: "done"},
	}
	if !reflect.DeepEqual(reloaded.history, want) {
		t.Fatalf("sanitized history mismatch\ngot:  %+v\nwant: %+v", reloaded.history, want)
	}
}
