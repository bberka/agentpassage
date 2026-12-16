package webchat

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
)

const (
	// DefaultMaxToolOutputChars caps a single tool result pasted inline into a
	// web chat input box before spilling the full text into a .txt attachment.
	DefaultMaxToolOutputChars = 24000

	// maxAttachmentChars caps an uploaded .txt attachment to avoid browser OOM.
	maxAttachmentChars = 512 * 1024

	toolCallOpenTag  = "<apx_tool_call>"
	toolCallCloseTag = "</apx_tool_call>"
)

// WireAttachment is a plain-text file uploaded to the web chat composer when a
// tool result is too large to paste inline.
type WireAttachment struct {
	Filename string `json:"filename"`
	MimeType string `json:"mime_type"`
	Content  string `json:"content"`
}

// DefaultSystemPrompt teaches a plain web chat model to behave like a
// tool-calling agent over structured XML-fenced JSON blocks.
const DefaultSystemPrompt = `You are connected to the user's local machine through AgentPassage (apx).
You can invoke local workspace tools and MCP tools listed below.

RULES FOR TOOL CALLS:
1. To call a tool, output a block in this exact format:
<apx_tool_call>{"name":"TOOL_NAME","arguments":{"key":"value"}}</apx_tool_call>
2. "arguments" MUST be a valid JSON object matching the tool's parameter schema.
3. You may emit multiple <apx_tool_call> blocks in one turn if they can run together.
4. After emitting <apx_tool_call> block(s), STOP immediately and wait for the host to reply with <apx_tool_result> blocks. Never invent or guess tool output.
5. Never wrap <apx_tool_call> inside markdown code fences.
6. When no tool is needed, answer the user directly in normal prose.`

// EffectiveMaxToolOutputChars returns the configured cap or the default.
func EffectiveMaxToolOutputChars(cfg config.WebChatConfig) int {
	if cfg.MaxToolOutputChars > 0 {
		return cfg.MaxToolOutputChars
	}
	return DefaultMaxToolOutputChars
}

// BuildBootstrapPrompt compiles the initial Turn-1 message sent to a fresh web
// chat tab.
func BuildBootstrapPrompt(
	cfg config.WebChatConfig,
	acct config.AccountConfig,
	req backend.ChatRequest,
	handoffSummary string,
) string {
	p, _ := BuildBootstrapPromptWithAttachments(cfg, acct, req, handoffSummary)
	return p
}

// BuildBootstrapPromptWithAttachments compiles the initial Turn-1 message plus
// any .txt attachments for oversized tool results.
func BuildBootstrapPromptWithAttachments(
	cfg config.WebChatConfig,
	acct config.AccountConfig,
	req backend.ChatRequest,
	handoffSummary string,
) (string, []WireAttachment) {
	maxToolOut := EffectiveMaxToolOutputChars(cfg)
	var b strings.Builder
	var atts []WireAttachment

	hasTools := len(req.Tools) > 0 && req.ToolChoice.Mode != backend.ToolChoiceNone
	if hasTools {
		b.WriteString("## Agent Tool Protocol\n")
		b.WriteString(DefaultSystemPrompt)
		b.WriteString("\n")
	}

	if custom := strings.TrimSpace(cfg.SystemPrompt); custom != "" {
		b.WriteString("\n## Additional Preferences\n")
		b.WriteString(custom)
		b.WriteString("\n")
	}
	if acctPrompt := strings.TrimSpace(acct.SystemPrompt); acctPrompt != "" {
		b.WriteString("\n## Account Preferences\n")
		b.WriteString(acctPrompt)
		b.WriteString("\n")
	}

	// Collect incoming system/developer messages from the caller or harness.
	var sysParts []string
	var nonSys []backend.Message
	for _, m := range req.Messages {
		role := strings.ToLower(strings.TrimSpace(m.Role))
		if role == "system" || role == "developer" {
			if t := strings.TrimSpace(m.Content); t != "" {
				sysParts = append(sysParts, t)
			}
			continue
		}
		nonSys = append(nonSys, m)
	}
	if len(sysParts) > 0 {
		b.WriteString("\n## Workspace Context\n")
		b.WriteString(strings.Join(sysParts, "\n\n"))
		b.WriteString("\n")
	}

	if hasTools {
		b.WriteString("\n## Available Tools\n")
		if req.ToolChoice.Mode == backend.ToolChoiceRequired {
			b.WriteString("You MUST call at least one tool in this turn.\n")
		} else if req.ToolChoice.Mode == backend.ToolChoiceNamed && req.ToolChoice.Name != "" {
			fmt.Fprintf(&b, "You MUST call the tool %q in this turn.\n", req.ToolChoice.Name)
		}
		b.WriteString(formatToolCatalog(req.Tools))
		b.WriteString("\n")
	}

	if s := strings.TrimSpace(handoffSummary); s != "" {
		b.WriteString("\n## Previous Conversation Summary\n")
		b.WriteString("This is a fresh tab continuing an earlier conversation that was compacted. Continue seamlessly from here:\n")
		b.WriteString(s)
		b.WriteString("\n")
	}

	// Include conversation turns. On a normal Turn 1 there is just one user message;
	// on recovery/handoff there may be prior turns.
	if len(nonSys) == 1 && strings.EqualFold(nonSys[0].Role, "user") {
		b.WriteString("\n## User Request\n")
		b.WriteString(nonSys[0].Content)
	} else if len(nonSys) > 0 {
		b.WriteString("\n## Conversation\n")
		txt, extra := formatMessages(nonSys, maxToolOut)
		b.WriteString(txt)
		atts = append(atts, extra...)
	}

	return strings.TrimSpace(b.String()), atts
}

