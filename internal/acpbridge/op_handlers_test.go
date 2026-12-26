package acpbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/secrets"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *syncBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

func (b *syncBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}

func newTestBridgeServer(t *testing.T, cfg *config.Config) (*bridgeServer, *syncBuffer, context.CancelFunc) {
	t.Helper()
	dir := t.TempDir()
	if cfg == nil {
		cfg = config.Default()
	}
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	gw := gateway.New(dir, cfg, sec, reg, nil)
	t.Cleanup(func() { _ = gw.Stop(context.Background()) })
	ctx, cancel := context.WithCancel(context.Background())
	out := &syncBuffer{}
	b := newBridgeServer(New(gw), ctx, out)
	t.Cleanup(func() {
		cancel()
		b.prepareWG.Wait()
		b.promptWG.Wait()
	})
	return b, out, cancel
}

func decodeRPCMessages(t *testing.T, buf *syncBuffer) []rpcMsg {
	t.Helper()
	var msgs []rpcMsg
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var m rpcMsg
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("unmarshal rpc line %q: %v", line, err)
		}
		if m.Method == "session/update" && strings.Contains(string(m.Params), `"available_commands_update"`) {
			continue
		}
		msgs = append(msgs, m)
	}
	return msgs
}

func TestHandleInitialize(t *testing.T) {
	b, out, cancel := newTestBridgeServer(t, nil)
	defer cancel()

	b.handleInitialize(rpcMsg{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`1`),
		Method:  "initialize",
		Params:  json.RawMessage(`{"protocolVersion":1,"clientCapabilities":{"fs":{"readTextFile":true,"writeTextFile":false},"terminal":true}}`),
	})

	if !b.caps.ReadTextFile || b.caps.WriteTextFile || !b.caps.Terminal {
		t.Fatalf("unexpected caps: %+v", b.caps)
	}

	msgs := decodeRPCMessages(t, out)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 message, got %d", len(msgs))
	}
	if msgs[0].Error != nil {
		t.Fatalf("unexpected error: %+v", msgs[0].Error)
	}
	var res map[string]any
	if err := json.Unmarshal(msgs[0].Result, &res); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if res["protocolVersion"] != float64(1) {
		t.Fatalf("protocolVersion = %v, want 1", res["protocolVersion"])
	}
	caps, _ := res["agentCapabilities"].(map[string]any)
	if caps["loadSession"] != true {
		t.Fatalf("loadSession = %v, want true", caps["loadSession"])
	}
}

