package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

// Minimal valid 1x1 PNG bytes.
var tinyPNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
	0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
	0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
	0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
	0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
	0x42, 0x60, 0x82,
}

func runRPC(t *testing.T, srv *Server, requests ...map[string]any) []map[string]any {
	t.Helper()
	var in bytes.Buffer
	for _, req := range requests {
		b, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		in.Write(b)
		in.WriteByte('\n')
	}
	var out bytes.Buffer
	if err := srv.Serve(context.Background(), &in, &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	var responses []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var resp map[string]any
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("unmarshal response %q: %v", line, err)
		}
		responses = append(responses, resp)
	}
	return responses
}

func TestMCPServerInitializeListCallAndErrors(t *testing.T) {
	var gotPayload map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/images/generations" {
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&gotPayload); err != nil {
			t.Errorf("decode request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"created": 1700000000,
			"data": []map[string]any{
				{"b64_json": base64.StdEncoding.EncodeToString(tinyPNG)},
			},
		})
	}))
	defer upstream.Close()

	// Closed port for the unreachable backend error case.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := ln.Addr().String()
	_ = ln.Close()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{
			ID:            "comfyui-local",
			Name:          "local",
			Kind:          config.KindAPIKey,
			Backend:       "comfyui",
			BaseURL:       upstream.URL + "/v1",
			AuthStyle:     config.AuthNone,
			Enabled:       true,
			MaxConcurrency: 4,
			Models:        []string{"sdxl"},
		},
		{
			ID:            "comfyui-dead",
			Name:          "dead",
			Kind:          config.KindAPIKey,
			Backend:       "comfyui",
			BaseURL:       "http://" + deadAddr + "/v1",
			AuthStyle:     config.AuthNone,
			Enabled:       true,
			MaxConcurrency: 4,
			Models:        []string{"offline-model"},
		},
		{
			ID:            "openai-main",
			Name:          "main",
			Kind:          config.KindAPIKey,
			Backend:       "openai",
			BaseURL:       upstream.URL + "/v1",
			Enabled:       true,
			MaxConcurrency: 4,
			Models:        []string{"gpt-4o"},
		},
	}

	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	defer logs.Close()
	gw := gateway.New(dir, cfg, sec, reg, logs)
	srv := New(gw)

	resps := runRPC(t, srv,
		map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "initialize",
			"params":  map[string]any{"protocolVersion": "2025-03-26"},
		},
		map[string]any{
			"jsonrpc": "2.0",
			"method":  "notifications/initialized",
		},
		map[string]any{
			"jsonrpc": "2.0",
			"id":      2,
			"method":  "tools/list",
		},
		map[string]any{
			"jsonrpc": "2.0",
			"id":      3,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "generate_image",
				"arguments": map[string]any{
					"prompt":          "a mountain lake at dawn",
					"model":           "comfyui/sdxl",
					"size":            "1024x1024",
					"negative_prompt": "blurry",
					"seed":            42,
					"n":               1,
				},
			},
		},
		map[string]any{
			"jsonrpc": "2.0",
			"id":      4,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "generate_image",
				"arguments": map[string]any{
					"prompt": "another lake",
					"model":  "comfyui/sdxl",
				},
			},
		},
		// Error 1: unknown model
		map[string]any{
			"jsonrpc": "2.0",
			"id":      5,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "generate_image",
				"arguments": map[string]any{"prompt": "test", "model": "no-such-model"},
			},
		},
		// Error 2: not an image model
		map[string]any{
			"jsonrpc": "2.0",
			"id":      6,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "generate_image",
				"arguments": map[string]any{"prompt": "test", "model": "openai/gpt-4o"},
			},
		},
		// Error 3: backend unreachable
		map[string]any{
			"jsonrpc": "2.0",
			"id":      7,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "generate_image",
				"arguments": map[string]any{"prompt": "test", "model": "comfyui/offline-model"},
			},
		},
	)

	// Notification produces no response, so 7 responses total.
	if len(resps) != 7 {
		t.Fatalf("got %d responses, want 7", len(resps))
	}

	// 1. initialize
	initRes := resps[0]["result"].(map[string]any)
	if initRes["protocolVersion"] != "2025-03-26" {
		t.Errorf("protocolVersion = %v, want 2025-03-26", initRes["protocolVersion"])
	}
	serverInfo := initRes["serverInfo"].(map[string]any)
	if serverInfo["name"] != "apx" {
		t.Errorf("serverInfo.name = %v, want apx", serverInfo["name"])
	}

	// 2. tools/list
	listRes := resps[1]["result"].(map[string]any)
	tools := listRes["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools count = %d, want 1", len(tools))
	}
	tool := tools[0].(map[string]any)
	if tool["name"] != "generate_image" {
		t.Errorf("tool name = %v, want generate_image", tool["name"])
	}
	desc := tool["description"].(string)
	if !strings.Contains(desc, "comfyui/sdxl") || strings.Contains(desc, "openai/gpt-4o") {
		t.Errorf("tool description should list image models only: %q", desc)
	}
	schema := tool["inputSchema"].(map[string]any)
	props := schema["properties"].(map[string]any)
	for _, field := range []string{"prompt", "model", "size", "negative_prompt", "seed", "n"} {
		if _, ok := props[field]; !ok {
			t.Errorf("inputSchema missing property %q", field)
		}
	}

	// 3. tools/call success + collision-safe second file
	call1 := resps[2]["result"].(map[string]any)
	if call1["isError"] != false {
		t.Fatalf("call 1 returned error: %v", call1)
	}
	path1 := call1["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.HasPrefix(path1, filepath.Join(dir, "images")) || !strings.HasSuffix(path1, ".png") {
		t.Errorf("unexpected image path: %q", path1)
	}
	saved, err := os.ReadFile(path1)
	if err != nil {
		t.Fatalf("read saved image %s: %v", path1, err)
	}
	if !bytes.Equal(saved, tinyPNG) {
		t.Errorf("saved PNG bytes mismatch")
	}

	call2 := resps[3]["result"].(map[string]any)
	path2 := call2["content"].([]any)[0].(map[string]any)["text"].(string)
	if path2 == path1 {
		t.Errorf("expected collision-safe distinct file paths, both got %q", path1)
	}
	if gotPayload["model"] != "sdxl" {
		t.Errorf("upstream model = %v, want sdxl", gotPayload["model"])
	}

	// 4. Error cases
	assertToolErr := func(idx int, wantSubstr string) {
		t.Helper()
		res := resps[idx]["result"].(map[string]any)
		if res["isError"] != true {
			t.Errorf("resp[%d] isError = %v, want true", idx, res["isError"])
		}
		txt := res["content"].([]any)[0].(map[string]any)["text"].(string)
		if !strings.Contains(txt, wantSubstr) {
			t.Errorf("resp[%d] text = %q, want substring %q", idx, txt, wantSubstr)
		}
	}
	assertToolErr(4, `Unknown model "no-such-model"`)
	assertToolErr(5, `Model "openai/gpt-4o" is not an image model`)
	assertToolErr(6, "Can't reach comfyui/dead at "+deadAddr)
}
