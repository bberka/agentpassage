package acpbridge

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/secrets"
)

// TestHelperResumeBridgeAgent is a fake ACP agent. Its reply to a prompt names
// the session, how it was reopened, its mode, and the prompt text. A prompt
// ending in WAIT_CANCEL runs until cancelled; one ending in FAIL_TURN fails.
// With APX_TEST_BRIDGE_CANCEL_HOLD_FILE set, it confirms a cancel only once
// that file exists. APX_TEST_BRIDGE_LOG gets a line per session/new and
// session/prompt it receives.
func TestHelperResumeBridgeAgent(t *testing.T) {
	if os.Getenv("APX_TEST_BRIDGE_RESUME_AGENT") != "1" {
		return
	}
	capMode := os.Getenv("APX_TEST_BRIDGE_CAP")
	failFile := os.Getenv("APX_TEST_BRIDGE_FAIL_FILE") // resume and load fail while it exists
	replayOnLoad := os.Getenv("APX_TEST_BRIDGE_REPLAY") == "1"
	agentTag := os.Getenv("APX_TEST_BRIDGE_TAG")
	cancelHoldFile := os.Getenv("APX_TEST_BRIDGE_CANCEL_HOLD_FILE")
	logFile := os.Getenv("APX_TEST_BRIDGE_LOG")
	logLine := func(line string) {
		if logFile == "" {
			return
		}
		if f, err := os.OpenFile(logFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.WriteString(line + "\n")
			_ = f.Close()
		}
	}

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
			sid := fmt.Sprintf("%s-up-%d-%d", agentTag, os.Getpid(), sessions)
			logLine("session/new " + sid)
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
			if _, err := os.Stat(failFile); failFile != "" && err == nil {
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
			out(map[string]any{"id": m.ID, "result": map[string]any{}})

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
			logLine(fmt.Sprintf("session/prompt %s %q", p.SessionID, text))
			if strings.HasSuffix(text, "FAIL_TURN") {
				out(map[string]any{"id": m.ID, "error": map[string]any{"code": -32000, "message": "turn failed"}})
				continue
			}
			if strings.HasSuffix(text, "WAIT_CANCEL") {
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
					for cancelHoldFile != "" {
						if _, err := os.Stat(cancelHoldFile); err == nil {
							break
						}
						time.Sleep(2 * time.Millisecond)
					}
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
	t.Cleanup(func() { _ = gw.Usage().Close() })
	t.Cleanup(gw.ACP().Close)
	return gw
}

func resumeBridgeAccount(id, capMode string, extraEnv map[string]string) config.AccountConfig {
	env := map[string]string{
		"APX_TEST_BRIDGE_RESUME_AGENT": "1",
		"APX_TEST_BRIDGE_CAP":          capMode,
		"APX_TEST_BRIDGE_TAG":          id,
	}
	maps.Copy(env, extraEnv)
	return config.AccountConfig{
		ID:             id,
		Name:           id,
		Kind:           config.KindACP,
		Backend:        "custom-acp",
		Enabled:        true,
		MaxConcurrency: 1,
		ExposeMode:     config.ExposePrefix,
		ModelPrefix:    id + "-",
		Models:         []string{"m1"},
		PermissionMode: config.PermAutoApprove,
		CustomCommand:  []string{os.Args[0], "-test.run=TestHelperResumeBridgeAgent"},
		CustomEnv:      env,
	}
}

// bridgeHost is the host side of one `apx acp` process.
type bridgeHost struct {
	t        *testing.T
	send     func(string)
	readLine func() map[string]any
	sid      string // the conversation
	lastID   float64
}

// withBridge runs fn against a new `apx acp` on dir, then ends that process's
// agents. Calling it twice with one dir is a restart.
func withBridge(t *testing.T, dir string, accounts []config.AccountConfig, fn func(h *bridgeHost)) {
	t.Helper()
	gw := newResumeBridgeGateway(t, dir, accounts)
	runBridgeInteractive(t, gw, func(send func(string), readLine func() map[string]any) {
		fn(&bridgeHost{t: t, send: send, readLine: readLine})
	})
	gw.ACP().Close()
}

// request sends a call about the conversation and returns its ID.
func (h *bridgeHost) request(method string, params map[string]any) float64 {
	h.t.Helper()
	if h.sid != "" {
		params["sessionId"] = h.sid
	}
	h.lastID++
	raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": h.lastID, "method": method, "params": params})
	if err != nil {
		h.t.Fatal(err)
	}
	h.send(string(raw))
	return h.lastID
}

// result reads up to the reply to id. It returns the reply, the session
// updates the host received before it, and the agent text among them.
func (h *bridgeHost) result(id float64) (res map[string]any, updates []map[string]any, text string) {
	h.t.Helper()
	for {
		msg := h.readLine()
		if got, ok := msg["id"].(float64); ok && got == id && msg["method"] == nil {
			if msg["error"] != nil {
				h.t.Fatalf("request %v failed: %v", id, msg["error"])
			}
			res, _ = msg["result"].(map[string]any)
			return res, updates, text
		}
		if msg["method"] != "session/update" {
			continue
		}
		params, _ := msg["params"].(map[string]any)
		u, _ := params["update"].(map[string]any)
		updates = append(updates, u)
		if u["sessionUpdate"] == "agent_message_chunk" {
			c, _ := u["content"].(map[string]any)
			s, _ := c["text"].(string)
			text += s
		}
	}
}

func (h *bridgeHost) open(cwd string) {
	h.t.Helper()
	res, _, _ := h.result(h.request("session/new", map[string]any{"cwd": cwd}))
	h.sid, _ = res["sessionId"].(string)
}

// load reopens the conversation and returns what the bridge replayed.
func (h *bridgeHost) load(sid, cwd string) []map[string]any {
	h.t.Helper()
	h.sid = sid
	_, updates, _ := h.result(h.request("session/load", map[string]any{"cwd": cwd}))
	return updates
}

func (h *bridgeHost) startPrompt(text string) float64 {
	h.t.Helper()
	return h.request("session/prompt", map[string]any{"prompt": []map[string]any{{"type": "text", "text": text}}})
}

// prompt runs a turn and returns the agent's text.
func (h *bridgeHost) prompt(text string) string {
	h.t.Helper()
	_, _, reply := h.result(h.startPrompt(text))
	return reply
}

// startLongTurn starts a turn that runs until cancelled and waits for its
// first output.
func (h *bridgeHost) startLongTurn() float64 {
	h.t.Helper()
	id := h.startPrompt("WAIT_CANCEL")
	for {
		msg := h.readLine()
		params, _ := msg["params"].(map[string]any)
		u, _ := params["update"].(map[string]any)
		if u["sessionUpdate"] == "agent_message_chunk" {
			return id
		}
	}
}

func (h *bridgeHost) cancel() {
	h.t.Helper()
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": h.sid}})
	h.send(string(raw))
}

// agentSession returns the agent session ID a fake agent's reply names.
func agentSession(t *testing.T, reply string) string {
	t.Helper()
	_, rest, ok := strings.Cut(reply, "sid=")
	sid, _, _ := strings.Cut(rest, " ")
	if !ok || sid == "" {
		t.Fatalf("no agent session in reply %q", reply)
	}
	return sid
}

func wantOnlyNewMessage(t *testing.T, reply, sid, prompt string) {
	t.Helper()
	if got := agentSession(t, reply); got != sid {
		t.Fatalf("turn ran in agent session %s, want %s: %q", got, sid, reply)
	}
	if !strings.HasSuffix(reply, "prompt="+prompt) {
		t.Fatalf("agent got more than the new message %q: %q", prompt, reply)
	}
}

func wantPasted(t *testing.T, reply, oldSID, earlier string) {
	t.Helper()
	if agentSession(t, reply) == oldSID || !strings.Contains(reply, " via= ") {
		t.Fatalf("turn went to the old agent session %s: %q", oldSID, reply)
	}
	if !strings.Contains(reply, "[User]\n"+earlier) {
		t.Fatalf("agent did not get the history as text: %q", reply)
	}
}

// firstTurnThenRestart runs one turn in a first `apx acp`, then fn in a second
// one on the same data directory after the host has loaded the conversation.
func firstTurnThenRestart(t *testing.T, accounts []config.AccountConfig, fn func(h *bridgeHost, agentSID string)) {
	t.Helper()
	dir, cwd := t.TempDir(), t.TempDir()
	var sid, agentSID string
	withBridge(t, dir, accounts, func(h *bridgeHost) {
		h.open(cwd)
		sid = h.sid
		agentSID = agentSession(t, h.prompt("turn one"))
	})
	withBridge(t, dir, accounts, func(h *bridgeHost) {
		h.load(sid, cwd)
		fn(h, agentSID)
	})
}

func TestBridgeCancelKeepsAgentSession(t *testing.T) {
	cases := map[string]func(h *bridgeHost, running float64){
		"host cancels and waits": func(h *bridgeHost, running float64) {
			h.cancel()
			if res, _, _ := h.result(running); res["stopReason"] != "cancelled" {
				t.Fatalf("cancelled turn replied %v", res)
			}
		},
		// The next prompt arrives while the agent is still ending the turn.
		"host cancels and prompts at once":   func(h *bridgeHost, _ float64) { h.cancel() },
		"host prompts over the running turn": func(*bridgeHost, float64) {},
	}
	for name, interrupt := range cases {
		t.Run(name, func(t *testing.T) {
			withBridge(t, t.TempDir(), []config.AccountConfig{resumeBridgeAccount("a1", "none", nil)}, func(h *bridgeHost) {
				h.open(t.TempDir())
				agentSID := agentSession(t, h.prompt("hello"))
				interrupt(h, h.startLongTurn())
				wantOnlyNewMessage(t, h.prompt("after-cancel"), agentSID, "after-cancel")
			})
		})
	}
}

// replies reads until every request in ids has its reply. It returns them in
// the order they arrived and the agent text sent to the host meanwhile.
func (h *bridgeHost) replies(ids ...float64) (order []float64, byID map[float64]map[string]any, text string) {
	h.t.Helper()
	byID = map[float64]map[string]any{}
	for len(byID) < len(ids) {
		msg := h.readLine()
		if id, ok := msg["id"].(float64); ok && msg["method"] == nil {
			for _, want := range ids {
				if id == want {
					order = append(order, id)
					byID[id] = msg
				}
			}
			continue
		}
		params, _ := msg["params"].(map[string]any)
		u, _ := params["update"].(map[string]any)
		if u["sessionUpdate"] == "agent_message_chunk" {
			c, _ := u["content"].(map[string]any)
			s, _ := c["text"].(string)
			text += s
		}
	}
	return order, byID, text
}

// interruptedTwice runs a turn A the agent is slow to cancel, sends turn B over
// it, and lets interrupt cancel B while the agent is still ending A. It returns
// A and B, which have not replied yet, and a func that lets the agent end A.
// ids are the turns the caller will read replies for.
func interruptedTwice(t *testing.T, h *bridgeHost, holdFile string, interrupt func() []float64) (ids []float64, release func()) {
	t.Helper()
	a := h.startLongTurn()
	b := h.startPrompt("turn B")
	ids = append([]float64{a, b}, interrupt()...)

	// The bridge answers requests in order, so once this unknown method has
	// its error everything sent above has been handled.
	order, _, _ := h.replies(h.request("apx/test_sync", map[string]any{}))
	if len(order) != 1 {
		t.Fatalf("got replies %v while the agent was still ending the first turn", order)
	}
	return ids, func() {
		t.Helper()
		if err := os.WriteFile(holdFile, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func stopReason(reply map[string]any) any {
	res, _ := reply["result"].(map[string]any)
	return res["stopReason"]
}

func slowCancelAccount(t *testing.T) (accounts []config.AccountConfig, holdFile, logFile string) {
	t.Helper()
	dir := t.TempDir()
	holdFile, logFile = filepath.Join(dir, "release"), filepath.Join(dir, "log")
	return []config.AccountConfig{resumeBridgeAccount("a1", "none", map[string]string{
		"APX_TEST_BRIDGE_CANCEL_HOLD_FILE": holdFile,
		"APX_TEST_BRIDGE_LOG":              logFile,
	})}, holdFile, logFile
}

// agentCalls returns the fake agent's log lines that start with prefix.
func agentCalls(t *testing.T, logFile, prefix string) []string {
	t.Helper()
	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	for line := range strings.SplitSeq(string(raw), "\n") {
		if strings.HasPrefix(line, prefix) {
			calls = append(calls, line)
		}
	}
	return calls
}

// Turn A is cancelled by B, and B by C while the agent is still ending A.
func TestBridgeTurnCancelledWhileWaitingStartsNoStream(t *testing.T) {
	accounts, holdFile, logFile := slowCancelAccount(t)
	withBridge(t, t.TempDir(), accounts, func(h *bridgeHost) {
		h.open(t.TempDir())
		agentSID := agentSession(t, h.prompt("turn one"))

		var c float64
		ids, release := interruptedTwice(t, h, holdFile, func() []float64 {
			c = h.startPrompt("turn C")
			return []float64{c}
		})
		release()
		order, replies, text := h.replies(ids...)
		a, b := ids[0], ids[1]
		if stopReason(replies[a]) != "cancelled" || stopReason(replies[b]) != "cancelled" || stopReason(replies[c]) != "end_turn" {
			t.Fatalf("replies = %v, want A and B cancelled and C ended", replies)
		}
		if order[0] != a || order[2] != c {
			t.Fatalf("replies arrived as %v, want A (%v), B (%v), C (%v): each turn waits for the one before", order, a, b, c)
		}

		// C runs after A has ended. A's session never saw B's message, so C
		// gets a new session with the whole history.
		wantPasted(t, text, agentSID, "turn B")
		if !strings.HasSuffix(text, "[User]\nturn C") {
			t.Fatalf("turn C did not end with its own message: %q", text)
		}
		// That session is kept: nothing B did cleared it or ran beside it.
		wantOnlyNewMessage(t, h.prompt("turn D"), agentSession(t, text), "turn D")

		// B reached the agent neither as a prompt nor as a session.
		if n := len(agentCalls(t, logFile, "session/new ")); n != 2 {
			t.Fatalf("agent got %d session/new, want 2: the first turn's and C's", n)
		}
		if n := len(agentCalls(t, logFile, "session/prompt ")); n != 4 {
			t.Fatalf("agent got %d prompts, want 4: turn one, A, C and D", n)
		}
	})
}

// Turn A is cancelled by B, and B by the host while the agent is still ending A.
func TestBridgeTurnCancelledWhileWaitingKeepsAgentSession(t *testing.T) {
	accounts, holdFile, logFile := slowCancelAccount(t)
	dir := t.TempDir()
	withBridge(t, dir, accounts, func(h *bridgeHost) {
		h.open(t.TempDir())
		agentSID := agentSession(t, h.prompt("turn one"))

		ids, release := interruptedTwice(t, h, holdFile, func() []float64 {
			h.cancel()
			return nil
		})
		release()
		order, replies, _ := h.replies(ids...)
		a, b := ids[0], ids[1]
		if stopReason(replies[a]) != "cancelled" || stopReason(replies[b]) != "cancelled" {
			t.Fatalf("replies = %v, want A and B cancelled", replies)
		}
		if order[0] != a {
			t.Fatalf("B replied before the turn it waited for")
		}

		// B ended last and left the session A kept in the conversation's file.
		raw, err := readSessionJSON(filepath.Join(dir, "sessions", h.sid+".json.gz"))
		if err != nil {
			t.Fatal(err)
		}
		var saved struct {
			AgentSession struct {
				SessionID string `json:"session_id"`
			} `json:"agent_session"`
			History []struct {
				Content string `json:"content"`
			} `json:"history"`
		}
		if err := json.Unmarshal(raw, &saved); err != nil {
			t.Fatal(err)
		}
		if saved.AgentSession.SessionID != agentSID {
			t.Fatalf("stored agent session = %q, want %s, the one turn A kept", saved.AgentSession.SessionID, agentSID)
		}
		if n := len(saved.History); n == 0 || saved.History[n-1].Content != "turn B" {
			t.Fatalf("turn B's message is not saved: %s", raw)
		}

		// B's message is in the history but not in that session, so the next
		// turn does not continue in it.
		wantPasted(t, h.prompt("turn D"), agentSID, "turn B")
		if n := len(agentCalls(t, logFile, "session/prompt ")); n != 3 {
			t.Fatalf("agent got %d prompts, want 3: turn one, A and D", n)
		}
	})
}

func TestBridgeRestartResumesAgentSession(t *testing.T) {
	dir, cwd := t.TempDir(), t.TempDir()
	accounts := []config.AccountConfig{resumeBridgeAccount("a1", "resume", nil)}
	var sid, agentSID string
	withBridge(t, dir, accounts, func(h *bridgeHost) {
		h.open(cwd)
		sid = h.sid
		agentSID = agentSession(t, h.prompt("SECRET-PROMPT-TEXT"))
	})

	// The stored entry names the agent session and holds no prompt text.
	raw, err := readSessionJSON(filepath.Join(dir, "sessions", sid+".json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		AgentSession json.RawMessage `json:"agent_session"`
	}
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(saved.AgentSession), `"session_id":"`+agentSID+`"`) && !strings.Contains(string(saved.AgentSession), `"session_id": "`+agentSID+`"`) {
		t.Fatalf("stored agent session = %s, want %s", saved.AgentSession, agentSID)
	}
	if strings.Contains(string(saved.AgentSession), "SECRET-PROMPT-TEXT") {
		t.Fatalf("stored agent session holds prompt text: %s", saved.AgentSession)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "sessions", "*.tmp")); len(left) != 0 {
		t.Fatalf("temporary files left behind: %v", left)
	}

	withBridge(t, dir, accounts, func(h *bridgeHost) {
		h.load(sid, cwd)
		// The host's mode reaches the resumed session, and a slash command
		// reaches the agent as a command, not inside a pasted history.
		h.result(h.request("session/set_mode", map[string]any{"modeId": "plan"}))
		reply := h.prompt("/compact focus")
		wantOnlyNewMessage(t, reply, agentSID, "/compact focus")
		if !strings.Contains(reply, " via=session/resume mode=plan ") {
			t.Fatalf("turn after restart = %q, want session/resume in plan mode", reply)
		}
		// The resumed session is the live one from here on.
		wantOnlyNewMessage(t, h.prompt("again"), agentSID, "again")
	})
}

func TestBridgeRestartAfterCancelResumes(t *testing.T) {
	dir, cwd := t.TempDir(), t.TempDir()
	accounts := []config.AccountConfig{resumeBridgeAccount("a1", "resume", nil)}
	var sid, agentSID string
	withBridge(t, dir, accounts, func(h *bridgeHost) {
		h.open(cwd)
		sid = h.sid
		agentSID = agentSession(t, h.prompt("turn one"))
		running := h.startLongTurn()
		h.cancel()
		h.result(running)
	})
	withBridge(t, dir, accounts, func(h *bridgeHost) {
		// The host reads these: the cancelled turn's message is replayed.
		replayed := false
		for _, u := range h.load(sid, cwd) {
			c, _ := u["content"].(map[string]any)
			if u["sessionUpdate"] == "user_message_chunk" && c["text"] == "WAIT_CANCEL" {
				replayed = true
			}
		}
		if !replayed {
			t.Fatal("session/load did not replay the cancelled turn's user message")
		}
		wantOnlyNewMessage(t, h.prompt("turn three"), agentSID, "turn three")
	})
}

// The agent here replays before it answers session/load, as the protocol says.
// A replay sent after that answer is dropped until the session takes a prompt.
func TestBridgeRestartLoadDropsReplayBeforeReply(t *testing.T) {
	accounts := []config.AccountConfig{resumeBridgeAccount("a1", "load", map[string]string{"APX_TEST_BRIDGE_REPLAY": "1"})}
	firstTurnThenRestart(t, accounts, func(h *bridgeHost, agentSID string) {
		_, updates, reply := h.result(h.startPrompt("turn two"))
		wantOnlyNewMessage(t, reply, agentSID, "turn two")
		if !strings.Contains(reply, " via=session/load ") {
			t.Fatalf("turn after restart = %q, want session/load", reply)
		}
		if strings.Contains(reply, "REPLAYED_OLD_REPLY") {
			t.Fatalf("the agent's replayed reply reached the host: %q", reply)
		}
		for _, u := range updates {
			if u["sessionUpdate"] == "usage_update" {
				t.Fatalf("the agent's replayed usage reached the host: %v", u)
			}
		}
	})
}

func TestBridgeRestartWithoutCapabilityPastesHistory(t *testing.T) {
	accounts := []config.AccountConfig{resumeBridgeAccount("a1", "none", nil)}
	firstTurnThenRestart(t, accounts, func(h *bridgeHost, agentSID string) {
		wantPasted(t, h.prompt("turn two"), agentSID, "turn one")
	})
}

func TestBridgeRestartAccountSwitchPastesHistory(t *testing.T) {
	accounts := []config.AccountConfig{resumeBridgeAccount("a1", "resume", nil), resumeBridgeAccount("a2", "resume", nil)}
	firstTurnThenRestart(t, accounts, func(h *bridgeHost, agentSID string) {
		if !strings.HasPrefix(agentSID, "a1-") {
			t.Fatalf("first turn ran in %s, want account a1", agentSID)
		}
		h.result(h.request("session/set_model", map[string]any{"modelId": "a2-m1"}))
		reply := h.prompt("turn two")
		wantPasted(t, reply, agentSID, "turn one")
		if !strings.HasPrefix(agentSession(t, reply), "a2-") {
			t.Fatalf("turn after the switch = %q, want account a2", reply)
		}
	})
}

func TestBridgeRestartResumeFailureFallsBack(t *testing.T) {
	failFile := filepath.Join(t.TempDir(), "fail")
	accounts := []config.AccountConfig{resumeBridgeAccount("a1", "resume", map[string]string{"APX_TEST_BRIDGE_FAIL_FILE": failFile})}
	dir, cwd := t.TempDir(), t.TempDir()
	var sid, agentSID string
	withBridge(t, dir, accounts, func(h *bridgeHost) {
		h.open(cwd)
		sid = h.sid
		agentSID = agentSession(t, h.prompt("turn one"))
	})
	if err := os.WriteFile(failFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	withBridge(t, dir, accounts, func(h *bridgeHost) {
		h.load(sid, cwd)
		wantPasted(t, h.prompt("turn two"), agentSID, "turn one")
	})
}

func TestBridgeRestartAfterFailedTurnPastesHistory(t *testing.T) {
	dir, cwd := t.TempDir(), t.TempDir()
	accounts := []config.AccountConfig{resumeBridgeAccount("a1", "resume", nil)}
	var sid, agentSID string
	withBridge(t, dir, accounts, func(h *bridgeHost) {
		h.open(cwd)
		sid = h.sid
		agentSID = agentSession(t, h.prompt("turn one"))
		failed := h.startPrompt("FAIL_TURN")
		for {
			if msg := h.readLine(); msg["id"] == failed && msg["error"] != nil {
				break
			}
		}
	})
	// The failed turn may be half in the agent session, so its ID is gone.
	raw, err := readSessionJSON(filepath.Join(dir, "sessions", sid+".json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "agent_session") {
		t.Fatalf("the agent session is still stored after a failed turn: %s", raw)
	}
	withBridge(t, dir, accounts, func(h *bridgeHost) {
		h.load(sid, cwd)
		wantPasted(t, h.prompt("turn three"), agentSID, "turn one")
	})
}

func TestBridgeRestartHistoryMismatchPastesHistory(t *testing.T) {
	dir, cwd := t.TempDir(), t.TempDir()
	accounts := []config.AccountConfig{resumeBridgeAccount("a1", "resume", nil)}
	var sid, agentSID string
	withBridge(t, dir, accounts, func(h *bridgeHost) {
		h.open(cwd)
		sid = h.sid
		agentSID = agentSession(t, h.prompt("turn one"))
	})

	// The conversation on disk now differs from what the agent session saw.
	path := filepath.Join(dir, "sessions", sid+".json.gz")
	raw, err := readSessionJSON(path)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(raw), `"content":"turn one"`, `"content":"turn one, edited"`, 1)
	if edited == string(raw) {
		t.Fatalf("no user message to edit in %s", raw)
	}
	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	_, _ = gw.Write([]byte(edited))
	_ = gw.Close()
	if err := os.WriteFile(path, gz.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	withBridge(t, dir, accounts, func(h *bridgeHost) {
		h.load(sid, cwd)
		wantPasted(t, h.prompt("turn two"), agentSID, "turn one, edited")
	})
}
