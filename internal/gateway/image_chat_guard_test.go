package gateway

import (
	"bytes"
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
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

// A chat request to an image model is refused before any account is tried,
// whichever ID the client used for it and whichever kind of account serves it.
func TestChatToImageModelIsRefusedForEveryIDFormAndEndpoint(t *testing.T) {
	dir := t.TempDir()
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		_, _ = io.WriteString(w, `{"id":"x","choices":[{"message":{"role":"assistant","content":"hi"}}]}`)
	}))
	defer upstream.Close()

	cfg := config.Default()
	cfg.Server.LocalKey = "apx-test-key"
	cfg.Accounts = []config.AccountConfig{
		{
			ID: "openai-main", Name: "main", Kind: config.KindAPIKey, Backend: "openai",
			BaseURL: upstream.URL + "/v1", Enabled: true, MaxConcurrency: 4,
			Models: []string{"gpt-4o", "dall-e-3"}, ExposeMode: config.ExposeBoth, ModelPrefix: "art-",
		},
		// Agent accounts whose command must never be started for an image model.
		{
			ID: "agent-acp", Name: "acp", Kind: config.KindACP, Backend: "fakeacp", Enabled: true, MaxConcurrency: 1,
			CustomCommand: []string{"/nonexistent/apx-test-agent"}, Models: []string{"gpt-image-1"},
		},
		{
			ID: "agent-cli", Name: "cli", Kind: config.KindCLI, Backend: "fakecli", Enabled: true, MaxConcurrency: 1,
			CustomCommand: []string{"/nonexistent/apx-test-agent"}, Models: []string{"imagen-4"},
		},
	}
	cfg.Models = []config.ModelOverride{{ID: "openai/dall-e-3", Alias: "picgen"}}

	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	defer logs.Close()
	srv := New(dir, cfg, sec, reg, logs)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ids := []string{"openai/dall-e-3", "art-dall-e-3", "picgen", "fakeacp/gpt-image-1", "fakecli/imagen-4"}
	for _, id := range ids {
		if _, err := srv.Router().Resolve(id); err != nil {
			t.Fatalf("%s does not resolve, so the test checks nothing: %v", id, err)
		}
	}
	bodies := map[string]func(model string) map[string]any{
		"/v1/chat/completions": func(m string) map[string]any {
			return map[string]any{"model": m, "messages": []map[string]string{{"role": "user", "content": "draw a cat"}}}
		},
		"/v1/responses": func(m string) map[string]any {
			return map[string]any{"model": m, "input": "draw a cat"}
		},
		"/v1/messages": func(m string) map[string]any {
			return map[string]any{"model": m, "max_tokens": 16, "messages": []map[string]string{{"role": "user", "content": "draw a cat"}}}
		},
	}
	for path, build := range bodies {
		for _, id := range ids {
			for _, stream := range []bool{false, true} {
				payload := build(id)
				payload["stream"] = stream
				raw, _ := json.Marshal(payload)
				req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(raw))
				req.Header.Set("Authorization", "Bearer apx-test-key")
				req.Header.Set("Content-Type", "application/json")
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatalf("POST %s (%s): %v", path, id, err)
				}
				text, _ := io.ReadAll(res.Body)
				res.Body.Close()
				if res.StatusCode != http.StatusBadRequest {
					t.Errorf("POST %s model=%s stream=%v: status %d, want 400; body %s", path, id, stream, res.StatusCode, text)
				}
				if want := id + " is an image model and can't chat."; !strings.Contains(string(text), want) {
					t.Errorf("POST %s model=%s stream=%v: body %s, want it to say %q", path, id, stream, text, want)
				}
			}
		}
	}

	// The `apx acp` bridge calls these without an HTTP hop.
	for _, id := range ids {
		req := backend.ChatRequest{Model: id, Messages: []backend.Message{{Role: "user", Content: "draw a cat"}}}
		_, err := srv.StreamDirect(context.Background(), req, func(backend.StreamChunk) error { return nil })
		if err == nil || !strings.HasPrefix(err.Error(), id+" is an image model and can't chat.") {
			t.Errorf("StreamDirect(%s) = %v, want the image model error", id, err)
		}
		if err := srv.PrepareAgentSession(context.Background(), req); err == nil || !strings.Contains(err.Error(), "is an image model") {
			t.Errorf("PrepareAgentSession(%s) = %v, want the image model error", id, err)
		}
	}
	if n := upstreamCalls.Load(); n != 0 {
		t.Errorf("%d chat requests reached the upstream, want 0", n)
	}
}
