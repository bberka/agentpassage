package acpbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/hostmcp"
	"github.com/bberka/agentpassage/internal/sharing"
	"github.com/bberka/agentpassage/internal/skills"
)

type promptBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	Data     string `json:"data"`
	MimeType string `json:"mimeType"`
	URI      string `json:"uri"`
	Name     string `json:"name"`
	Resource *struct {
		URI      string `json:"uri"`
		Text     string `json:"text"`
		Blob     string `json:"blob"`
		MimeType string `json:"mimeType"`
	} `json:"resource,omitempty"`
}

func parsePromptBlocks(blocks []promptBlock) (string, []backend.Attachment) {
	var promptSB strings.Builder
	var atts []backend.Attachment
	for _, blk := range blocks {
		switch {
		case (blk.Type == "image" || blk.Type == "audio") && blk.Data != "":
			atts = append(atts, backend.Attachment{Kind: blk.Type, Data: blk.Data, MimeType: blk.MimeType, URI: blk.URI})
		case blk.Type == "resource" && blk.Resource != nil && (blk.Resource.Text != "" || blk.Resource.Blob != ""):
			r := blk.Resource
			a := backend.Attachment{Kind: backend.AttachFile, Text: r.Text, Data: r.Blob, MimeType: r.MimeType, URI: r.URI, Name: path.Base(r.URI)}
			if strings.HasPrefix(r.MimeType, "image/") && r.Blob != "" {
				a.Kind = backend.AttachImage
			}
			atts = append(atts, a)
		case blk.Type == "resource_link" && blk.URI != "":
			atts = append(atts, backend.Attachment{Kind: backend.AttachLink, URI: blk.URI, Name: blk.Name, MimeType: blk.MimeType})
		case blk.Text != "":
			if promptSB.Len() > 0 {
				promptSB.WriteString("\n")
			}
			promptSB.WriteString(blk.Text)
		}
	}
	return promptSB.String(), atts
}

type promptTurnSpec struct {
	bs              *bridgeSession
	msgID           json.RawMessage
	userText        string
	userAtts        []backend.Attachment
	isCompact       bool
	compactFocus    string
	histSnap        []backend.Message
	reqModel        string
	reqEffort       string
	reqCwd          string
	reqMCP          []any
	permMode        string
	upstreamACPMode string
	permHandler     func(context.Context, backend.PermissionRequest) backend.PermissionDecision
	onCommands      func(json.RawMessage)
	previousTurn    chan struct{}
	prepared        chan struct{}
	turnDone        chan struct{}
}

func truncateTitle(text string, maxRunes int) string {
	t := strings.TrimSpace(strings.SplitN(text, "\n", 2)[0])
	r := []rune(t)
	if len(r) > maxRunes {
		return string(r[:maxRunes]) + "..."
	}
	return t
}

func parseCompactCommand(text string) (focus string, ok bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "/compact" {
		return "", true
	}
	if strings.HasPrefix(trimmed, "/compact ") {
		return strings.TrimSpace(trimmed[len("/compact"):]), true
	}
	return "", false
}