func TestHandleSessionOperations(t *testing.T) {
	cfg := config.Default()
	cfg.ACP.ExposeModes = true
	cfg.Accounts = []config.AccountConfig{
		{
			ID: "acct-1", Name: "a1", Kind: config.KindAPIKey, Backend: "deepseek",
			Enabled: true, BaseURL: "http://127.0.0.1:1/v1", AuthStyle: config.AuthNone,
			ExposeMode: config.ExposeBoth, Models: []string{"test-model"},
		},
	}
	b, out, cancel := newTestBridgeServer(t, cfg)
	defer cancel()
	defer b.prepareWG.Wait()

	// session/new
	b.handleSessionNew(rpcMsg{
		ID:     json.RawMessage(`10`),
		Method: "session/new",
		Params: json.RawMessage(`{"cwd":"/repo"}`),
	})
	msgs := decodeRPCMessages(t, out)
	if len(msgs) != 1 || msgs[0].Error != nil {
		t.Fatalf("session/new output = %+v", msgs)
	}
	var newRes struct {
		SessionID string `json:"sessionId"`
		Modes     struct {
			CurrentModeID string `json:"currentModeId"`
		} `json:"modes"`
	}
	if err := json.Unmarshal(msgs[0].Result, &newRes); err != nil {
		t.Fatalf("unmarshal session/new: %v", err)
	}
	if newRes.SessionID == "" {
		t.Fatal("expected non-empty sessionId")
	}
	if newRes.Modes.CurrentModeID != "auto" {
		t.Fatalf("currentModeId = %q, want auto", newRes.Modes.CurrentModeID)
	}

	// Seed history with user, assistant, tool, and empty messages to verify replay filtering.
	b.sessMu.Lock()
	bs := b.sess[newRes.SessionID]
	bs.history = []backend.Message{
		{Role: "user", Content: "hello"},
		{Role: "tool", Content: "ignored-tool-output"},
		{Role: "assistant", Content: ""},
		{Role: "assistant", Content: "world"},
	}
	bs.title = "hello"
	b.sessMu.Unlock()
	b.saveSession(bs)

	// session/list
	out.Reset()
	b.handleSessionList(rpcMsg{ID: json.RawMessage(`11`), Method: "session/list"})
	msgs = decodeRPCMessages(t, out)
	if len(msgs) != 1 || msgs[0].Error != nil {
		t.Fatalf("session/list output = %+v", msgs)
	}
	var listRes struct {
		Sessions []map[string]any `json:"sessions"`
	}
	if err := json.Unmarshal(msgs[0].Result, &listRes); err != nil {
		t.Fatalf("unmarshal session/list: %v", err)
	}
	if len(listRes.Sessions) != 1 || listRes.Sessions[0]["sessionId"] != newRes.SessionID {
		t.Fatalf("unexpected sessions list: %+v", listRes.Sessions)
	}

	// session/load missing session
	out.Reset()
	b.handleSessionLoad(rpcMsg{
		ID:     json.RawMessage(`12`),
		Method: "session/load",
		Params: json.RawMessage(`{"sessionId":"does-not-exist"}`),
	})
	msgs = decodeRPCMessages(t, out)
	if len(msgs) != 1 || msgs[0].Error == nil || msgs[0].Error.Code != -32602 {
		t.Fatalf("expected -32602 for missing session, got %+v", msgs)
	}

	// session/load existing session: expect 2 replay notifications + 1 reply
	out.Reset()
	b.handleSessionLoad(rpcMsg{
		ID:     json.RawMessage(`13`),
		Method: "session/load",
		Params: json.RawMessage(`{"sessionId":"` + newRes.SessionID + `","cwd":"/repo2"}`),
	})
	msgs = decodeRPCMessages(t, out)
	if len(msgs) != 3 {
		t.Fatalf("expected 3 messages (2 replays + 1 reply), got %d: %+v", len(msgs), msgs)
	}
	if msgs[0].Method != "session/update" || msgs[1].Method != "session/update" {
		t.Fatalf("expected first two messages to be session/update, got %q and %q", msgs[0].Method, msgs[1].Method)
	}
	if !strings.Contains(string(msgs[0].Params), `"user_message_chunk"`) || !strings.Contains(string(msgs[1].Params), `"agent_message_chunk"`) {
		t.Fatalf("unexpected replay params: %s | %s", msgs[0].Params, msgs[1].Params)
	}
	if msgs[2].Error != nil || string(msgs[2].ID) != "13" {
		t.Fatalf("unexpected load reply: %+v", msgs[2])
	}

	// session/fork
	out.Reset()
	b.handleSessionFork(rpcMsg{
		ID:     json.RawMessage(`14`),
		Method: "session/fork",
		Params: json.RawMessage(`{"sessionId":"` + newRes.SessionID + `","cwd":"/forked"}`),
	})
	msgs = decodeRPCMessages(t, out)
	if len(msgs) != 1 || msgs[0].Error != nil {
		t.Fatalf("session/fork output = %+v", msgs)
	}
	var forkRes struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(msgs[0].Result, &forkRes); err != nil {
		t.Fatalf("unmarshal session/fork: %v", err)
	}
	if forkRes.SessionID == "" || forkRes.SessionID == newRes.SessionID {
		t.Fatalf("expected distinct forked sessionId, got %q", forkRes.SessionID)
	}
	b.sessMu.Lock()
	forked := b.sess[forkRes.SessionID]
	b.sessMu.Unlock()
	if forked == nil || forked.cwd != "/forked" || len(forked.history) != 4 {
		t.Fatalf("unexpected forked session: %+v", forked)
	}
}

