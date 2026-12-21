package clibackend

import (
	"bufio"
	"context"
	"encoding/json"
	"strings"
)

// cliContext is how full a CLI session's context was after its last turn.
// window is 0 when the agent did not say how large it is.
type cliContext struct{ used, window int }

// parseContextLine reads context fill from one line of Claude Code's
// stream-json output. An assistant event carries the prompt size of its last
// model call (input plus cached tokens), and the result event names each
// model's context window. Other lines and other agents give nothing.
func parseContextLine(line string) (used, window int) {
	if !strings.Contains(line, `"usage"`) && !strings.Contains(line, `"contextWindow"`) {
		return 0, 0
	}
	var obj struct {
		Type    string `json:"type"`
		Parent  string `json:"parent_tool_use_id"`
		Message struct {
			Usage *struct {
				In     int `json:"input_tokens"`
				Create int `json:"cache_creation_input_tokens"`
				Read   int `json:"cache_read_input_tokens"`
			} `json:"usage"`
		} `json:"message"`
		ModelUsage map[string]struct {
			ContextWindow int `json:"contextWindow"`
		} `json:"modelUsage"`
	}
	if json.Unmarshal([]byte(line), &obj) != nil {
		return 0, 0
	}
	switch obj.Type {
	case "assistant":
		if u := obj.Message.Usage; u != nil && obj.Parent == "" {
			used = u.In + u.Create + u.Read
		}
	case "result":
		for _, mu := range obj.ModelUsage {
			window = max(window, mu.ContextWindow)
		}
	}
	return used, window
}

// needsCompact reports whether a session at c is at or past percent of its
// window or at or past tokens. An unknown size never triggers.
func needsCompact(c cliContext, percent, tokens int) bool {
	if c.used <= 0 {
		return false
	}
	if tokens > 0 && c.used >= tokens {
		return true
	}
	return percent > 0 && c.window > 0 && c.used*100 >= c.window*percent
}

// minIdleCompactTokens avoids compacting tiny chats on idle when no smaller
// auto-compact threshold is configured.
const minIdleCompactTokens = 8000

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

// needsIdleCompact reports whether an idle CLI session has enough context to
// compact before its prompt cache expires.
func needsIdleCompact(c cliContext, percent, tokens int) bool {
	if c.used <= 0 {
		return false
	}
	return c.used >= idleCompactFloor(c.window, percent, tokens)
}

// drain reads r to the end, so the process writing to it can finish.
func drain(ctx context.Context, sc *bufio.Scanner) {
	for ctx.Err() == nil && sc.Scan() {
	}
}
