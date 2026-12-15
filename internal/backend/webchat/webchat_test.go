package webchat

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
)

func TestStreamParserSplitsTagsWithoutLeak(t *testing.T) {
	tools := []backend.Tool{
		{Name: "read_file", Description: "Read a file"},
		{Name: "run_command", Description: "Run a command"},
	}
	p := NewStreamParser(tools, backend.ToolChoice{Mode: backend.ToolChoiceAuto})

	full := `Checking now. <apx_tool_call>{"name":"read_file","arguments":{"path":"README.md"}}</apx_tool_call> Done?`
	var vis strings.Builder
	var calls []backend.ToolCallDelta

	// Feed 3 bytes at a time to stress partial-tag buffering.
	for i := 0; i < len(full); i += 3 {
		end := min(i+3, len(full))
		v, c := p.Push(full[i:end])
		vis.WriteString(v)
		calls = append(calls, c...)
	}
	tail, tc := p.Finish()
	vis.WriteString(tail)
	calls = append(calls, tc...)

	if strings.Contains(vis.String(), "<apx_tool_call") || strings.Contains(vis.String(), "</apx_tool_call") {
		t.Fatalf("raw tool markup leaked into visible text: %q", vis.String())
	}
	if vis.String() != "Checking now.  Done?" {
		t.Fatalf("visible = %q, want %q", vis.String(), "Checking now.  Done?")
	}
	if len(calls) != 1 || calls[0].Name != "read_file" || calls[0].Arguments != `{"path":"README.md"}` {
		t.Fatalf("unexpected tool calls: %+v", calls)
	}
	if len(p.BadCalls) != 0 {
		t.Fatalf("unexpected bad calls: %v", p.BadCalls)
	}
}

func TestStreamParserDetectsBadJSONAndUnknownTool(t *testing.T) {
	tools := []backend.Tool{{Name: "read_file"}}
	p := NewStreamParser(tools, backend.ToolChoice{Mode: backend.ToolChoiceAuto})
	_, calls := p.Push(`<apx_tool_call>{bad json</apx_tool_call><apx_tool_call>{"name":"nope","arguments":{}}</apx_tool_call>`)
	_, tc := p.Finish()
	calls = append(calls, tc...)

	if len(calls) != 0 {
		t.Fatalf("expected 0 valid calls, got %+v", calls)
	}
	if len(p.BadCalls) != 2 {
		t.Fatalf("expected 2 bad calls, got %v", p.BadCalls)
	}
}

// testWSClient is a minimal RFC 6455 masked client for testing ServeWS end-to-end
// without third-party dependencies.
type testWSClient struct {
	conn net.Conn
	br   *bufio.Reader
}

func dialTestWS(t *testing.T, rawURL string) *testWSClient {
	t.Helper()
	addr := strings.TrimPrefix(rawURL, "http://")
	slash := strings.IndexByte(addr, '/')
	host := addr[:slash]
	path := addr[slash:]

	conn, err := net.DialTimeout("tcp", host, 5*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", host, err)
	}
	var keyBytes [16]byte
	_, _ = rand.Read(keyBytes[:])
	wsKey := base64.StdEncoding.EncodeToString(keyBytes[:])

	req := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		path, host, wsKey)
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatalf("write handshake: %v", err)
	}
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("expected 101 Switching Protocols, got %q (err=%v)", statusLine, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read handshake header: %v", err)
		}
		if line == "\r\n" {
			break
		}
	}
	return &testWSClient{conn: conn, br: br}
}

func (c *testWSClient) sendJSON(t *testing.T, v any) {
	t.Helper()
	payload, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	var hdr [14]byte
	hdr[0] = 0x81 // FIN + text
	n := len(payload)
	pos := 2
	switch {
	case n < 126:
		hdr[1] = 0x80 | byte(n)
	case n <= 65535:
		hdr[1] = 0x80 | 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		pos = 4
	default:
		hdr[1] = 0x80 | 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		pos = 10
	}
	copy(hdr[pos:pos+4], mask[:])
	pos += 4

	masked := make([]byte, n)
	for i := range payload {
		masked[i] = payload[i] ^ mask[i%4]
	}
	if _, err := c.conn.Write(hdr[:pos]); err != nil {
		t.Fatalf("write frame hdr: %v", err)
	}
	if _, err := c.conn.Write(masked); err != nil {
		t.Fatalf("write frame body: %v", err)
	}
}

func (c *testWSClient) readJSON(t *testing.T) wireEnvelope {
	t.Helper()
	for {
		var hdr [2]byte
		if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
			t.Fatalf("read frame hdr: %v", err)
		}
		op := hdr[0] & 0x0F
		length := uint64(hdr[1] & 0x7F)
		if length == 126 {
			var ext [2]byte
			_, _ = io.ReadFull(c.br, ext[:])
			length = uint64(binary.BigEndian.Uint16(ext[:]))
		} else if length == 127 {
			var ext [8]byte
			_, _ = io.ReadFull(c.br, ext[:])
			length = binary.BigEndian.Uint64(ext[:])
		}
		payload := make([]byte, length)
		if _, err := io.ReadFull(c.br, payload); err != nil {
			t.Fatalf("read frame payload: %v", err)
		}
		if op == opPing {
			continue
		}
		var env wireEnvelope
		if err := json.Unmarshal(payload, &env); err != nil {
			t.Fatalf("unmarshal frame %q: %v", string(payload), err)
		}
		return env
	}
}