func TestHandleConfigOperations(t *testing.T) {
	cfg := config.Default()
	cfg.ACP.ExposeModes = true
	cfg.Accounts = []config.AccountConfig{
		{
			ID: "acct-1", Name: "a1", Kind: config.KindAPIKey, Backend: "deepseek",
			Enabled: true, BaseURL: "http://127.0.0.1:1/v1", AuthStyle: config.AuthNone,
			ExposeMode: config.ExposeBoth, Models: []string{"model-a", "model-b"},
		},
	}
	b, out, cancel := newTestBridgeServer(t, cfg)
	defer cancel()
	defer b.prepareWG.Wait()

	b.sess["s1"] = &bridgeSession{
		id:        "s1",
		model:     "model-a",
		mode:      "auto",
		updatedAt: time.Now(),
	}

	// session/set_mode
	b.handleSetMode(rpcMsg{
		ID:     json.RawMessage(`20`),
		Method: "session/set_mode",
		Params: json.RawMessage(`{"sessionId":"s1","modeId":"plan"}`),
	})
	msgs := decodeRPCMessages(t, out)
	if len(msgs) != 2 {
		t.Fatalf("expected notification + reply for set_mode, got %d", len(msgs))
	}
	if msgs[0].Method != "session/update" || msgs[1].Error != nil {
		t.Fatalf("unexpected set_mode messages: %+v", msgs)
	}
	if b.sess["s1"].mode != "plan" || !b.sess["s1"].hostMode {
		t.Fatalf("expected mode=plan, hostMode=true; got mode=%q hostMode=%v", b.sess["s1"].mode, b.sess["s1"].hostMode)
	}

	// session/set_model
	out.Reset()
	b.handleSetModel(rpcMsg{
		ID:     json.RawMessage(`21`),
		Method: "session/set_model",
		Params: json.RawMessage(`{"sessionId":"s1","modelId":"model-b"}`),
	})
	msgs = decodeRPCMessages(t, out)
	if len(msgs) != 2 || msgs[0].Method != "session/update" || msgs[1].Error != nil {
		t.Fatalf("unexpected set_model messages: %+v", msgs)
	}
	if b.sess["s1"].model != "model-b" {
		t.Fatalf("model = %q, want model-b", b.sess["s1"].model)
	}

	// session/set_config_option
	out.Reset()
	b.handleSetConfigOption(rpcMsg{
		ID:     json.RawMessage(`22`),
		Method: "session/set_config_option",
		Params: json.RawMessage(`{"sessionId":"s1","configId":"mode","value":"full-access"}`),
	})
	msgs = decodeRPCMessages(t, out)
	if len(msgs) != 1 || msgs[0].Error != nil {
		t.Fatalf("unexpected set_config_option messages: %+v", msgs)
	}
	if b.sess["s1"].mode != "bypassPermissions" {
		t.Fatalf("mode = %q, want bypassPermissions", b.sess["s1"].mode)
	}
}

func TestConfigHelpers(t *testing.T) {
	if got := pickDefaultEffort([]string{"low", "high", "medium"}); got != "medium" {
		t.Fatalf("pickDefaultEffort = %q, want medium", got)
	}
	if got := pickDefaultEffort([]string{"low", "high"}); got != "high" {
		t.Fatalf("pickDefaultEffort = %q, want high", got)
	}
	if got := pickDefaultEffort([]string{"minimal"}); got != "minimal" {
		t.Fatalf("pickDefaultEffort = %q, want minimal", got)
	}
	if got := formatEffortLabel("xhigh"); got != "Extra High" {
		t.Fatalf("formatEffortLabel(xhigh) = %q, want Extra High", got)
	}
	if got := normalizeBridgeMode("approval-required"); got != "default" {
		t.Fatalf("normalizeBridgeMode = %q, want default", got)
	}
	if got := normalizeBridgeMode("auto-accept-edits"); got != "acceptEdits" {
		t.Fatalf("normalizeBridgeMode = %q, want acceptEdits", got)
	}
	if got := bridgeModeToPermission("plan"); got != config.PermDeny {
		t.Fatalf("bridgeModeToPermission(plan) = %q, want %q", got, config.PermDeny)
	}
	if got := bridgeModeToPermission("auto"); got != config.PermAutoApprove {
		t.Fatalf("bridgeModeToPermission(auto) = %q, want %q", got, config.PermAutoApprove)
	}
	info := modelInfo("m1", "Model 1", []string{"low", "high"})
	meta, _ := info["_meta"].(map[string]any)
	if meta["supportsReasoningEffort"] != true || meta["reasoningEffort"] != "high" {
		t.Fatalf("unexpected modelInfo meta: %+v", meta)
	}
}

