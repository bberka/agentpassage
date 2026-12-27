package httpbackend

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
)

func compactServer(t *testing.T, calls *atomic.Int32, seen *[]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls.Add(1)
		*seen = append(*seen, string(b))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": "SUMMARY"}, "finish_reason": "stop"}},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCompactReplacesOldMessagesNearTheWindow(t *testing.T) {
	var calls atomic.Int32
	var seen []string
	srv := compactServer(t, &calls, &seen)
	c := New()
	c.SetAutoCompact(80, 0)
	acct := config.AccountConfig{ID: "a", Kind: config.KindAPIKey, BaseURL: srv.URL, AuthStyle: "none", ContextWindow: 1000}
	big := strings.Repeat("x", 3000) // about 750 tokens
	req := backend.ChatRequest{
		Model: "m", UpstreamModel: "m", SessionKey: "conv",
		Messages: []backend.Message{
			{Role: "system", Content: "be brief"},
			{Role: "user", Content: big},
			{Role: "assistant", Content: big},
			{Role: "user", Content: "latest question"},
		},
	}
	out := c.compactRequest(context.Background(), acct, "", req)
	if calls.Load() != 1 {
		t.Fatalf("summary calls = %d, want 1", calls.Load())
	}
	if len(out.Messages) != 3 || out.Messages[0].Content != "be brief" ||
		!strings.Contains(out.Messages[1].Content, "SUMMARY") || out.Messages[2].Content != "latest question" {
		t.Fatalf("messages = %+v", out.Messages)
	}
	if len(req.Messages) != 4 {
		t.Fatal("the caller's messages were changed")
	}

	// The next turn reuses the stored summary: no second summary call.
	req.Messages = append(req.Messages, backend.Message{Role: "assistant", Content: "ok"}, backend.Message{Role: "user", Content: "more"})
	out = c.compactRequest(context.Background(), acct, "", req)
	if calls.Load() != 1 {
		t.Fatalf("summary calls = %d after a follow-up, want 1", calls.Load())
	}
	if !strings.Contains(out.Messages[1].Content, "SUMMARY") || out.Messages[len(out.Messages)-1].Content != "more" {
		t.Fatalf("messages = %+v", out.Messages)
	}
}

