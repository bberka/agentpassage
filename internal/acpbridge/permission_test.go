package acpbridge

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/secrets"
)

// TestHelperPermissionAgent asks its client for permission on every prompt and
// reports the option it got back.
func TestHelperPermissionAgent(t *testing.T) {
	if os.Getenv("APX_TEST_PERMISSION_AGENT") != "1" {
		return
	}
	out := func(v map[string]any) {
		v["jsonrpc"] = "2.0"
		b, _ := json.Marshal(v)
		fmt.Println(string(b))
	}
	update := func(sid string, text string) {
		out(map[string]any{"method": "session/update", "params": map[string]any{
			"sessionId": sid,
			"update": map[string]any{"sessionUpdate": "agent_message_chunk",
				"content": map[string]any{"type": "text", "text": text}},
		}})
	}
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	permID := 0
	for sc.Scan() {
		var m struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params struct {
				SessionID string `json:"sessionId"`
			} `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		switch m.Method {
		case "initialize":
			out(map[string]any{"id": m.ID, "result": map[string]any{"protocolVersion": 1}})
		case "session/new":
			out(map[string]any{"id": m.ID, "result": map[string]any{"sessionId": "up-perm"}})
		case "session/prompt":
			permID++
			reqID := "perm-" + strconv.Itoa(permID)
			out(map[string]any{"id": reqID, "method": "session/request_permission", "params": map[string]any{
				"sessionId": m.Params.SessionID,
				"toolCall": map[string]any{
					"toolCallId": reqID,
					"kind":       "edit",
					"title":      "Edit a.txt",
				},
				"options": []map[string]any{
					{"optionId": "allow_once", "name": "Allow once", "kind": "allow_once"},
					{"optionId": "reject_once", "name": "Reject", "kind": "reject_once"},
				},
			}})
			outcome := "none"
			for sc.Scan() {
				var reply struct {
					ID     any             `json:"id"`
					Result json.RawMessage `json:"result"`
				}
				if json.Unmarshal(sc.Bytes(), &reply) != nil || fmt.Sprint(reply.ID) != reqID {
					continue
				}
				var res struct {
					Outcome struct {
						Outcome  string `json:"outcome"`
						OptionID string `json:"optionId"`
					} `json:"outcome"`
				}
				_ = json.Unmarshal(reply.Result, &res)
				outcome = res.Outcome.Outcome
				if res.Outcome.OptionID != "" {
					outcome += ":" + res.Outcome.OptionID
				}
				break
			}
			update(m.Params.SessionID, "perm:"+outcome)
			out(map[string]any{"id": m.ID, "result": map[string]any{"stopReason": "end_turn"}})
		default:
			out(map[string]any{"id": m.ID, "result": map[string]any{}})
		}
	}
}

func newPermissionTestGateway(t *testing.T, permMode string, explicit bool) *gateway.Server {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{{
		ID:                     "agent",
		Name:                   "agent",
		Kind:                   config.KindACP,
		Backend:                "custom-acp",
		Enabled:                true,
		MaxConcurrency:         1,
		ExposeMode:             config.ExposePrefix,
		ModelPrefix:            "agent-",
		Models:                 []string{"m1"},
		PermissionMode:         permMode,
		PermissionModeExplicit: explicit,
		CustomCommand:          []string{os.Args[0], "-test.run=TestHelperPermissionAgent"},
		CustomEnv:              map[string]string{"APX_TEST_PERMISSION_AGENT": "1"},
	}}
	reg, _ := descriptors.LoadRegistry(dir)
	gw := gateway.New(dir, cfg, secrets.NewFileOnly(dir), reg, nil)
	t.Cleanup(func() { _ = gw.Usage().Close() })
	t.Cleanup(gw.ACP().Close)
	return gw
}

// runPermissionTurn prompts once, answers any host permission request with
// allow_once, and returns how often the host was asked plus the agent's report.
func runPermissionTurn(t *testing.T, gw *gateway.Server, hostMode string) (int, string) {
	t.Helper()
	permCount := 0
	var agentText strings.Builder
	runBridgeInteractive(t, gw, func(send func(string), readLine func() map[string]any) {
		send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
		_ = readLine()
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":%q}}`, t.TempDir()))
		var sid string
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 2 {
				res, _ := m["result"].(map[string]any)
				sid, _ = res["sessionId"].(string)
				break
			}
		}
		if hostMode != "" {
			send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/set_mode","params":{"sessionId":%q,"modeId":%q}}`, sid, hostMode))
			for {
				m := readLine()
				if id, ok := m["id"].(float64); ok && id == 3 {
					break
				}
			}
		}
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"edit it"}]}}`, sid))
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 4 {
				break
			}
			method, _ := m["method"].(string)
			switch method {
			case "session/request_permission":
				permCount++
				rawID, _ := json.Marshal(m["id"])
				send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"outcome":{"outcome":"selected","optionId":"allow_once"}}}`, string(rawID)))
			case "session/update":
				params, _ := m["params"].(map[string]any)
				upd, _ := params["update"].(map[string]any)
				if upd["sessionUpdate"] == "agent_message_chunk" {
					content, _ := upd["content"].(map[string]any)
					text, _ := content["text"].(string)
					agentText.WriteString(text)
				}
			}
		}
	})
	return permCount, agentText.String()
}

