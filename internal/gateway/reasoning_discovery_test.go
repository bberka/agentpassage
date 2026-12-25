package gateway_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/acpbridge"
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

	type rpcErr struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	type rpcMsg struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id,omitempty"`
		Method  string          `json:"method,omitempty"`
		Params  json.RawMessage `json:"params,omitempty"`
		Result  json.RawMessage `json:"result,omitempty"`
		Error   *rpcErr         `json:"error,omitempty"`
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
			switch mode {
			case "opencode_catalog":
				payload = map[string]any{
					"sessionId": "gw-sess-opencode",
					"configOptions": []map[string]any{
						modelOpt("opencode/beam-free", "opencode/beam-free", "opencode/big-pickle", "ollama/dolphin-llama3:8b"),
					},
				}
			case "account_wide":
				payload = map[string]any{
					"sessionId": "gw-sess-wide",
					"configOptions": []map[string]any{
						modelOpt("default", "default", "shared-a", "shared-b"),
						effortOpt("low", "low", "high"),
					},
				}
			case "partial_stall":
				payload = map[string]any{
					"sessionId": "gw-sess-partial",
					"configOptions": []map[string]any{
						modelOpt("default", "default", "alpha", "beta", "gamma"),
					},
				}
			case "uniform_claude":
				payload = map[string]any{
					"sessionId": "gw-sess-uniform",
					"configOptions": []map[string]any{
						{
							"id":           "model",
							"category":     "model",
							"currentValue": "default",
							"options": []map[string]string{
								{"value": "default", "name": "Default (recommended)"},
								{"value": "fable", "name": "Fable 5.2"},
								{"value": "claude-fable-5-2", "name": "Fable 5.2"},
								{"value": "sonnet", "name": "Sonnet 4.6"},
							},
						},
						effortOpt("medium", "low", "medium", "high"),
					},
				}
			default:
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
			if p.ConfigID == "model" {
				switch mode {
				case "per_model":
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
				case "partial_stall":
					if p.Value == "beta" {
						// Stall past the caller's deadline so gamma is never reached.
						time.Sleep(2 * time.Second)
						writeMsg(rpcMsg{
							JSONRPC: "2.0",
							ID:      msg.ID,
							Error:   &rpcErr{Code: -32000, Message: "stalled on beta"},
						})
						continue
					}
					cfgOpts := []map[string]any{
						modelOpt(p.Value, "default", "alpha", "beta", "gamma"),
						effortOpt("low", "low", "high"),
					}
					res, _ := json.Marshal(map[string]any{"configOptions": cfgOpts})
					writeMsg(rpcMsg{JSONRPC: "2.0", ID: msg.ID, Result: res})
					continue
				case "uniform_claude":
					cfgOpts := []map[string]any{
						modelOpt(p.Value, "default", "fable", "claude-fable-5-2", "sonnet"),
						effortOpt("medium", "low", "medium", "high"),
					}
					res, _ := json.Marshal(map[string]any{"configOptions": cfgOpts})
					writeMsg(rpcMsg{JSONRPC: "2.0", ID: msg.ID, Result: res})
					continue
				}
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

func TestHealthRefreshPartialDiscoveryPreservesStoredEfforts(t *testing.T) {
	dataDir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Server.LocalKey = "apx-test-key"
	cfg.Accounts = []config.AccountConfig{
		{
			ID:            "claude-partial",
			Name:          "partial",
			Kind:          config.KindACP,
			Backend:       "claude",
			Enabled:       true,
			ExposeMode:    config.ExposePool,
			Models:        []string{"alpha", "beta", "gamma"},
			CustomCommand: []string{exe, "-test.run=TestHelperGatewayACPProcess"},
			CustomEnv:     map[string]string{"APX_TEST_GW_ACP_MODE": "partial_stall"},
			ModelEfforts: map[string][]string{
				"beta":  {"low", "medium"},
				"gamma": {"low", "high", "max"},
			},
		},
	}

	reg, _ := descriptors.LoadRegistry(dataDir)
	sec := secrets.NewFileOnly(dataDir)
	logs := logbuf.New(50, dataDir, sec.KnownSecrets)
	t.Cleanup(func() { _ = logs.Close() })
	srv := gateway.New(dataDir, cfg, sec, reg, logs)
	t.Cleanup(srv.ACP().Close)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := srv.CheckHealthNow(ctx, ""); err != nil {
		t.Fatalf("CheckHealthNow failed: %v", err)
	}

	savedCfg, _, err := config.Load(dataDir)
	if err != nil {
		t.Fatalf("config.Load failed: %v", err)
	}
	acct := savedCfg.FindAccount("claude-partial")
	if acct == nil {
		t.Fatal("claude-partial missing from saved config")
	}
	// Partial discovery failed on beta: previously stored efforts for beta and gamma
	// must remain intact, while newly discovered alpha is merged in.
	if !reflect.DeepEqual(acct.ModelEfforts["beta"], []string{"low", "medium"}) {
		t.Fatalf("expected stored beta efforts preserved, got %#v", acct.ModelEfforts)
	}
	if !reflect.DeepEqual(acct.ModelEfforts["gamma"], []string{"low", "high", "max"}) {
		t.Fatalf("expected stored gamma efforts preserved, got %#v", acct.ModelEfforts)
	}
	if !reflect.DeepEqual(acct.ModelEfforts["alpha"], []string{"low", "high"}) {
		t.Fatalf("expected newly discovered alpha efforts merged, got %#v", acct.ModelEfforts)
	}
}

func TestAccountWideAgentKeepsDefaultAndLabelAliasEfforts(t *testing.T) {
	dataDir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Server.LocalKey = "apx-test-key"
	cfg.Accounts = []config.AccountConfig{
		{
			ID:            "claude-uniform",
			Name:          "uniform",
			Kind:          config.KindACP,
			Backend:       "claude",
			Enabled:       true,
			ExposeMode:    config.ExposePool,
			CustomCommand: []string{exe, "-test.run=TestHelperGatewayACPProcess"},
			CustomEnv:     map[string]string{"APX_TEST_GW_ACP_MODE": "uniform_claude"},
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

	acct := srv.Config().FindAccount("claude-uniform")
	if acct == nil {
		t.Fatal("claude-uniform missing")
	}
	if !acct.IsLabelAlias("fable") {
		t.Fatalf("expected 'fable' to be a label alias for 'claude-fable-5-2', labels=%#v models=%#v", acct.ModelLabels, acct.Models)
	}
	wantEfforts := []string{"low", "medium", "high"}
	if !reflect.DeepEqual(acct.ModelEfforts["*"], wantEfforts) {
		t.Fatalf("expected uniform account-wide agent to keep '*'=%v, got %#v", wantEfforts, acct.ModelEfforts)
	}

	// 1. Verify GET /v1/models advertises reasoning_efforts for claude/default and claude/claude-fable-5-2.
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer apx-test-key")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /v1/models failed: %v", err)
	}
	defer res.Body.Close()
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
	for _, modelID := range []string{"claude/default", "claude/claude-fable-5-2", "claude/sonnet"} {
		entry, ok := byID[modelID]
		if !ok {
			t.Fatalf("model %q missing from /v1/models", modelID)
		}
		arr, ok := entry["reasoning_efforts"].([]any)
		if !ok {
			t.Fatalf("expected %q to advertise reasoning_efforts=%v, got %#v", modelID, wantEfforts, entry["reasoning_efforts"])
		}
		got := make([]string, 0, len(arr))
		for _, v := range arr {
			got = append(got, v.(string))
		}
		if !reflect.DeepEqual(got, wantEfforts) {
			t.Fatalf("model %q reasoning_efforts mismatch: got %v, want %v", modelID, got, wantEfforts)
		}
	}

	// 2. Verify apx acp advertises thought_level for both claude/default and label alias claude/fable.
	bridge := acpbridge.New(srv)
	in := strings.NewReader(strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/tmp"}}`,
		``,
	}, "\n"))
	var out bytes.Buffer
	if err := bridge.Serve(context.Background(), in, &out); err != nil {
		t.Fatalf("bridge.Serve(init) failed: %v", err)
	}
	var sid string
	for line := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["id"] == float64(2) {
			sid = m["result"].(map[string]any)["sessionId"].(string)
		}
	}
	if sid == "" {
		t.Fatalf("missing sessionId in bridge output: %s", out.String())
	}

	checkBridgeModel := func(modelID string) {
		t.Helper()
		bIn := strings.NewReader(strings.Join([]string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`,
			`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/tmp"}}`,
		}, "\n") + "\n")
		var bOut bytes.Buffer
		b2 := acpbridge.New(srv)
		_ = b2.Serve(context.Background(), bIn, &bOut)
		var sID string
		for line := range strings.SplitSeq(strings.TrimSpace(bOut.String()), "\n") {
			var m map[string]any
			if json.Unmarshal([]byte(line), &m) == nil && m["id"] == float64(2) {
				sID = m["result"].(map[string]any)["sessionId"].(string)
			}
		}
		bOut.Reset()
		// Reuse b2 with the existing sessionId to switch to modelID.
		setIn := strings.NewReader(fmt.Sprintf(
			`{"jsonrpc":"2.0","id":3,"method":"session/set_config_option","params":{"sessionId":%q,"configId":"model","value":%q}}`+"\n",
			sID, modelID,
		))
		if err := b2.Serve(context.Background(), setIn, &bOut); err != nil {
			t.Fatalf("bridge.Serve(%s) failed: %v", modelID, err)
		}
		var resp map[string]any
		for line := range strings.SplitSeq(strings.TrimSpace(bOut.String()), "\n") {
			var m map[string]any
			if json.Unmarshal([]byte(line), &m) == nil && m["id"] == float64(3) {
				resp = m
				break
			}
		}
		if resp == nil {
			t.Fatalf("missing bridge response for %s (%s)", modelID, bOut.String())
		}
		resObj := resp["result"].(map[string]any)
		var gotVals []string
		for _, raw := range resObj["configOptions"].([]any) {
			opt := raw.(map[string]any)
			if opt["category"] == "thought_level" {
				for _, v := range opt["options"].([]any) {
					gotVals = append(gotVals, v.(map[string]any)["value"].(string))
				}
			}
		}
		if !reflect.DeepEqual(gotVals, wantEfforts) {
			t.Fatalf("apx acp thought_level for %q = %v, want %v", modelID, gotVals, wantEfforts)
		}
	}

	checkBridgeModel("claude/default")
	checkBridgeModel("claude/fable")
}
