package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

func TestStreamDirectMidTurnAutoContinueOnQuotaLimit(t *testing.T) {
	var mu sync.Mutex
	var secondMsgs []backend.Message

	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Part one.\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"error\":{\"type\":\"rate_limit_error\",\"message\":\"Weekly limit reached. Resets in 3d 4h.\"}}\n\n")
	}))
	defer first.Close()

	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []backend.Message `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		secondMsgs = body.Messages
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Part two.\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer second.Close()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Server.LocalKey = "apx-test-key"
	cfg.Accounts = []config.AccountConfig{
		{
			ID: "deepseek-a", Name: "a", Kind: config.KindAPIKey, Backend: "deepseek",
			BaseURL: first.URL + "/v1", Enabled: true, MaxConcurrency: 4, Models: []string{"deepseek-chat"},
		},
		{
			ID: "deepseek-b", Name: "b", Kind: config.KindAPIKey, Backend: "deepseek",
			BaseURL: second.URL + "/v1", Enabled: true, MaxConcurrency: 4, Models: []string{"deepseek-chat"},
		},
	}
	cfg.Routing = []config.RoutingRule{{
		Pattern:                     "deepseek/*",
		Strategy:                    config.StrategyFailover,
		AllowCrossAccountRetryOn429: true,
	}}
	sec := secrets.NewFileOnly(dir)
	_ = sec.Set("deepseek-a", "sk-a")
	_ = sec.Set("deepseek-b", "sk-b")
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(20, dir, sec.KnownSecrets)
	defer logs.Close()
	srv := New(dir, cfg, sec, reg, logs)

	var out strings.Builder
	acct, err := srv.StreamDirect(context.Background(), backend.ChatRequest{
		Model:      "deepseek/deepseek-chat",
		SessionKey: "conv-midturn",
		Messages:   []backend.Message{{Role: "user", Content: "finish the task"}},
	}, func(ch backend.StreamChunk) error {
		out.WriteString(ch.Delta)
		return nil
	})
	if err != nil {
		t.Fatalf("StreamDirect: %v", err)
	}
	if acct != "deepseek/b" {
		t.Fatalf("served by %q, want deepseek/b", acct)
	}
	if got := out.String(); got != "Part one.\n\nPart two." {
		t.Fatalf("streamed output = %q, want %q", got, "Part one.\n\nPart two.")
	}

	mu.Lock()
	msgs := append([]backend.Message(nil), secondMsgs...)
	mu.Unlock()
	if len(msgs) != 3 {
		t.Fatalf("second account messages = %+v, want 3 messages", msgs)
	}
	if msgs[1].Role != "assistant" || msgs[1].Content != "Part one." {
		t.Fatalf("partial assistant handoff = %+v", msgs[1])
	}
	if msgs[2].Role != "user" || msgs[2].Content != backend.MidTurnContinuePrompt {
		t.Fatalf("continue prompt handoff = %+v", msgs[2])
	}
}

func TestStreamDirectMidTurnNonRateLimitErrorDoesNotContinue(t *testing.T) {
	secondCalled := false
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Part one.\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"error\":{\"type\":\"server_error\",\"message\":\"internal failure\"}}\n\n")
	}))
	defer first.Close()

	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondCalled = true
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Part two.\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer second.Close()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Server.LocalKey = "apx-test-key"
	cfg.Accounts = []config.AccountConfig{
		{
			ID: "deepseek-a", Name: "a", Kind: config.KindAPIKey, Backend: "deepseek",
			BaseURL: first.URL + "/v1", Enabled: true, MaxConcurrency: 4, Models: []string{"deepseek-chat"},
		},
		{
			ID: "deepseek-b", Name: "b", Kind: config.KindAPIKey, Backend: "deepseek",
			BaseURL: second.URL + "/v1", Enabled: true, MaxConcurrency: 4, Models: []string{"deepseek-chat"},
		},
	}
	cfg.Routing = []config.RoutingRule{{
		Pattern:                     "deepseek/*",
		Strategy:                    config.StrategyFailover,
		AllowCrossAccountRetryOn429: true,
	}}
	sec := secrets.NewFileOnly(dir)
	_ = sec.Set("deepseek-a", "sk-a")
	_ = sec.Set("deepseek-b", "sk-b")
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(20, dir, sec.KnownSecrets)
	defer logs.Close()
	srv := New(dir, cfg, sec, reg, logs)

	_, err := srv.StreamDirect(context.Background(), backend.ChatRequest{
		Model:      "deepseek/deepseek-chat",
		SessionKey: "conv-midturn-err",
		Messages:   []backend.Message{{Role: "user", Content: "finish the task"}},
	}, func(backend.StreamChunk) error { return nil })
	if err == nil {
		t.Fatal("expected error on non-rate-limit mid-turn failure")
	}
	if secondCalled {
		t.Fatal("second account must not be called after non-rate-limit mid-turn error")
	}
}

func TestStreamDirectMidTurnRespectsWaitForReset(t *testing.T) {
	secondCalled := false
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Part one.\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"error\":{\"type\":\"rate_limit_error\",\"message\":\"Weekly limit reached. Resets in 3d 4h.\"}}\n\n")
	}))
	defer first.Close()

	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondCalled = true
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Part two.\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer second.Close()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Server.LocalKey = "apx-test-key"
	cfg.Sessions.WaitForResetWhenExhausted = true
	cfg.Accounts = []config.AccountConfig{
		{
			ID: "deepseek-a", Name: "a", Kind: config.KindAPIKey, Backend: "deepseek",
			BaseURL: first.URL + "/v1", Enabled: true, MaxConcurrency: 4, Models: []string{"deepseek-chat"},
		},
		{
			ID: "deepseek-b", Name: "b", Kind: config.KindAPIKey, Backend: "deepseek",
			BaseURL: second.URL + "/v1", Enabled: true, MaxConcurrency: 4, Models: []string{"deepseek-chat"},
		},
	}
	cfg.Routing = []config.RoutingRule{{
		Pattern:                     "deepseek/*",
		Strategy:                    config.StrategyFailover,
		AllowCrossAccountRetryOn429: true,
	}}
	sec := secrets.NewFileOnly(dir)
	_ = sec.Set("deepseek-a", "sk-a")
	_ = sec.Set("deepseek-b", "sk-b")
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(20, dir, sec.KnownSecrets)
	defer logs.Close()
	srv := New(dir, cfg, sec, reg, logs)
	srv.pool.PinSession("conv-wait", "deepseek-a")

	_, err := srv.StreamDirect(context.Background(), backend.ChatRequest{
		Model:      "deepseek/deepseek-chat",
		SessionKey: "conv-wait",
		Messages:   []backend.Message{{Role: "user", Content: "finish the task"}},
	}, func(backend.StreamChunk) error { return nil })
	if err == nil {
		t.Fatal("expected error when wait_for_reset_when_exhausted is enabled")
	}
	if secondCalled {
		t.Fatal("second account must not be called when wait_for_reset_when_exhausted is enabled")
	}
}