func TestAgentPermissionModePrecedence(t *testing.T) {
	cases := []struct {
		name          string
		accountMode   string
		explicitMode  bool
		hostMode      string
		wantPermCount int
	}{
		{name: "forwarded without host mode", wantPermCount: 1},
		{name: "keeps explicit account mode", accountMode: config.PermAutoApprove, explicitMode: true, wantPermCount: 0},
		{name: "keeps host mode", hostMode: "auto", wantPermCount: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gw := newPermissionTestGateway(t, tc.accountMode, tc.explicitMode)
			permCount, text := runPermissionTurn(t, gw, tc.hostMode)
			if permCount != tc.wantPermCount {
				t.Fatalf("host permission requests = %d, want %d", permCount, tc.wantPermCount)
			}
			if !strings.Contains(text, "perm:selected:allow_once") {
				t.Fatalf("agent got %q, want perm:selected:allow_once", text)
			}
		})
	}
}

func TestAPIKeyPermissionForwardedWithoutHostMode(t *testing.T) {
	var round int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		round++
		w.Header().Set("Content-Type", "text/event-stream")
		if round == 1 {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_c","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"echo hi\"}"}}]}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		} else {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"done"}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		}
		fmt.Fprintln(w, `data: [DONE]`)
	}))
	defer upstream.Close()

	gw := newAPIKeyTestGatewayPerm(t, upstream.URL, false, "", false)
	permCount := 0
	var builder strings.Builder
	runBridgeInteractive(t, gw, func(send func(string), readLine func() map[string]any) {
		send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
		_ = readLine()
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":%q}}`, t.TempDir()))
		var sid string
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 2 {
				res, _ := m["result"].(map[string]any)
				sid, _ = res["sessionId"].(string)
				break
			}
		}
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"run it"}]}}`, sid))
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 3 {
				break
			}
			method, _ := m["method"].(string)
			switch method {
			case "session/request_permission":
				permCount++
				rawID, _ := json.Marshal(m["id"])
				send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"outcome":{"outcome":"selected","optionId":"allow_once"}}}`, string(rawID)))
			case "session/update":
				params, _ := m["params"].(map[string]any)
				upd, _ := params["update"].(map[string]any)
				if upd["sessionUpdate"] == "agent_message_chunk" {
					content, _ := upd["content"].(map[string]any)
					text, _ := content["text"].(string)
					builder.WriteString(text)
				}
			}
		}
	})
	if permCount != 1 {
		t.Fatalf("host permission requests = %d, want 1", permCount)
	}
	if !strings.Contains(builder.String(), "done") {
		t.Fatalf("reply = %q, want done", builder.String())
	}
}

func TestAPIKeyPermissionRejectOnceDeniesExecution(t *testing.T) {
	workDir := t.TempDir()
	marker := filepath.Join(workDir, "should-not-exist.txt")
	var round int
	var toolResult string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		round++
		if round == 2 {
			body, _ := io.ReadAll(r.Body)
			toolResult = string(body)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if round == 1 {
			args, _ := json.Marshal(map[string]string{"path": "should-not-exist.txt", "content": "nope"})
			argStr, _ := json.Marshal(string(args))
			fmt.Fprintf(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_w","type":"function","function":{"name":"write_file","arguments":%s}}]}}]}`+"\n", string(argStr))
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		} else {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"acknowledged"}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		}
		fmt.Fprintln(w, `data: [DONE]`)
	}))
	defer upstream.Close()

	gw := newAPIKeyTestGatewayPerm(t, upstream.URL, false, "", false)
	permCount := 0
	runBridgeInteractive(t, gw, func(send func(string), readLine func() map[string]any) {
		send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
		_ = readLine()
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":%q}}`, workDir))
		var sid string
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 2 {
				res, _ := m["result"].(map[string]any)
				sid, _ = res["sessionId"].(string)
				break
			}
		}
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"write file"}]}}`, sid))
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 3 {
				break
			}
			if method, _ := m["method"].(string); method == "session/request_permission" {
				permCount++
				rawID, _ := json.Marshal(m["id"])
				send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"outcome":{"outcome":"selected","optionId":"reject_once"}}}`, string(rawID)))
			}
		}
	})
	if permCount != 1 {
		t.Fatalf("permission prompts = %d, want 1", permCount)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatalf("rejected write_file still created %s", marker)
	}
	if !strings.Contains(strings.ToLower(toolResult), "denied") {
		t.Fatalf("expected denied tool result in round 2 request, got %q", toolResult)
	}
}

