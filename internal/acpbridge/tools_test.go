package acpbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/hostmcp"
	"github.com/bberka/agentpassage/internal/secrets"
)

func init() {
	if os.Getenv("APX_TEST_FAKE_MCP") == "1" {
		runFakeMCPServer()
		os.Exit(0)
	}
}

func runFakeMCPServer() {
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal([]byte(line), &msg) != nil || len(msg.ID) == 0 {
			continue
		}
		var res any
		switch msg.Method {
		case "initialize":
			res = map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]string{"name": "demo", "version": "1.0"},
			}
		case "tools/list":
			res = map[string]any{
				"tools": []map[string]any{{
					"name":        "ping",
					"description": "Echo a message",
					"inputSchema": map[string]any{
						"type":       "object",
						"properties": map[string]any{"msg": map[string]any{"type": "string"}},
					},
				}},
			}
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			val, _ := p.Arguments["msg"].(string)
			res = map[string]any{
				"content": []map[string]any{{"type": "text", "text": "pong:" + val}},
			}
		}
		out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": res})
		_, _ = os.Stdout.Write(append(out, '\n'))
	}
}

func newAPIKeyTestGateway(t *testing.T, baseURL string, exposeModes bool) *gateway.Server {
	t.Helper()
	return newAPIKeyTestGatewayPerm(t, baseURL, exposeModes, config.PermAutoApprove, true)
}

func newAPIKeyTestGatewayPerm(t *testing.T, baseURL string, exposeModes bool, permMode string, explicit bool) *gateway.Server {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.ACP.ExposeModes = exposeModes
	cfg.ACP.APIKeyHarness = config.APIKeyHarnessBuiltin
	cfg.Accounts = []config.AccountConfig{{
		ID:                     "ds",
		Name:                   "main",
		Kind:                   config.KindAPIKey,
		Backend:                "deepseek",
		Enabled:                true,
		BaseURL:                baseURL + "/v1",
		AuthStyle:              config.AuthNone,
		ExposeMode:             config.ExposePool,
		Models:                 []string{"deepseek-chat"},
		MaxConcurrency:         2,
		PermissionMode:         permMode,
		PermissionModeExplicit: explicit,
	}}
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	gw := gateway.New(dir, cfg, sec, reg, nil)
	t.Cleanup(func() { _ = gw.Usage().Close() })
	return gw
}

func TestACPBridgeAPIKeyToolsEndToEnd(t *testing.T) {
	var mu sync.Mutex
	var round int
	var seenTools bool
	var toolResults []string

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Tools    []any `json:"tools"`
			Messages []struct {
				Role       string `json:"role"`
				Content    string `json:"content"`
				ToolCallID string `json:"tool_call_id"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)

		mu.Lock()
		round++
		cur := round
		if len(req.Tools) >= 6 {
			seenTools = true
		}
		for _, m := range req.Messages {
			if m.Role == "tool" {
				toolResults = append(toolResults, m.Content)
			}
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		switch cur {
		case 1:
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"hello.txt\",\"content\":\"hello world\"}"}}]}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		case 2:
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_2","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"hello.txt\"}"}},{"index":1,"id":"call_3","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"cat hello.txt\"}"}}]}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		default:
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"Done: hello world"}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		}
		fmt.Fprintln(w, `data: [DONE]`)
	}))
	defer upstream.Close()

	workDir := t.TempDir()
	gw := newAPIKeyTestGateway(t, upstream.URL, false)

	var updates []string
	var reply strings.Builder
	var promptErr error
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
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"create hello.txt and read it"}]}}`, sid))
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 3 {
				if e, ok := m["error"].(map[string]any); ok {
					promptErr = fmt.Errorf("%v", e["message"])
				}
				break
			}
			params, _ := m["params"].(map[string]any)
			upd, _ := params["update"].(map[string]any)
			if kind, _ := upd["sessionUpdate"].(string); kind != "" {
				updates = append(updates, kind)
				if kind == "agent_message_chunk" {
					content, _ := upd["content"].(map[string]any)
					text, _ := content["text"].(string)
					reply.WriteString(text)
				}
			}
		}
	})

	if promptErr != nil {
		t.Fatalf("prompt failed: %v", promptErr)
	}
	if !seenTools {
		t.Fatal("expected tools in upstream request")
	}
	if reply.String() != "Done: hello world" {
		t.Fatalf("reply = %q, want Done: hello world", reply.String())
	}
	data, err := os.ReadFile(filepath.Join(workDir, "hello.txt"))
	if err != nil || string(data) != "hello world" {
		t.Fatalf("hello.txt = %q, err=%v", string(data), err)
	}
	joined := strings.Join(updates, ",")
	if !strings.Contains(joined, "tool_call") || !strings.Contains(joined, "tool_call_update") {
		t.Fatalf("expected tool_call and tool_call_update in updates, got %v", updates)
	}
	if len(toolResults) == 0 {
		t.Fatal("expected tool results sent back to upstream")
	}
}