func (b *bridgeServer) handlePrompt(msg rpcMsg) {
	var p struct {
		SessionID string        `json:"sessionId"`
		Prompt    []promptBlock `json:"prompt"`
	}
	_ = json.Unmarshal(msg.Params, &p)

	b.sessMu.Lock()
	bs, ok := b.sess[p.SessionID]
	b.sessMu.Unlock()
	if !ok {
		b.replyErr(msg.ID, -32602, "unknown sessionId: "+p.SessionID)
		return
	}

	userText, atts := parsePromptBlocks(p.Prompt)
	if note := skills.Instructions(userText, b.gw.UserSkills(bs.cwd)); note != "" {
		userText += "\n\n" + note
	}

	compactFocus, isCompact := parseCompactCommand(userText)
	if len(atts) > 0 {
		isCompact = false
		compactFocus = ""
	}

	b.sessMu.Lock()
	if bs.model == "" {
		b.sessMu.Unlock()
		b.replyErr(msg.ID, -32602, "no model configured in apx; add an account first")
		return
	}
	if !isCompact {
		bs.history = append(bs.history, backend.Message{Role: "user", Content: userText, Attachments: atts})
		if bs.title == "" && userText != "" {
			bs.title = truncateTitle(userText, 64)
		}
		bs.updatedAt = time.Now()
	}
	histSnap := append([]backend.Message(nil), bs.history...)
	reqModel := bs.model
	reqEffort := bs.effort
	reqMode := bs.mode
	reqHostMode := bs.hostMode
	reqCwd := bs.cwd
	reqMCP := bs.mcpServers
	prepared := bs.prepared
	b.sessMu.Unlock()

	onCommands := b.commandReceiver(bs, b.notify)
	msgID := append(json.RawMessage(nil), msg.ID...)
	promptCtx, promptCancel := context.WithCancel(b.ctx)

	bs.promptMu.Lock()
	if bs.cancel != nil {
		bs.cancel()
	}
	previousTurn := bs.turnDone
	turnDone := make(chan struct{})
	bs.turnDone = turnDone
	bs.cancel = promptCancel
	bs.promptMu.Unlock()

	if !isCompact {
		// Persist the prompt after cancelling any interrupted turn (so cancel
		// isn't stalled behind disk I/O) and before starting the new turn so a
		// hard host crash mid-turn does not drop the in-flight user message.
		b.saveSession(bs)
	}

	permMode, upstreamACPMode := b.resolvePromptPermissions(reqMode, reqHostMode)
	permHandler := b.buildPermissionHandler(bs.id, permMode)

	spec := promptTurnSpec{
		bs:              bs,
		msgID:           msgID,
		userText:        userText,
		userAtts:        atts,
		isCompact:       isCompact,
		compactFocus:    compactFocus,
		histSnap:        histSnap,
		reqModel:        reqModel,
		reqEffort:       reqEffort,
		reqCwd:          reqCwd,
		reqMCP:          reqMCP,
		permMode:        permMode,
		upstreamACPMode: upstreamACPMode,
		permHandler:     permHandler,
		onCommands:      onCommands,
		previousTurn:    previousTurn,
		prepared:        prepared,
		turnDone:        turnDone,
	}

	b.promptWG.Add(1)
	go func() {
		defer b.promptWG.Done()
		defer func() {
			promptCancel()
			bs.promptMu.Lock()
			if bs.turnDone == turnDone {
				bs.cancel = nil // a newer turn's cancel stays
			}
			bs.promptMu.Unlock()
			close(turnDone)
		}()
		b.runPromptTurn(promptCtx, spec)
	}()
}

func (b *bridgeServer) handleCancel(msg rpcMsg) {
	var p struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(msg.Params, &p)
	b.sessMu.Lock()
	bs, ok := b.sess[p.SessionID]
	b.sessMu.Unlock()
	if ok {
		bs.promptMu.Lock()
		if bs.cancel != nil {
			bs.cancel()
		}
		bs.promptMu.Unlock()
	}
}

// resolvePromptPermissions determines the permission mode and upstream ACP mode
// for a prompt turn. Only override the account's configured permission_mode when
// the host explicitly set a mode (or when [acp] expose_modes is on). Otherwise
// let each account's permission_mode (default: auto-approve) decide, while still
// supplying permHandler in case an account is set to "ask".
func (s *Server) resolvePromptPermissions(reqMode string, reqHostMode bool) (permMode, upstreamACPMode string) {
	if !reqHostMode && !s.exposeModes() {
		return "", ""
	}
	permMode = bridgeModeToPermission(reqMode)
	upstreamACPMode = normalizeBridgeMode(reqMode)
	if upstreamACPMode == "default" {
		permMode = config.PermAsk
	}
	return permMode, upstreamACPMode
}

