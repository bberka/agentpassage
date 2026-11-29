package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

func TestImageModelsSurfaceInGateway(t *testing.T) {
	dir := t.TempDir()
	_, pngB64 := pngFixture()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/images/generations" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":[{"b64_json":"`+pngB64+`"}]}`)
			return
		}
		t.Errorf("unexpected upstream call to %s", r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer upstream.Close()

	cfg := config.Default()
	cfg.Server.LocalKey = "apx-test-key"
	cfg.Decision.Enabled = true
	cfg.Accounts = []config.AccountConfig{
		{
			ID:             "comfyui-local",
			Name:           "local",
			Kind:           config.KindAPIKey,
			Backend:        "comfyui",
			BaseURL:        upstream.URL + "/v1",
			Enabled:        true,
			MaxConcurrency: 4,
			Models:         []string{"sdxl"},
		},
		{
			ID:             "openai-main",
			Name:           "main",
			Kind:           config.KindAPIKey,
			Backend:        "openai",
			BaseURL:        upstream.URL + "/v1",
			Enabled:        true,
			MaxConcurrency: 4,
			Models:         []string{"gpt-4o", "dall-e-3"},
		},
	}
	cfg.Routing = []config.RoutingRule{
		{
			Pattern:        "openai/gpt-4o",
			Strategy:       config.StrategyFailover,
			FallbackModels: []string{"comfyui/sdxl", "openai/dall-e-3"},
		},
		// A catch-all rule that would send any failed request to a chat model.
		{
			Pattern:        "*",
			Strategy:       config.StrategyFailover,
			FallbackModels: []string{"openai/gpt-4o"},
			FallbackOn:     []string{"all"},
		},
	}

	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	defer logs.Close()
	srv := New(dir, cfg, sec, reg, logs)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. GET /v1/models lists image models with model_type="image" and omits model_type on chat models.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer apx-test-key")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /v1/models: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/models status = %d", res.StatusCode)
	}
	var listed struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&listed); err != nil {
		t.Fatalf("decode /v1/models: %v", err)
	}
	byID := make(map[string]map[string]any, len(listed.Data))
	for _, entry := range listed.Data {
		id, _ := entry["id"].(string)
		byID[id] = entry
	}
	for _, imgID := range []string{"comfyui/sdxl", "openai/dall-e-3"} {
		entry, ok := byID[imgID]
		if !ok {
			t.Fatalf("expected %q in GET /v1/models", imgID)
		}
		if entry["model_type"] != "image" {
			t.Errorf("%q model_type = %v, want \"image\"", imgID, entry["model_type"])
		}
	}
	if _, hasType := byID["openai/gpt-4o"]["model_type"]; hasType {
		t.Errorf("chat model openai/gpt-4o should omit model_type, got %v", byID["openai/gpt-4o"]["model_type"])
	}

	// The model count hosts and the usage page read counts chat models only,
	// as the Models screen does.
	stateReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/admin/state", nil)
	stateReq.Header.Set("Authorization", "Bearer apx-test-key")
	stateRes, err := http.DefaultClient.Do(stateReq)
	if err != nil {
		t.Fatalf("GET /admin/state: %v", err)
	}
	var state map[string]any
	_ = json.NewDecoder(stateRes.Body).Decode(&state)
	stateRes.Body.Close()
	if state["models_count"] != float64(1) {
		t.Errorf("models_count = %v, want 1 (gpt-4o; sdxl and dall-e-3 are image models)", state["models_count"])
	}

	// 2. Chat to an image model runs the image model (no writer set), so the
	// last user message is the prompt and the answer is the generated image.
	for _, imgID := range []string{"comfyui/sdxl", "openai/dall-e-3"} {
		body, _ := json.Marshal(map[string]any{
			"model":    imgID,
			"messages": []map[string]string{{"role": "user", "content": "draw a cat"}},
		})
		chatReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/chat/completions", bytes.NewReader(body))
		chatReq.Header.Set("Authorization", "Bearer apx-test-key")
		chatReq.Header.Set("Content-Type", "application/json")
		chatRes, err := http.DefaultClient.Do(chatReq)
		if err != nil {
			t.Fatalf("POST /v1/chat/completions (%s): %v", imgID, err)
		}
		var chatBody map[string]any
		_ = json.NewDecoder(chatRes.Body).Decode(&chatBody)
		chatRes.Body.Close()
		if chatRes.StatusCode != http.StatusOK {
			t.Errorf("chat to %s: status=%d, want 200; body=%v", imgID, chatRes.StatusCode, chatBody)
			continue
		}
		content := chatBody["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["content"].(string)
		if !strings.Contains(content, "data:image/png;base64,"+pngB64) {
			t.Errorf("chat to %s: content=%q, want the image data URL", imgID, content)
		}
	}

	// 3. Auto-router fallback skips image models (comfyui/sdxl sorts before openai/gpt-4o).
	chosen, _, matched := srv.ResolveDecisionModel("apx/auto", backend.ChatRequest{
		Messages: []backend.Message{{Role: "user", Content: "hello"}},
	})
	if !matched || chosen != "openai/gpt-4o" {
		t.Errorf("ResolveDecisionModel = (%q, %v), want (openai/gpt-4o, true)", chosen, matched)
	}

	// 4. A fallback chain never crosses between chat and image models.
	for _, id := range []string{"openai/gpt-4o", "comfyui/sdxl", "openai/dall-e-3"} {
		primary, err := srv.Router().Resolve(id)
		if err != nil {
			t.Fatal(err)
		}
		if len(primary.Rule.FallbackModels) == 0 {
			t.Fatalf("%s matched no rule with fallback models, so the test checks nothing", id)
		}
		chain := srv.buildModelChain(primary, "", nil)
		if len(chain) != 1 || chain[0].CanonicalModel != id {
			t.Errorf("fallback chain of %s crossed model kinds: %d plans", id, len(chain))
		}
	}
}
