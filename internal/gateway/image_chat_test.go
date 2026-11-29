package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

// pngFixture returns bytes that sniff as image/png and their base64 form.
func pngFixture() (raw []byte, b64 string) {
	raw = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x00")
	return raw, base64.StdEncoding.EncodeToString(raw)
}

// imageChatTestServer is a gateway server with one ComfyUI image model and an
// optional OpenAI writer model, each served by a fake upstream.
type imageChatTestServer struct {
	srv *Server
	ts  *httptest.Server
}

// newImageChatServer starts the gateway. imageFn answers POST /images/generations;
// writerFn answers POST /chat/completions. A nil writerFn leaves no writer account.
func newImageChatServer(t *testing.T, imageFn http.HandlerFunc, writerFn http.HandlerFunc, mutate func(*config.Config)) *imageChatTestServer {
	t.Helper()
	dir := t.TempDir()
	imageSrv := httptest.NewServer(imageFn)
	t.Cleanup(imageSrv.Close)

	cfg := config.Default()
	cfg.Server.LocalKey = "apx-test-key"
	cfg.Accounts = []config.AccountConfig{
		{
			ID: "comfyui-local", Name: "local", Kind: config.KindAPIKey, Backend: "comfyui",
			BaseURL: imageSrv.URL + "/v1", Enabled: true, MaxConcurrency: 4, Models: []string{"sdxl"},
		},
	}
	if writerFn != nil {
		writerSrv := httptest.NewServer(writerFn)
		t.Cleanup(writerSrv.Close)
		cfg.Accounts = append(cfg.Accounts, config.AccountConfig{
			ID: "openai-main", Name: "main", Kind: config.KindAPIKey, Backend: "openai",
			BaseURL: writerSrv.URL + "/v1", Enabled: true, MaxConcurrency: 4, Models: []string{"gpt-4o"},
		})
		cfg.Images.PromptWriter = "openai/gpt-4o"
	}
	if mutate != nil {
		mutate(cfg)
	}

	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	t.Cleanup(func() { _ = logs.Close() })
	srv := New(dir, cfg, sec, reg, logs)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &imageChatTestServer{srv: srv, ts: ts}
}

// postChat sends a chat completion and returns status and decoded body.
func (s *imageChatTestServer) postChat(t *testing.T, path string, body map[string]any, stream bool) (int, map[string]any) {
	t.Helper()
	body["stream"] = stream
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, s.ts.URL+path, bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer apx-test-key")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	var out map[string]any
	_ = json.Unmarshal(data, &out)
	return res.StatusCode, out
}