func (b *bridgeServer) buildPermissionHandler(sessionID, permMode string) func(context.Context, backend.PermissionRequest) backend.PermissionDecision {
	if permMode == config.PermAutoApprove || permMode == config.PermDeny {
		return nil
	}
	return func(pCtx context.Context, req backend.PermissionRequest) backend.PermissionDecision {
		opts := make([]map[string]string, 0, len(req.Options))
		for _, o := range req.Options {
			opts = append(opts, map[string]string{
				"optionId": o.ID,
				"name":     o.Name,
				"kind":     o.Kind,
			})
		}
		toolCall := make(map[string]any)
		if len(req.RawToolCall) > 0 {
			_ = json.Unmarshal(req.RawToolCall, &toolCall)
		}
		if id, _ := toolCall["toolCallId"].(string); id == "" {
			if req.ToolCallID != "" {
				toolCall["toolCallId"] = req.ToolCallID
			} else if req.ID != "" {
				toolCall["toolCallId"] = "apx-call-" + req.ID
			} else {
				toolCall["toolCallId"] = fmt.Sprintf("apx-call-%d", b.nextCallID.Add(1))
			}
		}
		if _, ok := toolCall["title"]; !ok && req.Title != "" {
			toolCall["title"] = req.Title
		}
		if _, ok := toolCall["kind"]; !ok && req.Kind != "" {
			toolCall["kind"] = req.Kind
		}
		if _, ok := toolCall["rawInput"]; !ok && req.Arguments != "" && json.Valid([]byte(req.Arguments)) {
			toolCall["rawInput"] = json.RawMessage(req.Arguments)
		}
		resRaw, err := b.callHost(pCtx, "session/request_permission", map[string]any{
			"sessionId": sessionID,
			"toolCall":  toolCall,
			"options":   opts,
		})
		if err != nil {
			if logs := b.gw.Logs(); logs != nil {
				logs.Warn("acp", fmt.Sprintf("host session/request_permission error (session=%s toolCallId=%v): %v", sessionID, toolCall["toolCallId"], err))
			}
			return backend.PermissionDecision{Approved: false}
		}
		var out struct {
			Outcome struct {
				Outcome  string `json:"outcome"`
				OptionID string `json:"optionId"`
			} `json:"outcome"`
		}
		if json.Unmarshal(resRaw, &out) == nil && out.Outcome.Outcome == "selected" {
			return backend.PermissionDecision{
				Approved: optionSelectionApproved(out.Outcome.OptionID, req.Options),
				OptionID: out.Outcome.OptionID,
			}
		}
		if logs := b.gw.Logs(); logs != nil {
			logs.Warn("acp", fmt.Sprintf("host session/request_permission not selected (session=%s toolCallId=%v resp=%s)", sessionID, toolCall["toolCallId"], string(resRaw)))
		}
		return backend.PermissionDecision{Approved: false}
	}
}

func optionSelectionApproved(optionID string, opts []backend.PermissionOption) bool {
	for _, o := range opts {
		if o.ID == optionID {
			kind := strings.ToLower(strings.TrimSpace(o.Kind))
			return kind != "reject_once" && kind != "reject_always"
		}
	}
	return !strings.HasPrefix(strings.ToLower(strings.TrimSpace(optionID)), "reject")
}

