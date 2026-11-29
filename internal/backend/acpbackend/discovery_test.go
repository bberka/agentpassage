package acpbackend

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
)

// TestHelperACPDiscoveryProcess simulates upstream ACP agents with different
// reasoning/effort discovery behaviors based on APX_TEST_ACP_DISCOVERY_MODE.
func TestHelperACPDiscoveryProcess(t *testing.T) {
	mode := os.Getenv("APX_TEST_ACP_DISCOVERY_MODE")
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

	sessionCounter := 0
	modelsBySession := map[string]string{}
	effortsBySession := map[string]string{}

	modelConfigOpt := func(cur string, ids ...string) map[string]any {
		opts := make([]map[string]string, 0, len(ids))
		for _, id := range ids {
			opts = append(opts, map[string]string{"value": id, "name": strings.ToUpper(id[:1]) + id[1:]})
		}
		return map[string]any{
			"id":           "model",
			"category":     "model",
			"currentValue": cur,
			"options":      opts,
		}
	}
	effortConfigOpt := func(cur string, vals ...string) map[string]any {
		opts := make([]map[string]string, 0, len(vals))
		for _, v := range vals {
			opts = append(opts, map[string]string{"value": v, "name": strings.ToUpper(v[:1]) + v[1:]})
		}
		return map[string]any{
			"id":           "thought_level",
			"category":     "thought_level",
			"currentValue": cur,
			"options":      opts,
		}
	}

	for scanner.Scan() {
		var msg rpcMessage
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}
		switch msg.Method {
		case "initialize":
			res, _ := json.Marshal(map[string]any{
				"protocolVersion": 1,
				"agentInfo":       map[string]string{"name": "mock-discovery-acp", "version": "1.0"},
			})
			writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: res})

		case "session/new":
			sessionCounter++
			sid := fmt.Sprintf("disc-sess-%d", sessionCounter)
			var payload map[string]any
			switch mode {
			case "per_model_config_option":
				// Starts on fast (no reasoning option at session/new time).
				modelsBySession[sid] = "fast"
				payload = map[string]any{
					"sessionId": sid,
					"configOptions": []map[string]any{
						modelConfigOpt("fast", "fast", "sonnet", "opus"),
					},
				}
			case "per_model_set_model_update":
				// Uses models.availableModels (session/set_model) and starts on opus with thought_level.
				modelsBySession[sid] = "opus"
				payload = map[string]any{
					"sessionId": sid,
					"models": map[string]any{
						"currentModelId": "opus",
						"availableModels": []map[string]any{
							{"modelId": "opus", "name": "Opus"},
							{"modelId": "haiku", "name": "Haiku"},
						},
					},
					"configOptions": []map[string]any{
						effortConfigOpt("high", "low", "high"),
					},
				}
			case "per_model_metadata":
				// Encodes reasoning efforts in availableModels metadata without dynamic updates.
				modelsBySession[sid] = "plain"
				payload = map[string]any{
					"sessionId": sid,
					"models": map[string]any{
						"currentModelId": "plain",
						"availableModels": []map[string]any{
							{"modelId": "plain", "name": "Plain"},
							{
								"modelId": "mid",
								"name":    "Mid",
								"reasoning_efforts": []string{
									"low", "high",
								},
							},
							{
								"modelId": "deep",
								"name":    "Deep",
								"_meta": map[string]any{
									"reasoningEfforts": []string{"default", "low", "high", "max"},
								},
							},
						},
					},
				}
			case "account_wide":
				modelsBySession[sid] = "default"
				payload = map[string]any{
					"sessionId": sid,
					"configOptions": []map[string]any{
						modelConfigOpt("default", "default", "alpha", "beta"),
						effortConfigOpt("default", "default", "low", "high"),
					},
				}
			case "no_reasoning":
				modelsBySession[sid] = "plain"
				payload = map[string]any{
					"sessionId": sid,
					"configOptions": []map[string]any{
						modelConfigOpt("plain", "plain", "other"),
					},
				}
			}
			res, _ := json.Marshal(payload)
			writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: res})

		case "session/set_config_option":
			var p setConfigOptionParams
			_ = json.Unmarshal(msg.Params, &p)
			if p.ConfigID == "thought_level" || p.ConfigID == "effort" {
				effortsBySession[p.SessionID] = p.Value
				writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage(`{}`)})
				continue
			}
			modelsBySession[p.SessionID] = p.Value
			if mode == "per_model_config_option" {
				cfgOpts := []map[string]any{
					modelConfigOpt(p.Value, "fast", "sonnet", "opus"),
				}
				switch p.Value {
				case "sonnet":
					cfgOpts = append(cfgOpts, effortConfigOpt("low", "low", "high"))
				case "opus":
					cfgOpts = append(cfgOpts, effortConfigOpt("default", "default", "low", "medium", "high", "max"))
				case "fast":
					// Explicitly no thought_level option on fast.
					effortsBySession[p.SessionID] = ""
				}
				res, _ := json.Marshal(map[string]any{"configOptions": cfgOpts})
				writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: res})
				continue
			}
			writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage(`{}`)})

		case "session/set_model":
			var p setModelParams
			_ = json.Unmarshal(msg.Params, &p)
			modelsBySession[p.SessionID] = p.ModelID
			if mode == "per_model_set_model_update" {
				var cfgOpts []map[string]any
				if p.ModelID == "opus" {
					cfgOpts = []map[string]any{effortConfigOpt("high", "low", "high")}
				} else {
					cfgOpts = []map[string]any{}
				}
				upd, _ := json.Marshal(map[string]any{
					"sessionId": p.SessionID,
					"update": map[string]any{
						"sessionUpdate": "config_option_update",
						"configOptions": cfgOpts,
					},
				})
				writeMsg(rpcMessage{JSONRPC: "2.0", Method: "session/update", Params: upd})
			}
			writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage(`{}`)})

		case "session/prompt":
			var p sessionPromptParams
			_ = json.Unmarshal(msg.Params, &p)
			reply := fmt.Sprintf("model=%s|effort=%s", modelsBySession[p.SessionID], effortsBySession[p.SessionID])
			upd, _ := json.Marshal(map[string]any{
				"sessionId": p.SessionID,
				"update": map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"content":       map[string]string{"type": "text", "text": reply},
				},
			})
			writeMsg(rpcMessage{JSONRPC: "2.0", Method: "session/update", Params: upd})
			res, _ := json.Marshal(map[string]any{"stopReason": "end_turn"})
			writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: res})

		case "session/close":
			writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage(`{}`)})
		}
	}
}

