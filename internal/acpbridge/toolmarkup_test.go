package acpbridge

import (
	"strings"
	"testing"
)

type markupCase struct {
	name  string
	parts []string
	emit  string
	fail  bool
}

func markupCases() []markupCase {
	return []markupCase{
		{name: "prose", parts: []string{"hello ", "there"}, emit: "hello there", fail: false},
		{name: "tool_call", parts: []string{"<tool_call>{\"name\":\"read\"}</tool_call>"}, emit: "", fail: true},
		{name: "function_calls", parts: []string{"<function_calls>\n<invoke name=\"read\">\n</invoke>\n</function_calls>"}, emit: "", fail: true},
		{name: "deepseek dsml", parts: []string{"I'll look.\n\n<｜DSML｜function_calls>\n<｜DSML｜invoke name=\"terminal\">"}, emit: "I'll look.\n\n", fail: true},
		{name: "deepseek dsml two bars", parts: []string{"I'll look.\n\n<｜｜DSML", "｜｜ calls> <｜｜DSML｜｜ invoke name=\"terminal\">"}, emit: "I'll look.\n\n", fail: true},
		{name: "dsml mid-sentence", parts: []string{"DeepSeek writes <｜DSML｜invoke> tags.\n"}, emit: "DeepSeek writes <｜DSML｜invoke> tags.\n", fail: false},
		{name: "deepseek", parts: []string{"<｜tool▁calls▁begin｜>read<｜tool▁calls▁end｜>"}, emit: "", fail: true},
		{name: "split", parts: []string{"<tool_", "call>{\"name\":\"read\"}"}, emit: "", fail: true},
		{name: "fenced", parts: []string{"See\n```\n<tool_call>{\"name\":\"read\"}</tool_call>\n```\n"}, emit: "See\n```\n<tool_call>{\"name\":\"read\"}</tool_call>\n```\n", fail: false},
		{name: "inline", parts: []string{"Models sometimes write <tool_call> tags."}, emit: "Models sometimes write <tool_call> tags.", fail: false},
		{name: "prose then line", parts: []string{"ok\n", "<tool_call>x</tool_call>"}, emit: "ok\n", fail: true},
		{name: "mid sentence", parts: []string{"Wrap the call in a ", "<tool_call> tag like this."}, emit: "Wrap the call in a <tool_call> tag like this.", fail: false},
		{name: "markup after mid line", parts: []string{"Sure.", "\n", "<tool_", "call>{}"}, emit: "Sure.\n", fail: true},
		{name: "midline fence chunk", parts: []string{"see ", "```", "\n<tool_call>{}"}, emit: "see ```\n", fail: true},
	}
}

func TestMarkupGate(t *testing.T) {
	for _, tc := range markupCases() {
		t.Run(tc.name, func(t *testing.T) {
			got, fail := runMarkup(tc.parts)
			if fail != tc.fail || got != tc.emit {
				t.Fatalf("fail=%v emit=%q, want fail=%v emit=%q", fail, got, tc.fail, tc.emit)
			}
		})
	}

	off := newMarkupGate(false)
	emit, fail := off.push("<tool_call>x</tool_call>")
	if fail || emit != "<tool_call>x</tool_call>" {
		t.Fatalf("disabled gate changed the reply: fail=%v emit=%q", fail, emit)
	}
}

func TestMarkupGateOneRunePerDelta(t *testing.T) {
	sentence := "Wrap the call in a <tool_call> tag like this."
	if emit, fail := runMarkup(splitRunes(sentence)); fail || emit != sentence {
		t.Fatalf("char deltas: fail=%v emit=%q", fail, emit)
	}

	for _, tc := range markupCases() {
		t.Run(tc.name, func(t *testing.T) {
			whole := strings.Join(tc.parts, "")
			wantEmit, wantFail := runMarkup([]string{whole})
			gotEmit, gotFail := runMarkup(splitRunes(whole))
			if gotFail != wantFail || gotEmit != wantEmit {
				t.Fatalf("per rune fail=%v emit=%q, whole fail=%v emit=%q", gotFail, gotEmit, wantFail, wantEmit)
			}
			if gotFail != tc.fail || gotEmit != tc.emit {
				t.Fatalf("per rune fail=%v emit=%q, want fail=%v emit=%q", gotFail, gotEmit, tc.fail, tc.emit)
			}
		})
	}
}

func runMarkup(parts []string) (string, bool) {
	g := newMarkupGate(true)
	var got string
	for _, p := range parts {
		emit, bad := g.push(p)
		got += emit
		if bad {
			return got, true
		}
	}
	emit, bad := g.finish()
	return got + emit, bad
}

func splitRunes(s string) []string {
	out := make([]string, 0, len(s))
	for _, r := range s {
		out = append(out, string(r))
	}
	return out
}