func TestCompactLeavesSmallOrUnconfiguredRequests(t *testing.T) {
	var calls atomic.Int32
	var seen []string
	srv := compactServer(t, &calls, &seen)
	big := strings.Repeat("x", 3000)
	msgs := []backend.Message{{Role: "user", Content: big}, {Role: "assistant", Content: big}, {Role: "user", Content: "q"}}
	for name, tc := range map[string]struct {
		percent, window int
	}{"off": {0, 1000}, "no window": {80, 0}, "fits": {80, 100000}} {
		c := New()
		c.SetAutoCompact(tc.percent, 0)
		acct := config.AccountConfig{ID: "a", BaseURL: srv.URL, AuthStyle: "none", ContextWindow: tc.window}
		out := c.compactRequest(context.Background(), acct, "", backend.ChatRequest{SessionKey: "c", Messages: msgs})
		if len(out.Messages) != 3 {
			t.Errorf("%s: messages were changed", name)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("summary calls = %d, want 0", calls.Load())
	}
}

func TestCompactAtATokenCountNeedsNoWindow(t *testing.T) {
	var calls atomic.Int32
	var seen []string
	srv := compactServer(t, &calls, &seen)
	c := New()
	c.SetAutoCompact(0, 500)
	acct := config.AccountConfig{ID: "a", BaseURL: srv.URL, AuthStyle: "none"}
	big := strings.Repeat("x", 3000)
	out := c.compactRequest(context.Background(), acct, "", backend.ChatRequest{SessionKey: "c", Messages: []backend.Message{
		{Role: "user", Content: big}, {Role: "assistant", Content: big}, {Role: "user", Content: "q"},
	}})
	if calls.Load() != 1 || len(out.Messages) != 2 {
		t.Fatalf("calls = %d, messages = %+v", calls.Load(), out.Messages)
	}
}

func TestIdleCompactSummarizesPrefixAndReusesOnNextTurn(t *testing.T) {
	var calls atomic.Int32
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		n := calls.Add(1)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		reply := "FIRST REPLY"
		if n == 2 {
			reply = "IDLE SUMMARY"
		} else if n == 3 {
			reply = "SECOND REPLY"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": reply}, "finish_reason": "stop"}},
		})
	}))
	t.Cleanup(srv.Close)

	c := New()
	defer c.Close()
	c.SetAutoCompactIdle(40 * time.Millisecond)

	acct := config.AccountConfig{ID: "a", Kind: config.KindAPIKey, BaseURL: srv.URL, AuthStyle: "none"}
	big := strings.Repeat("x", 36000) // ~9000 tokens, above minIdleCompactTokens
	turn1 := backend.ChatRequest{
		Model: "m", UpstreamModel: "m", SessionKey: "conv-idle",
		Messages: []backend.Message{
			{Role: "system", Content: "be brief"},
			{Role: "user", Content: big},
		},
	}
	resp, err := c.Complete(context.Background(), acct, "", turn1)
	if err != nil || resp == nil || resp.Content != "FIRST REPLY" {
		t.Fatalf("turn 1 = %+v, err = %v", resp, err)
	}

	// Wait for the idle compaction call to fire.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && calls.Load() < 2 {
		time.Sleep(10 * time.Millisecond)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls after idle = %d, want 2", calls.Load())
	}

	// Verify the idle compaction request preserved the exact conversation prefix
	// (system + big user message + FIRST REPLY) and appended compactPrompt.
	mu.Lock()
	compactBody := bodies[1]
	mu.Unlock()
	var parsed struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(compactBody), &parsed); err != nil {
		t.Fatalf("unmarshal compact body: %v", err)
	}
	if len(parsed.Messages) != 4 ||
		parsed.Messages[0].Content != "be brief" ||
		parsed.Messages[1].Content != big ||
		parsed.Messages[2].Role != "assistant" || parsed.Messages[2].Content != "FIRST REPLY" ||
		parsed.Messages[3].Role != "user" || !strings.Contains(parsed.Messages[3].Content, "Summarize the conversation") {
		t.Fatalf("idle compact messages = %+v", parsed.Messages)
	}

	// Turn 2 should reuse the proactively computed summary without another
	// summary call, even with AutoCompactPercent and AutoCompactTokens off.
	turn2 := backend.ChatRequest{
		Model: "m", UpstreamModel: "m", SessionKey: "conv-idle",
		Messages: []backend.Message{
			{Role: "system", Content: "be brief"},
			{Role: "user", Content: big},
			{Role: "assistant", Content: "FIRST REPLY"},
			{Role: "user", Content: "next question"},
		},
	}
	// Disable further idle compaction before turn 2 so call count stays exact.
	c.SetAutoCompactIdle(0)
	resp, err = c.Complete(context.Background(), acct, "", turn2)
	if err != nil || resp == nil || resp.Content != "SECOND REPLY" {
		t.Fatalf("turn 2 = %+v, err = %v", resp, err)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls after turn 2 = %d, want 3 (no extra summary call)", calls.Load())
	}
	mu.Lock()
	turn2Body := bodies[2]
	mu.Unlock()
	if !strings.Contains(turn2Body, "IDLE SUMMARY") || strings.Contains(turn2Body, big) {
		t.Fatalf("turn 2 body did not reuse idle summary: len=%d", len(turn2Body))
	}
}

func TestScheduleIdleCompactCancelsSupersededInFlight(t *testing.T) {
	c := New()
	defer c.Close()
	c.SetAutoCompactIdle(time.Hour)
	if !c.idleCompactEnabled() {
		t.Fatal("expected idleCompactEnabled to be true")
	}

	var cancelled atomic.Bool
	key := "sess-1|acct-1"
	c.compact.mu.Lock()
	c.compact.idle = map[string]*idleCompactEntry{
		key: {
			done:   make(chan struct{}),
			cancel: func() { cancelled.Store(true) },
		},
	}
	c.compact.mu.Unlock()

	acct := config.AccountConfig{ID: "acct-1"}
	big := strings.Repeat("x", 36000)
	req := backend.ChatRequest{
		SessionKey: "sess-1",
		Messages:   []backend.Message{{Role: "user", Content: big}},
	}
	c.scheduleIdleCompact(acct, "", req, req, "reply", false)
	if !cancelled.Load() {
		t.Fatal("expected superseded in-flight idle compaction to be cancelled")
	}

	c.SetAutoCompactIdle(0)
	if c.idleCompactEnabled() {
		t.Fatal("expected idleCompactEnabled to be false when idle delay is 0")
	}
}