func TestChatToImageModelWithoutWriterUsesLastUserMessage(t *testing.T) {
	_, b64 := pngFixture()
	var gotPrompt string
	var mu sync.Mutex
	imageFn := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req ImageRequest
		_ = json.Unmarshal(body, &req)
		mu.Lock()
		gotPrompt = req.Prompt
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"b64_json":"`+b64+`"}]}`)
	}
	s := newImageChatServer(t, imageFn, nil, nil)

	status, body := s.postChat(t, "/v1/chat/completions", map[string]any{
		"model":    "comfyui/sdxl",
		"messages": []map[string]string{{"role": "system", "content": "you are a painter"}, {"role": "user", "content": "draw a cat"}},
	}, false)
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %v", status, body)
	}
	mu.Lock()
	prompt := gotPrompt
	mu.Unlock()
	if prompt != "draw a cat" {
		t.Errorf("image prompt = %q, want the last user message", prompt)
	}
	content := body["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["content"].(string)
	if !strings.Contains(content, "![image](data:image/png;base64,"+b64) {
		t.Errorf("content = %q, want a data URL of the image", content)
	}
}

func TestChatToImageModelWithWriterRunsTheWritersCall(t *testing.T) {
	_, b64 := pngFixture()
	var gotPrompt, gotModel string
	var mu sync.Mutex
	imageFn := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req ImageRequest
		_ = json.Unmarshal(body, &req)
		mu.Lock()
		gotPrompt = req.Prompt
		gotModel = req.Model
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"b64_json":"`+b64+`"}]}`)
	}
	var writerBody map[string]any
	var wmu sync.Mutex
	writerFn := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		wmu.Lock()
		writerBody = m
		wmu.Unlock()
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"generate_image","arguments":"{\"prompt\":\"a cat in moonlight\"}"}}]},"finish_reason":"tool_calls"}]}`)
	}
	s := newImageChatServer(t, imageFn, writerFn, nil)

	status, body := s.postChat(t, "/v1/chat/completions", map[string]any{
		"model":    "comfyui/sdxl",
		"messages": []map[string]string{{"role": "user", "content": "make me a cat"}},
	}, false)
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %v", status, body)
	}
	mu.Lock()
	prompt, model := gotPrompt, gotModel
	mu.Unlock()
	// The writer's prompt ran on the image model the user picked (its upstream
	// model ID is "sdxl", not a model the writer chose).
	if prompt != "a cat in moonlight" {
		t.Errorf("image prompt = %q, want the writer's prompt", prompt)
	}
	if model != "sdxl" {
		t.Errorf("image model = %q, want the user's model (upstream sdxl)", model)
	}
	wmu.Lock()
	wb := writerBody
	wmu.Unlock()
	// The writer got the generate_image tool.
	tools, _ := wb["tools"].([]any)
	if len(tools) == 0 {
		t.Fatalf("writer request carried no tools: %v", wb)
	}
	fn := tools[0].(map[string]any)["function"].(map[string]any)
	if fn["name"] != "generate_image" {
		t.Errorf("writer tool = %v, want generate_image", fn["name"])
	}
}

func TestChatToImageModelWithWriterReturnsText(t *testing.T) {
	writerFn := func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"I can't draw that."},"finish_reason":"stop"}]}`)
	}
	s := newImageChatServer(t, nil, writerFn, nil)

	status, body := s.postChat(t, "/v1/chat/completions", map[string]any{
		"model":    "comfyui/sdxl",
		"messages": []map[string]string{{"role": "user", "content": "draw me a unicorn"}},
	}, false)
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %v", status, body)
	}
	content := body["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["content"].(string)
	if content != "I can't draw that." {
		t.Errorf("content = %q, want the writer's text", content)
	}
}

func TestChatToImageModelStripsEarlierImagesFromWriter(t *testing.T) {
	_, b64 := pngFixture()
	imageFn := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"b64_json":"`+b64+`"}]}`)
	}
	var writerMessages []map[string]any
	var mu sync.Mutex
	writerFn := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var m struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.Unmarshal(body, &m)
		mu.Lock()
		writerMessages = m.Messages
		mu.Unlock()
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}
	s := newImageChatServer(t, imageFn, writerFn, nil)

	// A user message carrying an image (as a data URL) in its content parts.
	contentParts := []map[string]any{
		{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64," + b64}},
		{"type": "text", "text": "make it night"},
	}
	status, _ := s.postChat(t, "/v1/chat/completions", map[string]any{
		"model":    "comfyui/sdxl",
		"messages": []map[string]any{{"role": "user", "content": contentParts}},
	}, false)
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	mu.Lock()
	msgs := writerMessages
	mu.Unlock()
	if len(msgs) == 0 {
		t.Fatal("writer received no messages")
	}
	// The image part must be gone; only the text remains.
	content := msgs[0]["content"]
	if s, ok := content.(string); ok {
		if s != "make it night" {
			t.Errorf("writer user message = %q, want text only", s)
		}
		return
	}
	t.Errorf("writer user message content = %v, want a string without the image", content)
}

func TestImageWriterRejectsAgentAccounts(t *testing.T) {
	dir := t.TempDir()
	imageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":[]}`)
	}))
	t.Cleanup(imageSrv.Close)

	cfg := config.Default()
	cfg.Server.LocalKey = "apx-test-key"
	cfg.Images.PromptWriter = "fakeacp/gpt-4o"
	cfg.Accounts = []config.AccountConfig{
		{
			ID: "comfyui-local", Name: "local", Kind: config.KindAPIKey, Backend: "comfyui",
			BaseURL: imageSrv.URL + "/v1", Enabled: true, MaxConcurrency: 4, Models: []string{"sdxl"},
		},
		{
			ID: "agent-acp", Name: "acp", Kind: config.KindACP, Backend: "fakeacp", Enabled: true, MaxConcurrency: 1,
			CustomCommand: []string{"/nonexistent/apx-test-agent"}, Models: []string{"gpt-4o"},
		},
	}

	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	defer logs.Close()
	srv := New(dir, cfg, sec, reg, logs)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	body, _ := json.Marshal(map[string]any{
		"model":    "comfyui/sdxl",
		"messages": []map[string]string{{"role": "user", "content": "draw a cat"}},
	})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/chat/completions", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer apx-test-key")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body = %s", res.StatusCode, out)
	}
	if !strings.Contains(string(out), "agent account") {
		t.Errorf("body = %s, want it to name the agent account", out)
	}
}

