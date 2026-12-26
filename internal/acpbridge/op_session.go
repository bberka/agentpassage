package acpbridge

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
)

func (b *bridgeServer) handleSessionNew(msg rpcMsg) {
	var p struct {
		Cwd        string `json:"cwd"`
		MCPServers []any  `json:"mcpServers"`
	}
	_ = json.Unmarshal(msg.Params, &p)

	defaultMode := b.defaultMode()
	configOpts, availModels, defaultModel, defaultEffort := b.buildModelOptions("", "", defaultMode)

	sid := b.newSessionID()
	bs := &bridgeSession{
		id:         sid,
		cwd:        p.Cwd,
		model:      defaultModel,
		effort:     defaultEffort,
		mode:       defaultMode,
		updatedAt:  time.Now(),
		mcpServers: p.MCPServers,
	}
	b.sessMu.Lock()
	b.sess[sid] = bs
	b.sessMu.Unlock()
	b.saveSession(bs)

	b.replyOK(msg.ID, b.sessionReply(sid, defaultModel, configOpts, availModels, defaultMode))
	b.prepare(bs)
	if b.hostTools() {
		b.gw.AnnounceNewTools(p.Cwd)
	}
}

func (b *bridgeServer) handleSessionLoad(msg rpcMsg) {
	var p struct {
		SessionID  string `json:"sessionId"`
		Cwd        string `json:"cwd"`
		MCPServers []any  `json:"mcpServers"`
	}
	_ = json.Unmarshal(msg.Params, &p)
	bs, ok := b.loadOrGetSession(p.SessionID)
	if !ok {
		if logs := b.gw.Logs(); logs != nil {
			logs.Warn("acp", fmt.Sprintf("session/load could not find session %s", p.SessionID))
		}
		b.replyErr(msg.ID, -32602, "session not found: "+p.SessionID)
		return
	}
	b.sessMu.Lock()
	if p.Cwd != "" {
		bs.cwd = p.Cwd
	}
	if len(p.MCPServers) > 0 {
		bs.mcpServers = p.MCPServers
	}
	if !b.exposeModes() && !bs.hostMode {
		// Sessions saved before modes were hidden defaulted to "auto",
		// which would override the account's permission_mode.
		bs.mode = b.defaultMode()
	}
	curModel, curEffort, curMode := bs.model, bs.effort, bs.mode
	hist := append([]backend.Message(nil), bs.history...)
	b.sessMu.Unlock()

	configOpts, availModels, resolvedModel, resolvedEffort := b.buildModelOptions(curModel, curEffort, curMode)
	b.sessMu.Lock()
	bs.model = resolvedModel
	bs.effort = resolvedEffort
	b.sessMu.Unlock()

	b.replayHistory(bs.id, hist)

	b.replyOK(msg.ID, b.sessionReply(bs.id, resolvedModel, configOpts, availModels, normalizeBridgeMode(curMode)))
	b.prepare(bs)
}

// replayHistory replays persisted user and assistant turns as session/update
// chunks per the ACP loadSession specification.
func (b *bridgeServer) replayHistory(sessionID string, hist []backend.Message) {
	for _, m := range hist {
		if m.Content == "" {
			continue
		}
		var updType string
		switch m.Role {
		case "user":
			updType = "user_message_chunk"
		case "assistant":
			updType = "agent_message_chunk"
		default:
			continue
		}
		b.notify("session/update", map[string]any{
			"sessionId": sessionID,
			"update": map[string]any{
				"sessionUpdate": updType,
				"content": map[string]any{
					"type": "text",
					"text": m.Content,
				},
			},
		})
	}
}

func (b *bridgeServer) handleSessionList(msg rpcMsg) {
	list := b.listPersistedSessions()
	b.replyOK(msg.ID, map[string]any{
		"sessions": list,
	})
}

func (b *bridgeServer) handleSessionFork(msg rpcMsg) {
	var p struct {
		SessionID  string `json:"sessionId"`
		Cwd        string `json:"cwd"`
		MCPServers []any  `json:"mcpServers"`
	}
	_ = json.Unmarshal(msg.Params, &p)
	orig, ok := b.loadOrGetSession(p.SessionID)
	if !ok {
		b.replyErr(msg.ID, -32602, "session not found: "+p.SessionID)
		return
	}
	b.sessMu.Lock()
	forkCwd := orig.cwd
	if p.Cwd != "" {
		forkCwd = p.Cwd
	}
	forkMCP := orig.mcpServers
	if len(p.MCPServers) > 0 {
		forkMCP = p.MCPServers
	}
	forkModel, forkEffort, forkMode, forkTitle := orig.model, orig.effort, orig.mode, orig.title
	forkHostMode := orig.hostMode
	if !b.exposeModes() && !forkHostMode {
		forkMode = b.defaultMode()
	}
	forkHist := append([]backend.Message(nil), orig.history...)
	b.sessMu.Unlock()

	newSID := b.newSessionID()
	configOpts, availModels, resolvedModel, resolvedEffort := b.buildModelOptions(forkModel, forkEffort, forkMode)
	forked := &bridgeSession{
		id:         newSID,
		cwd:        forkCwd,
		model:      resolvedModel,
		effort:     resolvedEffort,
		mode:       normalizeBridgeMode(forkMode),
		hostMode:   forkHostMode,
		title:      forkTitle,
		updatedAt:  time.Now(),
		mcpServers: forkMCP,
		history:    forkHist,
	}
	b.sessMu.Lock()
	b.sess[newSID] = forked
	b.sessMu.Unlock()
	b.saveSession(forked)

	b.replyOK(msg.ID, b.sessionReply(newSID, resolvedModel, configOpts, availModels, forked.mode))
	b.prepare(forked)
}

