package acpbackend

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
)

// TestHelperResumeACPProcess is a configurable fake ACP agent for testing
// cancel retention, session/resume, session/load replay suppression, and fallback.
//
// Controlled via env vars:
//   - APX_TEST_RESUME_HELPER=1: enable helper
//   - APX_TEST_RESUME_CAP: "resume", "load", "load_session_cap", or "none"
//   - APX_TEST_RESUME_FAIL=1: fail session/resume and session/load with RPC error
//   - APX_TEST_REPLAY_ON_LOAD=1: emit replayed updates during session/load
func TestHelperResumeACPProcess(t *testing.T) {
	if os.Getenv("APX_TEST_RESUME_HELPER") != "1" {
		return
	}
	capMode := os.Getenv("APX_TEST_RESUME_CAP")
	failResume := os.Getenv("APX_TEST_RESUME_FAIL") == "1"
	replayOnLoad := os.Getenv("APX_TEST_REPLAY_ON_LOAD") == "1"

	var writeMu sync.Mutex
	writer := bufio.NewWriter(os.Stdout)
	writeMsg := func(v any) {
		writeMu.Lock()
		defer writeMu.Unlock()
		b, _ := json.Marshal(v)
		_, _ = writer.Write(append(b, '\n'))
		_ = writer.Flush()
	}
	sendUpdate := func(sid string, u map[string]any) {
		params, _ := json.Marshal(map[string]any{
			"sessionId": sid,
			"update":    u,
		})
		writeMsg(rpcMessage{JSONRPC: "2.0", Method: "session/update", Params: params})
	}

	var mu sync.Mutex
	sessionCounter := 0
	modelsBySession := map[string]string{}
	modesBySession := map[string]string{}
	resumedVia := map[string]string{}
	cancelChBySession := map[string]chan struct{}{}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		var msg rpcMessage
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}
		switch msg.Method {
		case "initialize":
			agentCaps := map[string]any{}
			switch capMode {
			case "resume":
				agentCaps["sessionCapabilities"] = map[string]any{"resume": map[string]any{}}
			case "load":
				agentCaps["loadSession"] = true
			case "load_session_cap":
				agentCaps["sessionCapabilities"] = map[string]any{"load": map[string]any{}}
			}
			res, _ := json.Marshal(map[string]any{
				"protocolVersion":   1,
				"agentInfo":         map[string]string{"name": "mock-resume-acp", "version": "1.0"},
				"agentCapabilities": agentCaps,
			})
			writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: res})

		case "session/new":
			mu.Lock()
			sessionCounter++
			sid := fmt.Sprintf("up-%d", sessionCounter)
			modelsBySession[sid] = "default"
			modesBySession[sid] = "auto"
			mu.Unlock()
			res, _ := json.Marshal(map[string]any{
				"sessionId": sid,
				"models": map[string]any{
					"currentModelId": "default",
					"availableModels": []map[string]string{
						{"modelId": "default", "name": "Default"},
						{"modelId": "model-b", "name": "Model B"},
					},
				},
				"modes": map[string]any{
					"currentModeId": "auto",
				},
			})
			writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: res})

		case "session/resume", "session/load":
			var p sessionLoadParams
			_ = json.Unmarshal(msg.Params, &p)
			if failResume {
				writeMsg(rpcMessage{
					JSONRPC: "2.0",
					ID:      msg.ID,
					Error:   &rpcError{Code: -32000, Message: "session not found: " + p.SessionID},
				})
				continue
			}
			mu.Lock()
			resumedVia[p.SessionID] = msg.Method
			modelsBySession[p.SessionID] = "default"
			modesBySession[p.SessionID] = "auto"
			mu.Unlock()

			if msg.Method == "session/load" && replayOnLoad {
				sendUpdate(p.SessionID, map[string]any{
					"sessionUpdate": "user_message_chunk",
					"content":       map[string]any{"type": "text", "text": "REPLAYED_USER"},
				})
				sendUpdate(p.SessionID, map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"content":       map[string]any{"type": "text", "text": "REPLAYED_AGENT"},
				})
				sendUpdate(p.SessionID, map[string]any{
					"sessionUpdate": "tool_call",
					"toolCallId":    "tc-old",
					"title":         "REPLAYED_TOOL",
				})
				sendUpdate(p.SessionID, map[string]any{
					"sessionUpdate": "usage_update",
					"used":          99999,
					"size":          200000,
				})
			}

			// Omit sessionId from response to also verify fallback to requested sessionId.
			res, _ := json.Marshal(map[string]any{
				"models": map[string]any{
					"currentModelId": "default",
					"availableModels": []map[string]string{
						{"modelId": "default", "name": "Default"},
						{"modelId": "model-b", "name": "Model B"},
					},
				},
				"modes": map[string]any{
					"currentModeId": "auto",
				},
			})
			writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: res})

		case "session/set_model":
			var p setModelParams
			_ = json.Unmarshal(msg.Params, &p)
			mu.Lock()
			modelsBySession[p.SessionID] = p.ModelID
			mu.Unlock()
			writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage(`{}`)})

		case "session/set_mode":
			var p struct {
				SessionID string `json:"sessionId"`
				ModeID    string `json:"modeId"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			mu.Lock()
			modesBySession[p.SessionID] = p.ModeID
			mu.Unlock()
			writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage(`{}`)})

		case "session/cancel":
			var p sessionCancelParams
			_ = json.Unmarshal(msg.Params, &p)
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
			var p sessionPromptParams
			_ = json.Unmarshal(msg.Params, &p)
			text := ""
			if len(p.Prompt) > 0 {
				text = p.Prompt[0].Text
			}

			if strings.Contains(text, "FAIL_TURN") {
				writeMsg(rpcMessage{
					JSONRPC: "2.0",
					ID:      msg.ID,
					Error:   &rpcError{Code: -32000, Message: "simulated turn error"},
				})
				continue
			}

			if strings.Contains(text, "WAIT_CANCEL") {
				ch := make(chan struct{})
				mu.Lock()
				cancelChBySession[p.SessionID] = ch
				mu.Unlock()
				msgID := append(json.RawMessage(nil), msg.ID...)
				sid := p.SessionID
				go func() {
					sendUpdate(sid, map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "WORKING"},
					})
					<-ch
					res, _ := json.Marshal(map[string]any{"stopReason": "cancelled"})
					writeMsg(rpcMessage{JSONRPC: "2.0", ID: msgID, Result: res})
				}()
				continue
			}

			mu.Lock()
			mdl := modelsBySession[p.SessionID]
			mode := modesBySession[p.SessionID]
			via := resumedVia[p.SessionID]
			mu.Unlock()

			reply := fmt.Sprintf("sid=%s via=%s model=%s mode=%s prompt=%s", p.SessionID, via, mdl, mode, text)
			sendUpdate(p.SessionID, map[string]any{
				"sessionUpdate": "agent_message_chunk",
				"content":       map[string]any{"type": "text", "text": reply},
			})
			res, _ := json.Marshal(map[string]any{
				"stopReason": "end_turn",
				"usage": map[string]int{
					"inputTokens":  10,
					"outputTokens": 5,
				},
			})
			writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: res})
		}
	}
	os.Exit(0)
}

func newResumeTestManager(t *testing.T, id, capMode string, extraEnv map[string]string) (*Manager, config.AccountConfig) {
	t.Helper()
	dir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dir)
	mgr := NewManager(dir, reg, nil, config.ToolActivityDrop)
	t.Cleanup(mgr.Close)

	env := map[string]string{
		"APX_TEST_RESUME_HELPER": "1",
		"APX_TEST_RESUME_CAP":    capMode,
	}
	for k, v := range extraEnv {
		env[k] = v
	}
	acct := config.AccountConfig{
		ID:             id,
		Name:           id,
		Kind:           config.KindACP,
		Backend:        "custom-acp",
		Enabled:        true,
		PermissionMode: config.PermAutoApprove,
		CustomCommand:  []string{os.Args[0], "-test.run=TestHelperResumeACPProcess"},
		CustomEnv:      env,
	}
	return mgr, acct
}

func TestCancelKeepsSessionOnCancelledStopReason(t *testing.T) {
	mgr, acct := newResumeTestManager(t, "acct-cancel", "resume", nil)
	cwd := t.TempDir()
	sessionKey := "conv-cancel-" + t.Name()

	// Turn 1 succeeds and establishes session up-1.
	var saved backend.AgentSession
	var reply1 strings.Builder
	err := mgr.Stream(context.Background(), acct, backend.ChatRequest{
		SessionKey: sessionKey,
		Cwd:        cwd,
		Messages:   []backend.Message{{Role: "user", Content: "first"}},
		OnSession:  func(as backend.AgentSession) { saved = as },
	}, func(ch backend.StreamChunk) error {
		reply1.WriteString(ch.Delta)
		return nil
	})
	if err != nil {
		t.Fatalf("turn 1 failed: %v", err)
	}
	if !strings.Contains(reply1.String(), "sid=up-1 ") {
		t.Fatalf("turn 1 reply = %q, want sid=up-1", reply1.String())
	}

	// Turn 2 is cancelled once the agent starts streaming; agent responds with stopReason=cancelled.
	ctx2, cancel2 := context.WithCancel(context.Background())
	var savedAfterCancel backend.AgentSession
	err = mgr.Stream(ctx2, acct, backend.ChatRequest{
		SessionKey: sessionKey,
		Cwd:        cwd,
		Messages: []backend.Message{
			{Role: "user", Content: "first"},
			{Role: "assistant", Content: reply1.String()},
			{Role: "user", Content: "WAIT_CANCEL"},
		},
		OnSession: func(as backend.AgentSession) { savedAfterCancel = as },
	}, func(ch backend.StreamChunk) error {
		if strings.Contains(ch.Delta, "WORKING") {
			cancel2()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("turn 2 err = %v, want context.Canceled", err)
	}
	if savedAfterCancel.SessionID != saved.SessionID {
		t.Fatalf("OnSession after cancel = %q, want %q", savedAfterCancel.SessionID, saved.SessionID)
	}

	// Turn 3 must reuse the same agent session (up-1) and receive only "third", not pasted history.
	var reply3 strings.Builder
	err = mgr.Stream(context.Background(), acct, backend.ChatRequest{
		SessionKey: sessionKey,
		Cwd:        cwd,
		Messages: []backend.Message{
			{Role: "user", Content: "first"},
			{Role: "assistant", Content: reply1.String()},
			{Role: "user", Content: "WAIT_CANCEL"},
			{Role: "user", Content: "third"},
		},
	}, func(ch backend.StreamChunk) error {
		reply3.WriteString(ch.Delta)
		return nil
	})
	if err != nil {
		t.Fatalf("turn 3 failed: %v", err)
	}
	got := reply3.String()
	if !strings.Contains(got, "sid=up-1 ") {
		t.Fatalf("turn 3 opened a new session instead of keeping up-1: %q", got)
	}
	if !strings.HasSuffix(got, "prompt=third") {
		t.Fatalf("turn 3 received history instead of only the new message: %q", got)
	}
}

func TestFailureDropsSessionAndReplaysHistory(t *testing.T) {
	mgr, acct := newResumeTestManager(t, "acct-fail", "resume", nil)
	cwd := t.TempDir()
	sessionKey := "conv-fail-" + t.Name()

	var reply1 strings.Builder
	err := mgr.Stream(context.Background(), acct, backend.ChatRequest{
		SessionKey: sessionKey,
		Cwd:        cwd,
		Messages:   []backend.Message{{Role: "user", Content: "first"}},
	}, func(ch backend.StreamChunk) error {
		reply1.WriteString(ch.Delta)
		return nil
	})
	if err != nil {
		t.Fatalf("turn 1 failed: %v", err)
	}

	// Turn 2 fails with an RPC error -> session up-1 must be dropped.
	err = mgr.Stream(context.Background(), acct, backend.ChatRequest{
		SessionKey: sessionKey,
		Cwd:        cwd,
		Messages: []backend.Message{
			{Role: "user", Content: "first"},
			{Role: "assistant", Content: reply1.String()},
			{Role: "user", Content: "FAIL_TURN"},
		},
	}, func(ch backend.StreamChunk) error { return nil })
	if err == nil {
		t.Fatal("expected turn 2 to fail")
	}

	// Turn 3 must start a new session (up-2) and paste history.
	var reply3 strings.Builder
	err = mgr.Stream(context.Background(), acct, backend.ChatRequest{
		SessionKey: sessionKey,
		Cwd:        cwd,
		Messages: []backend.Message{
			{Role: "user", Content: "first"},
			{Role: "assistant", Content: reply1.String()},
			{Role: "user", Content: "retry"},
		},
	}, func(ch backend.StreamChunk) error {
		reply3.WriteString(ch.Delta)
		return nil
	})
	if err != nil {
		t.Fatalf("turn 3 failed: %v", err)
	}
	got := reply3.String()
	if !strings.Contains(got, "sid=up-2 ") {
		t.Fatalf("expected new session up-2 after failure, got: %q", got)
	}
	if !strings.Contains(got, "[User]\nfirst") {
		t.Fatalf("expected pasted history after failure, got: %q", got)
	}
}

func TestResumeWithSessionResumePassesModelAndMode(t *testing.T) {
	mgr, acct := newResumeTestManager(t, "acct-resume", "resume", nil)
	cwd := t.TempDir()
	sessionKey := "conv-resume-" + t.Name()

	ref := &backend.AgentSession{
		AccountID: acct.ID,
		SessionID: "persisted-42",
		Cwd:       cwd,
		History:   backend.HistorySum([]backend.Message{{Role: "user", Content: "first"}}),
		UpdatedAt: time.Now(),
	}

	var reply strings.Builder
	err := mgr.Stream(context.Background(), acct, backend.ChatRequest{
		SessionKey:    sessionKey,
		Cwd:           cwd,
		UpstreamModel: "model-b",
		ACPMode:       "plan",
		ResumeSession: ref,
		Messages: []backend.Message{
			{Role: "user", Content: "first"},
			{Role: "assistant", Content: "hi"},
			{Role: "user", Content: "/compact"},
		},
	}, func(ch backend.StreamChunk) error {
		reply.WriteString(ch.Delta)
		return nil
	})
	if err != nil {
		t.Fatalf("resumed turn failed: %v", err)
	}
	got := reply.String()
	if !strings.Contains(got, "sid=persisted-42 via=session/resume ") {
		t.Fatalf("expected session/resume on persisted-42, got: %q", got)
	}
	if !strings.Contains(got, "model=model-b mode=plan ") {
		t.Fatalf("expected model-b and plan mode passed through after resume, got: %q", got)
	}
	if !strings.HasSuffix(got, "prompt=/compact") {
		t.Fatalf("expected only the new message /compact, got: %q", got)
	}
}

func TestResumeWithSessionLoadSuppressesReplayedUpdates(t *testing.T) {
	mgr, acct := newResumeTestManager(t, "acct-load", "load", map[string]string{
		"APX_TEST_REPLAY_ON_LOAD": "1",
	})
	cwd := t.TempDir()
	sessionKey := "conv-load-" + t.Name()

	ref := &backend.AgentSession{
		AccountID: acct.ID,
		SessionID: "persisted-load-7",
		Cwd:       cwd,
		History:   backend.HistorySum([]backend.Message{{Role: "user", Content: "first"}}),
		UpdatedAt: time.Now(),
	}

	var reply strings.Builder
	var rawUpdates []string
	var usageChunks []*backend.Usage
	err := mgr.Stream(context.Background(), acct, backend.ChatRequest{
		SessionKey:    sessionKey,
		Cwd:           cwd,
		ResumeSession: ref,
		Messages: []backend.Message{
			{Role: "user", Content: "first"},
			{Role: "assistant", Content: "hi"},
			{Role: "user", Content: "second"},
		},
	}, func(ch backend.StreamChunk) error {
		reply.WriteString(ch.Delta)
		if len(ch.RawACPUpdate) > 0 {
			rawUpdates = append(rawUpdates, string(ch.RawACPUpdate))
		}
		if ch.Usage != nil {
			usageChunks = append(usageChunks, ch.Usage)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("session/load turn failed: %v", err)
	}
	got := reply.String()
	if !strings.Contains(got, "sid=persisted-load-7 via=session/load ") {
		t.Fatalf("expected session/load on persisted-load-7, got: %q", got)
	}
	if strings.Contains(got, "REPLAYED_AGENT") || strings.Contains(got, "REPLAYED_USER") {
		t.Fatalf("replayed text leaked into stream output: %q", got)
	}
	if len(rawUpdates) != 0 {
		t.Fatalf("replayed raw updates leaked to callback: %v", rawUpdates)
	}
	if len(usageChunks) != 1 || usageChunks[0].PromptTokens != 10 || usageChunks[0].CompletionTokens != 5 {
		t.Fatalf("unexpected usage chunks: %+v", usageChunks)
	}
}

func TestResumeSkippedWithoutCapability(t *testing.T) {
	mgr, acct := newResumeTestManager(t, "acct-nocap", "none", nil)
	cwd := t.TempDir()

	ref := &backend.AgentSession{
		AccountID: acct.ID,
		SessionID: "persisted-99",
		Cwd:       cwd,
		History:   backend.HistorySum([]backend.Message{{Role: "user", Content: "first"}}),
		UpdatedAt: time.Now(),
	}

	var reply strings.Builder
	err := mgr.Stream(context.Background(), acct, backend.ChatRequest{
		SessionKey:    "conv-nocap-" + t.Name(),
		Cwd:           cwd,
		ResumeSession: ref,
		Messages: []backend.Message{
			{Role: "user", Content: "first"},
			{Role: "assistant", Content: "hi"},
			{Role: "user", Content: "second"},
		},
	}, func(ch backend.StreamChunk) error {
		reply.WriteString(ch.Delta)
		return nil
	})
	if err != nil {
		t.Fatalf("turn failed: %v", err)
	}
	got := reply.String()
	if !strings.Contains(got, "sid=up-1 via= ") {
		t.Fatalf("expected fresh session up-1 without resume capability, got: %q", got)
	}
	if !strings.Contains(got, "[User]\nfirst") {
		t.Fatalf("expected pasted history when agent has no resume capability, got: %q", got)
	}
}

func TestResumeFailureFallsBackToPastedHistory(t *testing.T) {
	mgr, acct := newResumeTestManager(t, "acct-resumefail", "resume", map[string]string{
		"APX_TEST_RESUME_FAIL": "1",
	})
	cwd := t.TempDir()

	ref := &backend.AgentSession{
		AccountID: acct.ID,
		SessionID: "missing-session",
		Cwd:       cwd,
		History:   backend.HistorySum([]backend.Message{{Role: "user", Content: "first"}}),
		UpdatedAt: time.Now(),
	}

	var reply strings.Builder
	err := mgr.Stream(context.Background(), acct, backend.ChatRequest{
		SessionKey:    "conv-resumefail-" + t.Name(),
		Cwd:           cwd,
		ResumeSession: ref,
		Messages: []backend.Message{
			{Role: "user", Content: "first"},
			{Role: "assistant", Content: "hi"},
			{Role: "user", Content: "second"},
		},
	}, func(ch backend.StreamChunk) error {
		reply.WriteString(ch.Delta)
		return nil
	})
	if err != nil {
		t.Fatalf("turn should succeed via fallback, got error: %v", err)
	}
	got := reply.String()
	if !strings.Contains(got, "sid=up-1 via= ") {
		t.Fatalf("expected fallback to new session up-1, got: %q", got)
	}
	if !strings.Contains(got, "[User]\nfirst") {
		t.Fatalf("expected pasted history on resume failure fallback, got: %q", got)
	}
}

func TestResumeGuardsAccountHistoryAndExpiry(t *testing.T) {
	mgr, acct := newResumeTestManager(t, "acct-guards", "resume", nil)
	cwd := t.TempDir()
	goodHistory := backend.HistorySum([]backend.Message{{Role: "user", Content: "first"}})

	cases := []struct {
		name string
		ref  *backend.AgentSession
	}{
		{
			name: "account switch",
			ref: &backend.AgentSession{
				AccountID: "other-account",
				SessionID: "persisted-other",
				Cwd:       cwd,
				History:   goodHistory,
				UpdatedAt: time.Now(),
			},
		},
		{
			name: "history mismatch",
			ref: &backend.AgentSession{
				AccountID: acct.ID,
				SessionID: "persisted-stale-hist",
				Cwd:       cwd,
				History:   backend.HistorySum([]backend.Message{{Role: "user", Content: "different"}}),
				UpdatedAt: time.Now(),
			},
		},
		{
			name: "expired entry",
			ref: &backend.AgentSession{
				AccountID: acct.ID,
				SessionID: "persisted-expired",
				Cwd:       cwd,
				History:   goodHistory,
				UpdatedAt: time.Now().Add(-(backend.MaxAgentSessionAge + time.Hour)),
			},
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var reply strings.Builder
			err := mgr.Stream(context.Background(), acct, backend.ChatRequest{
				SessionKey:    fmt.Sprintf("conv-guard-%d-%s", i, t.Name()),
				Cwd:           cwd,
				ResumeSession: tc.ref,
				Messages: []backend.Message{
					{Role: "user", Content: "first"},
					{Role: "assistant", Content: "hi"},
					{Role: "user", Content: "second"},
				},
			}, func(ch backend.StreamChunk) error {
				reply.WriteString(ch.Delta)
				return nil
			})
			if err != nil {
				t.Fatalf("turn failed: %v", err)
			}
			got := reply.String()
			if strings.Contains(got, tc.ref.SessionID) || strings.Contains(got, "via=session/") {
				t.Fatalf("should not have resumed %s, got: %q", tc.ref.SessionID, got)
			}
			if !strings.Contains(got, "[User]\nfirst") {
				t.Fatalf("expected pasted history, got: %q", got)
			}
		})
	}
}