// BuildDeltaPrompt formats only the new messages added since lastMsgCount for
// an already-initialized browser tab.
func BuildDeltaPrompt(msgs []backend.Message, fromIdx int, maxToolOut int) string {
	p, _ := BuildDeltaPromptWithAttachments(msgs, fromIdx, maxToolOut)
	return p
}

// BuildDeltaPromptWithAttachments formats delta messages and spills oversized
// tool results into .txt attachments so the full output is still available.
func BuildDeltaPromptWithAttachments(msgs []backend.Message, fromIdx int, maxToolOut int) (string, []WireAttachment) {
	if fromIdx < 0 {
		fromIdx = 0
	}
	if fromIdx >= len(msgs) {
		return "", nil
	}
	if maxToolOut <= 0 {
		maxToolOut = DefaultMaxToolOutputChars
	}
	tail := msgs[fromIdx:]

	// Fast path: a single plain user message.
	if len(tail) == 1 && strings.EqualFold(tail[0].Role, "user") {
		return strings.TrimSpace(tail[0].Content), nil
	}
	txt, atts := formatMessages(tail, maxToolOut)
	return strings.TrimSpace(txt), atts
}

// BuildCompactPrompt asks the current browser tab to summarize the conversation
// so a fresh tab can take over with clean context.
func BuildCompactPrompt() string {
	return `Please write a concise, structured handoff summary of our conversation so far so we can continue in a fresh chat tab without losing context.
Include:
1. Overall goal and requirements
2. Files read, created, or modified (with key paths)
3. Important decisions, findings, and current state
4. Exact next steps still remaining

Do NOT call any tools in this reply. Output only the handoff summary.`
}

// BuildRepairPrompt asks the model to fix malformed JSON inside a tool call.
func BuildRepairPrompt(parseErr string) string {
	return fmt.Sprintf(
		"Your previous <apx_tool_call> block was invalid (%s). Please re-emit ONLY the corrected <apx_tool_call>{\"name\":\"...\",\"arguments\":{...}}</apx_tool_call> block(s) with valid JSON.",
		parseErr,
	)
}

func formatToolCatalog(tools []backend.Tool) string {
	type wireTool struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters,omitempty"`
	}
	list := make([]wireTool, 0, len(tools))
	for _, t := range tools {
		wt := wireTool{
			Name:        t.Name,
			Description: t.Description,
		}
		if len(t.Schema) > 0 && json.Valid(t.Schema) {
			wt.Parameters = t.Schema
		}
		list = append(list, wt)
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

func formatMessages(msgs []backend.Message, maxToolOut int) (string, []WireAttachment) {
	var b strings.Builder
	var atts []WireAttachment
	for i, m := range msgs {
		if i > 0 {
			b.WriteString("\n\n")
		}
		role := strings.ToLower(strings.TrimSpace(m.Role))
		switch role {
		case "tool":
			content := m.Content
			if maxToolOut > 0 && len(content) > maxToolOut {
				attName := fmt.Sprintf("apx_tool_result_%d.txt", len(atts)+1)
				attBody := truncateString(content, maxAttachmentChars)
				atts = append(atts, WireAttachment{
					Filename: attName,
					MimeType: "text/plain",
					Content:  attBody,
				})
				previewCap := min(4000, maxToolOut)
				content = content[:previewCap] + fmt.Sprintf("\n...[inline preview truncated; full %d-char output attached as %s]", len(m.Content), attName)
			}
			id := strings.TrimSpace(m.ToolCallID)
			if id != "" {
				fmt.Fprintf(&b, "<apx_tool_result id=%q>\n%s\n</apx_tool_result>", id, content)
			} else {
				fmt.Fprintf(&b, "<apx_tool_result>\n%s\n</apx_tool_result>", content)
			}
		case "assistant":
			if strings.TrimSpace(m.Content) != "" {
				b.WriteString("[ASSISTANT]\n")
				b.WriteString(m.Content)
			}
			for _, tc := range m.ToolCalls {
				b.WriteString("\n")
				fmt.Fprintf(&b, "%s{\"name\":%q,\"arguments\":%s}%s", toolCallOpenTag, tc.Name, string(tc.ArgumentsObject()), toolCallCloseTag)
			}
		case "system", "developer":
			b.WriteString("[SYSTEM]\n")
			b.WriteString(m.Content)
		default:
			b.WriteString("[USER]\n")
			b.WriteString(m.Content)
		}
	}
	return b.String(), atts
}

func truncateString(s string, maxChars int) string {
	if maxChars <= 0 || len(s) <= maxChars {
		return s
	}
	omitted := len(s) - maxChars
	return s[:maxChars] + fmt.Sprintf("\n...[truncated %d chars by apx webchat]", omitted)
}

// TitleHint builds a short recognizable chat title tagged with the thread ID
// so tabs can be identified and recovered in the browser sidebar.
func TitleHint(threadID string, msgs []backend.Message) string {
	shortID := threadID
	if len(shortID) > 10 {
		shortID = shortID[:10]
	}
	snippet := ""
	for _, m := range msgs {
		if strings.EqualFold(m.Role, "user") {
			snippet = strings.TrimSpace(m.Content)
			if idx := strings.IndexAny(snippet, "\r\n"); idx >= 0 {
				snippet = snippet[:idx]
			}
			if len(snippet) > 48 {
				snippet = snippet[:48] + "..."
			}
			break
		}
	}
	if snippet == "" {
		return fmt.Sprintf("[apx:%s]", shortID)
	}
	return fmt.Sprintf("[apx:%s] %s", shortID, snippet)
}
