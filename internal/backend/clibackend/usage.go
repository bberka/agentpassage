package clibackend

import (
	"encoding/json"
	"strings"

	"github.com/bberka/agentpassage/internal/backend"
)

// parseUsageLine reads the token usage a CLI reports in its JSON output, so a
// turn is recorded with real counts instead of estimates. Claude-style
// stream-json agents (Claude Code, agy) put an Anthropic usage block on each
// assistant message and on the final result; Codex puts its counts on the
// turn.completed event. Anthropic-style input_tokens excludes the cached
// input, while Codex and OpenAI-style prompt_tokens already include it. Lines
// without usage give nil.
func parseUsageLine(line string) *backend.Usage {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "{") || !strings.Contains(trimmed, `"usage"`) {
		return nil
	}
	var obj struct {
		Type    string `json:"type"`
		Parent  string `json:"parent_tool_use_id"`
		Message struct {
			Usage json.RawMessage `json:"usage"`
		} `json:"message"`
		Usage json.RawMessage `json:"usage"`
	}
	if json.Unmarshal([]byte(trimmed), &obj) != nil {
		return nil
	}
	raw := obj.Usage
	switch obj.Type {
	case "assistant":
		// A sub-agent's model call is not this turn's prompt size.
		if obj.Parent != "" {
			return nil
		}
		raw = obj.Message.Usage
	case "result", "turn.completed":
		// raw stays obj.Usage
	default:
		return nil
	}
	if len(raw) == 0 {
		return nil
	}
	var u struct {
		In         int `json:"input_tokens"`
		Out        int `json:"output_tokens"`
		Read       int `json:"cache_read_input_tokens"`
		Create     int `json:"cache_creation_input_tokens"`
		CachedIn   int `json:"cached_input_tokens"`
		Prompt     int `json:"prompt_tokens"`
		Completion int `json:"completion_tokens"`
		Details    struct {
			Cached int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	}
	if json.Unmarshal(raw, &u) != nil {
		return nil
	}
	prompt, completion := u.In, u.Out
	cacheIncluded := false // OpenAI-style counts already contain the cached input
	if prompt == 0 && u.Prompt > 0 {
		prompt, completion, cacheIncluded = u.Prompt, u.Completion, true
	}
	read := max(u.Read, u.CachedIn, u.Details.Cached)
	if obj.Type == "turn.completed" {
		cacheIncluded = true // Codex input_tokens counts the cached input too
	}
	if !cacheIncluded {
		prompt += read + u.Create
	}
	if prompt+completion+u.Create == 0 {
		return nil
	}
	return &backend.Usage{
		PromptTokens:     prompt,
		CompletionTokens: completion,
		TotalTokens:      prompt + completion,
		CacheReadTokens:  read,
		CacheWriteTokens: u.Create,
	}
}