func TestACPBridgeAPIKeyHostCapabilitiesAndPermissions(t *testing.T) {
	var mu sync.Mutex
	var round int
	var gotDenied bool

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)

		mu.Lock()
		round++
		cur := round
		for _, m := range req.Messages {
			if m.Role == "tool" && strings.Contains(m.Content, "Permission denied") {
				gotDenied = true
			}
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		switch cur {
		case 1:
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_w","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"a.txt\",\"content\":\"hi\"}"}}]}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		case 2:
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_c","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"rm -rf /\"}"}}]}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		default:
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"ok"}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		}
		fmt.Fprintln(w, `data: [DONE]`)
	}))
	defer upstream.Close()

	workDir := t.TempDir()
	gw := newAPIKeyTestGateway(t, upstream.URL, true)

	var hostWritePath string
	var permCount int
	runBridgeInteractive(t, gw, func(send func(string), readLine func() map[string]any) {
		send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{"fs":{"readTextFile":true,"writeTextFile":true},"terminal":true}}}`)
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
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/set_mode","params":{"sessionId":%q,"modeId":"default"}}`, sid))
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 3 {
				break
			}
		}
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"write and run"}]}}`, sid))
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 4 {
				break
			}
			method, _ := m["method"].(string)
			switch method {
			case "session/request_permission":
				permCount++
				params, _ := m["params"].(map[string]any)
				tc, _ := params["toolCall"].(map[string]any)
				kind, _ := tc["kind"].(string)
				outcome := map[string]any{"outcome": "cancelled"}
				if kind == "edit" {
					outcome = map[string]any{"outcome": "selected", "optionId": "allow_once"}
				}
				rawID, _ := json.Marshal(m["id"])
				send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"outcome":%s}}`, string(rawID), mustJSON(outcome)))
			case "fs/write_text_file":
				params, _ := m["params"].(map[string]any)
				hostWritePath, _ = params["path"].(string)
				rawID, _ := json.Marshal(m["id"])
				send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{}}`, string(rawID)))
			}
		}
	})

	if permCount != 2 {
		t.Fatalf("permCount = %d, want 2", permCount)
	}
	if hostWritePath != filepath.Join(workDir, "a.txt") {
		t.Fatalf("hostWritePath = %q, want %q", hostWritePath, filepath.Join(workDir, "a.txt"))
	}
	if !gotDenied {
		t.Fatal("expected denied run_command result sent back to model")
	}
}

func TestACPBridgeAPIKeyMCPServer(t *testing.T) {
	var mu sync.Mutex
	var round int
	var gotPong bool

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)

		mu.Lock()
		round++
		cur := round
		for _, m := range req.Messages {
			if m.Role == "tool" && strings.Contains(m.Content, "pong:hello") {
				gotPong = true
			}
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		if cur == 1 {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_m","type":"function","function":{"name":"mcp__demo__ping","arguments":"{\"msg\":\"hello\"}"}}]}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		} else {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"mcp ok"}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		}
		fmt.Fprintln(w, `data: [DONE]`)
	}))
	defer upstream.Close()

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	workDir := t.TempDir()
	gw := newAPIKeyTestGateway(t, upstream.URL, false)

	var reply strings.Builder
	runBridgeInteractive(t, gw, func(send func(string), readLine func() map[string]any) {
		send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
		_ = readLine()
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":%q,"mcpServers":[{"name":"demo","command":%q,"args":["-test.run=^$"],"env":[{"name":"APX_TEST_FAKE_MCP","value":"1"}]}]}}`, workDir, exe))
		var sid string
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 2 {
				res, _ := m["result"].(map[string]any)
				sid, _ = res["sessionId"].(string)
				break
			}
		}
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"ping mcp"}]}}`, sid))
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 3 {
				break
			}
			params, _ := m["params"].(map[string]any)
			upd, _ := params["update"].(map[string]any)
			if kind, _ := upd["sessionUpdate"].(string); kind == "agent_message_chunk" {
				content, _ := upd["content"].(map[string]any)
				text, _ := content["text"].(string)
				reply.WriteString(text)
			}
		}
	})

	if !gotPong {
		t.Fatal("expected pong:hello from MCP tool")
	}
	if reply.String() != "mcp ok" {
		t.Fatalf("reply = %q, want mcp ok", reply.String())
	}
}

func TestACPBridgeAPIKeySharedHostMCP(t *testing.T) {
	mcpURL, _ := newSSEMCPTestServer(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(fmt.Sprintf(
		`{"mcpServers":{"shared":{"type":"sse","url":%q}}}`, mcpURL)), 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var round int
	var gotPong bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)

		mu.Lock()
		round++
		cur := round
		for _, m := range req.Messages {
			if m.Role == "tool" && strings.Contains(m.Content, "pong:hi") {
				gotPong = true
			}
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		if cur == 1 {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_s","type":"function","function":{"name":"mcp__shared__ping","arguments":"{\"msg\":\"hi\"}"}}]}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		} else {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"shared ok"}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		}
		fmt.Fprintln(w, `data: [DONE]`)
	}))
	defer upstream.Close()

	workDir := t.TempDir()
	gw := newAPIKeyTestGateway(t, upstream.URL, false)

	servers, err := hostmcp.LoadAll(home, "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := ""
	for _, s := range servers {
		if s.Name == "shared" {
			fingerprint = s.Fingerprint
		}
	}
	if fingerprint == "" {
		t.Fatal("shared MCP server not found in host config")
	}
	choices := fmt.Sprintf(`{"mcp":{"shared":{%q:true}}}`, fingerprint)
	if err := os.WriteFile(filepath.Join(gw.DataDir(), "tools.json"), []byte(choices), 0o600); err != nil {
		t.Fatal(err)
	}

	var reply strings.Builder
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
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"ping shared"}]}}`, sid))
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 3 {
				break
			}
			params, _ := m["params"].(map[string]any)
			upd, _ := params["update"].(map[string]any)
			if kind, _ := upd["sessionUpdate"].(string); kind == "agent_message_chunk" {
				content, _ := upd["content"].(map[string]any)
				text, _ := content["text"].(string)
				reply.WriteString(text)
			}
		}
	})

	if !gotPong {
		t.Fatal("expected pong:hi from approved shared host MCP server")
	}
	if reply.String() != "shared ok" {
		t.Fatalf("reply = %q, want shared ok", reply.String())
	}
}

