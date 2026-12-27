package acpbackend

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/hostmcp"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/sharing"
)

// TestHelperACPProcess acts as a realistic ACP JSON-RPC stdio server subprocess during tests.
func TestHelperACPProcess(t *testing.T) {
	if os.Getenv("APX_TEST_ACP_HELPER") != "1" {
		return
	}
	profile := os.Getenv("APX_TEST_PROFILE")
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
	mcpBySession := map[string]string{}

	for scanner.Scan() {
		var msg rpcMessage
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}
		switch msg.Method {
		case "initialize":
			res, _ := json.Marshal(map[string]any{
				"protocolVersion": 1,
				"agentInfo":       map[string]string{"name": "mock-acp", "version": "1.0"},
			})
			writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: res})

		case "session/new":
			sessionCounter++
			sid := fmt.Sprintf("sess-%d", sessionCounter)
			modelsBySession[sid] = "default"
			effortsBySession[sid] = "default"
			var params struct {
				MCPServers []struct{ Name string } `json:"mcpServers"`
			}
			_ = json.Unmarshal(msg.Params, &params)
			for _, s := range params.MCPServers {
				mcpBySession[sid] += s.Name + ";"
			}
			res, _ := json.Marshal(map[string]any{
				"sessionId": sid,
				"configOptions": []map[string]any{
					{
						"id":           "model",
						"category":     "model",
						"currentValue": "default",
						"options": []map[string]any{
							{"value": "default", "name": "Default"},
							{"group": "gemini", "name": "Gemini", "options": []map[string]string{
								{"value": "gemini-3.1-pro", "name": "Gemini 3.1 Pro"},
							}},
						},
					},
					{
						"id":           "effort",
						"category":     "thought_level",
						"currentValue": "default",
						"options": []map[string]string{
							{"value": "default", "name": "Default"},
							{"value": "low", "name": "Low"},
							{"value": "high", "name": "High"},
							{"value": "max", "name": "Max"},
						},
					},
				},
			})
			writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: res})

		case "session/set_config_option":
			var p setConfigOptionParams
			_ = json.Unmarshal(msg.Params, &p)
			if p.ConfigID == "effort" || p.ConfigID == "thought_level" {
				effortsBySession[p.SessionID] = p.Value
			} else {
				modelsBySession[p.SessionID] = p.Value
			}
			writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage(`{}`)})

		case "session/prompt":
			var p sessionPromptParams
			_ = json.Unmarshal(msg.Params, &p)
			text := ""
			if len(p.Prompt) > 0 {
				text = p.Prompt[0].Text
			}

			if strings.Contains(text, "SILENT_STUCK") {
				continue
			}
			if strings.Contains(text, "HOLD_FOR_CANCEL") {
				held, _ := json.Marshal(map[string]any{
					"sessionId": p.SessionID,
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "holding"},
					},
				})
				writeMsg(rpcMessage{JSONRPC: "2.0", Method: "session/update", Params: held})
				for scanner.Scan() {
					var cancelMsg rpcMessage
					if json.Unmarshal(scanner.Bytes(), &cancelMsg) != nil {
						continue
					}
					if cancelMsg.Method == "session/cancel" {
						done, _ := json.Marshal(sessionPromptResult{StopReason: "cancelled"})
						writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: done})
						break
					}
				}
				continue
			}
			if strings.Contains(text, "CHUNK_FOREVER") {
				for range 100 {
					upd, _ := json.Marshal(map[string]any{
						"sessionId": p.SessionID,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "tick"},
						},
					})
					writeMsg(rpcMessage{JSONRPC: "2.0", Method: "session/update", Params: upd})
					time.Sleep(10 * time.Millisecond)
				}
				continue
			}

			if strings.Contains(text, "LONG_TOOL") {
				for _, st := range []string{"in_progress", "completed"} {
					upd, _ := json.Marshal(map[string]any{
						"sessionId": p.SessionID,
						"update":    map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "t1", "status": st},
					})
					writeMsg(rpcMessage{JSONRPC: "2.0", Method: "session/update", Params: upd})
					if st == "in_progress" {
						time.Sleep(300 * time.Millisecond)
					}
				}
				if strings.Contains(text, "LONG_TOOL_THEN_SILENT") {
					continue
				}
				text = "tool done"
			}

			// Optional permission roundtrip test
			if strings.Contains(text, "NEED_PERM") {
				permReq, _ := json.Marshal(map[string]any{
					"sessionId": p.SessionID,
					"toolCall":  map[string]any{"title": "Run tests", "name": "shell"},
					"options": []map[string]string{
						{"optionId": "allow_once", "name": "Allow", "kind": "allow_once"},
						{"optionId": "reject_once", "name": "Reject", "kind": "reject_once"},
					},
				})
				writeMsg(rpcMessage{JSONRPC: "2.0", ID: json.RawMessage(`999`), Method: "session/request_permission", Params: permReq})
				if scanner.Scan() {
					var permResp rpcMessage
					_ = json.Unmarshal(scanner.Bytes(), &permResp)
					var pr permissionResult
					_ = json.Unmarshal(permResp.Result, &pr)
					text = "perm=" + pr.Outcome.OptionID
				}
			}

			if strings.Contains(text, "NEED_QUOTA") && profile == os.Getenv("APX_TEST_QUOTA_PROFILE") {
				upd, _ := json.Marshal(map[string]any{
					"sessionId": p.SessionID,
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "\n⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 38m2s.\n"},
					},
				})
				writeMsg(rpcMessage{JSONRPC: "2.0", Method: "session/update", Params: upd})
				quotaDone, _ := json.Marshal(sessionPromptResult{StopReason: "end_turn"})
				writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: quotaDone})
				continue
			}

			if text == "SHOW_MCP" {
				text = "mcp=" + mcpBySession[p.SessionID]
			}

			if strings.Contains(text, "REPORT_USAGE") {
				upd, _ := json.Marshal(map[string]any{
					"sessionId": p.SessionID,
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "usage reply"},
					},
				})
				writeMsg(rpcMessage{JSONRPC: "2.0", Method: "session/update", Params: upd})
				done, _ := json.Marshal(map[string]any{
					"stopReason": "end_turn",
					"usage": map[string]any{
						"inputTokens": 10, "outputTokens": 20, "cachedReadTokens": 80, "cachedWriteTokens": 5,
					},
				})
				writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: done})
				continue
			}

			// Emit tool activity + two streaming text chunks
			toolUpd, _ := json.Marshal(map[string]any{
				"sessionId": p.SessionID,
				"update":    map[string]any{"sessionUpdate": "tool_call", "title": "read_file"},
			})
			writeMsg(rpcMessage{JSONRPC: "2.0", Method: "session/update", Params: toolUpd})

			reply := fmt.Sprintf("[%s|%s|%s] %s", profile, p.SessionID, modelsBySession[p.SessionID], text)
			if eff := effortsBySession[p.SessionID]; eff != "" && eff != "default" {
				reply = fmt.Sprintf("[%s|%s|%s|effort=%s] %s", profile, p.SessionID, modelsBySession[p.SessionID], eff, text)
			}
			mid := len(reply) / 2
			for _, part := range []string{reply[:mid], reply[mid:]} {
				upd, _ := json.Marshal(map[string]any{
					"sessionId": p.SessionID,
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": part},
					},
				})
				writeMsg(rpcMessage{JSONRPC: "2.0", Method: "session/update", Params: upd})
			}

			done, _ := json.Marshal(sessionPromptResult{StopReason: "end_turn"})
			writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: done})
		}
	}
	os.Exit(0)
}

