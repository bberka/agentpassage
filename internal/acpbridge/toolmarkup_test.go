package acpbridge

import "testing"

func TestMarkupGate(t *testing.T) {
	cases := []struct {
		name  string
		parts []string
		emit  string
		fail  bool
	}{
		{name: "prose", parts: []string{"hello ", "there"}, emit: "hello there", fail: false},
		{name: "tool_call", parts: []string{"<tool_call>{\"name\":\"read\"}</tool_call>"}, emit: "", fail: true},
		{name: "function_calls", parts: []string{"<function_calls>\n<invoke name=\"read\">\n</invoke>\n</function_calls>"}, emit: "", fail: true},
		{name: "deepseek", parts: []string{"<｜tool▁calls▁begin｜>read<｜tool▁calls▁end｜>"}, emit: "", fail: true},
		{name: "split", parts: []string{"<tool_", "call>{\"name\":\"read\"}"}, emit: "", fail: true},
		{name: "fenced", parts: []string{"See\n```\n<tool_call>{\"name\":\"read\"}</tool_call>\n```\n"}, emit: "See\n```\n<tool_call>{\"name\":\"read\"}</tool_call>\n```\n", fail: false},
		{name: "inline", parts: []string{"Models sometimes write <tool_call> tags."}, emit: "Models sometimes write <tool_call> tags.", fail: false},
		{name: "prose then line", parts: []string{"ok\n", "<tool_call>x</tool_call>"}, emit: "ok\n", fail: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newMarkupGate(true)
			var got string
			var fail bool
			for _, p := range tc.parts {
				emit, bad := g.push(p)
				got += emit
				if bad {
					fail = true
					break
				}
			}
			if !fail {
				emit, bad := g.finish()
				got += emit
				fail = bad
			}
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
