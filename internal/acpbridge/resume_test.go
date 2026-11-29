package acpbridge

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/secrets"
)

// TestHelperResumeBridgeAgent is a fake ACP agent subprocess for end-to-end
// bridge tests of cancel retention, restart resume/load, slash commands, and fallback.
func TestHelperResumeBridgeAgent(t *testing.T) {
	if os.Getenv("APX_TEST_BRIDGE_RESUME_AGENT") != "1" {
		return
	}
	capMode := os.Getenv("APX_TEST_BRIDGE_CAP")
	failResume := os.Getenv("APX_TEST_BRIDGE_FAIL_RESUME") == "1"
	replayOnLoad := os.Getenv("APX_TEST_BRIDGE_REPLAY") == "1"
	agentTag := os.Getenv("APX_TEST_BRIDGE_TAG")

	var writeMu sync.Mutex
	out := func(v map[string]any) {
		writeMu.Lock()
		defer writeMu.Unlock()
		v["jsonrpc"] = "2.0"
		b, _ := json.Marshal(v)
		fmt.Println(string(b))
	}
	update := func(sid string, u map[string]any) {
		out(map[string]any{"method": "session/update", "params": map[string]any{"sessionId": sid, "update": u}})
	}

	var mu sync.Mutex
	sessions := 0
	viaBySession := map[string]string{}
	modeBySession := map[string]string{}
	cancelChBySession := map[string]chan struct{}{}

	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var m struct {
			ID     any             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		switch m.Method {
		case "initialize":
			caps := map[string]any{}
			switch capMode {
			case "resume":
				caps["sessionCapabilities"] = map[string]any{"resume": map[string]any{}}
			case "load":
				caps["loadSession"] = true
			}
			out(map[string]any{
				"id": m.ID,
				"result": map[string]any{
					"protocolVersion":   1,
					"agentInfo":         map[string]string{"name": "mock-bridge-agent", "version": "1.0"},
					"agentCapabilities": caps,
				},
			})

		case "session/new":
			mu.Lock()
			sessions++
			sid := fmt.Sprintf("%s-up-%d", agentTag, sessions)
			modeBySession[sid] = "auto"
			mu.Unlock()
			update(sid, map[string]any{
				"sessionUpdate": "available_commands_update",
				"availableCommands": []any{
					map[string]any{"name": "compact", "description": "Compact"},
				},
			})
			out(map[string]any{"id": m.ID, "result": map[string]any{"sessionId": sid}})

		case "session/resume", "session/load":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(m.Params, &p)
			if failResume {
				out(map[string]any{
					"id":    m.ID,
					"error": map[string]any{"code": -32000, "message": "unknown session"},
				})
				continue
			}
			mu.Lock()
			viaBySession[p.SessionID] = m.Method
			modeBySession[p.SessionID] = "auto"
			mu.Unlock()
			if m.Method == "session/load" && replayOnLoad {
				update(p.SessionID, map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"content":       map[string]any{"type": "text", "text": "REPLAYED_OLD_REPLY"},
				})
				update(p.SessionID, map[string]any{
					"sessionUpdate": "usage_update",
					"used":          55555,
					"size":          100000,
				})
			}
			update(p.SessionID, map[string]any{
				"sessionUpdate": "available_commands_update",
				"availableCommands": []any{
					map[string]any{"name": "compact", "description": "Compact"},
				},
			})
			out(map[string]any{"id": m.ID, "result": map[string]any{"sessionId": p.SessionID}})

		case "session/set_mode":
			var p struct {
				SessionID string `json:"sessionId"`
				ModeID    string `json:"modeId"`
			}
			_ = json.Unmarshal(m.Params, &p)
			mu.Lock()
			modeBySession[p.SessionID] = p.ModeID
			mu.Unlock()
			out(map[string]any{"id": m.ID, "result": map[string]any{}})

		case "session/cancel":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(m.Params, &p)
			mu.Lock()
			if ch, ok := cancelChBySession[p.SessionID]; ok {
				select {
				case <-ch:
				default:
					close(ch)
				}
			}
			mu.Unlock()

		case "session/prompt":
			var p struct {
				SessionID string `json:"sessionId"`
				Prompt    []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			}
			_ = json.Unmarshal(m.Params, &p)
			text := ""
			if len(p.Prompt) > 0 {
				text = p.Prompt[0].Text
			}
			if strings.Contains(text, "WAIT_CANCEL") {
				ch := make(chan struct{})
				mu.Lock()
				cancelChBySession[p.SessionID] = ch
				mu.Unlock()
				msgID := m.ID
				sid := p.SessionID
				go func() {
					update(sid, map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "PARTIAL"},
					})
					<-ch
					out(map[string]any{"id": msgID, "result": map[string]any{"stopReason": "cancelled"}})
				}()
				continue
			}
			mu.Lock()
			via := viaBySession[p.SessionID]
			mode := modeBySession[p.SessionID]
			mu.Unlock()
			update(p.SessionID, map[string]any{
				"sessionUpdate": "agent_message_chunk",
				"content":       map[string]any{"type": "text", "text": fmt.Sprintf("sid=%s via=%s mode=%s prompt=%s", p.SessionID, via, mode, text)},
			})
			out(map[string]any{"id": m.ID, "result": map[string]any{"stopReason": "end_turn"}})

		default:
			out(map[string]any{"id": m.ID, "result": map[string]any{}})
		}
	}
	os.Exit(0)
}

