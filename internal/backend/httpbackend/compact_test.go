package httpbackend

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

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
