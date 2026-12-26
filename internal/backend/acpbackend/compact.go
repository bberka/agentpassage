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

const syntheticCompactPrompt = "Summarize the conversation so far for yourself so a fresh session can continue seamlessly. " +
	"Include the user's goal, key decisions, files read or modified, commands or tests run, " +
	"current state, and any pending work. Be concise and factual. Do not call any tools."

func formatHandoffPrompt(summary, nextPrompt string) string {
	var b strings.Builder
	b.WriteString("[Compacted conversation context from earlier in this thread]\n")
	b.WriteString(strings.TrimSpace(summary))
	b.WriteString("\n[End compacted context]")
	if strings.TrimSpace(nextPrompt) != "" {
		b.WriteString("\n\n")
		b.WriteString(nextPrompt)
	}
	return b.String()
}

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

// contextUsage returns the best known context size for sess: the agent's
// reported usage_update when available, falling back to the session's
// estimated token count so agents that omit usage_update still trigger token
// and idle compaction.
func (w *worker) contextUsage(sessionID string, estTokens int64) (used, size int64, ok bool) {
	w.cmdMu.Lock()
	u, have := w.ctxUse[sessionID]
	w.cmdMu.Unlock()
	if have {
		return u.used, u.size, true
	}
	if estTokens > 0 {
		return estTokens, 0, true
	}
	return 0, 0, false
}

// needsCompact reports whether the session's context is at or past percent of
// its window or at or past tokens.
func (w *worker) needsCompact(sess *acpSession, percent, tokens int) bool {
	if percent <= 0 && tokens <= 0 {
		return false
	}
	w.sessMu.Lock()
	est := sess.estTokens
	w.sessMu.Unlock()
	used, size, ok := w.contextUsage(sess.id, est)
	if !ok {
		return false
	}
	byPercent := percent > 0 && size > 0 && used*100 >= size*int64(percent)
	byTokens := tokens > 0 && used >= int64(tokens)
	return byPercent || byTokens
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
func (w *worker) needsIdleCompact(sess *acpSession, percent, tokens int) bool {
	w.sessMu.Lock()
	est := sess.estTokens
	hasHandoff := sess.handoffSummary != ""
	w.sessMu.Unlock()
	if hasHandoff {
		return false
	}
	used, size, ok := w.contextUsage(sess.id, est)
	if !ok || used <= 0 {
		return false
	}
	return used >= idleCompactFloor(size, percent, tokens)
}

func (w *worker) hasPendingHandoff(sess *acpSession) bool {
	w.sessMu.Lock()
	defer w.sessMu.Unlock()
	return sess.handoffSummary != ""
}

func (w *worker) takePendingHandoff(sess *acpSession) string {
	w.sessMu.Lock()
	defer w.sessMu.Unlock()
	s := sess.handoffSummary
	sess.handoffSummary = ""
	return s
}

// scheduleIdleCompact arms a one-shot timer to compact sess after the
// configured idle delay, while the provider's prompt cache is still warm.
func (w *worker) scheduleIdleCompact(sessionKey string, sess *acpSession) {
	pct, tokens, idle := w.mgr.autoCompactSettings()
	if idle <= 0 || !w.alive() || !w.needsIdleCompact(sess, pct, tokens) {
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
	w.sessMu.Unlock()
	if !w.needsIdleCompact(sess, pct, tokens) {
		w.sessMu.Lock()
		sess.idleTimer = nil
		w.sessMu.Unlock()
		return
	}
	w.sessMu.Lock()
	if idle <= 0 || !w.alive() || w.sessions[sessionKey] != sess || sess.busy || sess.compacting || sess.idleCompacted {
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
	w.mgr.compactSessionWithReason(ctx, w, sess, "auto compacted an idle session before cache expiry")
	cancel()

	w.sessMu.Lock()
	sess.busy = false
	sess.compacting = false
	sess.idleCompacted = true
	sess.lastUsed = time.Now()
	sess.compactDone = nil
	evicted := w.sessions[sessionKey] != sess
	close(done)
	w.sessMu.Unlock()
	if evicted {
		w.closeSession(sess)
	}
}

// compactSession asks the agent to compact the session before the next turn.
// Its output is dropped. A failure is logged and the turn goes on, because the
// agent may still fit the prompt or compact on its own.
func (m *Manager) compactSession(ctx context.Context, w *worker, sess *acpSession) {
	m.compactSessionWithReason(ctx, w, sess, "auto compacted a session near its context limit")
}

func (m *Manager) compactSessionWithReason(ctx context.Context, w *worker, sess *acpSession, reason string) {
	sessionID := sess.id
	w.cmdMu.Lock()
	delete(w.ctxUse, sessionID)
	w.cmdMu.Unlock()

	if w.hasCommand(sessionID, "compact") {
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
		return
	}

	// Synthetic compaction for agents without a native /compact command (such
	// as agy/Gemini): ask the live session for a concise handoff summary while
	// its prompt cache is still warm, then rotate to a fresh upstream session
	// seeded with that summary on the next turn.
	var summarySB strings.Builder
	unregister := w.registerStream(sessionID, func(update json.RawMessage) {
		delta, _, _ := extractUpdateParts(update, "")
		if delta != "" {
			summarySB.WriteString(delta)
		}
	})
	defer unregister()
	_, _, err := w.prompt(ctx, sessionPromptParams{
		SessionID: sessionID,
		Prompt:    []promptBlock{{Type: "text", Text: syntheticCompactPrompt}},
	})
	w.cmdMu.Lock()
	delete(w.ctxUse, sessionID)
	w.cmdMu.Unlock()
	if err != nil {
		if m.logs != nil {
			m.logs.Warn("acp", "synthetic auto compact failed: "+err.Error())
		}
		return
	}
	summary := strings.TrimSpace(summarySB.String())
	if summary == "" {
		if m.logs != nil {
			m.logs.Warn("acp", "synthetic auto compact returned empty summary")
		}
		return
	}
	w.sessMu.Lock()
	sess.handoffSummary = summary
	sess.estTokens = int64(len(summary) / 4)
	w.sessMu.Unlock()
	if m.logs != nil {
		m.logs.Info("acp", reason+" (synthetic)")
	}
}
