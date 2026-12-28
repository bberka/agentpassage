package httpbackend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
)

// minIdleCompactTokens avoids compacting tiny chats on idle when no smaller
// auto-compact threshold is configured.
const minIdleCompactTokens = 8000

const compactPrompt = "Summarize the conversation so far for yourself so it can continue after the " +
	"earlier messages are dropped. Keep the user's goals, decisions, facts, file names, " +
	"code and open tasks. Reply with the summary only."

// compactSummary is a summary that stands in for the first n messages of a
// conversation. sum is a hash of those messages, so a conversation that was
// edited or restarted does not reuse it.
type compactSummary struct {
	n    int
	sum  string
	text string
}

type idleCompactEntry struct {
	timer  *time.Timer
	done   chan struct{}
	cancel context.CancelFunc
}

type idleCompactSnapshot struct {
	acct       config.AccountConfig
	apiKey     string
	model      string
	upstream   string
	coveredN   int
	coveredSum string
	sentMsgs   []backend.Message
}

type compactState struct {
	mu        sync.Mutex
	percent   int
	tokens    int
	idleDelay time.Duration
	summaries map[string]compactSummary    // conversation key -> latest summary
	idle      map[string]*idleCompactEntry // conversation key -> pending/running idle compact
}

// SetAutoCompact sets when a request gets its older messages replaced by a
// summary: at percent of an account's context_window, or at a token count.
// 0 turns either off.
func (c *Client) SetAutoCompact(percent, tokens int) {
	c.compact.mu.Lock()
	defer c.compact.mu.Unlock()
	c.compact.percent = percent
	c.compact.tokens = tokens
}

// SetAutoCompactIdle sets how long a conversation sits idle before apx
// compacts it proactively while the provider's prompt cache is still warm.
// 0 turns it off and cancels any armed timers.
func (c *Client) SetAutoCompactIdle(idle time.Duration) {
	c.compact.mu.Lock()
	c.compact.idleDelay = idle
	if idle <= 0 {
		for k, e := range c.compact.idle {
			if e.timer != nil {
				e.timer.Stop()
				e.timer = nil
			}
			if e.done == nil {
				delete(c.compact.idle, k)
			}
		}
	}
	c.compact.mu.Unlock()
}