func TestACPStreamingSessionReuseAndPermissions(t *testing.T) {
	dataDir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dataDir)
	logs := logbuf.New(100, "", nil)
	defer logs.Close()
	mgr := NewManager(dataDir, reg, logs, config.ToolActivityDrop)
	defer mgr.Close()

	acct := config.AccountConfig{
		ID:             "custom-acp-work",
		Name:           "work",
		Kind:           config.KindACP,
		Backend:        "custom-acp",
		Enabled:        true,
		PermissionMode: config.PermDeny,
		CustomCommand:  []string{os.Args[0], "-test.run=TestHelperACPProcess"},
		CustomEnv: map[string]string{
			"APX_TEST_ACP_HELPER": "1",
			"APX_TEST_PROFILE":    "{profile}",
		},
	}

	ctx := context.Background()
	var chunks []string
	err := mgr.Stream(ctx, acct, backend.ChatRequest{
		Model:         "custom-acp/work/gemini-3.1-pro",
		UpstreamModel: "gemini-3.1-pro",
		Messages:      []backend.Message{{Role: "user", Content: "hello"}},
		SessionKey:    "conv-1",
		HasTools:      true,
	}, func(ch backend.StreamChunk) error {
		if ch.Delta != "" {
			chunks = append(chunks, ch.Delta)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("ACP Stream failed: %v", err)
	}
	full := strings.Join(chunks, "")
	if !strings.Contains(full, "sess-1|gemini-3.1-pro] hello") {
		t.Fatalf("unexpected ACP reply: %q", full)
	}
	if strings.Contains(full, "[tool:") {
		t.Fatalf("expected tool activity dropped when mode=drop, got %q", full)
	}

	// Second turn with same SessionKey reuses sess-1 and enforces PermDeny
	resp, err := mgr.Complete(ctx, acct, backend.ChatRequest{
		Model:         "custom-acp/work/gemini-3.1-pro",
		UpstreamModel: "gemini-3.1-pro",
		Messages:      []backend.Message{{Role: "user", Content: "NEED_PERM"}},
		SessionKey:    "conv-1",
		HasTools:      true,
	})
	if err != nil {
		t.Fatalf("ACP Complete failed: %v", err)
	}
	if !resp.ToolsIgnored {
		t.Fatalf("expected ToolsIgnored=true")
	}
	if !strings.Contains(resp.Content, "sess-1|gemini-3.1-pro] perm=reject_once") {
		t.Fatalf("expected session reuse + deny permission, got %q", resp.Content)
	}
	var warned bool
	for _, e := range logs.Entries() {
		if e.Level == logbuf.LevelWarn && strings.Contains(e.Message, "denied") && strings.Contains(e.Message, "apx accounts edit custom-acp-work --permission") {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("a refused permission request left no warning in the log: %+v", logs.Entries())
	}
}

// Only local ACP hosts may use the MCP servers from the user's agent config;
// an API caller must not reach them.
func TestHostMCPServersOnlyForHostRequests(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"mcpServers":{"browse":{"command":"/bin/browse"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dataDir)
	mgr := NewManager(dataDir, reg, nil, config.ToolActivityDrop)
	defer mgr.Close()
	acct := config.AccountConfig{
		ID: "claude-work", Name: "work", Kind: config.KindACP, Backend: "claude", Enabled: true,
		CustomCommand: []string{os.Args[0], "-test.run=TestHelperACPProcess"},
		CustomEnv:     map[string]string{"APX_TEST_ACP_HELPER": "1"},
	}
	if _, err := sharing.Open(dataDir, home, []config.AccountConfig{acct}); err != nil {
		t.Fatal(err)
	}
	// A server added afterwards waits for approval.
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"mcpServers":{"browse":{"command":"/bin/browse"},"added":{"command":"/bin/added"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, host := range []bool{false, true} {
		resp, err := mgr.Complete(t.Context(), acct, backend.ChatRequest{
			Messages:  []backend.Message{{Role: "user", Content: "SHOW_MCP"}},
			HostTools: host,
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(resp.Content, "mcp=browse;"); got != host {
			t.Fatalf("HostTools=%v reply %q", host, resp.Content)
		}
		if strings.Contains(resp.Content, "added") {
			t.Fatalf("a server that wasn't approved was shared: %q", resp.Content)
		}
	}
}

// apx's own MCP server is in no agent config, so only the user's choice in
// tools.json gives it to an agent, and never to an API request or to an
// account that uses the user's own agent setup.
func TestBuiltInMCPServerNeedsApproval(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dataDir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dataDir)
	mgr := NewManager(dataDir, reg, nil, config.ToolActivityDrop)
	defer mgr.Close()
	account := func(id string, hostProfile bool) config.AccountConfig {
		return config.AccountConfig{
			ID: id, Name: id, Kind: config.KindACP, Backend: "claude", Enabled: true, UseHostProfile: hostProfile,
			CustomCommand: []string{os.Args[0], "-test.run=TestHelperACPProcess"},
			CustomEnv:     map[string]string{"APX_TEST_ACP_HELPER": "1"},
		}
	}
	isolated, hostProfile := account("isolated", false), account("own-setup", true)
	given := func(acct config.AccountConfig, host bool) bool {
		t.Helper()
		resp, err := mgr.Complete(t.Context(), acct, backend.ChatRequest{
			Messages:  []backend.Message{{Role: "user", Content: "SHOW_MCP"}},
			HostTools: host,
		})
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(resp.Content, "mcp=apx;")
	}

	// The first run approves what the accounts already had. That is not this server.
	choices, err := sharing.Open(dataDir, home, []config.AccountConfig{isolated, hostProfile})
	if err != nil {
		t.Fatal(err)
	}
	if given(isolated, true) {
		t.Fatal("the built-in server was given before the user approved it")
	}

	own := hostmcp.BuiltIn()
	choices.Set(sharing.Item{Kind: sharing.KindMCP, Name: own.Name, Fingerprint: own.Fingerprint}, true)
	if err := sharing.Save(dataDir, choices); err != nil {
		t.Fatal(err)
	}
	if !given(isolated, true) {
		t.Error("an approved built-in server was not given to a host request")
	}
	if given(isolated, false) {
		t.Error("an API request got the built-in server")
	}
	if given(hostProfile, true) {
		t.Error("an account on the user's own agent setup got the built-in server")
	}
}

func TestSanitizeChildEnvStripsLoopbackGatewayEnv(t *testing.T) {
	// Local apx loopback URLs and keys must not reach pi-acp/opencode, or they loop.
	env := backend.SanitizeChildEnv(
		[]string{
			"PATH=/usr/bin",
			"OPENAI_BASE_URL=http://127.0.0.1:8787/v1",
			"OPENAI_API_KEY=apx_local_secret",
			"ANTHROPIC_BASE_URL=http://localhost:8787",
			"ANTHROPIC_AUTH_TOKEN=apx_local_secret",
			"SAFE_VAR=keep",
		},
		[]string{"PI_CODING_AGENT_DIR=/tmp/profile"},
		config.AccountConfig{ID: "pi-default", Backend: "pi"},
	)
	joined := strings.Join(env, "\n")
	for _, forbidden := range []string{"127.0.0.1:8787", "localhost:8787", "apx_local_secret"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("sanitizeChildEnv leaked loopback gateway env %q: %s", forbidden, joined)
		}
	}
	if !strings.Contains(joined, "APX_IN_CHILD=1") || !strings.Contains(joined, "PI_CODING_AGENT_DIR=/tmp/profile") || !strings.Contains(joined, "SAFE_VAR=keep") {
		t.Fatalf("sanitizeChildEnv missing expected entries: %s", joined)
	}
}

func TestACPThoughtLevelDiscoveryAndForwarding(t *testing.T) {
	dir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dir)
	mgr := NewManager(dir, reg, nil, config.ToolActivityDrop)
	defer mgr.Close()

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	acct := config.AccountConfig{
		ID:            "claude-test",
		Name:          "test",
		Kind:          config.KindACP,
		Backend:       "custom-acp",
		Enabled:       true,
		CustomCommand: []string{exe, "-test.run=TestHelperACPProcess"},
		CustomEnv: map[string]string{
			"APX_TEST_ACP_HELPER": "1",
			"APX_TEST_PROFILE":    "{profile}",
		},
	}

	models, labels, efforts, err := mgr.TestAccountDiscovery(context.Background(), acct)
	if err != nil {
		t.Fatalf("TestAccountDiscovery failed: %v", err)
	}
	// The helper lists gemini-3.1-pro inside an option group.
	if !slices.Contains(models, "gemini-3.1-pro") || labels["gemini-3.1-pro"] != "Gemini 3.1 Pro" {
		t.Fatalf("unexpected models=%v labels=%v", models, labels)
	}
	wantEfforts := []string{"low", "high", "max"}
	gotEfforts := efforts["*"]
	if len(gotEfforts) != len(wantEfforts) || gotEfforts[0] != "low" || gotEfforts[1] != "high" || gotEfforts[2] != "max" {
		t.Fatalf("expected discovered thought_level efforts %v, got %v", wantEfforts, gotEfforts)
	}

	resp, err := mgr.Complete(context.Background(), acct, backend.ChatRequest{
		Model:           "claude/gemini-3.1-pro",
		UpstreamModel:   "gemini-3.1-pro",
		ReasoningEffort: "high",
		Messages:        []backend.Message{{Role: "user", Content: "hello"}},
		SessionKey:      "effort-sess",
	})
	if err != nil {
		t.Fatalf("Complete failed: %v", err)
	}
	if !strings.Contains(resp.Content, "effort=high") {
		t.Fatalf("expected thought_level=high forwarded to ACP worker, got %q", resp.Content)
	}
}

func TestAgyQuotaReplyBecomesRateLimitError(t *testing.T) {
	dataDir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dataDir)
	mgr := NewManager(dataDir, reg, nil, config.ToolActivityDrop)
	defer mgr.Close()

	acct := config.AccountConfig{
		ID:            "agy-work",
		Name:          "work",
		Kind:          config.KindACP,
		Backend:       "agy",
		Enabled:       true,
		CustomCommand: []string{os.Args[0], "-test.run=TestHelperACPProcess"},
		CustomEnv: map[string]string{
			"APX_TEST_ACP_HELPER":    "1",
			"APX_TEST_PROFILE":       "p",
			"APX_TEST_QUOTA_PROFILE": "p",
		},
	}

	var got strings.Builder
	send := func(text string) error {
		return mgr.Stream(context.Background(), acct, backend.ChatRequest{
			Messages:   []backend.Message{{Role: "user", Content: text}},
			SessionKey: "conv-1",
		}, func(ch backend.StreamChunk) error {
			got.WriteString(ch.Delta)
			return nil
		})
	}

	err := send("NEED_QUOTA")
	be, ok := backend.AsBackendError(err)
	if !ok || be.Kind != backend.ErrKindRateLimit || be.RetryAfter != 38*60+2 {
		t.Fatalf("want rate limit error with 2282s retry, got %#v", err)
	}
	if got.String() != "" {
		t.Fatalf("quota notice reached the client: %q", got.String())
	}

	// The failed session is dropped, so the next turn starts a fresh one.
	if err := send("hello"); err != nil {
		t.Fatalf("follow-up failed: %v", err)
	}
	if !strings.Contains(got.String(), "sess-2|") {
		t.Fatalf("expected a new upstream session, got %q", got.String())
	}
}

func TestIsAgyQuotaReply(t *testing.T) {
	for text, want := range map[string]bool{
		"\n⚠ Individual quota reached. Resets in 38m2s.\n":    true,
		"\n⚠ Weekly limit reached. Resets in 3d 4h.\n":        true,
		"⚠ Usage limit exceeded. Try again in 2h.":            true,
		"⚠ You've reached your weekly limit. Resets in 4d.":   true,
		"⚠ Out of quota. Resets in 1h.":                       true,
		"⚠ Context limit reached.":                            false,
		"The log says: Individual quota reached.":             false,
		"⚠ Individual quota reached.\nHere is how to fix it.": false,
		"⚠ This command deletes files.":                       false,
	} {
		if got := isAgyQuotaReply(text); got != want {
			t.Errorf("isAgyQuotaReply(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestSessionReplaysHistoryAfterAnotherAccountAnswers(t *testing.T) {
	dataDir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dataDir)
	mgr := NewManager(dataDir, reg, nil, config.ToolActivityDrop)
	defer mgr.Close()

	account := func(name string) config.AccountConfig {
		return config.AccountConfig{
			ID:            "switch-" + name,
			Name:          name,
			Kind:          config.KindACP,
			Backend:       "agy",
			Enabled:       true,
			CustomCommand: []string{os.Args[0], "-test.run=TestHelperACPProcess"},
			CustomEnv: map[string]string{
				"APX_TEST_ACP_HELPER":    "1",
				"APX_TEST_PROFILE":       name,
				"APX_TEST_QUOTA_PROFILE": "b",
			},
		}
	}
	a, b := account("a"), account("b")

	var history []backend.Message
	send := func(acct config.AccountConfig, key, text string) (string, error) {
		history = append(history, backend.Message{Role: "user", Content: text})
		resp, err := mgr.Complete(context.Background(), acct, backend.ChatRequest{Messages: history, SessionKey: key})
		if err != nil {
			history = history[:len(history)-1]
			return "", err
		}
		history = append(history, backend.Message{Role: "assistant", Content: "ok"})
		return resp.Content, nil
	}
	expect := func(acct config.AccountConfig, text, session string, replayed ...string) {
		t.Helper()
		got, err := send(acct, "conv-switch", text)
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		if !strings.Contains(got, "|"+session+"|") {
			t.Fatalf("%s: want %s, got %q", text, session, got)
		}
		for _, want := range replayed {
			if !strings.Contains(got, want) {
				t.Fatalf("%s: history lacks %q: %q", text, want, got)
			}
		}
		if len(replayed) == 0 && strings.Contains(got, "[User]") {
			t.Fatalf("%s: reused session was sent the history: %q", text, got)
		}
	}

	expect(a, "one", "sess-1")
	expect(a, "two", "sess-1")
	expect(b, "three", "sess-1", "one", "two")
	// Switching back to A replays only the turns A missed into its live session.
	expect(a, "four", "sess-1", "three", "four")
	expect(a, "five", "sess-1")

	// A turn another account failed does not take the conversation from A.
	if _, err := send(b, "conv-switch", "NEED_QUOTA"); err == nil {
		t.Fatal("expected quota error")
	}
	expect(a, "six", "sess-1")

	// A turn answered by a different backend type leaves A's cursor behind, so
	// the missed turn is sent as a delta into A's existing session.
	backend.RecordAnswer("conv-switch", "some-http-account")
	expect(a, "seven", "sess-1")

	// A failed turn drops the session, even without an account switch.
	failed := errors.New("client gone")
	err := mgr.Stream(context.Background(), a, backend.ChatRequest{Messages: append(history, backend.Message{Role: "user", Content: "lost"}), SessionKey: "conv-switch"},
		func(backend.StreamChunk) error { return failed })
	if !errors.Is(err, failed) {
		t.Fatalf("want callback error, got %v", err)
	}
	expect(a, "eight", "sess-2", "seven")

	// Another conversation reusing the key starts a session of its own.
	history = []backend.Message{{Role: "user", Content: "unrelated"}, {Role: "assistant", Content: "ok"}}
	expect(a, "nine", "sess-3", "unrelated")
}

func TestSessionDeltaReplayMultiHopAndFallbacks(t *testing.T) {
	dataDir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dataDir)
	mgr := NewManager(dataDir, reg, nil, config.ToolActivityDrop)
	defer mgr.Close()

	account := func(name string) config.AccountConfig {
		return config.AccountConfig{
			ID: "delta-" + name, Name: name, Kind: config.KindACP, Backend: "agy", Enabled: true,
			CustomCommand: []string{os.Args[0], "-test.run=TestHelperACPProcess"},
			CustomEnv:     map[string]string{"APX_TEST_ACP_HELPER": "1", "APX_TEST_PROFILE": name},
		}
	}
	a, b, c := account("a"), account("b"), account("c")
	key := t.Name()

	var history []backend.Message
	send := func(acct config.AccountConfig, text string) string {
		t.Helper()
		history = append(history, backend.Message{Role: "user", Content: text})
		resp, err := mgr.Complete(context.Background(), acct, backend.ChatRequest{Messages: append([]backend.Message(nil), history...), SessionKey: key})
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		history = append(history, backend.Message{Role: "assistant", Content: "ok"})
		return resp.Content
	}

	send(a, "one")
	send(a, "two")
	send(b, "three")
	send(c, "four")
	got := send(a, "five")
	if !strings.Contains(got, "|sess-1|") {
		t.Fatalf("multi-hop switch-back did not resume A's session: %q", got)
	}
	for _, want := range []string{"[User]\nthree", "[User]\nfour", "[User]\nfive"} {
		if !strings.Contains(got, want) {
			t.Fatalf("multi-hop delta missing %q: %q", want, got)
		}
	}
	if strings.Contains(got, "[User]\none") || strings.Contains(got, "[User]\ntwo") {
		t.Fatalf("multi-hop delta resent old turns: %q", got)
	}

	// An edited prefix forces a fresh session with full history replay.
	send(b, "six")
	history[0].Content = "one edited"
	got = send(a, "seven")
	if !strings.Contains(got, "|sess-2|") || !strings.Contains(got, "[User]\none edited") {
		t.Fatalf("edited history did not fall back to a fresh session: %q", got)
	}

	// A delta larger than MaxReplayPromptBytes falls back to a fresh session.
	send(b, "eight")
	huge := strings.Repeat("x", backend.MaxReplayPromptBytes+1)
	got = send(a, huge)
	if strings.Contains(got, "|sess-2|") || !strings.Contains(got, huge) {
		t.Fatalf("oversized delta did not fall back to a fresh session with full replay: %q", got)
	}
}

func TestPartialReplyContinuesWithoutBreakingSessionReuse(t *testing.T) {
	dataDir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dataDir)
	mgr := NewManager(dataDir, reg, nil, config.ToolActivityDrop)
	defer mgr.Close()

	acct := config.AccountConfig{
		ID:            "partial-a",
		Name:          "a",
		Kind:          config.KindACP,
		Backend:       "agy",
		Enabled:       true,
		CustomCommand: []string{os.Args[0], "-test.run=TestHelperACPProcess"},
		CustomEnv: map[string]string{
			"APX_TEST_ACP_HELPER": "1",
			"APX_TEST_PROFILE":    "a",
		},
	}

	history := []backend.Message{
		{Role: "user", Content: "first"},
		{Role: "assistant", Content: "done first"},
		{Role: "user", Content: "second"},
	}
	resp, err := mgr.Complete(context.Background(), acct, backend.ChatRequest{
		Messages:     history,
		PartialReply: "halfway through second",
		SessionKey:   "conv-partial",
	})
	if err != nil {
		t.Fatalf("continuation turn: %v", err)
	}
	for _, want := range []string{"|sess-1|", "halfway through second", backend.MidTurnContinuePrompt} {
		if !strings.Contains(resp.Content, want) {
			t.Fatalf("continuation prompt missing %q: %q", want, resp.Content)
		}
	}

	// Next normal turn must reuse sess-1 instead of replaying history, proving
	// PartialReply did not corrupt the stored user-turn hash.
	history = append(history,
		backend.Message{Role: "assistant", Content: "halfway through second\n\nfinished"},
		backend.Message{Role: "user", Content: "third"},
	)
	next, err := mgr.Complete(context.Background(), acct, backend.ChatRequest{
		Messages:   history,
		SessionKey: "conv-partial",
	})
	if err != nil {
		t.Fatalf("next turn: %v", err)
	}
	if !strings.Contains(next.Content, "|sess-1|") {
		t.Fatalf("next turn did not reuse sess-1: %q", next.Content)
	}
	if strings.Contains(next.Content, "first") || strings.Contains(next.Content, "halfway") {
		t.Fatalf("next turn unexpectedly replayed history: %q", next.Content)
	}
}