func (b *bridgeServer) runPromptTurn(promptCtx context.Context, spec promptTurnSpec) {
	bs := spec.bs

	// The turn this one interrupted keeps its agent session only once
	// the agent has ended it, so wait for that before asking for it.
	for _, ready := range []chan struct{}{spec.previousTurn, spec.prepared} {
		if ready != nil {
			select {
			case <-ready:
			case <-promptCtx.Done():
			}
		}
	}
	if promptCtx.Err() != nil {
		// Cancelled before it started. The agent never saw this turn,
		// so it starts no stream and leaves the stored agent session
		// to the turn it interrupted. It ends only after that turn,
		// because the next turn waits for this one alone. The user
		// message stays in the history, so the next turn's history
		// check refuses a session that missed it.
		if spec.previousTurn != nil {
			<-spec.previousTurn
		}
		b.saveSession(bs)
		b.replyOK(spec.msgID, map[string]any{"stopReason": "cancelled"})
		return
	}

	if spec.isCompact {
		if !b.hasNativeCommand(bs, "compact") {
			b.runSyntheticCompact(promptCtx, spec)
			return
		}
		b.sessMu.Lock()
		bs.history = append(bs.history, backend.Message{Role: "user", Content: spec.userText, Attachments: spec.userAtts})
		spec.histSnap = append([]backend.Message(nil), bs.history...)
		b.sessMu.Unlock()
	}

	b.sessMu.Lock()
	resume := bs.agentSession
	b.sessMu.Unlock()

	var replySB strings.Builder
	emitText := func(text string) {
		if text == "" {
			return
		}
		replySB.WriteString(text)
		b.notify("session/update", map[string]any{
			"sessionId": bs.id,
			"update": map[string]any{
				"sessionUpdate": "agent_message_chunk",
				"content": map[string]any{
					"type": "text",
					"text": text,
				},
			},
		})
	}
	emitThought := func(text string) {
		b.notify("session/update", map[string]any{
			"sessionId": bs.id,
			"update": map[string]any{
				"sessionUpdate": "agent_thought_chunk",
				"content": map[string]any{
					"type": "text",
					"text": text,
				},
			},
		})
	}

	var kept *backend.AgentSession // the agent session this turn left usable
	var err error
	var turnMsgs []backend.Message
	stopReason := "end_turn"

	acpStreamCB := func(ch backend.StreamChunk) error {
		if len(ch.RawACPUpdate) > 0 {
			b.notify("session/update", map[string]any{
				"sessionId": bs.id,
				"update":    ch.RawACPUpdate,
			})
			return nil
		}
		if ch.Reasoning != "" {
			emitThought(ch.Reasoning)
		}
		if ch.Delta != "" {
			emitText(ch.Delta)
		}
		return nil
	}

	onSession := func(as backend.AgentSession) {
		b.sessMu.Lock()
		kept = &as
		b.sessMu.Unlock()
	}

	if b.apiKeyOnly(spec.reqModel) {
		if harnessAcct, harnessModel, ok := b.resolveAPIKeyHarness(spec.reqModel, spec.permMode); ok {
			err = b.gw.ACP().Stream(promptCtx, harnessAcct, backend.ChatRequest{
				Model:                  spec.reqModel,
				UpstreamModel:          harnessModel,
				ReasoningEffort:        spec.reqEffort,
				PermissionMode:         spec.permMode,
				HostDecidesPermissions: spec.permMode == "",
				ACPMode:                spec.upstreamACPMode,
				PermissionHandler:      spec.permHandler,
				MCPServers:             spec.reqMCP,
				HostTools:              b.hostTools(),
				OnCommands:             spec.onCommands,
				ResumeSession:          resume,
				OnSession:              onSession,
				Messages:               spec.histSnap,
				Stream:                 true,
				SessionKey:             bs.id,
				Conversation:           bs.id,
				Cwd:                    spec.reqCwd,
			}, acpStreamCB)
		} else {
			turnMsgs, stopReason, err = b.runAPIKeyToolLoop(promptCtx, spec, emitText, emitThought)
		}
	} else {
		_, err = b.gw.StreamDirect(promptCtx, backend.ChatRequest{
			Model:                  spec.reqModel,
			ReasoningEffort:        spec.reqEffort,
			PermissionMode:         spec.permMode,
			HostDecidesPermissions: spec.permMode == "",
			ACPMode:                spec.upstreamACPMode,
			PermissionHandler:      spec.permHandler,
			MCPServers:             spec.reqMCP,
			HostTools:              b.hostTools(),
			OnCommands:             spec.onCommands,
			ResumeSession:          resume,
			OnSession:              onSession,
			Messages:               spec.histSnap,
			Stream:                 true,
			SessionKey:             bs.id,
			Conversation:           bs.id,
			Cwd:                    spec.reqCwd,
		}, acpStreamCB)
	}

	// A turn that left no usable agent session ends the stored one too:
	// it failed, another kind of account answered, or the agent did
	// not confirm a cancel.
	b.sessMu.Lock()
	bs.agentSession = kept
	b.sessMu.Unlock()

	if err != nil {
		// Preserve any completed tool rounds from the API-key loop (dropping
		// unanswered tool calls) so cancel/failure doesn't discard finished work.
		if len(turnMsgs) > 0 {
			if completed := fromPersistedHistory(toPersistedHistory(turnMsgs)); len(completed) > 0 {
				b.sessMu.Lock()
				bs.history = append(bs.history, completed...)
				bs.updatedAt = time.Now()
				b.sessMu.Unlock()
			}
		}
		// Saved now, so a restart does not resume a session that is
		// missing this turn or holds half of it.
		b.saveSession(bs)
		if errors.Is(err, context.Canceled) || errors.Is(promptCtx.Err(), context.Canceled) {
			b.replyOK(spec.msgID, map[string]any{"stopReason": "cancelled"})
			return
		}
		if errors.Is(err, errToolMarkup) {
			b.replyErr(spec.msgID, -32000, toolMarkupMessage)
			return
		}
		b.replyErr(spec.msgID, -32000, err.Error())
		return
	}

	b.sessMu.Lock()
	if len(turnMsgs) > 0 {
		bs.history = append(bs.history, turnMsgs...)
	} else {
		bs.history = append(bs.history, backend.Message{Role: "assistant", Content: replySB.String()})
	}
	if !spec.isCompact && bs.title == "" && spec.userText != "" {
		bs.title = truncateTitle(spec.userText, 64)
	}
	bs.updatedAt = time.Now()
	b.sessMu.Unlock()
	if stopReason == "max_turn_requests" {
		if logs := b.gw.Logs(); logs != nil {
			logs.Warn("acp", fmt.Sprintf("session %s stopped at max_turn_requests (%d tool rounds)", bs.id, maxToolRounds))
		}
	}
	b.saveSession(bs)
	b.replyOK(spec.msgID, map[string]any{"stopReason": stopReason})
}

