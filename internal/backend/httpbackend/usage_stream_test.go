package httpbackend

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
)

// A streaming request must ask for the final usage chunk, or OpenAI-compatible
// providers send no usage and prompt-cache hits fall back to 0.
func TestOpenAIStreamAsksForUsage(t *testing.T) {
	req := backend.ChatRequest{UpstreamModel: "m", Messages: []backend.Message{{Role: "user", Content: "hi"}}}
	body, err := buildOpenAIPayload(req, true)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	opts, ok := payload["stream_options"].(map[string]any)
	if !ok || opts["include_usage"] != true {
		t.Fatalf("stream payload stream_options = %v, want include_usage true: %s", payload["stream_options"], body)
	}
	// Non-streaming requests carry no stream_options.
	body, err = buildOpenAIPayload(req, false)
	if err != nil {
		t.Fatal(err)
	}
	payload = nil
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	if _, ok := payload["stream_options"]; ok {
		t.Fatalf("non-streaming payload has stream_options: %s", body)
	}
}

// A pass-through client's own stream_options survive; apx only adds the usage ask.
func TestOpenAIStreamKeepsClientStreamOptions(t *testing.T) {
	req := backend.ChatRequest{
		UpstreamModel: "m",
		Messages:      []backend.Message{{Role: "user", Content: "hi"}},
		RawOpenAIBody: []byte(`{"model":"old","messages":[],"stream":false,"stream_options":{"include_usage":false,"other":1}}`),
	}
	body, err := buildOpenAIPayload(req, true)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	opts, ok := payload["stream_options"].(map[string]any)
	if !ok || opts["include_usage"] != true || opts["other"] != float64(1) {
		t.Fatalf("stream_options = %v, want include_usage true with the client's other option kept: %s", payload["stream_options"], body)
	}
	// A pass-through non-streaming request keeps the client's own stream_options.
	body, err = buildOpenAIPayload(req, false)
	if err != nil {
		t.Fatal(err)
	}
	payload = nil
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	opts, ok = payload["stream_options"].(map[string]any)
	if !ok || opts["include_usage"] != false || opts["other"] != float64(1) {
		t.Fatalf("non-streaming pass-through stream_options = %v, want the client's own: %s", payload["stream_options"], body)
	}
}

// The final usage chunk of an OpenAI-compatible stream reaches the caller,
// with the provider's prompt-cache fields read.
func TestOpenAIStreamDeliversUsageChunk(t *testing.T) {
	for name, tc := range map[string]struct {
		usageJSON          string
		wantRead, wantMiss int
	}{
		"openai cached_tokens": {
			usageJSON: `{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,"prompt_tokens_details":{"cached_tokens":80}}`,
			wantRead:  80,
		},
		"deepseek hit and miss": {
			usageJSON: `{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,"prompt_cache_hit_tokens":80,"prompt_cache_miss_tokens":20}`,
			wantRead:  80,
			wantMiss:  20,
		},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			var payload map[string]any
			_ = json.Unmarshal(b, &payload)
			opts, _ := payload["stream_options"].(map[string]any)
			if opts["include_usage"] != true {
				t.Errorf("%s: request did not ask for usage: %s", name, b)
			}
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"+
				"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"+
				"data: {\"choices\":[],\"usage\":"+tc.usageJSON+"}\n\n"+
				"data: [DONE]\n\n")
		}))
		var got *backend.Usage
		var text string
		err := New().Stream(context.Background(), config.AccountConfig{BaseURL: srv.URL}, "", backend.ChatRequest{
			Model: "m", UpstreamModel: "m", Messages: []backend.Message{{Role: "user", Content: "hi"}},
		}, func(ch backend.StreamChunk) error {
			text += ch.Delta
			if ch.Usage != nil {
				got = ch.Usage
			}
			return nil
		})
		srv.Close()
		if err != nil {
			t.Fatalf("%s: Stream: %v", name, err)
		}
		if text != "hi" {
			t.Errorf("%s: text = %q, want hi", name, text)
		}
		if got == nil {
			t.Fatalf("%s: no usage chunk reached the caller", name)
		}
		if got.PromptTokens != 100 || got.CompletionTokens != 20 || got.TotalTokens != 120 {
			t.Errorf("%s: usage = %+v, want 100/20/120", name, got)
		}
		if got.CacheReadTokens != tc.wantRead || got.CacheMissTokens != tc.wantMiss {
			t.Errorf("%s: cache read/miss = %d/%d, want %d/%d", name, got.CacheReadTokens, got.CacheMissTokens, tc.wantRead, tc.wantMiss)
		}
	}
}