func newResumeBridgeGateway(t *testing.T, dir string, accounts []config.AccountConfig) *gateway.Server {
	t.Helper()
	cfg := config.Default()
	cfg.ACP.ExposeModes = true
	cfg.Accounts = accounts
	reg, _ := descriptors.LoadRegistry(dir)
	gw := gateway.New(dir, cfg, secrets.NewFileOnly(dir), reg, nil)
	t.Cleanup(gw.ACP().Close)
	return gw
}

func makeResumeBridgeAccount(id, prefix, capMode string, extraEnv map[string]string) config.AccountConfig {
	env := map[string]string{
		"APX_TEST_BRIDGE_RESUME_AGENT": "1",
		"APX_TEST_BRIDGE_CAP":          capMode,
		"APX_TEST_BRIDGE_TAG":          id,
	}
	for k, v := range extraEnv {
		env[k] = v
	}
	return config.AccountConfig{
		ID:             id,
		Name:           id,
		Kind:           config.KindACP,
		Backend:        "custom-acp",
		Enabled:        true,
		MaxConcurrency: 1,
		ExposeMode:     config.ExposePrefix,
		ModelPrefix:    prefix,
		Models:         []string{"m1"},
		PermissionMode: config.PermAutoApprove,
		CustomCommand:  []string{os.Args[0], "-test.run=TestHelperResumeBridgeAgent"},
		CustomEnv:      env,
	}
}

func readBridgePromptReply(t *testing.T, readLine func() map[string]any, reqID float64) (string, []map[string]any, map[string]any) {
	t.Helper()
	var text strings.Builder
	var updates []map[string]any
	for {
		msg := readLine()
		if msg["error"] != nil {
			t.Fatalf("unexpected RPC error: %v", msg)
		}
		if id, ok := msg["id"].(float64); ok && id == reqID {
			res, _ := msg["result"].(map[string]any)
			return text.String(), updates, res
		}
		if msg["method"] == "session/update" {
			params, _ := msg["params"].(map[string]any)
			u, _ := params["update"].(map[string]any)
			updates = append(updates, u)
			if u["sessionUpdate"] == "agent_message_chunk" {
				c, _ := u["content"].(map[string]any)
				if s, _ := c["text"].(string); s != "" {
					text.WriteString(s)
				}
			}
		}
	}
}

func readBridgeResult(t *testing.T, readLine func() map[string]any, reqID float64) map[string]any {
	t.Helper()
	for {
		msg := readLine()
		if msg["error"] != nil {
			t.Fatalf("unexpected RPC error: %v", msg)
		}
		if id, ok := msg["id"].(float64); ok && id == reqID {
			res, _ := msg["result"].(map[string]any)
			return res
		}
	}
}

