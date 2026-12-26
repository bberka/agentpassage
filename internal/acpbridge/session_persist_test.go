package acpbridge

import (
	"bytes"
	"context"
	"encoding/json"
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

	sessDir := filepath.Join(dir, "sessions")
	raw, err := readSessionJSON(filepath.Join(sessDir, "tool-sess.json.gz"))
	if err != nil {
		t.Fatalf("read persisted session: %v", err)
	}
	for _, needle := range []string{`"tool_calls"`, `"tool_call_id":"call_1"`, `"read_file"`} {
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

func TestHandlePromptSavesUserMessageBeforeTurnCompletes(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	gw := gateway.New(dir, cfg, sec, reg, nil)
	t.Cleanup(func() { _ = gw.Usage().Close() })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b := newBridgeServer(New(gw), ctx, &bytes.Buffer{})
	prepared := make(chan struct{}) // stays open so the turn blocks before running
	bs := &bridgeSession{
		id:       "crash-save-sess",
		cwd:      dir,
		model:    "deepseek/deepseek-chat",
		prepared: prepared,
	}
	b.sess[bs.id] = bs

	b.handlePrompt(rpcMsg{
		JSONRPC: "2.0",
		ID:      json.RawMessage("1"),
		Method:  "session/prompt",
		Params:  json.RawMessage(`{"sessionId":"crash-save-sess","prompt":[{"type":"text","text":"persist me before crash"}]}`),
	})

	// Read from disk while the turn is still blocked on prepared.
	reloaded, ok := New(gw).loadOrGetSession(bs.id)
	if !ok {
		t.Fatal("expected session file to exist before turn completes")
	}
	if len(reloaded.history) != 1 || reloaded.history[0].Role != "user" || reloaded.history[0].Content != "persist me before crash" {
		t.Fatalf("expected in-flight user message persisted, got %+v", reloaded.history)
	}
	if reloaded.title != "persist me before crash" {
		t.Fatalf("expected title persisted, got %q", reloaded.title)
	}
	if reloaded.updatedAt.IsZero() {
		t.Fatal("expected updatedAt persisted")
	}

	cancel()
	b.promptWG.Wait()
}

func TestTruncateTitleUTF8Safe(t *testing.T) {
	in := strings.Repeat("ş", 70)
	got := truncateTitle(in, 64)
	if !strings.HasSuffix(got, "...") || len([]rune(strings.TrimSuffix(got, "..."))) != 64 {
		t.Fatalf("unexpected truncated title: %q", got)
	}
}

func TestSessionIndexCachesAndMigratesLegacyJSON(t *testing.T) {
	dir := t.TempDir()
	sessDir := filepath.Join(dir, "sessions")
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacyPath := filepath.Join(sessDir, "legacy-mig.json")
	if err := os.WriteFile(legacyPath, []byte(`{"id":"legacy-mig","title":"Old Title","updated_at":"2026-12-26T00:00:00Z","history":[{"role":"user","content":"hello"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	gw := gateway.New(dir, cfg, sec, reg, nil)
	t.Cleanup(func() { _ = gw.Usage().Close() })

	srv := New(gw)
	// First list populates index.json.
	list := srv.listPersistedSessions()
	if len(list) != 1 || list[0]["title"] != "Old Title" {
		t.Fatalf("unexpected initial list: %+v", list)
	}
	if _, err := os.Stat(filepath.Join(sessDir, sessionIndexFile)); err != nil {
		t.Fatalf("expected index.json created: %v", err)
	}

	// Load legacy .json, save, verify migrated to .json.gz and old .json removed.
	bs, ok := srv.loadOrGetSession("legacy-mig")
	if !ok {
		t.Fatal("expected legacy session to load")
	}
	bs.title = "New Title"
	srv.saveSession(bs)
	if _, err := os.Stat(legacyPath); !os.IsNotExist(err) {
		t.Fatalf("expected legacy .json removed after save, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(sessDir, "legacy-mig.json.gz")); err != nil {
		t.Fatalf("expected .json.gz written after save: %v", err)
	}
}
