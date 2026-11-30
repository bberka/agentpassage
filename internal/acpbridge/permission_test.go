package acpbridge

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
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

func TestAgentPermissionForwardedWithoutHostMode(t *testing.T) {
	gw := newPermissionTestGateway(t, "", false)
	permCount, text := runPermissionTurn(t, gw, "")
	if permCount != 1 {
		t.Fatalf("host permission requests = %d, want 1", permCount)
	}
	if !strings.Contains(text, "perm:selected:allow_once") {
		t.Fatalf("agent got %q, want the host's allow_once", text)
	}
}

func TestAgentPermissionKeepsExplicitAccountMode(t *testing.T) {
	gw := newPermissionTestGateway(t, config.PermAutoApprove, true)
	permCount, text := runPermissionTurn(t, gw, "")
	if permCount != 0 {
		t.Fatalf("host permission requests = %d, want 0 for an explicit account mode", permCount)
	}
	if !strings.Contains(text, "perm:selected:allow_once") {
		t.Fatalf("agent got %q, want auto-approval", text)
	}
}

func TestAgentPermissionKeepsHostMode(t *testing.T) {
	gw := newPermissionTestGateway(t, "", false)
	permCount, text := runPermissionTurn(t, gw, "auto")
	if permCount != 0 {
		t.Fatalf("host permission requests = %d, want 0 when the host set auto", permCount)
	}
	if !strings.Contains(text, "perm:selected:allow_once") {
		t.Fatalf("agent got %q, want the host mode's auto-approval", text)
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