func (c *Client) stopIdleCompacts() {
	c.compact.mu.Lock()
	var cancels []context.CancelFunc
	for k, e := range c.compact.idle {
		if e.timer != nil {
			e.timer.Stop()
			e.timer = nil
		}
		if e.cancel != nil {
			cancels = append(cancels, e.cancel)
		}
		delete(c.compact.idle, k)
	}
	c.compact.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func (c *Client) idleCompactEnabled() bool {
	c.compact.mu.Lock()
	enabled := c.compact.idleDelay > 0
	c.compact.mu.Unlock()
	return enabled
}

func idleCompactFloor(window, percent, tokens int) int {
	floor := minIdleCompactTokens
	if tokens > 0 && tokens < floor {
		floor = tokens
	}
	if percent > 0 && window > 0 {
		if byPct := window * percent / 100; byPct > 0 && byPct < floor {
			floor = byPct
		}
	}
	return floor
}

// waitOrCancelIdleCompact cancels any armed idle timer for key, or waits for
// an in-flight idle compaction to finish so the next turn can reuse its summary.
func (c *Client) waitOrCancelIdleCompact(ctx context.Context, key string) {
	c.compact.mu.Lock()
	e := c.compact.idle[key]
	if e == nil {
		c.compact.mu.Unlock()
		return
	}
	if e.timer != nil {
		e.timer.Stop()
		e.timer = nil
	}
	done := e.done
	if done == nil {
		delete(c.compact.idle, key)
	}
	c.compact.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
}

// scheduleIdleCompact arms a one-shot timer to summarize the completed turn
// while the provider's prompt cache is still warm.
func (c *Client) scheduleIdleCompact(acct config.AccountConfig, apiKey string, origReq, sentReq backend.ChatRequest, assistantText string, hasToolCalls bool) {
	if origReq.SessionKey == "" || hasToolCalls || strings.TrimSpace(assistantText) == "" {
		return
	}
	c.compact.mu.Lock()
	percent, tokens, idle := c.compact.percent, c.compact.tokens, c.compact.idleDelay
	c.compact.mu.Unlock()
	if idle <= 0 {
		return
	}

	assistantMsg := backend.Message{Role: "assistant", Content: assistantText}
	sentMsgs := make([]backend.Message, 0, len(sentReq.Messages)+1)
	sentMsgs = append(sentMsgs, sentReq.Messages...)
	sentMsgs = append(sentMsgs, assistantMsg)
	if estimateTokens(sentMsgs) < idleCompactFloor(acct.ContextWindow, percent, tokens) {
		return
	}

	start := 0
	for start < len(origReq.Messages) && origReq.Messages[start].Role == "system" {
		start++
	}
	covered := make([]backend.Message, 0, len(origReq.Messages)-start+1)
	covered = append(covered, origReq.Messages[start:]...)
	covered = append(covered, assistantMsg)
	if len(covered) == 0 {
		return
	}

	snap := idleCompactSnapshot{
		acct:       acct,
		apiKey:     apiKey,
		model:      origReq.Model,
		upstream:   origReq.UpstreamModel,
		coveredN:   len(covered),
		coveredSum: hashMessages(covered),
		sentMsgs:   sentMsgs,
	}
	key := origReq.SessionKey + "|" + acct.ID

	var prevCancel context.CancelFunc
	c.compact.mu.Lock()
	if c.compact.idleDelay <= 0 {
		c.compact.mu.Unlock()
		return
	}
	if prev := c.compact.idle[key]; prev != nil {
		if prev.timer != nil {
			prev.timer.Stop()
		}
		prevCancel = prev.cancel
	}
	if c.compact.idle == nil {
		c.compact.idle = make(map[string]*idleCompactEntry)
	}
	entry := &idleCompactEntry{}
	c.compact.idle[key] = entry
	entry.timer = time.AfterFunc(idle, func() {
		c.runIdleCompact(key, entry, snap)
	})
	c.compact.mu.Unlock()
	if prevCancel != nil {
		prevCancel()
	}
}

func (c *Client) runIdleCompact(key string, entry *idleCompactEntry, snap idleCompactSnapshot) {
	c.compact.mu.Lock()
	if c.compact.idleDelay <= 0 || c.compact.idle[key] != entry || entry.done != nil {
		entry.timer = nil
		c.compact.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	done := make(chan struct{})
	entry.timer = nil
	entry.done = done
	entry.cancel = cancel
	c.compact.mu.Unlock()

	defer func() {
		cancel()
		c.compact.mu.Lock()
		if c.compact.idle[key] == entry {
			delete(c.compact.idle, key)
		}
		c.compact.mu.Unlock()
		close(done)
	}()

	// Append the summarize instruction to the exact prefix sent on the last
	// turn so the provider's prompt cache is hit.
	msgs := make([]backend.Message, 0, len(snap.sentMsgs)+1)
	msgs = append(msgs, snap.sentMsgs...)
	msgs = append(msgs, backend.Message{Role: "user", Content: compactPrompt})

	resp, err := c.Complete(ctx, snap.acct, snap.apiKey, backend.ChatRequest{
		Model:         snap.model,
		UpstreamModel: snap.upstream,
		MaxTokens:     2000,
		Messages:      msgs,
	})
	if err != nil || resp == nil || strings.TrimSpace(resp.Content) == "" {
		return
	}
	text := strings.TrimSpace(resp.Content)
	c.compact.mu.Lock()
	if c.compact.summaries == nil || len(c.compact.summaries) > 256 {
		c.compact.summaries = make(map[string]compactSummary)
	}
	c.compact.summaries[key] = compactSummary{n: snap.coveredN, sum: snap.coveredSum, text: text}
	c.compact.mu.Unlock()
}

// estimateTokens is a rough count: about four characters a token.
func estimateTokens(msgs []backend.Message) int {
	n := 0
	for _, m := range msgs {
		n += len(m.Content)
		for _, tc := range m.ToolCalls {
			n += len(tc.Name) + len(tc.Arguments)
		}
	}
	return n / 4
}

func hashMessages(msgs []backend.Message) string {
	h := sha256.New()
	for _, m := range msgs {
		h.Write([]byte(m.Role))
		h.Write([]byte{0})
		h.Write([]byte(m.Content))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// compactRequest returns req with its older messages summarized when it
// nears the account's context window. The system messages and the last user
// turn onward stay as they are. Any failure returns req unchanged.
func (c *Client) compactRequest(ctx context.Context, acct config.AccountConfig, apiKey string, req backend.ChatRequest) backend.ChatRequest {
	if req.SessionKey == "" {
		return req
	}
	key := req.SessionKey + "|" + acct.ID
	c.waitOrCancelIdleCompact(ctx, key)

	c.compact.mu.Lock()
	percent, tokens := c.compact.percent, c.compact.tokens
	prev, hit := c.compact.summaries[key]
	c.compact.mu.Unlock()
	limit := 0
	if percent > 0 && acct.ContextWindow > 0 {
		limit = acct.ContextWindow * percent / 100
	}
	if tokens > 0 && (limit == 0 || tokens < limit) {
		limit = tokens
	}
	if !hit && (limit <= 0 || estimateTokens(req.Messages) < limit) {
		return req
	}

	// head: leading system messages. body: what may be summarized. tail: the
	// current turn, from the last user message, so tool results stay with
	// their calls.
	start := 0
	for start < len(req.Messages) && req.Messages[start].Role == "system" {
		start++
	}
	last := -1
	for i := len(req.Messages) - 1; i >= start; i-- {
		if req.Messages[i].Role == "user" {
			last = i
			break
		}
	}
	if last <= start {
		return req
	}
	head, body, tail := req.Messages[:start], req.Messages[start:last], req.Messages[last:]

	if hit && (prev.n > len(body) || prev.sum != hashMessages(body[:prev.n])) {
		hit = false
	}
	var text string
	covered := 0
	if hit {
		text, covered = prev.text, prev.n
		rest := append([]backend.Message{{Role: "system", Content: text}}, body[covered:]...)
		if limit <= 0 || estimateTokens(head)+estimateTokens(rest)+estimateTokens(tail) < limit {
			return withSummary(req, head, text, body[covered:], tail)
		}
	}
	if limit <= 0 || estimateTokens(req.Messages) < limit {
		return req
	}

	var sb strings.Builder
	if text != "" {
		sb.WriteString("Earlier summary:\n" + text + "\n\n")
	}
	for _, m := range body[covered:] {
		sb.WriteString(m.Role + ": " + m.Content + "\n")
		for _, tc := range m.ToolCalls {
			sb.WriteString("assistant called " + tc.Name + "\n")
		}
	}
	transcript := sb.String()
	// Keep the newest part when the transcript alone would not fit.
	if max := limit * 4; len(transcript) > max {
		transcript = transcript[len(transcript)-max:]
	}
	resp, err := c.Complete(ctx, acct, apiKey, backend.ChatRequest{
		Model:         req.Model,
		UpstreamModel: req.UpstreamModel,
		MaxTokens:     2000,
		Messages: []backend.Message{
			{Role: "system", Content: compactPrompt},
			{Role: "user", Content: transcript},
		},
	})
	if err != nil || resp == nil || strings.TrimSpace(resp.Content) == "" {
		return req
	}
	text = strings.TrimSpace(resp.Content)
	c.compact.mu.Lock()
	if c.compact.summaries == nil || len(c.compact.summaries) > 256 {
		c.compact.summaries = make(map[string]compactSummary)
	}
	c.compact.summaries[key] = compactSummary{n: len(body), sum: hashMessages(body), text: text}
	c.compact.mu.Unlock()
	return withSummary(req, head, text, nil, tail)
}

func withSummary(req backend.ChatRequest, head []backend.Message, text string, rest, tail []backend.Message) backend.ChatRequest {
	msgs := make([]backend.Message, 0, len(head)+1+len(rest)+len(tail))
	msgs = append(msgs, head...)
	msgs = append(msgs, backend.Message{Role: "system", Content: "Summary of the earlier conversation:\n" + text})
	msgs = append(msgs, rest...)
	msgs = append(msgs, tail...)
	req.Messages = msgs
	return req
}
