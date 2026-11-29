package acpbridge

import (
	"errors"
	"strings"
)

// toolMarkupMessage is the session/prompt error when an API-key model writes a
// tool call as text. Those models have no tools on the ACP bridge.
const toolMarkupMessage = "The model tried to call a tool. API-key models have no tools through apx, so pick an agent model for work that needs files or commands."

// errToolMarkup stops the API-key stream. The host sees toolMarkupMessage.
var errToolMarkup = errors.New("api-key model returned tool-call markup")

// Openers are complete once this text begins a line. A shorter prefix is held
// so the markup is not streamed before the line can be judged.
var markupOpeners = []string{
	"<tool_call>",
	"<tool_call ",
	"<function_calls>",
	"<function_calls ",
	"<invoke name=",
	"<｜tool▁calls▁begin｜>",
	"<｜tool▁call▁begin｜>",
	// DeepSeek V4 writes DSML, seen with one bar and with two.
	"<｜DSML｜",
	"<｜｜DSML｜｜",
}

// markupGate drops tool-call markup written as text. Lines inside a fence
// pass through. Turn markup on only for an API-key model.
//
// atLine is true at the start of the reply and after an emitted newline.
// Markup openers and fence marks count only then, so a "<tool_call>" or
// "```" that continues a line is ordinary text.
type markupGate struct {
	on      bool
	pending string
	inFence bool
	fence   string // opening run, such as "```"
	atLine  bool
}

func newMarkupGate(on bool) *markupGate {
	return &markupGate{on: on, atLine: true}
}

// push accepts one stream delta. emit is text safe to show. fail means the
// reply is tool-call markup and emit does not include that markup.
func (g *markupGate) push(delta string) (emit string, fail bool) {
	if !g.on || delta == "" {
		return delta, false
	}
	g.pending += delta
	return g.drain(false)
}

// finish flushes text still held at the end of the stream.
func (g *markupGate) finish() (emit string, fail bool) {
	if !g.on {
		return "", false
	}
	return g.drain(true)
}

func (g *markupGate) drain(end bool) (string, bool) {
	var out strings.Builder
	for g.pending != "" {
		// Mid-line text is not an opener. Emit through the next newline.
		if !g.atLine && !g.inFence {
			n := strings.IndexByte(g.pending, '\n')
			if n < 0 {
				out.WriteString(g.pending)
				g.pending = ""
				return out.String(), false
			}
			out.WriteString(g.pending[:n+1])
			g.pending = g.pending[n+1:]
			g.atLine = true
			continue
		}

		if g.inFence {
			n := strings.IndexByte(g.pending, '\n')
			if n < 0 {
				if end {
					out.WriteString(g.pending)
					g.pending = ""
					g.atLine = false
				}
				return out.String(), false
			}
			line := g.pending[:n+1]
			g.pending = g.pending[n+1:]
			out.WriteString(line)
			g.atLine = true
			if fenceClose(line, g.fence) {
				g.inFence = false
				g.fence = ""
			}
			continue
		}

		n := strings.IndexByte(g.pending, '\n')
		if n < 0 {
			if end {
				if lineStartsWithMarkup(g.pending) {
					g.pending = ""
					return out.String(), true
				}
				out.WriteString(g.pending)
				g.pending = ""
				g.atLine = false
				return out.String(), false
			}
			trim := trimLeftSpace(g.pending)
			if trim == "" || markupPrefix(trim) || fencePrefix(trim) {
				return out.String(), false
			}
			if lineStartsWithMarkup(g.pending) {
				g.pending = ""
				return out.String(), true
			}
			out.WriteString(g.pending)
			g.pending = ""
			g.atLine = false
			return out.String(), false
		}

		line := g.pending[:n+1]
		body := g.pending[:n]
		if lineStartsWithMarkup(body) {
			g.pending = ""
			return out.String(), true
		}
		g.pending = g.pending[n+1:]
		if open, ok := fenceOpen(body); ok {
			g.inFence = true
			g.fence = open
		}
		out.WriteString(line)
		g.atLine = true
	}
	return out.String(), false
}

func lineStartsWithMarkup(line string) bool {
	trim := trimLeftSpace(strings.TrimRight(line, "\r"))
	for _, op := range markupOpeners {
		if strings.HasPrefix(trim, op) {
			return true
		}
	}
	return false
}

func markupPrefix(trim string) bool {
	if lineStartsWithMarkup(trim) {
		return false
	}
	for _, op := range markupOpeners {
		if strings.HasPrefix(op, trim) {
			return true
		}
	}
	return false
}

func trimLeftSpace(s string) string {
	return strings.TrimLeft(s, " \t")
}

func fenceOpen(line string) (string, bool) {
	trim := trimLeftSpace(strings.TrimRight(line, "\r"))
	if len(trim) < 3 {
		return "", false
	}
	mark := trim[0]
	if mark != '`' && mark != '~' {
		return "", false
	}
	i := 0
	for i < len(trim) && trim[i] == mark {
		i++
	}
	if i < 3 {
		return "", false
	}
	return trim[:i], true
}

func fencePrefix(trim string) bool {
	if trim == "" {
		return false
	}
	mark := trim[0]
	if mark != '`' && mark != '~' {
		return false
	}
	for i := 0; i < len(trim); i++ {
		if trim[i] != mark {
			return false
		}
	}
	return true
}

func fenceClose(line, open string) bool {
	if open == "" {
		return false
	}
	trim := strings.TrimRight(trimLeftSpace(strings.TrimRight(line, "\r\n")), " \t")
	if len(trim) < len(open) {
		return false
	}
	for i := 0; i < len(trim); i++ {
		if trim[i] != open[0] {
			return false
		}
	}
	return len(trim) >= len(open)
}
