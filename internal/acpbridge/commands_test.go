package acpbridge

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/secrets"
)

// TestHelperCommandAgent is an ACP agent that offers a command as soon as a
// session opens and replies with the session and the prompt it received.
func TestHelperCommandAgent(t *testing.T) {
	if os.Getenv("APX_TEST_COMMAND_AGENT") != "1" {
		return
	}
	out := func(v map[string]any) {
		v["jsonrpc"] = "2.0"
		b, _ := json.Marshal(v)
		fmt.Println(string(b))
	}
	update := func(sid any, u map[string]any) {
		out(map[string]any{"method": "session/update", "params": map[string]any{"sessionId": sid, "update": u}})
	}
	sessions := 0
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var m struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params struct {
				SessionID string `json:"sessionId"`
				Prompt    []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			} `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		switch m.Method {
		case "session/new":
			sessions++
			sid := fmt.Sprintf("up-%d", sessions)
			// Before the reply, the earliest an agent can send it.
			update(sid, map[string]any{"sessionUpdate": "available_commands_update", "availableCommands": []any{
				map[string]any{"name": "compact", "description": "Compact", "input": map[string]any{"hint": "focus"}},
			}})
			out(map[string]any{"id": m.ID, "result": map[string]any{"sessionId": sid}})
		case "session/prompt":
			update(m.Params.SessionID, map[string]any{"sessionUpdate": "agent_message_chunk",
				"content": map[string]any{"type": "text", "text": m.Params.SessionID + ":" + m.Params.Prompt[0].Text}})
			out(map[string]any{"id": m.ID, "result": map[string]any{"stopReason": "end_turn"}})
		default:
			out(map[string]any{"id": m.ID, "result": map[string]any{}})
		}
	}
	os.Exit(0)
}

// The host gets the agent's own commands before the first prompt, a typed
// command reaches the same session unchanged, and another provider's model
// takes the commands off the list.
func TestAgentCommandsPassThrough(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{ID: "agent", Name: "agent", Kind: config.KindACP, Backend: "custom-acp", Enabled: true, MaxConcurrency: 1,
			ExposeMode: config.ExposePrefix, ModelPrefix: "agent-", Models: []string{"m1"},
			CustomCommand: []string{os.Args[0], "-test.run=TestHelperCommandAgent"},
			CustomEnv:     map[string]string{"APX_TEST_COMMAND_AGENT": "1"}},
		{ID: "api", Name: "api", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, MaxConcurrency: 1,
			ExposeMode: config.ExposePrefix, ModelPrefix: "api-", Models: []string{"m2"},
			BaseURL: "http://127.0.0.1:1/v1", AuthStyle: config.AuthNone},
	}
	reg, _ := descriptors.LoadRegistry(dir)
	gw := gateway.New(dir, cfg, secrets.NewFileOnly(dir), reg, nil)
	defer func() { _ = gw.Usage().Close() }()
	defer gw.ACP().Close()

	runBridgeInteractiveRaw(t, gw, func(send func(string), readLine func() map[string]any) {
		// read returns the next update of a kind, or the reply to a request.
		read := func(want string) map[string]any {
			for {
				msg := readLine()
				if msg["error"] != nil {
					t.Fatalf("error: %v", msg)
				}
				if want == "reply" && msg["result"] != nil {
					return msg["result"].(map[string]any)
				}
				params, _ := msg["params"].(map[string]any)
				if u, _ := params["update"].(map[string]any); u["sessionUpdate"] == want {
					return u
				}
			}
		}
		// A skill in the project: its list must not reach the host before the
		// agent's own, or a host that looks for /compact in the first list
		// would stop at the skills.
		project := t.TempDir()
		skill := filepath.Join(project, ".agents", "skills", "demo", "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(skill), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(skill, []byte("---\nname: demo\ndescription: Demo skill\n---\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		send(`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"` + filepath.ToSlash(project) + `"}}`)
		sid := read("reply")["sessionId"].(string)
		send(`{"jsonrpc":"2.0","id":2,"method":"session/set_config_option","params":{"sessionId":"` + sid + `","configId":"model","value":"agent-m1"}}`)

		commands := read("available_commands_update")["availableCommands"].([]any)
		got, _ := json.Marshal(commands)
		if !strings.HasPrefix(string(got), `[{"description":"Compact","input":{"hint":"focus"},"name":"compact"}`) {
			t.Fatalf("first command list = %s", got)
		}

		send(`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"` + sid + `","prompt":[{"type":"text","text":"/compact keep tests"}]}}`)
		content := read("agent_message_chunk")["content"].(map[string]any)
		if content["text"] != "up-1:/compact keep tests" {
			t.Fatalf("agent received %q", content["text"])
		}
		read("reply")

		send(`{"jsonrpc":"2.0","id":4,"method":"session/set_model","params":{"sessionId":"` + sid + `","modelId":"api-m2"}}`)
		left := read("available_commands_update")["availableCommands"].([]any)
		if len(left) != 2 || left[0].(map[string]any)["name"] != "compact" || left[1].(map[string]any)["name"] != "$demo" {
			t.Fatalf("API model should offer synthetic compact and the skill, got %v", left)
		}
	})
}

// TestHelperNoCompactAgent is an ACP agent (like agy/Gemini) that advertises no
// /compact command and replies with its session ID and prompt text.
func TestHelperNoCompactAgent(t *testing.T) {
	if os.Getenv("APX_TEST_NO_COMPACT_AGENT") != "1" {
		return
	}
	out := func(v map[string]any) {
		v["jsonrpc"] = "2.0"
		b, _ := json.Marshal(v)
		fmt.Println(string(b))
	}
	update := func(sid any, u map[string]any) {
		out(map[string]any{"method": "session/update", "params": map[string]any{"sessionId": sid, "update": u}})
	}
	sessions := 0
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var m struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params struct {
				SessionID string `json:"sessionId"`
				Prompt    []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			} `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		switch m.Method {
		case "session/new":
			sessions++
			sid := fmt.Sprintf("up-%d", sessions)
			out(map[string]any{"id": m.ID, "result": map[string]any{"sessionId": sid}})
		case "session/prompt":
			text := m.Params.Prompt[0].Text
			reply := m.Params.SessionID + ":" + text
			if strings.Contains(text, "Summarize the conversation so far") {
				focus := ""
				if idx := strings.Index(text, "Focus especially on:"); idx >= 0 {
					focus = " " + strings.TrimSpace(text[idx:])
				}
				reply = "SUMMARY(" + m.Params.SessionID + ")" + focus
			}
			update(m.Params.SessionID, map[string]any{"sessionUpdate": "agent_message_chunk",
				"content": map[string]any{"type": "text", "text": reply}})
			out(map[string]any{"id": m.ID, "result": map[string]any{"stopReason": "end_turn"}})
		default:
			out(map[string]any{"id": m.ID, "result": map[string]any{}})
		}
	}
	os.Exit(0)
}