func TestParsePromptBlocks(t *testing.T) {
	blocks := []promptBlock{
		{Type: "text", Text: "first line"},
		{Type: "text", Text: "second line"},
		{Type: "image", Data: "aW1n", MimeType: "image/png"},
		{Type: "audio", Data: "YXVk", MimeType: "audio/wav"},
		{Type: "resource", Resource: &struct {
			URI      string `json:"uri"`
			Text     string `json:"text"`
			Blob     string `json:"blob"`
			MimeType string `json:"mimeType"`
		}{URI: "file:///a/b.txt", Text: "hello", MimeType: "text/plain"}},
		{Type: "resource", Resource: &struct {
			URI      string `json:"uri"`
			Text     string `json:"text"`
			Blob     string `json:"blob"`
			MimeType string `json:"mimeType"`
		}{URI: "file:///a/pic.png", Blob: "cG5n", MimeType: "image/png"}},
		{Type: "resource_link", URI: "https://example.com/doc", Name: "doc", MimeType: "text/html"},
	}
	text, atts := parsePromptBlocks(blocks)
	if text != "first line\nsecond line" {
		t.Fatalf("text = %q, want %q", text, "first line\nsecond line")
	}
	if len(atts) != 5 {
		t.Fatalf("len(atts) = %d, want 5: %+v", len(atts), atts)
	}
	if atts[0].Kind != "image" || atts[1].Kind != "audio" {
		t.Fatalf("unexpected first two attachments: %+v", atts[:2])
	}
	if atts[2].Kind != backend.AttachFile || atts[2].Name != "b.txt" {
		t.Fatalf("unexpected text resource attachment: %+v", atts[2])
	}
	if atts[3].Kind != backend.AttachImage {
		t.Fatalf("expected image blob resource to become AttachImage, got %+v", atts[3])
	}
	if atts[4].Kind != backend.AttachLink || atts[4].URI != "https://example.com/doc" {
		t.Fatalf("unexpected resource_link attachment: %+v", atts[4])
	}
}

func TestHandlePromptErrorsAndSuccess(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"pong\"},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer up.Close()

	cfg := config.Default()
	cfg.ACP.APIKeyHarness = config.APIKeyHarnessBuiltin
	cfg.Accounts = []config.AccountConfig{
		{
			ID: "acct-1", Name: "a1", Kind: config.KindAPIKey, Backend: "deepseek",
			Enabled: true, BaseURL: up.URL + "/v1", AuthStyle: config.AuthNone,
			ExposeMode: config.ExposeBoth, Models: []string{"m1"}, MaxConcurrency: 8,
		},
	}
	cfg.Routing = []config.RoutingRule{
		{Pattern: "*", Strategy: config.StrategyFailover},
	}
	b, out, cancel := newTestBridgeServer(t, cfg)
	defer cancel()

	// Unknown session
	b.handlePrompt(rpcMsg{
		ID:     json.RawMessage(`30`),
		Method: "session/prompt",
		Params: json.RawMessage(`{"sessionId":"missing","prompt":[{"type":"text","text":"hi"}]}`),
	})
	msgs := decodeRPCMessages(t, out)
	if len(msgs) != 1 || msgs[0].Error == nil || msgs[0].Error.Code != -32602 {
		t.Fatalf("expected -32602 for unknown session, got %+v", msgs)
	}

	// Session with empty model
	out.Reset()
	b.sess["empty-model"] = &bridgeSession{id: "empty-model"}
	b.handlePrompt(rpcMsg{
		ID:     json.RawMessage(`31`),
		Method: "session/prompt",
		Params: json.RawMessage(`{"sessionId":"empty-model","prompt":[{"type":"text","text":"hi"}]}`),
	})
	msgs = decodeRPCMessages(t, out)
	if len(msgs) != 1 || msgs[0].Error == nil || msgs[0].Error.Code != -32602 {
		t.Fatalf("expected -32602 for empty model, got %+v", msgs)
	}

	// Valid prompt
	out.Reset()
	b.sess["s1"] = &bridgeSession{id: "s1", model: "m1", cwd: t.TempDir()}
	b.handlePrompt(rpcMsg{
		ID:     json.RawMessage(`32`),
		Method: "session/prompt",
		Params: json.RawMessage(`{"sessionId":"s1","prompt":[{"type":"text","text":"ping"}]}`),
	})
	b.promptWG.Wait()

	msgs = decodeRPCMessages(t, out)
	if len(msgs) < 2 {
		t.Fatalf("expected chunk notification + reply, got %+v", msgs)
	}
	last := msgs[len(msgs)-1]
	if last.Error != nil || string(last.ID) != "32" {
		t.Fatalf("unexpected prompt reply: %+v", last)
	}
	if !strings.Contains(string(last.Result), `"end_turn"`) {
		t.Fatalf("expected stopReason end_turn, got %s", last.Result)
	}
	if b.sess["s1"].title != "ping" {
		t.Fatalf("session title = %q, want ping", b.sess["s1"].title)
	}
}

