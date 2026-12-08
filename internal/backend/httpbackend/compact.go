package httpbackend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
)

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

type compactState struct {
	mu        sync.Mutex
	percent   int
	tokens    int
	summaries map[string]compactSummary // conversation key -> latest summary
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
	c.compact.mu.Lock()
	percent, tokens := c.compact.percent, c.compact.tokens
	c.compact.mu.Unlock()
	limit := 0
	if percent > 0 && acct.ContextWindow > 0 {
		limit = acct.ContextWindow * percent / 100
	}
	if tokens > 0 && (limit == 0 || tokens < limit) {
		limit = tokens
	}
	if limit <= 0 || req.SessionKey == "" {
		return req
	}
	if estimateTokens(req.Messages) < limit {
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

	key := req.SessionKey + "|" + acct.ID
	c.compact.mu.Lock()
	prev, hit := c.compact.summaries[key]
	c.compact.mu.Unlock()
	if hit && (prev.n > len(body) || prev.sum != hashMessages(body[:prev.n])) {
		hit = false
	}
	var text string
	covered := 0
	if hit {
		text, covered = prev.text, prev.n
		rest := append([]backend.Message{{Role: "system", Content: text}}, body[covered:]...)
		if estimateTokens(head)+estimateTokens(rest)+estimateTokens(tail) < limit {
			return withSummary(req, head, text, body[covered:], tail)
		}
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
