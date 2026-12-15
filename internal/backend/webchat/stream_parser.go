package webchat

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/bberka/agentpassage/internal/backend"
)

// StreamParser incrementally extracts <apx_tool_call>{...}</apx_tool_call>
// blocks from a streaming web chat response while forwarding normal prose
// immediately and holding back partial tags so raw markup never leaks.
type StreamParser struct {
	allowTools bool
	allowed    map[string]bool
	buf        string
	inCall     bool
	nextIdx    int
	BadCalls   []string
}

func NewStreamParser(tools []backend.Tool, choice backend.ToolChoice) *StreamParser {
	allow := len(tools) > 0 && choice.Mode != backend.ToolChoiceNone
	allowed := make(map[string]bool, len(tools))
	for _, t := range tools {
		allowed[t.Name] = true
	}
	return &StreamParser{
		allowTools: allow,
		allowed:    allowed,
	}
}

// Push feeds a new streamed delta and returns visible text ready to emit plus
// any complete tool calls parsed from this chunk.
func (p *StreamParser) Push(delta string) (string, []backend.ToolCallDelta) {
	if !p.allowTools {
		return delta, nil
	}
	p.buf += delta
	var visible strings.Builder
	var calls []backend.ToolCallDelta

	for len(p.buf) > 0 {
		if !p.inCall {
			idx := strings.Index(p.buf, toolCallOpenTag)
			if idx >= 0 {
				visible.WriteString(p.buf[:idx])
				p.buf = p.buf[idx+len(toolCallOpenTag):]
				p.inCall = true
				continue
			}
			// Hold back any trailing suffix that could be the start of <apx_tool_call>.
			keep := partialPrefixLen(p.buf, toolCallOpenTag)
			emitLen := len(p.buf) - keep
			if emitLen > 0 {
				visible.WriteString(p.buf[:emitLen])
				p.buf = p.buf[emitLen:]
			}
			break
		}

		// Inside <apx_tool_call> ... look for </apx_tool_call>.
		endIdx := strings.Index(p.buf, toolCallCloseTag)
		if endIdx < 0 {
			break
		}
		raw := strings.TrimSpace(p.buf[:endIdx])
		p.buf = p.buf[endIdx+len(toolCallCloseTag):]
		p.inCall = false

		if tc, err := p.parseCallJSON(raw); err == nil {
			calls = append(calls, tc)
		} else {
			p.BadCalls = append(p.BadCalls, err.Error())
		}
	}

	return visible.String(), calls
}

// Finish flushes any remaining buffered text at the end of a turn.
func (p *StreamParser) Finish() (string, []backend.ToolCallDelta) {
	if !p.allowTools {
		return "", nil
	}
	rem := p.buf
	p.buf = ""
	if p.inCall {
		p.inCall = false
		raw := strings.TrimSpace(rem)
		if raw != "" {
			// Best effort: if the model forgot the closing tag but emitted valid JSON.
			if tc, err := p.parseCallJSON(raw); err == nil {
				return "", []backend.ToolCallDelta{tc}
			}
			p.BadCalls = append(p.BadCalls, "unclosed <apx_tool_call> block")
		}
		return "", nil
	}
	return rem, nil
}

func (p *StreamParser) parseCallJSON(raw string) (backend.ToolCallDelta, error) {
	// Strip accidental markdown code fences inside the tag if a model added them.
	cleaned := strings.TrimSpace(raw)
	if strings.HasPrefix(cleaned, "```") {
		if nl := strings.IndexByte(cleaned, '\n'); nl >= 0 {
			cleaned = cleaned[nl+1:]
		}
		cleaned = strings.TrimSuffix(strings.TrimSpace(cleaned), "```")
		cleaned = strings.TrimSpace(cleaned)
	}

	var payload struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal([]byte(cleaned), &payload); err != nil {
		return backend.ToolCallDelta{}, fmt.Errorf("invalid JSON: %v", err)
	}
	name := strings.TrimSpace(payload.Name)
	if name == "" {
		return backend.ToolCallDelta{}, fmt.Errorf("missing tool name")
	}
	if len(p.allowed) > 0 && !p.allowed[name] {
		return backend.ToolCallDelta{}, fmt.Errorf("unknown tool %q", name)
	}

	argsStr := "{}"
	if len(payload.Arguments) > 0 {
		trimmed := strings.TrimSpace(string(payload.Arguments))
		// Some models double-encode arguments as a JSON string.
		if strings.HasPrefix(trimmed, "\"") {
			var inner string
			if err := json.Unmarshal(payload.Arguments, &inner); err == nil && json.Valid([]byte(inner)) {
				trimmed = strings.TrimSpace(inner)
			}
		}
		if trimmed != "" && trimmed != "null" {
			if !json.Valid([]byte(trimmed)) {
				return backend.ToolCallDelta{}, fmt.Errorf("arguments for %q is not valid JSON", name)
			}
			argsStr = trimmed
		}
	}

	idx := p.nextIdx
	p.nextIdx++
	return backend.ToolCallDelta{
		Index:     idx,
		ID:        fmt.Sprintf("webcall_%d", idx+1),
		Name:      name,
		Arguments: argsStr,
	}, nil
}

// partialPrefixLen returns the length of the longest suffix of s that is a
// strict prefix of tag.
func partialPrefixLen(s, tag string) int {
	maxLen := min(len(s), len(tag)-1)
	for n := maxLen; n > 0; n-- {
		if strings.HasSuffix(s, tag[:n]) {
			return n
		}
	}
	return 0
}
