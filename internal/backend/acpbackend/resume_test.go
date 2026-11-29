package acpbackend

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
)

// TestHelperResumeACPProcess is a fake ACP agent. Its reply to a prompt names
// the session, how it was reopened, its model and mode, and the prompt text.
//
// Environment:
//   - APX_TEST_RESUME_HELPER=1: run as the agent
//   - APX_TEST_RESUME_CAP: "resume", "load" or "none"
//   - APX_TEST_RESUME_FAIL_FILE: session/resume and session/load fail while this file exists
//   - APX_TEST_REPLAY_ON_LOAD=1: replay old updates during session/load
//   - APX_TEST_RESUME_BARE=1: answer session/resume with {} and no model state
//
// Prompts: FAIL_TURN fails, WAIT_CANCEL ends as "cancelled" once cancelled,
// WAIT_END ends as "end_turn" once cancelled.
func TestHelperResumeACPProcess(t *testing.T) {
	if os.Getenv("APX_TEST_RESUME_HELPER") != "1" {
		return
	}
	capMode := os.Getenv("APX_TEST_RESUME_CAP")
	failFile := os.Getenv("APX_TEST_RESUME_FAIL_FILE")
	bare := os.Getenv("APX_TEST_RESUME_BARE") == "1"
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
			sid := fmt.Sprintf("up-%d-%d", os.Getpid(), sessionCounter)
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
			if _, err := os.Stat(failFile); failFile != "" && err == nil {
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

			if bare {
				mu.Lock()
				modelsBySession[p.SessionID] = "unknown"
				mu.Unlock()
				writeMsg(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage(`{}`)})
				continue
			}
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

			if strings.HasSuffix(text, "FAIL_TURN") {
				writeMsg(rpcMessage{
					JSONRPC: "2.0",
					ID:      msg.ID,
					Error:   &rpcError{Code: -32000, Message: "simulated turn error"},
				})
				continue
			}

			if strings.HasSuffix(text, "WAIT_CANCEL") || strings.HasSuffix(text, "WAIT_END") {
				stop := "cancelled"
				if strings.HasSuffix(text, "WAIT_END") {
					stop = "end_turn"
				}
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
					res, _ := json.Marshal(map[string]any{"stopReason": stop})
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

// newResumeManager returns a manager and an account that runs the fake agent.
// Two managers made with the same arguments start the agent the same way, like
// `apx acp` before and after a restart.
func newResumeManager(t *testing.T, dataDir, capMode string, extraEnv map[string]string) (*Manager, config.AccountConfig) {
	t.Helper()
	reg, _ := descriptors.LoadRegistry(dataDir)
	mgr := NewManager(dataDir, reg, nil, config.ToolActivityDrop)
	t.Cleanup(mgr.Close)

	env := map[string]string{
		"APX_TEST_RESUME_HELPER": "1",
		"APX_TEST_RESUME_CAP":    capMode,
	}
	for k, v := range extraEnv {
		env[k] = v
	}
	return mgr, config.AccountConfig{
		ID:             "acct",
		Name:           "acct",
		Kind:           config.KindACP,
		Backend:        "custom-acp",
		Enabled:        true,
		PermissionMode: config.PermAutoApprove,
		CustomCommand:  []string{os.Args[0], "-test.run=TestHelperResumeACPProcess"},
		CustomEnv:      env,
	}
}

// resumeTurn runs one turn and returns the reply text and the agent session
// the turn left for a later resume, nil when it left none.
func resumeTurn(t *testing.T, mgr *Manager, acct config.AccountConfig, req backend.ChatRequest) (string, *backend.AgentSession) {
	t.Helper()
	var reply strings.Builder
	var ref *backend.AgentSession
	req.OnSession = func(as backend.AgentSession) { ref = &as }
	if err := mgr.Stream(context.Background(), acct, req, func(ch backend.StreamChunk) error {
		reply.WriteString(ch.Delta)
		return nil
	}); err != nil {
		t.Fatalf("turn failed: %v", err)
	}
	return reply.String(), ref
}

// cancelTurn starts a turn and cancels it once the agent has begun to answer.
func cancelTurn(t *testing.T, mgr *Manager, acct config.AccountConfig, req backend.ChatRequest) *backend.AgentSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var ref *backend.AgentSession
	req.OnSession = func(as backend.AgentSession) { ref = &as }
	err := mgr.Stream(ctx, acct, req, func(ch backend.StreamChunk) error {
		if strings.Contains(ch.Delta, "WORKING") {
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled turn err = %v, want context.Canceled", err)
	}
	return ref
}

func users(texts ...string) []backend.Message {
	var msgs []backend.Message
	for i, text := range texts {
		if i > 0 {
			msgs = append(msgs, backend.Message{Role: "assistant", Content: "ok"})
		}
		msgs = append(msgs, backend.Message{Role: "user", Content: text})
	}
	return msgs
}

func wantSameSession(t *testing.T, reply, sid, prompt string) {
	t.Helper()
	if !strings.Contains(reply, "sid="+sid+" ") {
		t.Fatalf("turn did not run in session %s: %q", sid, reply)
	}
	if !strings.HasSuffix(reply, "prompt="+prompt) {
		t.Fatalf("turn got more than the new message %q: %q", prompt, reply)
	}
}

func wantPastedHistory(t *testing.T, reply, notSID string) {
	t.Helper()
	if strings.Contains(reply, "sid="+notSID+" ") || strings.Contains(reply, "via=session/") {
		t.Fatalf("turn reused or resumed a session it should not have: %q", reply)
	}
	if !strings.Contains(reply, "[User]\nfirst") {
		t.Fatalf("turn did not get the history as text: %q", reply)
	}
}

func TestCancelledTurnKeepsSession(t *testing.T) {
	mgr, acct := newResumeManager(t, t.TempDir(), "none", nil)
	req := backend.ChatRequest{SessionKey: t.Name(), Cwd: t.TempDir()}

	req.Messages = users("first")
	_, first := resumeTurn(t, mgr, acct, req)

	req.Messages = users("first", "WAIT_CANCEL")
	afterCancel := cancelTurn(t, mgr, acct, req)
	if afterCancel == nil || afterCancel.SessionID != first.SessionID {
		t.Fatalf("session reported after the cancel = %+v, want %s", afterCancel, first.SessionID)
	}
	if afterCancel.History == first.History {
		t.Fatal("the cancelled turn is not in the stored history sum")
	}

	req.Messages = append(users("first", "WAIT_CANCEL"), backend.Message{Role: "user", Content: "third"})
	reply, _ := resumeTurn(t, mgr, acct, req)
	wantSameSession(t, reply, first.SessionID, "third")
}

func TestCancelNotConfirmedDropsSession(t *testing.T) {
	mgr, acct := newResumeManager(t, t.TempDir(), "none", nil)
	req := backend.ChatRequest{SessionKey: t.Name(), Cwd: t.TempDir()}

	req.Messages = users("first")
	_, first := resumeTurn(t, mgr, acct, req)

	// The agent ends the turn as "end_turn", not "cancelled".
	req.Messages = users("first", "WAIT_END")
	if ref := cancelTurn(t, mgr, acct, req); ref != nil {
		t.Fatalf("a turn the agent did not report as cancelled left session %+v", ref)
	}

	req.Messages = append(users("first", "WAIT_END"), backend.Message{Role: "user", Content: "third"})
	reply, _ := resumeTurn(t, mgr, acct, req)
	wantPastedHistory(t, reply, first.SessionID)
}

func TestFailedTurnDropsSession(t *testing.T) {
	mgr, acct := newResumeManager(t, t.TempDir(), "none", nil)
	req := backend.ChatRequest{SessionKey: t.Name(), Cwd: t.TempDir()}

	req.Messages = users("first")
	_, first := resumeTurn(t, mgr, acct, req)

	req.Messages = users("first", "FAIL_TURN")
	reported := false
	req.OnSession = func(backend.AgentSession) { reported = true }
	if err := mgr.Stream(context.Background(), acct, req, func(backend.StreamChunk) error { return nil }); err == nil {
		t.Fatal("turn 2 should fail")
	}
	if reported {
		t.Fatal("a failed turn reported a session to keep")
	}

	req.Messages = users("first", "retry")
	reply, _ := resumeTurn(t, mgr, acct, req)
	wantPastedHistory(t, reply, first.SessionID)
}

// restartWithStoredSession runs one turn, then returns a second manager on the
// same data directory with the session that turn stored.
func restartWithStoredSession(t *testing.T, capMode string, env map[string]string) (*Manager, config.AccountConfig, backend.ChatRequest) {
	t.Helper()
	dir := t.TempDir()
	mgr1, acct := newResumeManager(t, dir, capMode, env)
	req := backend.ChatRequest{SessionKey: t.Name(), Cwd: t.TempDir(), UpstreamModel: "default", Messages: users("first")}
	_, ref := resumeTurn(t, mgr1, acct, req)
	if ref == nil || ref.SessionID == "" {
		t.Fatalf("first turn stored %+v, want its session", ref)
	}
	mgr1.Close()

	mgr2, _ := newResumeManager(t, dir, capMode, env)
	req.ResumeSession = ref
	req.Messages = users("first", "second")
	return mgr2, acct, req
}

func TestRestartResumesStoredSession(t *testing.T) {
	mgr, acct, req := restartWithStoredSession(t, "resume", nil)
	// The host's model and mode apply to a resumed session as to a new one,
	// and a slash command arrives as the whole prompt.
	req.UpstreamModel, req.ACPMode = "model-b", "plan"
	req.Messages = users("first", "/compact")

	reply, ref := resumeTurn(t, mgr, acct, req)
	stored := req.ResumeSession.SessionID
	wantSameSession(t, reply, stored, "/compact")
	if !strings.Contains(reply, "via=session/resume model=model-b mode=plan ") {
		t.Fatalf("resumed turn = %q, want session/resume with model-b and plan", reply)
	}
	if ref == nil || ref.SessionID != stored || ref.Model != "model-b" {
		t.Fatalf("resumed turn stored %+v, want %s on model-b", ref, stored)
	}
}

func TestRestartLoadsStoredSessionWithoutReplay(t *testing.T) {
	mgr, acct, req := restartWithStoredSession(t, "load", map[string]string{"APX_TEST_REPLAY_ON_LOAD": "1"})

	var reply strings.Builder
	var raw []string
	var usage []*backend.Usage
	if err := mgr.Stream(context.Background(), acct, req, func(ch backend.StreamChunk) error {
		reply.WriteString(ch.Delta)
		if len(ch.RawACPUpdate) > 0 {
			raw = append(raw, string(ch.RawACPUpdate))
		}
		if ch.Usage != nil {
			usage = append(usage, ch.Usage)
		}
		return nil
	}); err != nil {
		t.Fatalf("turn failed: %v", err)
	}
	wantSameSession(t, reply.String(), req.ResumeSession.SessionID, "second")
	if !strings.Contains(reply.String(), "via=session/load ") {
		t.Fatalf("turn = %q, want session/load", reply.String())
	}
	if strings.Contains(reply.String(), "REPLAYED") {
		t.Fatalf("replayed text reached the caller: %q", reply.String())
	}
	if len(raw) != 0 {
		t.Fatalf("replayed tool or usage updates reached the caller: %v", raw)
	}
	if len(usage) != 1 || usage[0].PromptTokens != 10 || usage[0].CompletionTokens != 5 {
		t.Fatalf("usage = %+v, want the new turn's only", usage)
	}
}

func TestRestartWithoutCapabilityPastesHistory(t *testing.T) {
	mgr, acct, req := restartWithStoredSession(t, "none", nil)
	reply, _ := resumeTurn(t, mgr, acct, req)
	wantPastedHistory(t, reply, req.ResumeSession.SessionID)
}

func TestResumeFailureFallsBackToPastedHistory(t *testing.T) {
	failFile := filepath.Join(t.TempDir(), "fail")
	mgr, acct, req := restartWithStoredSession(t, "resume", map[string]string{"APX_TEST_RESUME_FAIL_FILE": failFile})
	if err := os.WriteFile(failFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	reply, ref := resumeTurn(t, mgr, acct, req)
	wantPastedHistory(t, reply, req.ResumeSession.SessionID)
	if ref == nil || ref.SessionID == req.ResumeSession.SessionID {
		t.Fatalf("fallback turn stored %+v, want its new session", ref)
	}

	// Without the failure the same request resumes, so the fallback above was
	// caused by the failed call.
	if err := os.Remove(failFile); err != nil {
		t.Fatal(err)
	}
	req.SessionKey += "-ok"
	reply, _ = resumeTurn(t, mgr, acct, req)
	wantSameSession(t, reply, req.ResumeSession.SessionID, "second")
}

func TestStoredSessionNotResumed(t *testing.T) {
	cases := map[string]func(ref *backend.AgentSession, req *backend.ChatRequest){
		"other account": func(ref *backend.AgentSession, _ *backend.ChatRequest) { ref.AccountID = "other" },
		"history mismatch": func(_ *backend.AgentSession, req *backend.ChatRequest) {
			req.Messages = append(users("first", "a turn the session never saw"), backend.Message{Role: "user", Content: "second"})
		},
		"older than the age limit": func(ref *backend.AgentSession, _ *backend.ChatRequest) {
			ref.UpdatedAt = time.Now().Add(-backend.MaxAgentSessionAge - time.Hour)
		},
		"agent started another way": func(ref *backend.AgentSession, _ *backend.ChatRequest) { ref.Launch = "other" },
		"other folder":              func(ref *backend.AgentSession, _ *backend.ChatRequest) { ref.Cwd = "/elsewhere" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			mgr, acct, req := restartWithStoredSession(t, "resume", nil)
			ref := *req.ResumeSession
			req.ResumeSession = &ref
			change(&ref, &req)
			reply, _ := resumeTurn(t, mgr, acct, req)
			wantPastedHistory(t, reply, req.ResumeSession.SessionID)
		})
	}
}

// A resume reply may leave out the model state. apx then has no way to switch
// the model, so the session is used only for the model it last ran.
func TestResumeWithoutModelStateKeepsModel(t *testing.T) {
	env := map[string]string{"APX_TEST_RESUME_BARE": "1"}

	mgr, acct, req := restartWithStoredSession(t, "resume", env)
	reply, _ := resumeTurn(t, mgr, acct, req)
	wantSameSession(t, reply, req.ResumeSession.SessionID, "second")

	mgr, acct, req = restartWithStoredSession(t, "resume", env)
	req.UpstreamModel = "model-b"
	reply, _ = resumeTurn(t, mgr, acct, req)
	wantPastedHistory(t, reply, req.ResumeSession.SessionID)
	if !strings.Contains(reply, "model=model-b ") {
		t.Fatalf("fallback turn = %q, want the host's model-b", reply)
	}
}

func TestLaunchSum(t *testing.T) {
	base := launchSum([]string{"agent", "--acp"}, []string{"B=2", "A=1"}, false, "")
	if base != launchSum([]string{"agent", "--acp"}, []string{"A=1", "B=2"}, false, "") {
		t.Fatal("the order of the environment changed the sum")
	}
	for name, other := range map[string]string{
		"command":     launchSum([]string{"agent", "--other"}, []string{"A=1", "B=2"}, false, ""),
		"environment": launchSum([]string{"agent", "--acp"}, []string{"A=1", "B=3"}, false, ""),
		"host tools":  launchSum([]string{"agent", "--acp"}, []string{"A=1", "B=2"}, true, ""),
		"sandbox":     launchSum([]string{"agent", "--acp"}, []string{"A=1", "B=2"}, false, "strict"),
	} {
		if other == base {
			t.Fatalf("a different %s gave the same sum", name)
		}
	}
}