func TestAPIKeyToolRoundLimitWrapUpAndHistory(t *testing.T) {
	origMax := maxToolRounds
	maxToolRounds = 2
	t.Cleanup(func() { maxToolRounds = origMax })

	var mu sync.Mutex
	var calls int
	var wrapToolChoice any
	var followUpRoles []string
	var followUpToolContents []string

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ToolChoice any `json:"tool_choice"`
			Messages   []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)

		mu.Lock()
		calls++
		cur := calls
		if cur == 3 {
			wrapToolChoice = req.ToolChoice
		}
		if cur == 4 {
			for _, m := range req.Messages {
				followUpRoles = append(followUpRoles, m.Role)
				if m.Role == "tool" {
					followUpToolContents = append(followUpToolContents, m.Content)
				}
			}
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		switch cur {
		case 1:
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"step 1. ","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"a.txt\",\"content\":\"alpha\"}"}}]}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		case 2:
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"step 2. ","tool_calls":[{"index":0,"id":"call_2","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"a.txt\"}"}}]}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		case 3:
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"Wrapped up after limit."}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		default:
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"Continued with alpha."}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		}
		fmt.Fprintln(w, `data: [DONE]`)
	}))
	defer upstream.Close()

	workDir := t.TempDir()
	gw := newAPIKeyTestGateway(t, upstream.URL, false)

	var firstStop, secondStop string
	var firstReply, secondReply strings.Builder
	var loadedUserChunks []string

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
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"work"}]}}`, sid))
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 3 {
				res, _ := m["result"].(map[string]any)
				firstStop, _ = res["stopReason"].(string)
				break
			}
			params, _ := m["params"].(map[string]any)
			upd, _ := params["update"].(map[string]any)
			if kind, _ := upd["sessionUpdate"].(string); kind == "agent_message_chunk" {
				content, _ := upd["content"].(map[string]any)
				text, _ := content["text"].(string)
				firstReply.WriteString(text)
			}
		}
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"and?"}]}}`, sid))
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 4 {
				res, _ := m["result"].(map[string]any)
				secondStop, _ = res["stopReason"].(string)
				break
			}
			params, _ := m["params"].(map[string]any)
			upd, _ := params["update"].(map[string]any)
			if kind, _ := upd["sessionUpdate"].(string); kind == "agent_message_chunk" {
				content, _ := upd["content"].(map[string]any)
				text, _ := content["text"].(string)
				secondReply.WriteString(text)
			}
		}
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":5,"method":"session/load","params":{"sessionId":%q,"cwd":%q}}`, sid, workDir))
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 5 {
				break
			}
			params, _ := m["params"].(map[string]any)
			upd, _ := params["update"].(map[string]any)
			if kind, _ := upd["sessionUpdate"].(string); kind == "user_message_chunk" {
				content, _ := upd["content"].(map[string]any)
				text, _ := content["text"].(string)
				loadedUserChunks = append(loadedUserChunks, text)
			}
		}
	})

	if firstStop != "max_turn_requests" {
		t.Fatalf("first stopReason = %q, want max_turn_requests", firstStop)
	}
	if wrapToolChoice != "none" {
		t.Fatalf("wrap-up tool_choice = %#v, want \"none\"", wrapToolChoice)
	}
	if !strings.Contains(firstReply.String(), "Wrapped up after limit.") {
		t.Fatalf("first reply = %q, want wrap-up text", firstReply.String())
	}
	if secondStop != "end_turn" || secondReply.String() != "Continued with alpha." {
		t.Fatalf("second turn stop=%q reply=%q", secondStop, secondReply.String())
	}
	if len(followUpToolContents) < 2 || !strings.Contains(strings.Join(followUpToolContents, "\n"), "alpha") {
		t.Fatalf("follow-up missing prior tool results: roles=%v contents=%v", followUpRoles, followUpToolContents)
	}
	if len(loadedUserChunks) != 2 || loadedUserChunks[0] != "work" || loadedUserChunks[1] != "and?" {
		t.Fatalf("session/load replayed user chunks = %q, want [work and?]", loadedUserChunks)
	}
}

