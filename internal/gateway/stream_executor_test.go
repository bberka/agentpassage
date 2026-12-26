package gateway

import (
	"bytes"
	"context"
	"encoding/json"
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

type fakeBackendCall struct {
	Account config.AccountConfig
	Req     backend.ChatRequest
}

type fakeBackend struct {
	mu         sync.Mutex
	calls      []fakeBackendCall
	onComplete func(ctx context.Context, acct config.AccountConfig, req backend.ChatRequest) (*backend.ChatResponse, error)
	onStream   func(ctx context.Context, acct config.AccountConfig, req backend.ChatRequest, cb backend.StreamCallback) error
}

var _ backend.Backend = (*fakeBackend)(nil)

func (f *fakeBackend) Discover(_ context.Context, acct config.AccountConfig, _ backend.DiscoverOptions) (backend.DiscoveryResult, error) {
	return backend.DiscoveryResult{Models: acct.Models}, nil
}

func (f *fakeBackend) Test(_ context.Context, acct config.AccountConfig) ([]string, error) {
	return acct.Models, nil
}

func (f *fakeBackend) Complete(ctx context.Context, acct config.AccountConfig, req backend.ChatRequest) (*backend.ChatResponse, error) {
	f.mu.Lock()
	f.calls = append(f.calls, fakeBackendCall{Account: acct, Req: req})
	fn := f.onComplete
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, acct, req)
	}
	return &backend.ChatResponse{Content: "ok", FinishReason: "stop"}, nil
}

func (f *fakeBackend) Stream(ctx context.Context, acct config.AccountConfig, req backend.ChatRequest, cb backend.StreamCallback) error {
	f.mu.Lock()
	f.calls = append(f.calls, fakeBackendCall{Account: acct, Req: req})
	fn := f.onStream
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, acct, req, cb)
	}
	return nil
}

func (f *fakeBackend) recordedCalls() []fakeBackendCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeBackendCall(nil), f.calls...)
}

func newFakeGatewayServer(t *testing.T, cfg *config.Config, fb backend.Backend) *Server {
	t.Helper()
	dir := t.TempDir()
	cfg.Server.LocalKey = "apx-test-key"
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	t.Cleanup(func() { logs.Close() })
	srv := New(dir, cfg, sec, reg, logs)
	t.Cleanup(func() { _ = srv.usage.Close() })
	srv.backends[config.KindAPIKey] = fb
	srv.backends[config.KindACP] = fb
	srv.backends[config.KindCLI] = fb
	return srv
}

