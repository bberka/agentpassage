package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/usage"
)

func TestAccountSwitchTrackingCrossTurnSessionSwitch(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{ID: "ds-a", Name: "a", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, MaxConcurrency: 4, Models: []string{"deepseek-chat"}},
		{ID: "ds-b", Name: "b", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, MaxConcurrency: 4, Models: []string{"deepseek-chat"}},
	}
	cfg.Routing = []config.RoutingRule{
		{
			Pattern:                     "deepseek/*",
			Strategy:                    config.StrategyFailover,
			AllowCrossAccountRetryOn429: true,
		},
	}

	var failA atomic.Bool
	fb := &fakeBackend{
		onComplete: func(_ context.Context, acct config.AccountConfig, req backend.ChatRequest) (*backend.ChatResponse, error) {
			if acct.ID == "ds-a" && failA.Load() {
				return nil, &backend.BackendError{Kind: backend.ErrKindRateLimit, StatusCode: 429, Message: "quota exceeded"}
			}
			return &backend.ChatResponse{
				ID:           "resp-" + acct.ID,
				Model:        req.Model,
				Content:      "ok from " + acct.ID,
				FinishReason: "stop",
				Usage:        backend.Usage{PromptTokens: 12000, CompletionTokens: 100, TotalTokens: 12100, CacheReadTokens: 0},
			}, nil
		},
	}
	srv := newFakeGatewayServer(t, cfg, fb)
	t.Cleanup(func() { _ = srv.Usage().Close() })
	h := srv.Handler()

	sendTurn := func() {
		t.Helper()
		body := `{"model":"deepseek/deepseek-chat","messages":[{"role":"user","content":"hello"}],"stream":false}`
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer apx-test-key")
		req.Header.Set("X-Session-ID", "conv-1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
		}
	}

	// Turn 1: pins session conv-1 to deepseek/a (not switched).
	sendTurn()
	// Account A hits rate limit -> Turn 2 switches to deepseek/b and causes a cache drop.
	failA.Store(true)
	sendTurn()
	// Turn 3: stays pinned on deepseek/b (not switched).
	sendTurn()

	sum := srv.Usage().Summary()
	if sum.TotalRequests != 3 {
		t.Fatalf("TotalRequests = %d, want 3", sum.TotalRequests)
	}
	if sum.AccountSwitches != 1 {
		t.Errorf("AccountSwitches = %d, want 1", sum.AccountSwitches)
	}
	if sum.SwitchCacheDrops != 1 {
		t.Errorf("SwitchCacheDrops = %d, want 1", sum.SwitchCacheDrops)
	}
	// Recent is newest-first: [Turn 3, Turn 2, Turn 1].
	if len(sum.Recent) != 3 {
		t.Fatalf("len(Recent) = %d, want 3", len(sum.Recent))
	}
	if sum.Recent[0].AccountSwitched {
		t.Errorf("Turn 3 should not be marked switched: %+v", sum.Recent[0])
	}
	if !sum.Recent[1].AccountSwitched || sum.Recent[1].PrevAccount != "deepseek/a" || sum.Recent[1].Account != "deepseek/b" {
		t.Errorf("Turn 2 = %+v, want AccountSwitched=true PrevAccount=deepseek/a Account=deepseek/b", sum.Recent[1])
	}
	if sum.Recent[2].AccountSwitched {
		t.Errorf("Turn 1 should not be marked switched: %+v", sum.Recent[2])
	}
}

func TestAccountSwitchTrackingStreamFailoverAndUsageHub(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{ID: "ds-a", Name: "a", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, MaxConcurrency: 4, Models: []string{"deepseek-chat"}},
		{ID: "ds-b", Name: "b", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, MaxConcurrency: 4, Models: []string{"deepseek-chat"}},
	}
	cfg.Routing = []config.RoutingRule{
		{
			Pattern:                     "deepseek/*",
			Strategy:                    config.StrategyFailover,
			AllowCrossAccountRetryOn429: true,
		},
	}

	fb := &fakeBackend{
		onStream: func(_ context.Context, acct config.AccountConfig, _ backend.ChatRequest, cb backend.StreamCallback) error {
			if acct.ID == "ds-a" {
				return &backend.BackendError{Kind: backend.ErrKindRateLimit, StatusCode: 429, Message: "rate limit"}
			}
			_ = cb(backend.StreamChunk{
				Delta:        "hello",
				FinishReason: "stop",
				Usage:        &backend.Usage{PromptTokens: 9500, CompletionTokens: 50, TotalTokens: 9550, CacheReadTokens: 0},
			})
			return nil
		},
	}
	srv := newFakeGatewayServer(t, cfg, fb)
	t.Cleanup(func() { _ = srv.Usage().Close() })
	h := srv.Handler()

	// Stream via OpenAI SSE endpoint without a session key: in-turn failover from ds-a -> ds-b.
	body := `{"model":"deepseek/deepseek-chat","messages":[{"role":"user","content":"hello"}],"stream":true}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer apx-test-key")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("stream status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	// Verify /admin/usage JSON exposes switch metrics.
	usageReq := httptest.NewRequest(http.MethodGet, "/admin/usage", nil)
	usageReq.Header.Set("Authorization", "Bearer apx-test-key")
	usageRec := httptest.NewRecorder()
	h.ServeHTTP(usageRec, usageReq)
	if usageRec.Code != http.StatusOK {
		t.Fatalf("GET /admin/usage status = %d, want 200", usageRec.Code)
	}
	var sum usage.Summary
	if err := json.Unmarshal(usageRec.Body.Bytes(), &sum); err != nil {
		t.Fatalf("decode /admin/usage: %v", err)
	}
	if sum.AccountSwitches != 1 || sum.SwitchCacheDrops != 1 {
		t.Errorf("summary switches/drops = %d/%d, want 1/1", sum.AccountSwitches, sum.SwitchCacheDrops)
	}
	if len(sum.Recent) != 1 || !sum.Recent[0].AccountSwitched || sum.Recent[0].PrevAccount != "deepseek/a" {
		t.Errorf("recent[0] = %+v, want switched from deepseek/a", sum.Recent)
	}

	// Verify /usage HTML includes switch drop rendering.
	hubRec := httptest.NewRecorder()
	h.ServeHTTP(hubRec, httptest.NewRequest(http.MethodGet, "/usage", nil))
	html := hubRec.Body.String()
	for _, want := range []string{"switch_cache_drops", "account_switched", "switch drop", "Switched from "} {
		if !strings.Contains(html, want) {
			t.Errorf("GET /usage missing %q", want)
		}
	}
}