func runDiscoveryModeTest(t *testing.T, mode string) (*Manager, config.AccountConfig, []string, map[string][]string) {
	t.Helper()
	dataDir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dataDir)
	mgr := NewManager(dataDir, reg, nil, config.ToolActivityDrop)
	t.Cleanup(mgr.Close)

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	acct := config.AccountConfig{
		ID:            "acp-" + mode,
		Name:          mode,
		Kind:          config.KindACP,
		Backend:       "custom-acp",
		Enabled:       true,
		CustomCommand: []string{exe, "-test.run=TestHelperACPDiscoveryProcess"},
		CustomEnv: map[string]string{
			"APX_TEST_ACP_DISCOVERY_MODE": mode,
		},
	}
	models, _, efforts, err := mgr.TestAccountDiscovery(context.Background(), acct)
	if err != nil {
		t.Fatalf("TestAccountDiscovery(%s) failed: %v", mode, err)
	}
	return mgr, acct, models, efforts
}

func TestACPDiscoveryPerModelConfigOption(t *testing.T) {
	mgr, acct, _, efforts := runDiscoveryModeTest(t, "per_model_config_option")

	want := map[string][]string{
		"sonnet": {"low", "high"},
		"opus":   {"low", "medium", "high", "max"},
	}
	if !reflect.DeepEqual(efforts, want) {
		t.Fatalf("efforts mismatch:\ngot:  %#v\nwant: %#v", efforts, want)
	}
	if _, hasWildcard := efforts["*"]; hasWildcard {
		t.Fatalf("expected no account-wide wildcard when per-model options differ: %#v", efforts)
	}
	if _, hasFast := efforts["fast"]; hasFast {
		t.Fatalf("expected non-reasoning model 'fast' to have no efforts: %#v", efforts)
	}

	// Switching from opus (with effort) to fast (without effort) on the same session
	// must clear stale effortConfigID and not send a stale effort to fast.
	resp, err := mgr.Complete(context.Background(), acct, backend.ChatRequest{
		Model:           "custom-acp/opus",
		UpstreamModel:   "opus",
		ReasoningEffort: "max",
		Messages:        []backend.Message{{Role: "user", Content: "first"}},
		SessionKey:      "switch-effort-sess",
	})
	if err != nil {
		t.Fatalf("Complete(opus) failed: %v", err)
	}
	if resp.Content != "model=opus|effort=max" {
		t.Fatalf("unexpected opus reply: %q", resp.Content)
	}
	resp, err = mgr.Complete(context.Background(), acct, backend.ChatRequest{
		Model:           "custom-acp/fast",
		UpstreamModel:   "fast",
		ReasoningEffort: "max",
		Messages: []backend.Message{
			{Role: "user", Content: "first"},
			{Role: "assistant", Content: "ok"},
			{Role: "user", Content: "second"},
		},
		SessionKey: "switch-effort-sess",
	})
	if err != nil {
		t.Fatalf("Complete(fast) failed: %v", err)
	}
	if resp.Content != "model=fast|effort=" {
		t.Fatalf("expected stale effort cleared when switching to non-reasoning model, got %q", resp.Content)
	}
}

func TestACPDiscoveryPerModelSetModelUpdate(t *testing.T) {
	_, _, _, efforts := runDiscoveryModeTest(t, "per_model_set_model_update")

	want := map[string][]string{
		"opus": {"low", "high"},
	}
	if !reflect.DeepEqual(efforts, want) {
		t.Fatalf("efforts mismatch:\ngot:  %#v\nwant: %#v", efforts, want)
	}
}

func TestACPDiscoveryPerModelMetadata(t *testing.T) {
	_, _, _, efforts := runDiscoveryModeTest(t, "per_model_metadata")

	want := map[string][]string{
		"mid":  {"low", "high"},
		"deep": {"low", "high", "max"},
	}
	if !reflect.DeepEqual(efforts, want) {
		t.Fatalf("efforts mismatch:\ngot:  %#v\nwant: %#v", efforts, want)
	}
}

func TestACPDiscoveryAccountWide(t *testing.T) {
	_, _, _, efforts := runDiscoveryModeTest(t, "account_wide")

	want := map[string][]string{
		"*": {"low", "high"},
	}
	if !reflect.DeepEqual(efforts, want) {
		t.Fatalf("efforts mismatch:\ngot:  %#v\nwant: %#v", efforts, want)
	}
}

func TestACPDiscoveryNoReasoningSupport(t *testing.T) {
	_, _, _, efforts := runDiscoveryModeTest(t, "no_reasoning")

	if len(efforts) != 0 {
		t.Fatalf("expected no efforts for agent without reasoning support, got %#v", efforts)
	}
}
