package acpbackend

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"time"
)

// minIdleCompactTokens avoids compacting tiny chats on idle when no smaller
// auto-compact threshold is configured.
const minIdleCompactTokens int64 = 8000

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

func idleCompactFloor(window int64, percent, tokens int) int64 {
	floor := minIdleCompactTokens
	if tokens > 0 && int64(tokens) < floor {
		floor = int64(tokens)
	}
	if percent > 0 && window > 0 {
		if byPct := window * int64(percent) / 100; byPct > 0 && byPct < floor {
			floor = byPct
		}
	}
	return floor
}

// needsIdleCompact reports whether an idle session has enough context to be
// worth compacting before its prompt cache expires.
func (w *worker) needsIdleCompact(sessionID string, percent, tokens int) bool {
	w.cmdMu.Lock()
	u, ok := w.ctxUse[sessionID]
	w.cmdMu.Unlock()
	if !ok || u.used <= 0 {
		return false
	}
	if u.used < idleCompactFloor(u.size, percent, tokens) {
		return false
	}
	return w.hasCommand(sessionID, "compact")
}

// scheduleIdleCompact arms a one-shot timer to compact sess after the
// configured idle delay, while the provider's prompt cache is still warm.
func (w *worker) scheduleIdleCompact(sessionKey string, sess *acpSession) {
	pct, tokens, idle := w.mgr.autoCompactSettings()
	if idle <= 0 || !w.alive() || !w.needsIdleCompact(sess.id, pct, tokens) {
		return
	}
	w.sessMu.Lock()
	defer w.sessMu.Unlock()
	if w.sessions[sessionKey] != sess || sess.busy || sess.compacting || sess.idleCompacted {
		return
	}
	if sess.idleTimer != nil {
		sess.idleTimer.Stop()
	}
	sess.idleTimer = time.AfterFunc(idle, func() {
		w.runIdleCompact(sessionKey, sess)
	})
}

func (w *worker) runIdleCompact(sessionKey string, sess *acpSession) {
	pct, tokens, idle := w.mgr.autoCompactSettings()
	w.sessMu.Lock()
	if idle <= 0 || !w.alive() || w.sessions[sessionKey] != sess || sess.busy || sess.compacting || sess.idleCompacted {
		sess.idleTimer = nil
		w.sessMu.Unlock()
		return
	}
	if !w.needsIdleCompact(sess.id, pct, tokens) {
		sess.idleTimer = nil
		w.sessMu.Unlock()
		return
	}
	sess.busy = true
	sess.compacting = true
	sess.idleTimer = nil
	done := make(chan struct{})
	sess.compactDone = done
	w.sessMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	w.mgr.compactSessionWithReason(ctx, w, sess.id, "auto compacted an idle session before cache expiry")
	cancel()

	w.sessMu.Lock()
	sess.busy = false
	sess.compacting = false
	sess.idleCompacted = true
	sess.compactDone = nil
	close(done)
	w.sessMu.Unlock()
}

// compactSession asks the agent to compact the session before the next turn.
// Its output is dropped. A failure is logged and the turn goes on, because the
// agent may still fit the prompt or compact on its own.
func (m *Manager) compactSession(ctx context.Context, w *worker, sessionID string) {
	m.compactSessionWithReason(ctx, w, sessionID, "auto compacted a session near its context limit")
}

func (m *Manager) compactSessionWithReason(ctx context.Context, w *worker, sessionID, reason string) {
	w.cmdMu.Lock()
	delete(w.ctxUse, sessionID)
	w.cmdMu.Unlock()
	unregister := w.registerStream(sessionID, func(json.RawMessage) {})
	defer unregister()
	_, _, err := w.prompt(ctx, sessionPromptParams{
		SessionID: sessionID,
		Prompt:    []promptBlock{{Type: "text", Text: "/compact"}},
	})
	w.cmdMu.Lock()
	delete(w.ctxUse, sessionID)
	w.cmdMu.Unlock()
	if m.logs == nil {
		return
	}
	if err != nil {
		m.logs.Warn("acp", "auto compact failed: "+err.Error())
		return
	}
	m.logs.Info("acp", reason)
}
