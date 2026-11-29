package gateway_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

// TestHelperGatewayACPProcess is a fake upstream ACP agent for gateway health
// refresh and /v1/models reasoning_efforts contract tests.
func TestHelperGatewayACPProcess(t *testing.T) {
	mode := os.Getenv("APX_TEST_GW_ACP_MODE")
	if mode == "" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	writer := bufio.NewWriter(os.Stdout)
	writeMsg := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = writer.Write(append(b, '\n'))
		_ = writer.Flush()
	}

	type rpcMsg struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id,omitempty"`
		Method  string          `json:"method,omitempty"`
		Params  json.RawMessage `json:"params,omitempty"`
		Result  json.RawMessage `json:"result,omitempty"`
	}

	modelOpt := func(cur string, ids ...string) map[string]any {
		opts := make([]map[string]string, 0, len(ids))
		for _, id := range ids {
			opts = append(opts, map[string]string{"value": id, "name": id})
		}
		return map[string]any{
			"id":           "model",
			"category":     "model",
			"currentValue": cur,
			"options":      opts,
		}
	}
	effortOpt := func(cur string, vals ...string) map[string]any {
		opts := make([]map[string]string, 0, len(vals))
		for _, v := range vals {
			opts = append(opts, map[string]string{"value": v, "name": v})
		}
		return map[string]any{
			"id":           "thought_level",
			"category":     "thought_level",
			"currentValue": cur,
			"options":      opts,
		}
	}

	for scanner.Scan() {
		var msg rpcMsg
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}
		switch msg.Method {
		case "initialize":
			res, _ := json.Marshal(map[string]any{"protocolVersion": 1})
			writeMsg(rpcMsg{JSONRPC: "2.0", ID: msg.ID, Result: res})
		case "session/new":
			var payload map[string]any
			if mode == "account_wide" {
				payload = map[string]any{
					"sessionId": "gw-sess-wide",
					"configOptions": []map[string]any{
						modelOpt("default", "default", "shared-a", "shared-b"),
						effortOpt("low", "low", "high"),
					},
				}
			} else {
				// Starts on haiku (no thought_level at session/new).
				payload = map[string]any{
					"sessionId": "gw-sess-model",
					"configOptions": []map[string]any{
						modelOpt("haiku", "haiku", "sonnet", "opus"),
					},
				}
			}
			res, _ := json.Marshal(payload)
			writeMsg(rpcMsg{JSONRPC: "2.0", ID: msg.ID, Result: res})
		case "session/set_config_option":
			var p struct {
				ConfigID string `json:"configId"`
				Value    string `json:"value"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			if mode == "per_model" && p.ConfigID == "model" {
				cfgOpts := []map[string]any{modelOpt(p.Value, "haiku", "sonnet", "opus")}
				switch p.Value {
				case "sonnet":
					cfgOpts = append(cfgOpts, effortOpt("low", "low", "high"))
				case "opus":
					cfgOpts = append(cfgOpts, effortOpt("medium", "low", "medium", "high", "max"))
				}
				res, _ := json.Marshal(map[string]any{"configOptions": cfgOpts})
				writeMsg(rpcMsg{JSONRPC: "2.0", ID: msg.ID, Result: res})
				continue
			}
			writeMsg(rpcMsg{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage(`{}`)})
		case "session/close":
			writeMsg(rpcMsg{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage(`{}`)})
		}
	}
}

func TestHealthRefreshPersistsReasoningEffortsAndExposesCatalogFields(t *testing.T) {
	dataDir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Server.LocalKey = "apx-test-key"
	cfg.Accounts = []config.AccountConfig{
		{
			ID:            "claude-main",
			Name:          "main",
			Kind:          config.KindACP,
			Backend:       "claude",
			Enabled:       true,
			ExposeMode:    config.ExposePool,
			CustomCommand: []string{exe, "-test.run=TestHelperGatewayACPProcess"},
			CustomEnv:     map[string]string{"APX_TEST_GW_ACP_MODE": "per_model"},
			// Stale wildcard that must be replaced by per-model discovery on refresh.
			ModelEfforts: map[string][]string{"*": {"low"}},
		},
		{
			ID:            "custom-wide",
			Name:          "wide",
			Kind:          config.KindACP,
			Backend:       "custom-acp",
			Enabled:       true,
			ExposeMode:    config.ExposePool,
			CustomCommand: []string{exe, "-test.run=TestHelperGatewayACPProcess"},
			CustomEnv:     map[string]string{"APX_TEST_GW_ACP_MODE": "account_wide"},
		},
	}

	reg, _ := descriptors.LoadRegistry(dataDir)
	sec := secrets.NewFileOnly(dataDir)
	logs := logbuf.New(50, dataDir, sec.KnownSecrets)
	t.Cleanup(func() { _ = logs.Close() })
	srv := gateway.New(dataDir, cfg, sec, reg, logs)
	t.Cleanup(srv.ACP().Close)

	if _, err := srv.CheckHealthNow(context.Background(), ""); err != nil {
		t.Fatalf("CheckHealthNow failed: %v", err)
	}

	// Reload from disk to verify health refresh persisted the discovered metadata.
	savedCfg, _, err := config.Load(dataDir)
	if err != nil {
		t.Fatalf("config.Load failed: %v", err)
	}
	claudeAcct := savedCfg.FindAccount("claude-main")
	if claudeAcct == nil {
		t.Fatal("claude-main missing from saved config")
	}
	wantClaudeEfforts := map[string][]string{
		"sonnet": {"low", "high"},
		"opus":   {"low", "medium", "high", "max"},
	}
	if !reflect.DeepEqual(claudeAcct.ModelEfforts, wantClaudeEfforts) {
		t.Fatalf("saved claude ModelEfforts mismatch:\ngot:  %#v\nwant: %#v", claudeAcct.ModelEfforts, wantClaudeEfforts)
	}

	// Assert /v1/models exposes reasoning_efforts per model and omits it on non-reasoning models.
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer apx-test-key")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /v1/models failed: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/models status=%d", res.StatusCode)
	}
	var body struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatalf("decode /v1/models: %v", err)
	}
	byID := make(map[string]map[string]any, len(body.Data))
	for _, entry := range body.Data {
		if id, ok := entry["id"].(string); ok {
			byID[id] = entry
		}
	}

	assertEfforts := func(modelID string, want []string) {
		t.Helper()
		entry, ok := byID[modelID]
		if !ok {
			t.Fatalf("model %q missing from /v1/models", modelID)
		}
		raw, present := entry["reasoning_efforts"]
		if len(want) == 0 {
			if present {
				t.Fatalf("expected %q to omit reasoning_efforts, got %#v", modelID, raw)
			}
			return
		}
		if !present {
			t.Fatalf("expected %q to include reasoning_efforts=%v", modelID, want)
		}
		arr, ok := raw.([]any)
		if !ok {
			t.Fatalf("expected %q reasoning_efforts array, got %T", modelID, raw)
		}
		got := make([]string, 0, len(arr))
		for _, v := range arr {
			got = append(got, v.(string))
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("model %q reasoning_efforts mismatch: got %v, want %v", modelID, got, want)
		}
	}

	assertEfforts("claude/opus", []string{"low", "medium", "high", "max"})
	assertEfforts("claude/sonnet", []string{"low", "high"})
	assertEfforts("claude/haiku", nil)
	assertEfforts("custom-acp/shared-a", []string{"low", "high"})
	assertEfforts("custom-acp/shared-b", []string{"low", "high"})
}