const syntheticCompactPrompt = "Summarize the conversation so far so a fresh session can continue seamlessly. " +
	"Include the user's goal, key decisions, files read or modified, commands or tests run, " +
	"current state, and any pending work. Be concise and factual. Do not call any tools."

func (b *bridgeServer) runSyntheticCompact(promptCtx context.Context, spec promptTurnSpec) {
	bs := spec.bs
	emitText := func(text string) {
		if text == "" {
			return
		}
		b.notify("session/update", map[string]any{
			"sessionId": bs.id,
			"update": map[string]any{
				"sessionUpdate": "agent_message_chunk",
				"content": map[string]any{
					"type": "text",
					"text": text,
				},
			},
		})
	}

	if len(spec.histSnap) == 0 {
		emitText("Nothing to compact yet.")
		b.replyOK(spec.msgID, map[string]any{"stopReason": "end_turn"})
		return
	}

	prompt := syntheticCompactPrompt
	if spec.compactFocus != "" {
		prompt += "\n\nFocus especially on: " + spec.compactFocus
	}

	b.sessMu.Lock()
	resume := bs.agentSession
	// Snapshot history after waiting for spec.previousTurn (in runPromptTurn)
	// so a previous turn's reply is included in the compacted summary.
	histSnap := append([]backend.Message(nil), bs.history...)
	b.sessMu.Unlock()

	msgs := make([]backend.Message, 0, len(histSnap)+1)
	msgs = append(msgs, histSnap...)
	msgs = append(msgs, backend.Message{Role: "user", Content: prompt})

	var summarySB strings.Builder
	cb := func(ch backend.StreamChunk) error {
		if ch.Delta != "" {
			summarySB.WriteString(ch.Delta)
		}
		return nil
	}

	var err error
	if b.apiKeyOnly(spec.reqModel) {
		if harnessAcct, harnessModel, ok := b.resolveAPIKeyHarness(spec.reqModel, spec.permMode); ok {
			err = b.gw.ACP().Stream(promptCtx, harnessAcct, backend.ChatRequest{
				Model:                  spec.reqModel,
				UpstreamModel:          harnessModel,
				ReasoningEffort:        spec.reqEffort,
				PermissionMode:         spec.permMode,
				HostDecidesPermissions: spec.permMode == "",
				ACPMode:                spec.upstreamACPMode,
				PermissionHandler:      spec.permHandler,
				MCPServers:             spec.reqMCP,
				HostTools:              b.hostTools(),
				OnCommands:             spec.onCommands,
				ResumeSession:          resume,
				Messages:               msgs,
				Stream:                 true,
				SessionKey:             bs.id,
				Conversation:           bs.id,
				Cwd:                    spec.reqCwd,
			}, cb)
		} else {
			_, err = b.gw.StreamDirect(promptCtx, backend.ChatRequest{
				Model:           spec.reqModel,
				ReasoningEffort: spec.reqEffort,
				Messages:        msgs,
				Stream:          true,
				SessionKey:      bs.id,
				Conversation:    bs.id,
				Cwd:             spec.reqCwd,
			}, cb)
		}
	} else {
		_, err = b.gw.StreamDirect(promptCtx, backend.ChatRequest{
			Model:                  spec.reqModel,
			ReasoningEffort:        spec.reqEffort,
			PermissionMode:         spec.permMode,
			HostDecidesPermissions: spec.permMode == "",
			ACPMode:                spec.upstreamACPMode,
			PermissionHandler:      spec.permHandler,
			MCPServers:             spec.reqMCP,
			HostTools:              b.hostTools(),
			OnCommands:             spec.onCommands,
			ResumeSession:          resume,
			Messages:               msgs,
			Stream:                 true,
			SessionKey:             bs.id,
			Conversation:           bs.id,
			Cwd:                    spec.reqCwd,
		}, cb)
	}

	if err != nil {
		b.sessMu.Lock()
		bs.agentSession = nil
		b.sessMu.Unlock()
		b.gw.DropAgentSession(bs.id)
		b.saveSession(bs)
		if errors.Is(err, context.Canceled) || errors.Is(promptCtx.Err(), context.Canceled) {
			b.replyOK(spec.msgID, map[string]any{"stopReason": "cancelled"})
			return
		}
		b.replyErr(spec.msgID, -32000, "compact failed: "+err.Error())
		return
	}

	summary := strings.TrimSpace(summarySB.String())
	if summary == "" {
		b.sessMu.Lock()
		bs.agentSession = nil
		b.sessMu.Unlock()
		b.gw.DropAgentSession(bs.id)
		b.saveSession(bs)
		b.replyErr(spec.msgID, -32000, "compact returned an empty summary")
		return
	}

	b.sessMu.Lock()
	bs.history = []backend.Message{
		{Role: "user", Content: "[Compacted conversation context from earlier in this thread]\n\n" + summary},
		{Role: "assistant", Content: "Understood. I have the compacted context and am ready to continue."},
	}
	bs.agentSession = nil
	bs.updatedAt = time.Now()
	b.sessMu.Unlock()

	b.gw.DropAgentSession(bs.id)
	b.saveSession(bs)

	emitText("Context compacted.\n\n" + summary)
	b.replyOK(spec.msgID, map[string]any{"stopReason": "end_turn"})
}

