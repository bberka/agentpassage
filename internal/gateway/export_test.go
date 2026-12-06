package gateway_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/secrets"
	"github.com/bberka/agentpassage/internal/setup"
)

func exportTestServer(t *testing.T) (*gateway.Server, string) {
	t.Helper()
	dir := t.TempDir()
	store := secrets.NewFileOnly(dir)
	if err := store.Set("openai-main", "sk-openai-test-secret"); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Server.LocalKey = "admin-primary-key"
	cfg.Server.APIKeys = []config.ClientKey{
		{ID: "admin2", Name: "admin2", Key: "admin-role-key", Role: config.KeyRoleAdmin},
		{ID: "dash", Name: "dash", Key: "dashboard-key", Role: config.KeyRoleDashboard},
		{ID: "client", Name: "client", Key: "client-key", Role: config.KeyRoleClient},
	}
	cfg.Accounts = []config.AccountConfig{
		{
			ID:      "openai-main",
			Name:    "main",
			Kind:    config.KindAPIKey,
			Backend: "openai",
			Enabled: true,
			Models:  []string{"gpt-4o"},
		},
		{
			ID:             "claude-main",
			Name:           "main",
			Kind:           config.KindACP,
			Backend:        "claude-acp",
			Enabled:        true,
			UseHostProfile: true,
			Models:         []string{"claude-sonnet-4-6"},
		},
	}
	reg, _ := descriptors.LoadRegistry(dir)
	srv := gateway.New(dir, cfg, store, reg, nil)
	return srv, dir
}