// sessionReply is the result of session/new, load, resume and fork.
func (s *Server) sessionReply(sessionID, model string, configOpts []map[string]any, availModels []map[string]any, mode string) map[string]any {
	return s.withModes(map[string]any{
		"sessionId":     sessionID,
		"configOptions": configOpts,
		"models": map[string]any{
			"currentModelId":  model,
			"availableModels": availModels,
		},
	}, mode)
}

// withModes adds the ACP `modes` block to a session reply when modes are shown.
func (s *Server) withModes(reply map[string]any, current string) map[string]any {
	if s.exposeModes() {
		reply["modes"] = map[string]any{
			"currentModeId":  current,
			"availableModes": bridgeAvailableModes(),
		}
	}
	return reply
}

func (s *Server) newSessionID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return fmt.Sprintf("apx-sess-%s-%d", hex.EncodeToString(b[:]), s.nextID.Add(1))
	}
	return fmt.Sprintf("apx-sess-%d", s.nextID.Add(1))
}

func (s *Server) sessionsDir() string {
	if s.gw == nil || s.gw.DataDir() == "" {
		return ""
	}
	return filepath.Join(s.gw.DataDir(), "sessions")
}

func (s *Server) saveSession(bs *bridgeSession) {
	dir := s.sessionsDir()
	if dir == "" || bs == nil || bs.id == "" {
		return
	}
	_ = os.MkdirAll(dir, 0o700)
	s.sessMu.Lock()
	agentSession := bs.agentSession
	if agentSession != nil && agentSession.Expired(time.Now()) {
		agentSession = nil
	}
	ps := persistedSession{
		ID:           bs.id,
		Cwd:          bs.cwd,
		Model:        bs.model,
		Effort:       bs.effort,
		Mode:         bs.mode,
		HostMode:     bs.hostMode,
		Title:        bs.title,
		UpdatedAt:    bs.updatedAt,
		History:      toPersistedHistory(bs.history),
		AgentSession: agentSession,
	}
	s.sessMu.Unlock()
	if ps.UpdatedAt.IsZero() {
		ps.UpdatedAt = time.Now()
	}
	raw, err := json.MarshalIndent(ps, "", "  ")
	if err != nil {
		return
	}
	// Serialize writes per session so concurrent saves never race on Windows
	// os.Rename sharing rules.
	bs.saveMu.Lock()
	defer bs.saveMu.Unlock()
	// Written aside under its own name and renamed, so a reader or a second
	// `apx acp` process saving the same conversation never sees half a file.
	safe := filepath.Base(bs.id)
	tmp, err := os.CreateTemp(dir, safe+".*.tmp")
	if err != nil {
		if s.gw != nil {
			if logs := s.gw.Logs(); logs != nil {
				logs.Warn("acp", fmt.Sprintf("could not create temp session file for %s: %v", bs.id, err))
			}
		}
		return
	}
	_, err = tmp.Write(raw)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(dir, safe+".json"))
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		if s.gw != nil {
			if logs := s.gw.Logs(); logs != nil {
				logs.Warn("acp", fmt.Sprintf("could not save session %s: %v", bs.id, err))
			}
		}
	}
}

func (s *Server) loadOrGetSession(sid string) (*bridgeSession, bool) {
	if sid == "" {
		return nil, false
	}
	s.sessMu.Lock()
	if bs, ok := s.sess[sid]; ok {
		s.sessMu.Unlock()
		return bs, true
	}
	s.sessMu.Unlock()

	dir := s.sessionsDir()
	if dir == "" {
		return nil, false
	}
	raw, err := os.ReadFile(filepath.Join(dir, filepath.Base(sid)+".json"))
	if err != nil {
		return nil, false
	}
	var ps persistedSession
	if json.Unmarshal(raw, &ps) != nil || ps.ID == "" {
		return nil, false
	}
	if ps.AgentSession != nil && ps.AgentSession.Expired(time.Now()) {
		ps.AgentSession = nil
	}
	bs := &bridgeSession{
		id:           ps.ID,
		cwd:          ps.Cwd,
		model:        ps.Model,
		effort:       ps.Effort,
		mode:         ps.Mode,
		hostMode:     ps.HostMode,
		title:        ps.Title,
		updatedAt:    ps.UpdatedAt,
		history:      fromPersistedHistory(ps.History),
		agentSession: ps.AgentSession,
	}
	s.sessMu.Lock()
	s.sess[bs.id] = bs
	s.sessMu.Unlock()
	return bs, true
}

