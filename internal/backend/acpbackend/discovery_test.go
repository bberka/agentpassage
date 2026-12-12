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
	modesBySession := map[string]string{}
	modeSetCount := map[string]int{}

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
	modeConfigOpt := func(cur string) map[string]any {
		return map[string]any{
			"id":           "mode",
			"category":     "mode",
			"currentValue": cur,
			"options": []map[string]string{
				{"value": "default", "name": "Default"},
				{"value": "plan", "name": "Plan"},
				{"value": "bypassPermissions", "name": "Bypass"},
			},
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
			case "uniform_config_option":
				// Like claude-agent-acp: answers every model switch with identical thought_level options.
				modelsBySession[sid] = "default"
				payload = map[string]any{
					"sessionId": sid,
					"configOptions": []map[string]any{
						modelConfigOpt("default", "default", "fable", "sonnet"),
						effortConfigOpt("medium", "low", "medium", "high"),
					},
				}
			case "partial_error":
				// Succeeds on first model, fails on second, never reaches third.
				modelsBySession[sid] = "default"
				payload = map[string]any{
					"sessionId": sid,
					"configOptions": []map[string]any{
						modelConfigOpt("default", "default", "alpha", "beta", "gamma"),
					},
				}
			case "mode_on_switch":
				modelsBySession[sid] = "fast"
				modesBySession[sid] = "default"
				payload = map[string]any{
					"sessionId": sid,
					"configOptions": []map[string]any{
						modelConfigOpt("fast", "fast", "sonnet", "opus"),
						modeConfigOpt("default"),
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
			case "codex_modes":
				modelsBySession[sid] = "gpt-6.3-astra"
				modesBySession[sid] = "agent"
				payload = map[string]any{
					"sessionId": sid,
					"configOptions": []map[string]any{
						modelConfigOpt("gpt-6.3-astra", "gpt-6.3-astra"),
						{
							"id":           "mode",
							"category":     "mode",
							"currentValue": "agent",
							"options": []map[string]string{
								{"value": "read-only", "name": "Read-only"},
								{"value": "workspace-write", "name": "Workspace access"},
								{"value": "agent", "name": "Auto review"},
								{"value": "agent-full-access", "name": "Full access"},
							},
						},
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
			if p.ConfigID == "mode" {
				modesBySession[p.SessionID] = p.Value
				modeSetCount[p.SessionID]++
				writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage(`{}`)})
				continue
			}
			modelsBySession[p.SessionID] = p.Value
			switch mode {
			case "per_model_config_option":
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
			case "uniform_config_option":
				cfgOpts := []map[string]any{
					modelConfigOpt(p.Value, "default", "fable", "sonnet"),
					effortConfigOpt("medium", "low", "medium", "high"),
				}
				res, _ := json.Marshal(map[string]any{"configOptions": cfgOpts})
				writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: res})
				continue
			case "partial_error":
				if p.Value == "beta" {
					writeMsg(rpcMessage{
						JSONRPC: "2.0",
						ID:      msg.ID,
						Error:   &rpcError{Code: -32000, Message: "temporary upstream error"},
					})
					continue
				}
				cfgOpts := []map[string]any{
					modelConfigOpt(p.Value, "default", "alpha", "beta", "gamma"),
					effortConfigOpt("low", "low", "high"),
				}
				res, _ := json.Marshal(map[string]any{"configOptions": cfgOpts})
				writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: res})
				continue
			case "mode_on_switch":
				// Upstream echoes a different mode in configOptions on model switch.
				cfgOpts := []map[string]any{
					modelConfigOpt(p.Value, "fast", "sonnet", "opus"),
					effortConfigOpt("low", "low", "high"),
					modeConfigOpt("bypassPermissions"),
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
			if mode == "mode_on_switch" || mode == "codex_modes" {
				reply = fmt.Sprintf("model=%s|mode=%s|modeSets=%d", modelsBySession[p.SessionID], modesBySession[p.SessionID], modeSetCount[p.SessionID])
			}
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

func runDiscoveryModeTest(t *testing.T, mode string) (*Manager, config.AccountConfig, backend.DiscoveryResult) {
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
	res, err := mgr.DiscoverAccount(context.Background(), acct, nil)
	if err != nil {
		t.Fatalf("DiscoverAccount(%s) failed: %v", mode, err)
	}
	return mgr, acct, res
}

func TestACPDiscoveryPerModelConfigOption(t *testing.T) {
	mgr, acct, res := runDiscoveryModeTest(t, "per_model_config_option")
	if !res.EffortsComplete {
		t.Fatal("expected EffortsComplete=true when all models were probed cleanly")
	}
	efforts := res.Efforts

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

func TestACPDiscoveryEffortModes(t *testing.T) {
	cases := []struct {
		name string
		mode string
		want map[string][]string
	}{
		{
			name: "per model set_model update",
			mode: "per_model_set_model_update",
			want: map[string][]string{"opus": {"low", "high"}},
		},
		{
			name: "uniform per model keeps wildcard",
			mode: "uniform_config_option",
			want: map[string][]string{
				"*":      {"low", "medium", "high"},
				"fable":  {"low", "medium", "high"},
				"sonnet": {"low", "medium", "high"},
			},
		},
		{
			name: "account wide",
			mode: "account_wide",
			want: map[string][]string{"*": {"low", "high"}},
		},
		{
			name: "no reasoning support",
			mode: "no_reasoning",
			want: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, res := runDiscoveryModeTest(t, tc.mode)
			if !res.EffortsComplete {
				t.Fatal("expected EffortsComplete=true")
			}
			if len(tc.want) == 0 {
				if len(res.Efforts) != 0 {
					t.Fatalf("expected no efforts, got %#v", res.Efforts)
				}
				return
			}
			if !reflect.DeepEqual(res.Efforts, tc.want) {
				t.Fatalf("efforts mismatch:\ngot:  %#v\nwant: %#v", res.Efforts, tc.want)
			}
		})
	}
}

func TestACPDiscoveryPartialFailureReportsIncomplete(t *testing.T) {
	_, _, res := runDiscoveryModeTest(t, "partial_error")
	if res.EffortsComplete {
		t.Fatal("expected EffortsComplete=false when a model switch errors")
	}
	if !reflect.DeepEqual(res.Efforts["alpha"], []string{"low", "high"}) {
		t.Fatalf("expected partial results for alpha to be preserved, got %#v", res.Efforts)
	}
	if _, hasWildcard := res.Efforts["*"]; hasWildcard {
		t.Fatalf("expected no '*' wildcard on incomplete probe, got %#v", res.Efforts)
	}
}

func TestAcquireSessionModelSwitchPreservesHostMode(t *testing.T) {
	mgr, acct, _ := runDiscoveryModeTest(t, "mode_on_switch")

	// Turn 1: host chooses ACPMode="plan" and switches model to sonnet.
	// The fake agent returns mode.currentValue="bypassPermissions" in the model-switch
	// configOptions response, which must NOT overwrite the session's currentMode.
	resp, err := mgr.Complete(context.Background(), acct, backend.ChatRequest{
		Model:         "custom-acp/sonnet",
		UpstreamModel: "sonnet",
		ACPMode:       "plan",
		Messages:      []backend.Message{{Role: "user", Content: "first"}},
		SessionKey:    "mode-preserve-sess",
	})
	if err != nil {
		t.Fatalf("Complete(turn 1) failed: %v", err)
	}
	if resp.Content != "model=sonnet|mode=plan|modeSets=1" {
		t.Fatalf("unexpected turn 1 reply: %q", resp.Content)
	}

	// Turn 2: same host mode ("plan") on a different model ("opus").
	// If model switch had clobbered sess.currentMode to "bypassPermissions", acquireSession
	// would think the mode drifted and send a second session/set_config_option for mode.
	resp, err = mgr.Complete(context.Background(), acct, backend.ChatRequest{
		Model:         "custom-acp/opus",
		UpstreamModel: "opus",
		ACPMode:       "plan",
		Messages: []backend.Message{
			{Role: "user", Content: "first"},
			{Role: "assistant", Content: "ok"},
			{Role: "user", Content: "second"},
		},
		SessionKey: "mode-preserve-sess",
	})
	if err != nil {
		t.Fatalf("Complete(turn 2) failed: %v", err)
	}
	if resp.Content != "model=opus|mode=plan|modeSets=1" {
		t.Fatalf("expected host mode preserved without drift across model switch, got %q", resp.Content)
	}
}

func TestAcquireSessionMapsCodexFullAccessMode(t *testing.T) {
	mgr, acct, _ := runDiscoveryModeTest(t, "codex_modes")
	acct.PermissionMode = config.PermAutoApprove
	acct.PermissionModeExplicit = true

	// Case 1: Host sends apx's normalized "bypassPermissions" -> mapped to codex-acp's "agent-full-access".
	resp, err := mgr.Complete(context.Background(), acct, backend.ChatRequest{
		Model:         "custom-acp/gpt-6.3-astra",
		UpstreamModel: "gpt-6.3-astra",
		ACPMode:       "bypassPermissions",
		Messages:      []backend.Message{{Role: "user", Content: "hi"}},
		SessionKey:    "codex-bypass-sess",
	})
	if err != nil {
		t.Fatalf("Complete(bypassPermissions) failed: %v", err)
	}
	if resp.Content != "model=gpt-6.3-astra|mode=agent-full-access|modeSets=1" {
		t.Fatalf("unexpected bypassPermissions reply: %q", resp.Content)
	}

	// Case 2: No host mode (expose_modes=false), account is auto-approve -> upgrades "agent" (Guardian) to "agent-full-access".
	resp, err = mgr.Complete(context.Background(), acct, backend.ChatRequest{
		Model:         "custom-acp/gpt-6.3-astra",
		UpstreamModel: "gpt-6.3-astra",
		Messages:      []backend.Message{{Role: "user", Content: "hi"}},
		SessionKey:    "codex-auto-approve-sess",
	})
	if err != nil {
		t.Fatalf("Complete(auto-approve) failed: %v", err)
	}
	if resp.Content != "model=gpt-6.3-astra|mode=agent-full-access|modeSets=1" {
		t.Fatalf("unexpected auto-approve reply: %q", resp.Content)
	}
}
