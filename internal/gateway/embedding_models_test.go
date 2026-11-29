package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

func TestEmbeddingModelsSurfaceAndRefuseChat(t *testing.T) {
	chatCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/embeddings":
			_, _ = io.WriteString(w, `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"usage":{"prompt_tokens":2,"total_tokens":2}}`)
		default:
			chatCalls++
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"should not happen"}}]}`)
		}
	}))
	defer upstream.Close()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Server.LocalKey = "apx-test-key"
	cfg.Accounts = []config.AccountConfig{
		{
			ID:             "openai-main",
			Name:           "main",
			Kind:           config.KindAPIKey,
			Backend:        "openai",
			BaseURL:        upstream.URL + "/v1",
			AuthStyle:      config.AuthNone,
			Enabled:        true,
			MaxConcurrency: 4,
			Models:         []string{"gpt-4o", "text-embedding-3-small", "go-vector-1"},
			// A provider-typed embedding model whose name says nothing.
			ModelMeta: map[string]config.ModelMeta{"go-vector-1": {Embedding: true}},
		},
	}

	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	defer logs.Close()
	srv := New(dir, cfg, sec, reg, logs)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	do := func(path, body string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer apx-test-key")
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res, string(b)
	}

	// GET /v1/models marks both embedding models, by name and by list type.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer apx-test-key")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&listed); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	byID := make(map[string]map[string]any, len(listed.Data))
	for _, entry := range listed.Data {
		id, _ := entry["id"].(string)
		byID[id] = entry
	}
	for _, id := range []string{"openai/text-embedding-3-small", "openai/go-vector-1"} {
		if got := byID[id]["model_type"]; got != "embedding" {
			t.Errorf("%q model_type = %v, want embedding", id, got)
		}
	}
	if _, has := byID["openai/gpt-4o"]["model_type"]; has {
		t.Errorf("chat model should omit model_type, got %v", byID["openai/gpt-4o"]["model_type"])
	}

	// Chat paths refuse with 400 and never reach the provider.
	chatPaths := map[string]string{
		"/v1/chat/completions": `{"model":"openai/text-embedding-3-small","messages":[{"role":"user","content":"hi"}]}`,
		"/v1/responses":        `{"model":"openai/go-vector-1","input":"hi"}`,
		"/v1/messages":         `{"model":"openai/text-embedding-3-small","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`,
	}
	for path, body := range chatPaths {
		res, out := do(path, body)
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("POST %s status = %d, want 400; body=%s", path, res.StatusCode, out)
		}
		if !strings.Contains(out, "embedding model") || !strings.Contains(out, "/v1/embeddings") {
			t.Errorf("POST %s body = %s, want an embedding refusal", path, out)
		}
	}
	if chatCalls != 0 {
		t.Errorf("embedding models reached the provider with %d chat calls, want 0", chatCalls)
	}

	// /v1/embeddings still routes to the provider.
	res, out := do("/v1/embeddings", `{"model":"openai/text-embedding-3-small","input":"hi"}`)
	if res.StatusCode != http.StatusOK || !strings.Contains(out, `"embedding"`) {
		t.Errorf("POST /v1/embeddings status = %d, body=%s", res.StatusCode, out)
	}
}
