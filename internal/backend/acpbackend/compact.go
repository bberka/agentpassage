package acpbackend

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
)

// ctxUsage is how full an agent session's context is, from its usage_update.
type ctxUsage struct{ used, size int64 }

// noteContextUsage keeps a session's latest context fill from a session/update.
func (w *worker) noteContextUsage(sessionID string, update json.RawMessage) {
	if !bytes.Contains(update, []byte("usage_update")) {
		return
	}
	var u struct {
		SessionUpdate string `json:"sessionUpdate"`
		Used          int64  `json:"used"`
		Size          int64  `json:"size"`
	}
	if json.Unmarshal(update, &u) != nil || u.SessionUpdate != "usage_update" || u.Size <= 0 {
		return
	}
	w.cmdMu.Lock()
	w.ctxUse[sessionID] = ctxUsage{used: u.Used, size: u.Size}
	w.cmdMu.Unlock()
}

// hasCommand reports whether the session's agent offers the slash command.
func (w *worker) hasCommand(sessionID, name string) bool {
	w.cmdMu.Lock()
	raw := w.commands[sessionID]
	w.cmdMu.Unlock()
	var list []struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &list) != nil {
		return false
	}
	for _, c := range list {
		if strings.TrimPrefix(c.Name, "/") == name {
			return true
		}
	}
	return false
}

// needsCompact reports whether the session's context is at or past percent of
// its window or at or past tokens.
// It is false until the agent has reported usage, and when it offers no
// compact command.
func (w *worker) needsCompact(sessionID string, percent, tokens int) bool {
	if percent <= 0 && tokens <= 0 {
		return false
	}
	w.cmdMu.Lock()
	u, ok := w.ctxUse[sessionID]
	w.cmdMu.Unlock()
	if !ok {
		return false
	}
	byPercent := percent > 0 && u.used*100 >= u.size*int64(percent)
	byTokens := tokens > 0 && u.used >= int64(tokens)
	if !byPercent && !byTokens {
		return false
	}
	return w.hasCommand(sessionID, "compact")
}

// compactSession asks the agent to compact the session before the next turn.
// Its output is dropped. A failure is logged and the turn goes on, because the
// agent may still fit the prompt or compact on its own.
func (m *Manager) compactSession(ctx context.Context, w *worker, sessionID string) {
	w.cmdMu.Lock()
	delete(w.ctxUse, sessionID)
	w.cmdMu.Unlock()
	unregister := w.registerStream(sessionID, func(json.RawMessage) {})
	defer unregister()
	_, _, err := w.prompt(ctx, sessionPromptParams{
		SessionID: sessionID,
		Prompt:    []promptBlock{{Type: "text", Text: "/compact"}},
	})
	if m.logs == nil {
		return
	}
	if err != nil {
		m.logs.Warn("acp", "auto compact failed: "+err.Error())
		return
	}
	m.logs.Info("acp", "auto compacted a session near its context limit")
}