func TestHandleCancelAndResolvePermissions(t *testing.T) {
	b, _, cancel := newTestBridgeServer(t, nil)
	defer cancel()

	// resolvePromptPermissions with exposeModes=false and hostMode=false
	if pm, am := b.resolvePromptPermissions("auto", false); pm != "" || am != "" {
		t.Fatalf("expected empty modes when hidden, got perm=%q acp=%q", pm, am)
	}
	if pm, am := b.resolvePromptPermissions("default", true); pm != config.PermAsk || am != "default" {
		t.Fatalf("expected ask/default when hostMode=true, got perm=%q acp=%q", pm, am)
	}
	if pm, am := b.resolvePromptPermissions("plan", true); pm != config.PermDeny || am != "plan" {
		t.Fatalf("expected deny/plan when hostMode=true, got perm=%q acp=%q", pm, am)
	}

	// handleCancel triggers active cancel func
	called := false
	b.sess["s-cancel"] = &bridgeSession{
		id: "s-cancel",
		cancel: func() {
			called = true
		},
	}
	b.handleCancel(rpcMsg{
		Method: "session/cancel",
		Params: json.RawMessage(`{"sessionId":"s-cancel"}`),
	})
	if !called {
		t.Fatal("expected handleCancel to invoke session cancel func")
	}
}

func TestDispatchAndHostRPC(t *testing.T) {
	b, out, cancel := newTestBridgeServer(t, nil)
	defer cancel()

	// Unknown method with ID returns -32601
	b.dispatch(rpcMsg{ID: json.RawMessage(`40`), Method: "no/such_method"})
	msgs := decodeRPCMessages(t, out)
	if len(msgs) != 1 || msgs[0].Error == nil || msgs[0].Error.Code != -32601 {
		t.Fatalf("expected -32601 for unknown method, got %+v", msgs)
	}

	// Unknown notification without ID produces no output
	out.Reset()
	b.dispatch(rpcMsg{Method: "no/such_notification"})
	if out.Len() != 0 {
		t.Fatalf("expected no output for unknown notification, got %q", out.String())
	}

	// callHost + dispatchHostResponse round-trip
	resCh := make(chan json.RawMessage, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := b.callHost(context.Background(), "session/request_permission", map[string]any{"x": 1})
		if err != nil {
			errCh <- err
			return
		}
		resCh <- res
	}()

	// Wait for the pending call to register
	var callID string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b.pendingMu.Lock()
		for k := range b.pending {
			callID = k
		}
		b.pendingMu.Unlock()
		if callID != "" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if callID == "" {
		t.Fatal("callHost did not register pending request")
	}

	idRaw, _ := json.Marshal(callID)
	b.dispatch(rpcMsg{
		JSONRPC: "2.0",
		ID:      idRaw,
		Result:  json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow"}}`),
	})

	select {
	case err := <-errCh:
		t.Fatalf("callHost failed: %v", err)
	case res := <-resCh:
		if !strings.Contains(string(res), `"allow"`) {
			t.Fatalf("unexpected callHost result: %s", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for callHost response")
	}
}