func toPersistedHistory(hist []backend.Message) []persistedMessage {
	if len(hist) == 0 {
		return nil
	}
	out := make([]persistedMessage, len(hist))
	for i, m := range hist {
		pm := persistedMessage{
			Role:       m.Role,
			Content:    m.Content,
			ToolCallID: m.ToolCallID,
		}
		if len(m.ToolCalls) > 0 {
			pm.ToolCalls = make([]persistedToolCall, len(m.ToolCalls))
			for j, tc := range m.ToolCalls {
				pm.ToolCalls[j] = persistedToolCall{
					ID:        tc.ID,
					Name:      tc.Name,
					Arguments: tc.Arguments,
				}
			}
		}
		out[i] = pm
	}
	return out
}

// fromPersistedHistory converts saved messages back to backend.Message and
// drops orphaned tool messages (empty or unmatched tool_call_id) as well as
// unanswered assistant tool calls left behind by older apx versions or crashes.
func fromPersistedHistory(hist []persistedMessage) []backend.Message {
	if len(hist) == 0 {
		return nil
	}
	out := make([]backend.Message, 0, len(hist))
	var pending map[string]bool
	asstIdx := -1
	flushPending := func() {
		if asstIdx >= 0 && len(pending) > 0 {
			kept := out[asstIdx].ToolCalls[:0]
			for _, tc := range out[asstIdx].ToolCalls {
				if !pending[tc.ID] {
					kept = append(kept, tc)
				}
			}
			if len(kept) == 0 {
				out[asstIdx].ToolCalls = nil
			} else {
				out[asstIdx].ToolCalls = kept
			}
			if out[asstIdx].Content == "" && len(out[asstIdx].ToolCalls) == 0 {
				out = append(out[:asstIdx], out[asstIdx+1:]...)
			}
		}
		pending = nil
		asstIdx = -1
	}

	for _, pm := range hist {
		if pm.Role == "tool" {
			if pm.ToolCallID == "" || !pending[pm.ToolCallID] {
				continue
			}
			delete(pending, pm.ToolCallID)
			out = append(out, backend.Message{
				Role:       pm.Role,
				Content:    pm.Content,
				ToolCallID: pm.ToolCallID,
			})
			continue
		}
		flushPending()
		msg := backend.Message{
			Role:       pm.Role,
			Content:    pm.Content,
			ToolCallID: pm.ToolCallID,
		}
		if len(pm.ToolCalls) > 0 {
			calls := make([]backend.ToolCall, 0, len(pm.ToolCalls))
			pending = make(map[string]bool, len(pm.ToolCalls))
			for _, tc := range pm.ToolCalls {
				if tc.ID == "" {
					continue
				}
				calls = append(calls, backend.ToolCall{
					ID:        tc.ID,
					Name:      tc.Name,
					Arguments: tc.Arguments,
				})
				pending[tc.ID] = true
			}
			if len(calls) > 0 {
				msg.ToolCalls = calls
				asstIdx = len(out)
			} else {
				pending = nil
			}
		}
		out = append(out, msg)
	}
	flushPending()
	return out
}

func (s *Server) listPersistedSessions() []map[string]any {
	byID := make(map[string]persistedSession)
	if dir := s.sessionsDir(); dir != "" {
		if entries, err := os.ReadDir(dir); err == nil {
			for _, e := range entries {
				if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
					continue
				}
				raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
				if err != nil {
					continue
				}
				var ps persistedSession
				if json.Unmarshal(raw, &ps) == nil && ps.ID != "" {
					byID[ps.ID] = ps
				}
			}
		}
	}
	s.sessMu.Lock()
	for _, bs := range s.sess {
		byID[bs.id] = persistedSession{
			ID:        bs.id,
			Cwd:       bs.cwd,
			Model:     bs.model,
			Title:     bs.title,
			UpdatedAt: bs.updatedAt,
		}
	}
	s.sessMu.Unlock()

	items := make([]persistedSession, 0, len(byID))
	for _, ps := range byID {
		items = append(items, ps)
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].UpdatedAt.After(items[j].UpdatedAt)
	})
	out := make([]map[string]any, 0, len(items))
	for _, ps := range items {
		out = append(out, map[string]any{
			"sessionId": ps.ID,
			"cwd":       ps.Cwd,
			"title":     ps.Title,
			"updatedAt": ps.UpdatedAt.UTC().Format(time.RFC3339),
		})
	}
	return out
}