func TestAPIKeyToolRoundLimitFallbackNotice(t *testing.T) {
	origMax := maxToolRounds
	maxToolRounds = 1
	t.Cleanup(func() { maxToolRounds = origMax })

	var mu sync.Mutex
	var calls int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		cur := calls
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if cur == 1 {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"b.txt\",\"content\":\"beta\"}"}}]}}]}`)
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		} else {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		}
		fmt.Fprintln(w, `data: [DONE]`)
	}))
	defer upstream.Close()

	workDir := t.TempDir()
	gw := newAPIKeyTestGateway(t, upstream.URL, false)

	var stop string
	var reply strings.Builder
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
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"work"}]}}`, sid))
		for {
			m := readLine()
			if id, ok := m["id"].(float64); ok && id == 3 {
				res, _ := m["result"].(map[string]any)
				stop, _ = res["stopReason"].(string)
				break
			}
			params, _ := m["params"].(map[string]any)
			upd, _ := params["update"].(map[string]any)
			if kind, _ := upd["sessionUpdate"].(string); kind == "agent_message_chunk" {
				content, _ := upd["content"].(map[string]any)
				text, _ := content["text"].(string)
				reply.WriteString(text)
			}
		}
	})

	if stop != "max_turn_requests" {
		t.Fatalf("stopReason = %q, want max_turn_requests", stop)
	}
	if !strings.Contains(reply.String(), "tool-call limit") {
		t.Fatalf("reply = %q, want fallback tool-call limit notice", reply.String())
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestLimitedBufferAndReadFileSlice(t *testing.T) {
	lb := newLimitedBuffer(10)
	if n, err := lb.Write([]byte("0123456789abcdef")); err != nil || n != 16 {
		t.Fatalf("Write = %d, %v; want 16, nil", n, err)
	}
	got := lb.String()
	if !strings.HasPrefix(got, "0123456789") || !strings.Contains(got, "truncated") {
		t.Fatalf("unexpected limitedBuffer output: %q", got)
	}

	p := filepath.Join(t.TempDir(), "lines.txt")
	if err := os.WriteFile(p, []byte("l1\nl2\nl3\nl4\nl5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	slice, err := readFileSlice(p, 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	if slice != "l2\nl3" {
		t.Fatalf("readFileSlice(2, 2) = %q, want %q", slice, "l2\nl3")
	}
}

func TestRunHostTerminalUsesBoundedTimeoutForCleanup(t *testing.T) {
	var releaseHasDeadline, outputHasDeadline bool
	rt := &toolRuntime{
		sessionID: "sess-1",
		callHost: func(ctx context.Context, method string, params any) (json.RawMessage, error) {
			switch method {
			case "terminal/create":
				return json.RawMessage(`{"terminalId":"term-1"}`), nil
			case "terminal/wait_for_exit":
				return json.RawMessage(`{"exitCode":0}`), nil
			case "terminal/output":
				d, ok := ctx.Deadline()
				outputHasDeadline = ok && time.Until(d) <= 6*time.Second && time.Until(d) > 0
				return json.RawMessage(`{"output":"ok"}`), nil
			case "terminal/release":
				d, ok := ctx.Deadline()
				releaseHasDeadline = ok && time.Until(d) <= 6*time.Second && time.Until(d) > 0
				return json.RawMessage(`{}`), nil
			default:
				return json.RawMessage(`{}`), nil
			}
		},
	}
	out, err := rt.runHostTerminal(context.Background(), "echo ok", t.TempDir())
	if err != nil || out != "ok" {
		t.Fatalf("runHostTerminal = %q, %v; want ok, nil", out, err)
	}
	if !outputHasDeadline {
		t.Fatal("terminal/output context missing 5s timeout")
	}
	if !releaseHasDeadline {
		t.Fatal("terminal/release context missing 5s timeout")
	}
}

func TestConcurrentMCPCacheMissClosesDuplicateClient(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bs := &bridgeSession{}
	cwd := t.TempDir()
	servers := []any{map[string]any{
		"name":    "demo",
		"command": exe,
		"args":    []any{"-test.run=^$"},
		"env":     []any{map[string]any{"name": "APX_TEST_FAKE_MCP", "value": "1"}},
	}}

	var wg sync.WaitGroup
	rts := make([]*toolRuntime, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rts[idx] = newToolRuntimeForSession(context.Background(), bs, "s", cwd, t.TempDir(), clientCaps{}, nil, nil, "", "", nil, nil, servers)
		}(i)
	}
	wg.Wait()
	defer bs.closeMCPCache()

	if len(rts[0].mcpClients) != 1 || len(rts[1].mcpClients) != 1 {
		t.Fatalf("expected 1 MCP client per runtime, got %d and %d", len(rts[0].mcpClients), len(rts[1].mcpClients))
	}
	if rts[0].mcpClients[0] != rts[1].mcpClients[0] {
		t.Fatal("expected both runtimes to share the single cached MCP client")
	}
}