func TestAdminExportAuthAndTransport(t *testing.T) {
	srv, _ := exportTestServer(t)
	h := srv.Handler()

	doReq := func(key, remoteAddr string, headers map[string]string, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/admin/export", strings.NewReader(body))
		req.RemoteAddr = remoteAddr
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	// Auth checks
	if rr := doReq("", "127.0.0.1:1234", nil, `{}`); rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated export = %d, want 401", rr.Code)
	}
	if rr := doReq("client-key", "127.0.0.1:1234", nil, `{}`); rr.Code != http.StatusForbidden {
		t.Fatalf("client key export = %d, want 403", rr.Code)
	}
	if rr := doReq("dashboard-key", "127.0.0.1:1234", nil, `{}`); rr.Code != http.StatusForbidden {
		t.Fatalf("dashboard key export = %d, want 403", rr.Code)
	}

	// Transport encryption checks
	if rr := doReq("admin-role-key", "192.168.1.50:4321", nil, `{}`); rr.Code != http.StatusForbidden {
		t.Fatalf("non-loopback plain HTTP export = %d, want 403", rr.Code)
	}
	if rr := doReq("admin-role-key", "192.168.1.50:4321", map[string]string{"X-Forwarded-Proto": "https"}, `{}`); rr.Code != http.StatusForbidden {
		t.Fatalf("non-loopback spoofed X-Forwarded-Proto = %d, want 403", rr.Code)
	}
	if rr := doReq("admin-role-key", "127.0.0.1:1234", map[string]string{"X-Forwarded-For": "203.0.113.10", "X-Forwarded-Proto": "http"}, `{}`); rr.Code != http.StatusForbidden {
		t.Fatalf("proxied HTTP export = %d, want 403", rr.Code)
	}
	if rr := doReq("admin-role-key", "127.0.0.1:1234", map[string]string{"X-Forwarded-For": "203.0.113.10"}, `{}`); rr.Code != http.StatusForbidden {
		t.Fatalf("proxied without proto export = %d, want 403", rr.Code)
	}
	if rr := doReq("admin-role-key", "127.0.0.1:1234", map[string]string{"X-Forwarded-For": "203.0.113.10", "X-Forwarded-Proto": "https"}, `{}`); rr.Code != http.StatusOK {
		t.Fatalf("proxied HTTPS export = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	if rr := doReq("admin-role-key", "127.0.0.1:1234", map[string]string{"Forwarded": `for=203.0.113.10;proto=https`}, `{}`); rr.Code != http.StatusOK {
		t.Fatalf("Forwarded proto=https export = %d, want 200: %s", rr.Code, rr.Body.String())
	}

	// Direct TLS server + FetchExport client
	ts := httptest.NewTLSServer(h)
	t.Cleanup(ts.Close)

	bundle, err := setup.FetchExport(context.Background(), ts.Client(), ts.URL, "admin-role-key", false)
	if err != nil {
		t.Fatalf("FetchExport(without keys) error: %v", err)
	}
	if len(bundle.Config.Accounts) != 2 {
		t.Fatalf("expected 2 accounts, got %d", len(bundle.Config.Accounts))
	}
	if bundle.Config.Server.LocalKey != "" || len(bundle.Config.Server.APIKeys) != 0 {
		t.Fatalf("server keys must not be exported")
	}
	if len(bundle.APIKeyAccounts) != 1 || bundle.APIKeyAccounts[0].ID != "openai-main" {
		t.Fatalf("unexpected api_key_accounts: %+v", bundle.APIKeyAccounts)
	}
	if len(bundle.APIKeys) != 0 {
		t.Fatalf("API keys must not be included when include_api_keys=false")
	}

	bundleWithKeys, err := setup.FetchExport(context.Background(), ts.Client(), ts.URL+"/v1", "admin-primary-key", true)
	if err != nil {
		t.Fatalf("FetchExport(with keys) error: %v", err)
	}
	if bundleWithKeys.APIKeys["openai-main"] != "sk-openai-test-secret" {
		t.Fatalf("expected API key in export when include_api_keys=true")
	}
}

// TestRemoteAPISecondDevice verifies Option 2 end-to-end: a second apx gateway
// configured with the first apx as a custom HTTP account discovers models and
// forwards chat completions and tool calls cleanly.
func TestRemoteAPISecondDevice(t *testing.T) {
	// 1. Upstream mock OpenAI-compatible provider supporting tool calls.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			var req map[string]any
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if tools, ok := req["tools"].([]any); ok && len(tools) > 0 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":      "chatcmpl-tool",
					"object":  "chat.completion",
					"created": 1700000000,
					"model":   req["model"],
					"choices": []map[string]any{{
						"index": 0,
						"message": map[string]any{
							"role":    "assistant",
							"content": nil,
							"tool_calls": []map[string]any{{
								"id":   "call_123",
								"type": "function",
								"function": map[string]any{
									"name":      "read_file",
									"arguments": `{"path":"README.md"}`,
								},
							}},
						},
						"finish_reason": "tool_calls",
					}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      "chatcmpl-1",
				"object":  "chat.completion",
				"created": 1700000000,
				"model":   req["model"],
				"choices": []map[string]any{{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": "hello from host apx"},
					"finish_reason": "stop",
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)

	// 2. First (host) apx gateway serving the upstream API-key account.
	hostDir := t.TempDir()
	hostStore := secrets.NewFileOnly(hostDir)
	_ = hostStore.Set("openai-host", "sk-upstream")
	hostCfg := config.Default()
	hostCfg.Server.LocalKey = "host-admin-key"
	hostCfg.Server.APIKeys = []config.ClientKey{
		{ID: "laptop", Name: "laptop", Key: "host-client-key", Role: config.KeyRoleClient},
	}
	hostCfg.Accounts = []config.AccountConfig{{
		ID:             "openai-host",
		Name:           "host",
		Kind:           config.KindAPIKey,
		Backend:        "openai",
		BaseURL:        upstream.URL + "/v1",
		AuthStyle:      config.AuthBearer,
		Enabled:        true,
		Models:         []string{"gpt-4o"},
		MaxConcurrency: 8,
	}}
	hostCfg.Normalize()
	hostReg, _ := descriptors.LoadRegistry(hostDir)
	hostSrv := gateway.New(hostDir, hostCfg, hostStore, hostReg, nil)
	hostTS := httptest.NewServer(hostSrv.Handler())
	t.Cleanup(hostTS.Close)

	// 3. Second device probes host apx and configures Option 2 (remote API account).
	discovered, err := setup.ProbeRemoteAPI(context.Background(), hostTS.Client(), hostTS.URL, "host-client-key")
	if err != nil {
		t.Fatalf("ProbeRemoteAPI error: %v", err)
	}
	if len(discovered) == 0 {
		t.Fatalf("expected discovered models from host apx")
	}

	devDir := t.TempDir()
	devStore := secrets.NewFileOnly(devDir)
	devCfg := config.Default()
	devCfg.Server.LocalKey = "device-local-key"
	acct, err := setup.ApplyRemoteAPI(devCfg, devStore, setup.RemoteAPIOptions{
		URL:    hostTS.URL,
		APIKey: "host-client-key",
		Name:   "home",
		Models: discovered,
	})
	if err != nil {
		t.Fatalf("ApplyRemoteAPI error: %v", err)
	}
	devReg, _ := descriptors.LoadRegistry(devDir)
	devSrv := gateway.New(devDir, devCfg, devStore, devReg, nil)
	devTS := httptest.NewServer(devSrv.Handler())
	t.Cleanup(devTS.Close)

	// 4. Verify chat completion + tool call passthrough through second apx -> first apx -> upstream.
	modelID := "custom/" + acct.Models[0]
	chatPayload, _ := json.Marshal(map[string]any{
		"model":    modelID,
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	})
	req, _ := http.NewRequest(http.MethodPost, devTS.URL+"/v1/chat/completions", bytes.NewReader(chatPayload))
	req.Header.Set("Authorization", "Bearer device-local-key")
	req.Header.Set("Content-Type", "application/json")
	resp, err := devTS.Client().Do(req)
	if err != nil {
		t.Fatalf("chat through second apx failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var errBody bytes.Buffer
		_, _ = errBody.ReadFrom(resp.Body)
		t.Fatalf("chat status = %d, want 200: %s", resp.StatusCode, errBody.String())
	}
	var chatOut struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&chatOut); err != nil {
		t.Fatal(err)
	}
	if len(chatOut.Choices) != 1 || chatOut.Choices[0].Message.Content != "hello from host apx" {
		t.Fatalf("unexpected chat output: %+v", chatOut)
	}

	// Verify tool calls pass through for API-key models.
	toolPayload, _ := json.Marshal(map[string]any{
		"model":    modelID,
		"messages": []map[string]any{{"role": "user", "content": "read README.md"}},
		"tools": []map[string]any{{
			"type": "function",
			"function": map[string]any{
				"name":       "read_file",
				"parameters": map[string]any{"type": "object"},
			},
		}},
	})
	req2, _ := http.NewRequest(http.MethodPost, devTS.URL+"/v1/chat/completions", bytes.NewReader(toolPayload))
	req2.Header.Set("Authorization", "Bearer device-local-key")
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := devTS.Client().Do(req2)
	if err != nil {
		t.Fatalf("tool call through second apx failed: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("tool call status = %d, want 200", resp2.StatusCode)
	}
	var toolOut struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp2.Body).Decode(&toolOut); err != nil {
		t.Fatal(err)
	}
	if len(toolOut.Choices) != 1 || len(toolOut.Choices[0].Message.ToolCalls) != 1 ||
		toolOut.Choices[0].Message.ToolCalls[0].Function.Name != "read_file" {
		t.Fatalf("expected tool call passed through, got: %+v", toolOut)
	}
}