func TestExecuteStreamFailoverAcrossAccountsAndModels(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{ID: "p-a", Name: "a", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, MaxConcurrency: 4, Models: []string{"primary-model"}},
		{ID: "p-b", Name: "b", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, MaxConcurrency: 4, Models: []string{"primary-model"}},
		{ID: "f-a", Name: "fb", Kind: config.KindAPIKey, Backend: "openai", Enabled: true, MaxConcurrency: 4, Models: []string{"fallback-model"}},
	}
	cfg.Routing = []config.RoutingRule{
		{
			Pattern:                     "deepseek/*",
			Strategy:                    config.StrategyFailover,
			AllowCrossAccountRetryOn429: true,
			FallbackModels:              []string{"openai/fallback-model"},
			FallbackOn:                  []string{"rate_limit", "transient"},
		},
	}

	fb := &fakeBackend{
		onStream: func(_ context.Context, acct config.AccountConfig, req backend.ChatRequest, cb backend.StreamCallback) error {
			switch acct.ID {
			case "p-a":
				return &backend.BackendError{Kind: backend.ErrKindTransient, StatusCode: 503, Message: "upstream busy"}
			case "p-b":
				return &backend.BackendError{Kind: backend.ErrKindRateLimit, StatusCode: 429, Message: "quota exceeded"}
			case "f-a":
				_ = cb(backend.StreamChunk{Delta: "served by fallback", FinishReason: "stop", Usage: &backend.Usage{PromptTokens: 5, CompletionTokens: 3, TotalTokens: 8}})
				return nil
			default:
				t.Fatalf("unexpected account %s", acct.ID)
				return nil
			}
		},
	}
	srv := newFakeGatewayServer(t, cfg, fb)
	plan, err := srv.router.Resolve("deepseek/primary-model")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	var gotText strings.Builder
	var gotAttempt streamAttempt
	res, err := srv.executeStream(context.Background(), streamTurnOptions{
		PrimaryPlan: plan,
		Req: backend.ChatRequest{
			Model:      "deepseek/primary-model",
			SessionKey: "sess-failover",
			Messages:   []backend.Message{{Role: "user", Content: "hello"}},
		},
		AllowMidTurnContinue: true,
		OnChunk: func(attempt streamAttempt, ch backend.StreamChunk) error {
			gotAttempt = attempt
			gotText.WriteString(ch.Delta)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("executeStream: %v", err)
	}
	if gotText.String() != "served by fallback" {
		t.Fatalf("text = %q, want %q", gotText.String(), "served by fallback")
	}
	if res.account != "openai/fb" || res.model != "openai/fallback-model" {
		t.Fatalf("result = (%s, %s), want (openai/fb, openai/fallback-model)", res.account, res.model)
	}
	if gotAttempt.FallbackFrom != "deepseek/primary-model" {
		t.Fatalf("FallbackFrom = %q, want deepseek/primary-model", gotAttempt.FallbackFrom)
	}
	if res.usage == nil || res.usage.TotalTokens != 8 {
		t.Fatalf("usage = %+v, want total=8", res.usage)
	}
	calls := fb.recordedCalls()
	if len(calls) != 3 || calls[0].Account.ID != "p-a" || calls[1].Account.ID != "p-b" || calls[2].Account.ID != "f-a" {
		t.Fatalf("unexpected call sequence: %d calls", len(calls))
	}
}

func TestExecuteStreamMidTurnContinuePartialReply(t *testing.T) {
	t.Run("api_key appends assistant and continue messages", func(t *testing.T) {
		cfg := config.Default()
		cfg.Accounts = []config.AccountConfig{
			{ID: "api-a", Name: "a", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, MaxConcurrency: 4, Models: []string{"m"}},
			{ID: "api-b", Name: "b", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, MaxConcurrency: 4, Models: []string{"m"}},
		}
		cfg.Routing = []config.RoutingRule{{
			Pattern:                     "deepseek/*",
			Strategy:                    config.StrategyFailover,
			AllowCrossAccountRetryOn429: true,
		}}

		fb := &fakeBackend{
			onStream: func(_ context.Context, acct config.AccountConfig, req backend.ChatRequest, cb backend.StreamCallback) error {
				if acct.ID == "api-a" {
					_ = cb(backend.StreamChunk{Delta: "First half."})
					return &backend.BackendError{Kind: backend.ErrKindRateLimit, StatusCode: 429, Message: "limit reached"}
				}
				_ = cb(backend.StreamChunk{Delta: "Second half.", FinishReason: "stop"})
				return nil
			},
		}
		srv := newFakeGatewayServer(t, cfg, fb)

		var out strings.Builder
		acct, err := srv.StreamDirect(context.Background(), backend.ChatRequest{
			Model:      "deepseek/m",
			SessionKey: "midturn-api",
			Messages:   []backend.Message{{Role: "user", Content: "go"}},
		}, func(ch backend.StreamChunk) error {
			out.WriteString(ch.Delta)
			return nil
		})
		if err != nil {
			t.Fatalf("StreamDirect: %v", err)
		}
		if acct != "deepseek/b" {
			t.Fatalf("acct = %q, want deepseek/b", acct)
		}
		if out.String() != "First half.\n\nSecond half." {
			t.Fatalf("out = %q, want %q", out.String(), "First half.\n\nSecond half.")
		}
		calls := fb.recordedCalls()
		if len(calls) != 2 {
			t.Fatalf("calls = %d, want 2", len(calls))
		}
		if calls[1].Req.PartialReply != "First half." {
			t.Fatalf("PartialReply = %q, want %q", calls[1].Req.PartialReply, "First half.")
		}
		if len(calls[1].Req.Messages) != 3 ||
			calls[1].Req.Messages[1].Role != "assistant" || calls[1].Req.Messages[1].Content != "First half." ||
			calls[1].Req.Messages[2].Role != "user" || calls[1].Req.Messages[2].Content != backend.MidTurnContinuePrompt {
			t.Fatalf("unexpected continuation messages: %+v", calls[1].Req.Messages)
		}
	})

	t.Run("acp preserves messages and passes PartialReply", func(t *testing.T) {
		cfg := config.Default()
		cfg.Accounts = []config.AccountConfig{
			{ID: "acp-a", Name: "a", Kind: config.KindACP, Backend: "claude", Enabled: true, MaxConcurrency: 4, Models: []string{"sonnet"}},
			{ID: "acp-b", Name: "b", Kind: config.KindACP, Backend: "claude", Enabled: true, MaxConcurrency: 4, Models: []string{"sonnet"}},
		}
		cfg.Routing = []config.RoutingRule{{
			Pattern:                     "claude/*",
			Strategy:                    config.StrategyFailover,
			AllowCrossAccountRetryOn429: true,
		}}

		fb := &fakeBackend{
			onStream: func(_ context.Context, acct config.AccountConfig, req backend.ChatRequest, cb backend.StreamCallback) error {
				if acct.ID == "acp-a" {
					_ = cb(backend.StreamChunk{Delta: "Line one\n"})
					return &backend.BackendError{Kind: backend.ErrKindRateLimit, Message: "quota exhausted"}
				}
				_ = cb(backend.StreamChunk{Delta: "Line two", FinishReason: "stop"})
				return nil
			},
		}
		srv := newFakeGatewayServer(t, cfg, fb)

		var out strings.Builder
		_, err := srv.StreamDirect(context.Background(), backend.ChatRequest{
			Model:      "claude/sonnet",
			SessionKey: "midturn-acp",
			Messages:   []backend.Message{{Role: "user", Content: "go"}},
		}, func(ch backend.StreamChunk) error {
			out.WriteString(ch.Delta)
			return nil
		})
		if err != nil {
			t.Fatalf("StreamDirect: %v", err)
		}
		if out.String() != "Line one\nLine two" {
			t.Fatalf("out = %q, want %q", out.String(), "Line one\nLine two")
		}
		calls := fb.recordedCalls()
		if len(calls) != 2 {
			t.Fatalf("calls = %d, want 2", len(calls))
		}
		if calls[1].Req.PartialReply != "Line one\n" {
			t.Fatalf("PartialReply = %q, want %q", calls[1].Req.PartialReply, "Line one\n")
		}
		if len(calls[1].Req.Messages) != 1 {
			t.Fatalf("ACP messages should remain length 1, got %+v", calls[1].Req.Messages)
		}
	})

	t.Run("tool calls block mid-turn continue", func(t *testing.T) {
		cfg := config.Default()
		cfg.Accounts = []config.AccountConfig{
			{ID: "api-a", Name: "a", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, MaxConcurrency: 4, Models: []string{"m"}},
			{ID: "api-b", Name: "b", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, MaxConcurrency: 4, Models: []string{"m"}},
		}
		cfg.Routing = []config.RoutingRule{{
			Pattern:                     "deepseek/*",
			Strategy:                    config.StrategyFailover,
			AllowCrossAccountRetryOn429: true,
		}}

		fb := &fakeBackend{
			onStream: func(_ context.Context, acct config.AccountConfig, _ backend.ChatRequest, cb backend.StreamCallback) error {
				if acct.ID == "api-a" {
					_ = cb(backend.StreamChunk{
						Delta:     "calling tool",
						ToolCalls: []backend.ToolCallDelta{{Index: 0, ID: "call_1", Name: "read_file"}},
					})
					return &backend.BackendError{Kind: backend.ErrKindRateLimit, StatusCode: 429, Message: "limit"}
				}
				t.Fatal("second account must not be called after tool calls were emitted")
				return nil
			},
		}
		srv := newFakeGatewayServer(t, cfg, fb)
		_, err := srv.StreamDirect(context.Background(), backend.ChatRequest{
			Model:      "deepseek/m",
			SessionKey: "midturn-tools",
			Messages:   []backend.Message{{Role: "user", Content: "go"}},
		}, func(backend.StreamChunk) error { return nil })
		if err == nil {
			t.Fatal("expected rate limit error")
		}
	})
}

func TestExecuteStreamPrivacyFlushAcrossChunks(t *testing.T) {
	cfg := config.Default()
	cfg.Privacy = config.PrivacyConfig{Enabled: true, RedactEmails: true}
	cfg.Accounts = []config.AccountConfig{
		{ID: "api-a", Name: "a", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, MaxConcurrency: 4, Models: []string{"m"}},
	}

	var sawRedacted string
	fb := &fakeBackend{
		onStream: func(_ context.Context, _ config.AccountConfig, req backend.ChatRequest, cb backend.StreamCallback) error {
			sawRedacted = req.Messages[0].Content
			// Split the redacted placeholder across two chunks and omit FinishReason
			// so end-of-stream tail flush is also exercised.
			mid := len(sawRedacted) / 2
			_ = cb(backend.StreamChunk{Delta: sawRedacted[:mid]})
			_ = cb(backend.StreamChunk{Delta: sawRedacted[mid:] + " [tail"})
			return nil
		},
	}
	srv := newFakeGatewayServer(t, cfg, fb)

	var out strings.Builder
	_, err := srv.StreamDirect(context.Background(), backend.ChatRequest{
		Model:      "deepseek/m",
		SessionKey: "priv-flush",
		Messages:   []backend.Message{{Role: "user", Content: "Contact alice@example.com now"}},
	}, func(ch backend.StreamChunk) error {
		out.WriteString(ch.Delta)
		return nil
	})
	if err != nil {
		t.Fatalf("StreamDirect: %v", err)
	}
	if strings.Contains(sawRedacted, "alice@example.com") {
		t.Fatalf("upstream received unredacted email: %q", sawRedacted)
	}
	want := "Contact alice@example.com now [tail"
	if out.String() != want {
		t.Fatalf("restored output = %q, want %q", out.String(), want)
	}
}

func TestExecuteStreamOpenAIAndAnthropicSSEViaFakeBackend(t *testing.T) {
	for _, tc := range []struct {
		name     string
		path     string
		wantText string
		wantErr  string
	}{
		{name: "openai", path: "/v1/chat/completions", wantText: "hello alice@example.com", wantErr: "upstream_error"},
		{name: "anthropic", path: "/v1/messages", wantText: "hello alice@example.com", wantErr: "event: error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Privacy = config.PrivacyConfig{Enabled: true, RedactEmails: true}
			cfg.Accounts = []config.AccountConfig{
				{ID: "api-a", Name: "a", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, MaxConcurrency: 4, Models: []string{"m"}},
				{ID: "api-b", Name: "b", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, MaxConcurrency: 4, Models: []string{"m"}},
			}
			cfg.Routing = []config.RoutingRule{{Pattern: "deepseek/*", Strategy: config.StrategyFailover}}

			failAfterStart := false
			fb := &fakeBackend{
				onStream: func(_ context.Context, acct config.AccountConfig, req backend.ChatRequest, cb backend.StreamCallback) error {
					if failAfterStart {
						_ = cb(backend.StreamChunk{Delta: "partial"})
						return &backend.BackendError{Kind: backend.ErrKindTransient, StatusCode: 502, Message: "dropped"}
					}
					if acct.ID == "api-a" {
						return &backend.BackendError{Kind: backend.ErrKindTransient, StatusCode: 503, Message: "retry me"}
					}
					msg := req.Messages[0].Content
					mid := len(msg) / 2
					_ = cb(backend.StreamChunk{Delta: msg[:mid]})
					_ = cb(backend.StreamChunk{Delta: msg[mid:], FinishReason: "stop", Usage: &backend.Usage{PromptTokens: 4, CompletionTokens: 6, TotalTokens: 10}})
					return nil
				},
			}
			srv := newFakeGatewayServer(t, cfg, fb)
			ts := httptest.NewServer(srv.Handler())
			defer ts.Close()

			post := func(content string) (int, string, http.Header) {
				body, _ := json.Marshal(map[string]any{
					"model": "deepseek/m", "stream": true, "max_tokens": 32,
					"messages": []map[string]string{{"role": "user", "content": content}},
				})
				req, _ := http.NewRequest(http.MethodPost, ts.URL+tc.path, bytes.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+cfg.Server.LocalKey)
				req.Header.Set("Content-Type", "application/json")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatalf("POST %s: %v", tc.path, err)
				}
				defer resp.Body.Close()
				var buf bytes.Buffer
				_, _ = buf.ReadFrom(resp.Body)
				return resp.StatusCode, buf.String(), resp.Header
			}

			// Failover before headers + privacy restoration across split chunks.
			status, out, hdr := post("hello alice@example.com")
			if status != http.StatusOK {
				t.Fatalf("status = %d, body = %s", status, out)
			}
			if hdr.Get("X-Apx-Account") != "deepseek/b" {
				t.Fatalf("X-Apx-Account = %q, want deepseek/b", hdr.Get("X-Apx-Account"))
			}
			if !strings.Contains(out, "alice@example.com") {
				t.Fatalf("SSE output did not restore email: %s", out)
			}

			// Mid-stream error after headers emits wire error event without retrying.
			failAfterStart = true
			status, out, _ = post("trigger mid-stream error")
			if status != http.StatusOK {
				t.Fatalf("mid-stream error status = %d, want 200 SSE", status)
			}
			if !strings.Contains(out, tc.wantErr) {
				t.Fatalf("SSE output missing %q: %s", tc.wantErr, out)
			}
		})
	}
}