func (b *bridgeServer) runAPIKeyToolLoop(
	promptCtx context.Context,
	spec promptTurnSpec,
	emitText func(string),
	emitThought func(string),
) ([]backend.Message, string, error) {
	bs := spec.bs
	b.sessMu.Lock()
	if bs.allowAlways == nil {
		bs.allowAlways = make(map[string]bool)
	}
	allowAlways := bs.allowAlways
	b.sessMu.Unlock()

	rt := newToolRuntimeForSession(
		b.ctx, bs, bs.id, spec.reqCwd, b.gw.DataDir(), b.caps, b.callHost, b.notify,
		b.apiKeyPermMode(spec.reqModel, spec.permMode), spec.upstreamACPMode, spec.permHandler, allowAlways,
		b.apiKeyMCPServers(spec.reqMCP, spec.reqCwd),
	)
	defer rt.close()

	workMsgs := withWorkspaceBootstrap(spec.reqCwd, b.gw.UserSkills(spec.reqCwd), append([]backend.Message(nil), spec.histSnap...))
	tools := rt.tools()
	var turnMsgs []backend.Message
	var err error
	stopReason := "end_turn"
	hitToolLimit := true

	for range maxToolRounds {
		var roundSB strings.Builder
		var acc toolCallAcc
		gate := newMarkupGate(true)
		_, err = b.gw.StreamDirect(promptCtx, backend.ChatRequest{
			Model:           spec.reqModel,
			ReasoningEffort: spec.reqEffort,
			Messages:        workMsgs,
			Stream:          true,
			SessionKey:      bs.id,
			Conversation:    bs.id,
			Cwd:             spec.reqCwd,
			Tools:           tools,
			ToolChoice:      backend.ToolChoice{Mode: backend.ToolChoiceAuto},
		}, func(ch backend.StreamChunk) error {
			if ch.Reasoning != "" {
				emitThought(ch.Reasoning)
			}
			if len(ch.ToolCalls) > 0 {
				acc.push(ch.ToolCalls)
			}
			if ch.Delta != "" {
				emit, bad := gate.push(ch.Delta)
				roundSB.WriteString(emit)
				emitText(emit)
				if bad {
					return errToolMarkup
				}
			}
			return nil
		})
		if err != nil {
			hitToolLimit = false
			break
		}
		calls := acc.finish()
		if len(calls) == 0 {
			tail, bad := gate.finish()
			if bad {
				err = errToolMarkup
			} else {
				roundSB.WriteString(tail)
				emitText(tail)
				if roundSB.Len() > 0 {
					turnMsgs = append(turnMsgs, backend.Message{
						Role:    "assistant",
						Content: roundSB.String(),
					})
				}
			}
			hitToolLimit = false
			break
		}
		// Ignore any trailing held text before tool calls, or flush if safe.
		if tail, bad := gate.finish(); !bad && tail != "" {
			roundSB.WriteString(tail)
			emitText(tail)
		}
		asstMsg := backend.Message{
			Role:      "assistant",
			Content:   roundSB.String(),
			ToolCalls: calls,
		}
		workMsgs = append(workMsgs, asstMsg)
		turnMsgs = append(turnMsgs, asstMsg)
		for _, tc := range calls {
			if promptCtx.Err() != nil {
				err = promptCtx.Err()
				break
			}
			res := rt.execute(promptCtx, tc)
			toolMsg := backend.Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Content:    res,
			}
			workMsgs = append(workMsgs, toolMsg)
			turnMsgs = append(turnMsgs, toolMsg)
		}
		if err != nil {
			hitToolLimit = false
			break
		}
	}

	if err == nil && hitToolLimit {
		stopReason = "max_turn_requests"
		var wrapSB strings.Builder
		gate := newMarkupGate(true)
		wrapMsgs := append(append([]backend.Message(nil), workMsgs...), backend.Message{
			Role:    "user",
			Content: "Tool call limit reached for this turn. Summarize what you found and what remains without calling more tools.",
		})
		_, err = b.gw.StreamDirect(promptCtx, backend.ChatRequest{
			Model:           spec.reqModel,
			ReasoningEffort: spec.reqEffort,
			Messages:        wrapMsgs,
			Stream:          true,
			SessionKey:      bs.id,
			Conversation:    bs.id,
			Cwd:             spec.reqCwd,
			Tools:           tools,
			ToolChoice:      backend.ToolChoice{Mode: backend.ToolChoiceNone},
		}, func(ch backend.StreamChunk) error {
			if ch.Reasoning != "" {
				emitThought(ch.Reasoning)
			}
			if ch.Delta != "" {
				emit, bad := gate.push(ch.Delta)
				wrapSB.WriteString(emit)
				emitText(emit)
				if bad {
					return errToolMarkup
				}
			}
			return nil
		})
		if err == nil {
			tail, bad := gate.finish()
			if bad {
				err = errToolMarkup
			} else {
				wrapSB.WriteString(tail)
				emitText(tail)
			}
		}
		if err == nil {
			if wrapSB.Len() == 0 {
				const notice = "\n\n[Stopped: reached the tool-call limit for this turn. Send a follow-up to continue.]"
				wrapSB.WriteString(notice)
				emitText(notice)
			}
			turnMsgs = append(turnMsgs, backend.Message{
				Role:    "assistant",
				Content: wrapSB.String(),
			})
		}
	}

	return turnMsgs, stopReason, err
}