func TestManagerEndToEndToolLoopRecoveryAndCompaction(t *testing.T) {
	dataDir := t.TempDir()
	mgr := NewManager(dataDir, nil)
	mgr.SetConfig(config.WebChatConfig{
		SystemPrompt: "Always be concise.",
	}, config.SessionsConfig{
		AutoCompactTokens: 0,
	})
	mgr.SetTokenCheck(func(tok string) bool { return tok == "secret-local-key" })

	srv := httptest.NewServer(http.HandlerFunc(mgr.ServeWS))
	defer srv.Close()

	// Reject unauthorized token.
	resp, err := http.Get(srv.URL + "/?token=wrong")
	if err != nil {
		t.Fatalf("http get: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("want 401 for bad token, got %d", resp.StatusCode)
	}

	// Connect mock browser extension.
	ext := dialTestWS(t, srv.URL+"/?token=secret-local-key")
	defer ext.conn.Close()

	ext.sendJSON(t, wireEnvelope{
		Type:    "hello",
		Version: "0.1.0",
		Sites:   []string{"chatgpt", "gemini"},
		AllModels: map[string][]ModelInfo{
			"chatgpt": {{ID: "gpt-5", DisplayName: "GPT-5"}},
		},
	})
	ack := ext.readJSON(t)
	if ack.Type != "hello_ack" {
		t.Fatalf("want hello_ack, got %+v", ack)
	}

	acct := config.AccountConfig{
		ID:           "chatgpt-web-default",
		Name:         "default",
		Kind:         config.KindWebChat,
		Backend:      "chatgpt-web",
		SystemPrompt: "Prefer Go stdlib.",
	}

	// Turn 1: bootstrap with tool call.
	turn1Done := make(chan error, 1)
	var gotText1 strings.Builder
	var gotCalls1 []backend.ToolCall
	go func() {
		turn1Done <- mgr.Stream(context.Background(), acct, backend.ChatRequest{
			Model:         "chatgpt-web/gpt-5",
			UpstreamModel: "gpt-5",
			Conversation:  "thread-abc123",
			Messages:      []backend.Message{{Role: "user", Content: "Read README.md"}},
			Tools:         []backend.Tool{{Name: "read_file", Description: "Read file"}},
			ToolChoice:    backend.ToolChoice{Mode: backend.ToolChoiceAuto},
		}, func(ch backend.StreamChunk) error {
			gotText1.WriteString(ch.Delta)
			for _, tc := range ch.ToolCalls {
				gotCalls1 = backend.MergeToolCall(gotCalls1, tc)
			}
			return nil
		})
	}()

	req1 := ext.readJSON(t)
	if req1.Type != "run_turn" || !req1.IsNew || req1.Site != "chatgpt" || req1.Model != "gpt-5" {
		t.Fatalf("unexpected Turn 1 wire request: %+v", req1)
	}
	if !strings.Contains(req1.Prompt, "Always be concise.") || !strings.Contains(req1.Prompt, "Prefer Go stdlib.") {
		t.Fatalf("custom system prompts missing from Turn 1 bootstrap: %q", req1.Prompt)
	}
	if !strings.Contains(req1.TitleHint, "[apx:thread-abc") {
		t.Fatalf("expected thread ID tag in title hint, got %q", req1.TitleHint)
	}

	ext.sendJSON(t, wireEnvelope{Type: "stream_delta", TurnID: req1.TurnID, Delta: "Reading it. <apx_tool_call>"})
	ext.sendJSON(t, wireEnvelope{Type: "stream_delta", TurnID: req1.TurnID, Delta: `{"name":"read_file","arguments":{"path":"README.md"}}</apx_tool_call>`})
	ext.sendJSON(t, wireEnvelope{
		Type:      "turn_done",
		TurnID:    req1.TurnID,
		RemoteURL: "https://chatgpt.com/c/conv-999",
		TabID:     42,
		Title:     req1.TitleHint,
	})

	if err := <-turn1Done; err != nil {
		t.Fatalf("Turn 1 error: %v", err)
	}
	if len(gotCalls1) != 1 || gotCalls1[0].Name != "read_file" {
		t.Fatalf("expected 1 read_file tool call, got %+v", gotCalls1)
	}

	// Turn 2: delta-only tool result reuses saved RemoteURL & TabID.
	turn2Done := make(chan error, 1)
	var gotText2 strings.Builder
	go func() {
		turn2Done <- mgr.Stream(context.Background(), acct, backend.ChatRequest{
			Model:         "chatgpt-web/gpt-5",
			UpstreamModel: "gpt-5",
			Conversation:  "thread-abc123",
			Messages: []backend.Message{
				{Role: "user", Content: "Read README.md"},
				{Role: "assistant", Content: "Reading it.", ToolCalls: gotCalls1},
				{Role: "tool", ToolCallID: gotCalls1[0].ID, Content: "# AgentPassage"},
			},
			Tools:      []backend.Tool{{Name: "read_file"}},
			ToolChoice: backend.ToolChoice{Mode: backend.ToolChoiceAuto},
		}, func(ch backend.StreamChunk) error {
			gotText2.WriteString(ch.Delta)
			return nil
		})
	}()

	req2 := ext.readJSON(t)
	if req2.IsNew || req2.RemoteURL != "https://chatgpt.com/c/conv-999" || req2.TabID != 42 {
		t.Fatalf("Turn 2 should reuse saved tab/URL, got %+v", req2)
	}
	if !strings.Contains(req2.Prompt, "<apx_tool_result") || !strings.Contains(req2.Prompt, "# AgentPassage") {
		t.Fatalf("Turn 2 should send delta tool result, got %q", req2.Prompt)
	}
	ext.sendJSON(t, wireEnvelope{Type: "stream_delta", TurnID: req2.TurnID, Delta: "The title is AgentPassage."})
	ext.sendJSON(t, wireEnvelope{Type: "turn_done", TurnID: req2.TurnID, RemoteURL: "https://chatgpt.com/c/conv-999", TabID: 42})

	if err := <-turn2Done; err != nil {
		t.Fatalf("Turn 2 error: %v", err)
	}
	if gotText2.String() != "The title is AgentPassage." {
		t.Fatalf("Turn 2 text = %q", gotText2.String())
	}

	// Verify thread record persisted on disk and survives Manager restart.
	reloaded := NewManager(dataDir, nil)
	rec, ok := reloaded.threads.Get(acct.ID, "thread-abc123")
	if !ok || rec.RemoteURL != "https://chatgpt.com/c/conv-999" || rec.TabID != 42 {
		t.Fatalf("persisted thread record mismatch: ok=%v rec=%+v", ok, rec)
	}

	// Explicit /compact triggers handoff summary and clears remote URL for next fresh tab.
	compactDone := make(chan error, 1)
	var compactOut strings.Builder
	go func() {
		compactDone <- mgr.Stream(context.Background(), acct, backend.ChatRequest{
			Model:         "chatgpt-web/gpt-5",
			UpstreamModel: "gpt-5",
			Conversation:  "thread-abc123",
			Messages: []backend.Message{
				{Role: "user", Content: "Read README.md"},
				{Role: "assistant", Content: "The title is AgentPassage."},
				{Role: "user", Content: "/compact"},
			},
		}, func(ch backend.StreamChunk) error {
			compactOut.WriteString(ch.Delta)
			return nil
		})
	}()

	reqCompact := ext.readJSON(t)
	if !strings.Contains(reqCompact.Prompt, "handoff summary") {
		t.Fatalf("expected compact prompt, got %q", reqCompact.Prompt)
	}
	ext.sendJSON(t, wireEnvelope{Type: "turn_done", TurnID: reqCompact.TurnID, Text: "Goal: read README. Done."})

	if err := <-compactDone; err != nil {
		t.Fatalf("compact error: %v", err)
	}
	if !strings.Contains(compactOut.String(), "Goal: read README. Done.") {
		t.Fatalf("unexpected compact output: %q", compactOut.String())
	}
	afterCompact, ok := mgr.threads.Get(acct.ID, "thread-abc123")
	if !ok || afterCompact.RemoteURL != "" || afterCompact.Compactions != 1 {
		t.Fatalf("expected cleared URL and compactions=1 after /compact, got %+v", afterCompact)
	}

	// Extension forget_thread syncs deletion to apx's ThreadStore.
	ext.sendJSON(t, wireEnvelope{Type: "forget_thread", ThreadID: "thread-abc123"})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, still := mgr.threads.Get(acct.ID, "thread-abc123"); !still {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, still := mgr.threads.Get(acct.ID, "thread-abc123"); still {
		t.Fatalf("expected forget_thread to remove thread-abc123 from ThreadStore")
	}
}

func TestDeltaPromptSpillsLargeToolOutputToAttachment(t *testing.T) {
	big := strings.Repeat("line of output\n", 500) // ~7500 chars
	msgs := []backend.Message{
		{Role: "user", Content: "run test"},
		{Role: "tool", ToolCallID: "webcall_1", Content: big},
	}
	prompt, atts := BuildDeltaPromptWithAttachments(msgs, 1, 2000)
	if len(atts) != 1 {
		t.Fatalf("expected 1 attachment, got %d", len(atts))
	}
	if atts[0].Filename != "apx_tool_result_1.txt" || atts[0].MimeType != "text/plain" {
		t.Fatalf("unexpected attachment metadata: %+v", atts[0])
	}
	if atts[0].Content != big {
		t.Fatalf("attachment content length = %d, want %d", len(atts[0].Content), len(big))
	}
	if !strings.Contains(prompt, "attached as apx_tool_result_1.txt") {
		t.Fatalf("prompt should reference attachment filename, got %q", prompt)
	}
}