func TestBridgeCancelKeepsAgentSession(t *testing.T) {
	dir := t.TempDir()
	cwd := t.TempDir()
	gw := newResumeBridgeGateway(t, dir, []config.AccountConfig{
		makeResumeBridgeAccount("a1", "a1-", "resume", nil),
	})

	runBridgeInteractive(t, gw, func(send func(string), readLine func() map[string]any) {
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":%q}}`, cwd))
		sid := readBridgeResult(t, readLine, 1)["sessionId"].(string)

		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"hello"}]}}`, sid))
		r1, _, _ := readBridgePromptReply(t, readLine, 2)
		if !strings.Contains(r1, "sid=a1-up-1 ") {
			t.Fatalf("turn 1 = %q, want a1-up-1", r1)
		}

		// Start turn 2, wait for PARTIAL chunk, then cancel.
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"WAIT_CANCEL"}]}}`, sid))
		for {
			msg := readLine()
			if msg["method"] == "session/update" {
				params, _ := msg["params"].(map[string]any)
				u, _ := params["update"].(map[string]any)
				if u["sessionUpdate"] == "agent_message_chunk" {
					break
				}
			}
		}
		send(fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":%q}}`, sid))
		cancelRes := readBridgeResult(t, readLine, 3)
		if cancelRes["stopReason"] != "cancelled" {
			t.Fatalf("cancel reply = %v, want stopReason=cancelled", cancelRes)
		}

		// Turn 3 must still use a1-up-1 and send only "after-cancel".
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"after-cancel"}]}}`, sid))
		r3, _, _ := readBridgePromptReply(t, readLine, 4)
		if !strings.Contains(r3, "sid=a1-up-1 ") {
			t.Fatalf("turn 3 opened new session after cancel: %q", r3)
		}
		if !strings.HasSuffix(r3, "prompt=after-cancel") {
			t.Fatalf("turn 3 replayed history instead of only new message: %q", r3)
		}
	})
}

func TestBridgeRestartResumesSessionAndSlashCommand(t *testing.T) {
	dir := t.TempDir()
	cwd := t.TempDir()
	acct := makeResumeBridgeAccount("a1", "a1-", "resume", nil)

	var bridgeSID string
	gw1 := newResumeBridgeGateway(t, dir, []config.AccountConfig{acct})
	runBridgeInteractive(t, gw1, func(send func(string), readLine func() map[string]any) {
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":%q}}`, cwd))
		bridgeSID = readBridgeResult(t, readLine, 1)["sessionId"].(string)

		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"first turn"}]}}`, bridgeSID))
		r1, _, _ := readBridgePromptReply(t, readLine, 2)
		if !strings.Contains(r1, "sid=a1-up-1 ") {
			t.Fatalf("turn 1 = %q, want a1-up-1", r1)
		}
	})
	gw1.ACP().Close()

	// New gateway and bridge on the same data directory simulates a bridge restart.
	gw2 := newResumeBridgeGateway(t, dir, []config.AccountConfig{acct})
	runBridgeInteractive(t, gw2, func(send func(string), readLine func() map[string]any) {
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"session/load","params":{"sessionId":%q,"cwd":%q}}`, bridgeSID, cwd))
		readBridgeResult(t, readLine, 1)

		// Change mode after restart to verify host mode is passed through to the resumed session.
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/set_mode","params":{"sessionId":%q,"modeId":"plan"}}`, bridgeSID))
		readBridgeResult(t, readLine, 2)

		// Send a slash command as the first prompt after restart.
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"/compact focus"}]}}`, bridgeSID))
		r2, _, _ := readBridgePromptReply(t, readLine, 3)
		if !strings.Contains(r2, "sid=a1-up-1 via=session/resume ") {
			t.Fatalf("expected session/resume of a1-up-1 after restart, got: %q", r2)
		}
		if !strings.Contains(r2, "mode=plan ") {
			t.Fatalf("expected host mode plan passed through after resume, got: %q", r2)
		}
		if !strings.HasSuffix(r2, "prompt=/compact focus") {
			t.Fatalf("slash command after restart was wrapped in history: %q", r2)
		}
	})
}

func TestBridgeRestartSessionLoadDoesNotForwardReplay(t *testing.T) {
	dir := t.TempDir()
	cwd := t.TempDir()
	acct := makeResumeBridgeAccount("a1", "a1-", "load", map[string]string{
		"APX_TEST_BRIDGE_REPLAY": "1",
	})

	var bridgeSID string
	gw1 := newResumeBridgeGateway(t, dir, []config.AccountConfig{acct})
	runBridgeInteractive(t, gw1, func(send func(string), readLine func() map[string]any) {
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":%q}}`, cwd))
		bridgeSID = readBridgeResult(t, readLine, 1)["sessionId"].(string)

		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"turn one"}]}}`, bridgeSID))
		readBridgePromptReply(t, readLine, 2)
	})
	gw1.ACP().Close()

	gw2 := newResumeBridgeGateway(t, dir, []config.AccountConfig{acct})
	runBridgeInteractive(t, gw2, func(send func(string), readLine func() map[string]any) {
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"session/load","params":{"sessionId":%q,"cwd":%q}}`, bridgeSID, cwd))
		readBridgeResult(t, readLine, 1)

		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"turn two"}]}}`, bridgeSID))
		r2, updates, _ := readBridgePromptReply(t, readLine, 2)
		if !strings.Contains(r2, "sid=a1-up-1 via=session/load ") {
			t.Fatalf("expected session/load of a1-up-1, got: %q", r2)
		}
		if strings.Contains(r2, "REPLAYED_OLD_REPLY") {
			t.Fatalf("upstream replayed message leaked to host: %q", r2)
		}
		for _, u := range updates {
			if u["sessionUpdate"] == "usage_update" {
				t.Fatalf("upstream replayed usage_update leaked to host: %v", u)
			}
		}
	})
}

func TestBridgeRestartAccountSwitchPastesHistory(t *testing.T) {
	dir := t.TempDir()
	cwd := t.TempDir()
	acctA := makeResumeBridgeAccount("a1", "a1-", "resume", nil)
	acctB := makeResumeBridgeAccount("a2", "a2-", "resume", nil)

	var bridgeSID string
	gw1 := newResumeBridgeGateway(t, dir, []config.AccountConfig{acctA, acctB})
	runBridgeInteractive(t, gw1, func(send func(string), readLine func() map[string]any) {
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":%q}}`, cwd))
		bridgeSID = readBridgeResult(t, readLine, 1)["sessionId"].(string)

		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"turn on a1"}]}}`, bridgeSID))
		r1, _, _ := readBridgePromptReply(t, readLine, 2)
		if !strings.Contains(r1, "sid=a1-up-1 ") {
			t.Fatalf("turn 1 = %q, want a1-up-1", r1)
		}
	})
	gw1.ACP().Close()

	gw2 := newResumeBridgeGateway(t, dir, []config.AccountConfig{acctA, acctB})
	runBridgeInteractive(t, gw2, func(send func(string), readLine func() map[string]any) {
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"session/load","params":{"sessionId":%q,"cwd":%q}}`, bridgeSID, cwd))
		readBridgeResult(t, readLine, 1)

		// Switch to account a2 before the next prompt.
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/set_model","params":{"sessionId":%q,"modelId":"a2-m1"}}`, bridgeSID))
		readBridgeResult(t, readLine, 2)

		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"turn on a2"}]}}`, bridgeSID))
		r2, _, _ := readBridgePromptReply(t, readLine, 3)
		if !strings.Contains(r2, "sid=a2-up-") || !strings.Contains(r2, " via= ") {
			t.Fatalf("expected fresh session on a2 without resume, got: %q", r2)
		}
		if !strings.Contains(r2, "[User]\nturn on a1") {
			t.Fatalf("expected pasted history after account switch, got: %q", r2)
		}
	})
}

func TestBridgeRestartResumeFailureFallsBack(t *testing.T) {
	dir := t.TempDir()
	cwd := t.TempDir()
	acctOK := makeResumeBridgeAccount("a1", "a1-", "resume", nil)
	acctFail := makeResumeBridgeAccount("a1", "a1-", "resume", map[string]string{
		"APX_TEST_BRIDGE_FAIL_RESUME": "1",
	})

	var bridgeSID string
	gw1 := newResumeBridgeGateway(t, dir, []config.AccountConfig{acctOK})
	runBridgeInteractive(t, gw1, func(send func(string), readLine func() map[string]any) {
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":%q}}`, cwd))
		bridgeSID = readBridgeResult(t, readLine, 1)["sessionId"].(string)

		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"turn one"}]}}`, bridgeSID))
		readBridgePromptReply(t, readLine, 2)
	})
	gw1.ACP().Close()

	gw2 := newResumeBridgeGateway(t, dir, []config.AccountConfig{acctFail})
	runBridgeInteractive(t, gw2, func(send func(string), readLine func() map[string]any) {
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"session/load","params":{"sessionId":%q,"cwd":%q}}`, bridgeSID, cwd))
		readBridgeResult(t, readLine, 1)

		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"turn two"}]}}`, bridgeSID))
		r2, _, _ := readBridgePromptReply(t, readLine, 2)
		if !strings.Contains(r2, "via= ") {
			t.Fatalf("expected fallback to new session, got: %q", r2)
		}
		if !strings.Contains(r2, "[User]\nturn one") {
			t.Fatalf("expected pasted history after resume failure, got: %q", r2)
		}
	})
}