// apiKeyOnly reports whether every account that can serve model is an
// API-key account. Agent backends keep their own tools, so their text is
// left unchanged. A mixed pool is left unchanged too.
func (s *Server) apiKeyOnly(model string) bool {
	plan, err := s.gw.Router().Resolve(model)
	if err != nil || plan == nil || len(plan.CandidateIDs) == 0 {
		return false
	}
	cfg := s.gw.Config()
	if cfg == nil {
		return false
	}
	kind := make(map[string]string, len(cfg.Accounts))
	for _, acct := range cfg.Accounts {
		kind[acct.ID] = acct.Kind
	}
	for _, id := range plan.CandidateIDs {
		if kind[id] != config.KindAPIKey && kind[id] != config.KindWebChat {
			return false
		}
	}
	return true
}

func (s *Server) apiKeyPermMode(model, hostPermMode string) string {
	if hostPermMode != "" {
		return hostPermMode
	}
	plan, err := s.gw.Router().Resolve(model)
	if err == nil && plan != nil {
		if cfg := s.gw.Config(); cfg != nil {
			byID := make(map[string]config.AccountConfig, len(cfg.Accounts))
			for _, acct := range cfg.Accounts {
				byID[acct.ID] = acct
			}
			for _, id := range plan.CandidateIDs {
				if acct, ok := byID[id]; ok && acct.PermissionModeExplicit {
					return acct.PermissionMode
				}
			}
		}
	}
	return config.PermAsk
}

func (s *Server) apiKeyMCPServers(sent []any, cwd string) []any {
	if !s.hostTools() || s.gw == nil || s.gw.DataDir() == "" {
		return sent
	}
	choices, err := sharing.Load(s.gw.DataDir())
	if err != nil {
		return sent
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return sent
	}
	// API-key models have no agent config of their own, so they get the
	// approved servers from every host config the user shares, plus `apx mcp`.
	servers, err := hostmcp.Load(home, "", cwd)
	if err != nil {
		return sent
	}
	mcpURL, mcpBearer := s.gw.BuiltInMCPTarget()
	servers = hostmcp.WithBuiltInHTTP(servers, mcpURL, mcpBearer)
	servers = hostmcp.Keep(servers, choices.Allows)
	if len(servers) == 0 {
		return sent
	}
	return hostmcp.Merge(sent, servers, hostmcp.Capabilities{HTTP: true, SSE: true})
}