func TestAPIKeyAcceptEditsApprovesEditsAsksForShell(t *testing.T) {
	workDir := t.TempDir()
	var round int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		round++
		w.Header().Set("Content-Type", "text/event-stream")
		switch round {
		case 1:
			args, _ := json.Marshal(map[string]string{"path": "ok.txt", "content": "edited"})
			argStr, _ := json.Marshal(string(args))
			fmt.Fprintf(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_e","type":"function","function":{"name":"write_file","arguments":%s}}]}}]}`+"\n", string(argStr))
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		case 2:
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_s","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"echo hi\"}"}}]}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		default:
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"done"}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		}
		fmt.Fprintln(w, `data: [DONE]`)
	}))
	defer upstream.Close()

	gw := newAPIKeyTestGatewayPerm(t, upstream.URL, false, "", false)
	var askedKinds []string
	runBridgeInteractive(t, gw, func(send func(string), readLine func() map[string]any) {
		send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
		_ = readLine()
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":%q}}`, workDir))
		var sid string
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 2 {
				res, _ := m["result"].(map[string]any)
				sid, _ = res["sessionId"].(string)
				break
			}
		}
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/set_mode","params":{"sessionId":%q,"modeId":"acceptEdits"}}`, sid))
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 3 {
				break
			}
		}
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"edit then run"}]}}`, sid))
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 4 {
				break
			}
			if method, _ := m["method"].(string); method == "session/request_permission" {
				params, _ := m["params"].(map[string]any)
				tc, _ := params["toolCall"].(map[string]any)
				kind, _ := tc["kind"].(string)
				askedKinds = append(askedKinds, kind)
				rawID, _ := json.Marshal(m["id"])
				send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"outcome":{"outcome":"selected","optionId":"reject_once"}}}`, string(rawID)))
			}
		}
	})
	raw, err := os.ReadFile(filepath.Join(workDir, "ok.txt"))
	if err != nil || string(raw) != "edited" {
		t.Fatalf("write_file should auto-approve in acceptEdits mode: raw=%q err=%v", string(raw), err)
	}
	if len(askedKinds) != 1 || askedKinds[0] != "execute" {
		t.Fatalf("askedKinds = %v, want [execute]", askedKinds)
	}
}

func TestAPIKeyPlanModeAllowsReadDeniesWrite(t *testing.T) {
	workDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workDir, "notes.txt"), []byte("plan-context"), 0o644); err != nil {
		t.Fatal(err)
	}
	var round int
	var readPayload, writePayload string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		round++
		body, _ := io.ReadAll(r.Body)
		if round == 2 {
			readPayload = string(body)
		} else if round == 3 {
			writePayload = string(body)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch round {
		case 1:
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_r","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"notes.txt\"}"}}]}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		case 2:
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_w","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"blocked.txt\",\"content\":\"no\"}"}}]}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		default:
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"planned"}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		}
		fmt.Fprintln(w, `data: [DONE]`)
	}))
	defer upstream.Close()

	gw := newAPIKeyTestGatewayPerm(t, upstream.URL, false, "", false)
	permCount := 0
	runBridgeInteractive(t, gw, func(send func(string), readLine func() map[string]any) {
		send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
		_ = readLine()
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":%q}}`, workDir))
		var sid string
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 2 {
				res, _ := m["result"].(map[string]any)
				sid, _ = res["sessionId"].(string)
				break
			}
		}
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/set_mode","params":{"sessionId":%q,"modeId":"plan"}}`, sid))
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 3 {
				break
			}
		}
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"inspect and plan"}]}}`, sid))
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 4 {
				break
			}
			if method, _ := m["method"].(string); method == "session/request_permission" {
				permCount++
			}
		}
	})
	if permCount != 0 {
		t.Fatalf("plan mode should not prompt host, got %d prompts", permCount)
	}
	if !strings.Contains(readPayload, "plan-context") {
		t.Fatalf("plan mode should allow read_file, got round 2 body: %q", readPayload)
	}
	if !strings.Contains(strings.ToLower(writePayload), "denied") {
		t.Fatalf("plan mode should deny write_file, got round 3 body: %q", writePayload)
	}
	if _, err := os.Stat(filepath.Join(workDir, "blocked.txt")); err == nil {
		t.Fatalf("plan mode created blocked.txt")
	}
}