func TestSyntheticCompactSummarizesAndResetsUpstreamSession(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{ID: "gemini-agent", Name: "gemini-agent", Kind: config.KindACP, Backend: "custom-acp", Enabled: true, MaxConcurrency: 1,
			ExposeMode: config.ExposePrefix, ModelPrefix: "gem-", Models: []string{"m1"},
			CustomCommand: []string{os.Args[0], "-test.run=TestHelperNoCompactAgent"},
			CustomEnv:     map[string]string{"APX_TEST_NO_COMPACT_AGENT": "1"}},
	}
	reg, _ := descriptors.LoadRegistry(dir)
	gw := gateway.New(dir, cfg, secrets.NewFileOnly(dir), reg, nil)
	defer func() { _ = gw.Usage().Close() }()
	defer gw.ACP().Close()

	runBridgeInteractiveRaw(t, gw, func(send func(string), readLine func() map[string]any) {
		read := func(want string) map[string]any {
			for {
				msg := readLine()
				if msg["error"] != nil {
					t.Fatalf("error: %v", msg)
				}
				if want == "reply" && msg["result"] != nil {
					return msg["result"].(map[string]any)
				}
				params, _ := msg["params"].(map[string]any)
				if u, _ := params["update"].(map[string]any); u["sessionUpdate"] == want {
					return u
				}
			}
		}

		project := t.TempDir()
		send(`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"` + filepath.ToSlash(project) + `"}}`)
		sid := read("reply")["sessionId"].(string)

		// Even though the upstream agent never sent available_commands_update,
		// the bridge must advertise synthetic /compact so hosts like T3 Code allow it.
		commands := read("available_commands_update")["availableCommands"].([]any)
		if len(commands) != 1 || commands[0].(map[string]any)["name"] != "compact" {
			t.Fatalf("expected synthetic compact command, got %v", commands)
		}

		// Turn 1 runs in up-1.
		send(`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"` + sid + `","prompt":[{"type":"text","text":"build auth"}]}}`)
		t1 := read("agent_message_chunk")["content"].(map[string]any)["text"].(string)
		if !strings.HasPrefix(t1, "up-1:") {
			t.Fatalf("turn 1 should run in up-1, got %q", t1)
		}
		read("reply")

		// Synthetic /compact runs summarization on warm up-1 with the focus hint,
		// replaces history, and drops up-1.
		send(`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"` + sid + `","prompt":[{"type":"text","text":"/compact keep auth notes"}]}}`)
		compacted := read("agent_message_chunk")["content"].(map[string]any)["text"].(string)
		if !strings.HasPrefix(compacted, "Context compacted.\n\nSUMMARY(up-1)") || !strings.Contains(compacted, "Focus especially on: keep auth notes") {
			t.Fatalf("unexpected synthetic compact reply: %q", compacted)
		}
		read("reply")

		// Turn 2 must open a fresh upstream session up-2 seeded with the compacted summary.
		send(`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"` + sid + `","prompt":[{"type":"text","text":"next step"}]}}`)
		t2 := read("agent_message_chunk")["content"].(map[string]any)["text"].(string)
		if !strings.HasPrefix(t2, "up-2:") {
			t.Fatalf("turn 2 after synthetic compact should open fresh up-2, got %q", t2)
		}
		if !strings.Contains(t2, "SUMMARY(up-1)") || !strings.Contains(t2, "next step") {
			t.Fatalf("turn 2 should carry compacted summary and new prompt, got %q", t2)
		}
		read("reply")
	})
}