func TestOpenAIStreamDropsWhitespaceOnlyContentOnToolRounds(t *testing.T) {
	for _, tc := range []struct {
		name      string
		chunks    []backend.StreamChunk
		wantText  string
		wantCalls bool
	}{
		{
			name: "tool round with leading whitespace",
			chunks: []backend.StreamChunk{
				{Delta: "\n\n"},
				{ToolCalls: []backend.ToolCallDelta{{Index: 0, ID: "c1", Name: "bash", Arguments: "{"}}},
				{ToolCalls: []backend.ToolCallDelta{{Index: 0, Arguments: "\"cmd\":\"ls\"}"}}},
				{FinishReason: "tool_calls"},
			},
			wantText:  "",
			wantCalls: true,
		},
		{
			name: "tool round with whitespace split across chunks",
			chunks: []backend.StreamChunk{
				{Delta: "\n"},
				{Delta: "\n"},
				{ToolCalls: []backend.ToolCallDelta{{Index: 0, ID: "c1", Name: "bash", Arguments: "{}"}}},
				{FinishReason: "tool_calls"},
			},
			wantText:  "",
			wantCalls: true,
		},
		{
			name: "real text after whitespace keeps both",
			chunks: []backend.StreamChunk{
				{Delta: "\n\n"},
				{Delta: "hello"},
				{FinishReason: "stop"},
			},
			wantText: "\n\nhello",
		},
		{
			name: "whitespace-only plain response is preserved",
			chunks: []backend.StreamChunk{
				{Delta: "\n\n"},
				{FinishReason: "stop"},
			},
			wantText: "\n\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Accounts = []config.AccountConfig{
				{ID: "api-a", Name: "a", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, MaxConcurrency: 4, Models: []string{"m"}},
			}
			fb := &fakeBackend{
				onStream: func(_ context.Context, _ config.AccountConfig, _ backend.ChatRequest, cb backend.StreamCallback) error {
					for _, ch := range tc.chunks {
						if err := cb(ch); err != nil {
							return err
						}
					}
					return nil
				},
			}
			srv := newFakeGatewayServer(t, cfg, fb)
			ts := httptest.NewServer(srv.Handler())
			defer ts.Close()

			body, _ := json.Marshal(map[string]any{
				"model": "deepseek/m", "stream": true, "max_tokens": 32,
				"messages": []map[string]string{{"role": "user", "content": "hi"}},
				"tools":    []map[string]any{{"type": "function", "function": map[string]any{"name": "bash", "parameters": map[string]any{"type": "object"}}}},
			})
			req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/chat/completions", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+cfg.Server.LocalKey)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("POST /v1/chat/completions: %v", err)
			}
			defer resp.Body.Close()
			var buf bytes.Buffer
			_, _ = buf.ReadFrom(resp.Body)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, body = %s", resp.StatusCode, buf.String())
			}

			var gotText strings.Builder
			gotCalls := false
			for _, line := range strings.Split(buf.String(), "\n") {
				if !strings.HasPrefix(line, "data: ") {
					continue
				}
				data := strings.TrimSpace(strings.TrimPrefix(line, "data: "))
				if data == "[DONE]" {
					continue
				}
				var ev struct {
					Choices []struct {
						Delta struct {
							Content   string          `json:"content"`
							ToolCalls json.RawMessage `json:"tool_calls"`
						} `json:"delta"`
					} `json:"choices"`
				}
				if err := json.Unmarshal([]byte(data), &ev); err != nil {
					t.Fatalf("invalid SSE chunk %q: %v", data, err)
				}
				if len(ev.Choices) == 0 {
					continue
				}
				gotText.WriteString(ev.Choices[0].Delta.Content)
				if len(ev.Choices[0].Delta.ToolCalls) > 0 && string(ev.Choices[0].Delta.ToolCalls) != "null" {
					gotCalls = true
				}
			}
			if gotText.String() != tc.wantText {
				t.Fatalf("content = %q, want %q", gotText.String(), tc.wantText)
			}
			if gotCalls != tc.wantCalls {
				t.Fatalf("got tool_calls = %v, want %v", gotCalls, tc.wantCalls)
			}
		})
	}
}