func TestImageWriterEnforcesClientKeyAccess(t *testing.T) {
	dir := t.TempDir()
	imageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":[]}`)
	}))
	t.Cleanup(imageSrv.Close)
	writerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(writerSrv.Close)

	cfg := config.Default()
	cfg.Server.LocalKey = "apx-test-key"
	cfg.Images.PromptWriter = "openai/gpt-4o"
	cfg.Accounts = []config.AccountConfig{
		{
			ID: "comfyui-local", Name: "local", Kind: config.KindAPIKey, Backend: "comfyui",
			BaseURL: imageSrv.URL + "/v1", Enabled: true, MaxConcurrency: 4, Models: []string{"sdxl"},
		},
		{
			ID: "openai-main", Name: "main", Kind: config.KindAPIKey, Backend: "openai",
			BaseURL: writerSrv.URL + "/v1", Enabled: true, MaxConcurrency: 4, Models: []string{"gpt-4o"},
		},
	}
	// A client key allowed to use the image model but not the writer.
	cfg.Server.APIKeys = []config.ClientKey{{
		ID: "limited", Name: "limited", Key: "apx-limited-key", Role: config.KeyRoleClient,
		Models: []string{"comfyui/sdxl"},
	}}

	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	defer logs.Close()
	srv := New(dir, cfg, sec, reg, logs)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	body, _ := json.Marshal(map[string]any{
		"model":    "comfyui/sdxl",
		"messages": []map[string]string{{"role": "user", "content": "draw a cat"}},
	})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/chat/completions", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer apx-limited-key")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body = %s", res.StatusCode, out)
	}
	if !strings.Contains(string(out), "image prompt writer") {
		t.Errorf("body = %s, want it to name the image prompt writer", out)
	}
}

func TestChatToImageModelStreams(t *testing.T) {
	_, b64 := pngFixture()
	imageFn := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"b64_json":"`+b64+`"}]}`)
	}
	s := newImageChatServer(t, imageFn, nil, nil)

	raw, _ := json.Marshal(map[string]any{
		"model":    "comfyui/sdxl",
		"stream":   true,
		"messages": []map[string]string{{"role": "user", "content": "draw a cat"}},
	})
	req, _ := http.NewRequest(http.MethodPost, s.ts.URL+"/v1/chat/completions", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer apx-test-key")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; body = %s", res.StatusCode, body)
	}
	if !strings.Contains(string(body), "data:image/png;base64,"+b64) {
		t.Errorf("stream body = %s, want the image data URL", body)
	}
	if !strings.Contains(string(body), "[DONE]") {
		t.Errorf("stream body = %s, want [DONE]", body)
	}
}
