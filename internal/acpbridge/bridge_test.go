package acpbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/secrets"
)

func runBridgeInteractive(t *testing.T, gw *gateway.Server, fn func(send func(string), readLine func() map[string]any)) {
	t.Helper()
	runBridge(t, New(gw), fn)
}

func runBridgeInteractiveRaw(t *testing.T, gw *gateway.Server, fn func(send func(string), readLine func() map[string]any)) {
	t.Helper()
	runBridgeWithFilter(t, New(gw), false, fn)
}

func runBridge(t *testing.T, bridge *Server, fn func(send func(string), readLine func() map[string]any)) {
	t.Helper()
	runBridgeWithFilter(t, bridge, true, fn)
}

func isAvailableCommandsUpdate(m map[string]any) bool {
	if m["method"] != "session/update" {
		return false
	}
	params, ok := m["params"].(map[string]any)
	if !ok {
		return false
	}
	upd, ok := params["update"].(map[string]any)
	return ok && upd["sessionUpdate"] == "available_commands_update"
}

func runBridgeWithFilter(t *testing.T, bridge *Server, skipAvailableCommands bool, fn func(send func(string), readLine func() map[string]any)) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	done := make(chan error, 1)
	go func() {
		done <- bridge.Serve(context.Background(), inR, outW)
		_ = outW.Close()
	}()

	lines := make(chan map[string]any, 64)
	scanErr := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			var m map[string]any
			if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
				scanErr <- fmt.Errorf("invalid JSON-RPC line %q: %w", sc.Text(), err)
				_, _ = io.Copy(io.Discard, outR)
				close(lines)
				return
			}
			lines <- m
		}
		scanErr <- sc.Err()
		close(lines)
	}()

	send := func(line string) {
		if _, err := io.WriteString(inW, line+"\n"); err != nil {
			t.Fatalf("write rpc line: %v", err)
		}
	}
	readLine := func() map[string]any {
		for {
			m, ok := <-lines
			if !ok {
				t.Fatalf("unexpected EOF reading bridge output (err=%v)", <-scanErr)
			}
			if skipAvailableCommands && isAvailableCommandsUpdate(m) {
				continue
			}
			return m
		}
	}

	fn(send, readLine)
	_ = inW.Close()
	for range lines {
	}
	if err := <-scanErr; err != nil {
		t.Fatalf("read bridge output: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("bridge.Serve failed: %v", err)
	}
}

func TestACPBridgeStdioServerEndToEnd(t *testing.T) {
	upA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"from-account-A\"},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upA.Close()

	upB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"from-account-B\"},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upB.Close()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.ACP.APIKeyHarness = config.APIKeyHarnessBuiltin
	cfg.Accounts = []config.AccountConfig{
		{ID: "mock-a", Name: "a", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, BaseURL: upA.URL + "/v1", AuthStyle: config.AuthNone, ExposeMode: config.ExposeBoth, ModelPrefix: "a-", Models: []string{"gemini-4-neon"}, MaxConcurrency: 8},
		{ID: "mock-b", Name: "b", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, BaseURL: upB.URL + "/v1", AuthStyle: config.AuthNone, ExposeMode: config.ExposeBoth, ModelPrefix: "b-", Models: []string{"gemini-4-neon"}, MaxConcurrency: 8},
	}
	cfg.Routing = []config.RoutingRule{
		{Pattern: "*", Strategy: config.StrategyFailover, AllowCrossAccountRetryOn429: true},
	}
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	gw := gateway.New(dir, cfg, sec, reg, nil)
	t.Cleanup(func() { _ = gw.Usage().Close() })

	// Send initialize, session/new, set model to b-gemini-4-neon, and prompt over stdio
	var allOut bytes.Buffer
	runBridgeInteractive(t, gw, func(send func(string), readLine func() map[string]any) {
		readResp := func(wantID float64) map[string]any {
			for {
				m := readLine()
				raw, _ := json.Marshal(m)
				allOut.Write(raw)
				allOut.WriteByte('\n')
				if id, ok := m["id"].(float64); ok && id == wantID {
					return m
				}
			}
		}

		send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
		_ = readResp(1)

		send(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/tmp"}}`)
		newRes := readResp(2)
		rawNew, _ := json.Marshal(newRes)
		resMap := newRes["result"].(map[string]any)
		sid, _ := resMap["sessionId"].(string)
		if sid == "" {
			t.Fatalf("expected non-empty sessionId in session/new, got: %s", string(rawNew))
		}

		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/set_config_option","params":{"sessionId":%q,"configId":"model","value":"b-gemini-4-neon"}}`, sid))
		setRes := readResp(3)
		rawSet, _ := json.Marshal(setRes)
		res, _ := setRes["result"].(map[string]any)
		opts, okOpts := res["configOptions"].([]any)
		if !okOpts || len(opts) == 0 {
			t.Fatalf("session/set_config_option must return non-empty configOptions (ACP v1 schema), got: %s", string(rawSet))
		}
		first := opts[0].(map[string]any)
		if first["currentValue"] != "b-gemini-4-neon" {
			t.Fatalf("expected updated currentValue b-gemini-4-neon, got %v", first["currentValue"])
		}

		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"hello"}]}}`, sid))
		_ = readResp(4)
	})

	got := allOut.String()
	if !strings.Contains(got, `"a-gemini-4-neon"`) || !strings.Contains(got, `"b-gemini-4-neon"`) || !strings.Contains(got, `"deepseek/gemini-4-neon"`) {
		t.Fatalf("expected both prefixed and provider-pooled models in session/new, got:\n%s", got)
	}
	if strings.Contains(got, `"modelId":"gemini-4-neon"`) {
		t.Fatalf("expected bare trimmed model hidden by default, got:\n%s", got)
	}
	if !strings.Contains(got, "from-account-B") {
		t.Fatalf("expected b-gemini-4-neon routed to account B, got:\n%s", got)
	}
}

func TestACPBridgeThoughtLevelConfigOption(t *testing.T) {
	var seenModel string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		seenModel, _ = body["model"].(string)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok-high\"},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer up.Close()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Catalog.HideBackendQualified = true
	cfg.ACP.ExposeModes = true
	cfg.ACP.APIKeyHarness = config.APIKeyHarnessBuiltin
	cfg.Accounts = []config.AccountConfig{
		{
			ID:             "agy-bb",
			Name:           "bb",
			Kind:           config.KindAPIKey,
			Backend:        "agy",
			Enabled:        true,
			BaseURL:        up.URL + "/v1",
			AuthStyle:      config.AuthNone,
			ExposeMode:     config.ExposePool,
			Models:         []string{"gemini-4-neon", "gemini-4-neon-low", "gemini-4-neon-high"},
			MaxConcurrency: 4,
		},
	}
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	gw := gateway.New(dir, cfg, sec, reg, nil)
	t.Cleanup(func() { _ = gw.Usage().Close() })

	var allOut bytes.Buffer
	var sid1, sid2 string
	runBridgeInteractive(t, gw, func(send func(string), readLine func() map[string]any) {
		send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
		_ = readLine()

		send(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/tmp"}}`)
		newRes := readLine()
		rawNew, _ := json.Marshal(newRes)
		if strings.Contains(string(rawNew), `"name":"Default"`) {
			t.Fatalf("expected synthetic Default thinking option hidden, got: %s", string(rawNew))
		}
		if !strings.Contains(string(rawNew), `"category":"mode"`) || !strings.Contains(string(rawNew), `"bypassPermissions"`) {
			t.Fatalf("expected mode configOption and modes in session/new, got: %s", string(rawNew))
		}
		sid1, _ = newRes["result"].(map[string]any)["sessionId"].(string)

		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":6,"method":"session/set_mode","params":{"sessionId":%q,"modeId":"bypassPermissions"}}`, sid1))
		modeUpd := readLine()
		if modeUpd["method"] != "session/update" {
			t.Fatalf("expected session/update on session/set_mode, got %+v", modeUpd)
		}
		reply6 := readLine()
		if id, _ := reply6["id"].(float64); id != 6 {
			t.Fatalf("expected reply id=6 for session/set_mode, got %+v", reply6)
		}

		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/set_config_option","params":{"sessionId":%q,"configId":"thought_level","value":"high"}}`, sid1))
		setRes := readLine()
		rawSet, _ := json.Marshal(setRes)
		allOut.Write(rawSet)
		allOut.WriteByte('\n')

		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"think hard"}]}}`, sid1))
		for {
			m := readLine()
			raw, _ := json.Marshal(m)
			allOut.Write(raw)
			allOut.WriteByte('\n')
			if id, ok := m["id"].(float64); ok && id == 4 {
				break
			}
		}

		// session/set_model should emit config_option_update notification before replying {}
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":5,"method":"session/set_model","params":{"sessionId":%q,"modelId":"gemini-4-neon"}}`, sid1))
		upd := readLine()
		if upd["method"] != "session/update" {
			t.Fatalf("expected session/update config_option_update on session/set_model, got %+v", upd)
		}
		reply5 := readLine()
		if id, _ := reply5["id"].(float64); id != 5 {
			t.Fatalf("expected reply id=5 after config_option_update, got %+v", reply5)
		}
	})

	// Second independent bridge instance must generate a distinct session ID.
	runBridgeInteractive(t, gw, func(send func(string), readLine func() map[string]any) {
		send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
		_ = readLine()
		send(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/tmp"}}`)
		newRes := readLine()
		sid2, _ = newRes["result"].(map[string]any)["sessionId"].(string)
	})
	if sid1 == "" || sid2 == "" || sid1 == sid2 {
		t.Fatalf("expected distinct session IDs across bridge instances, got sid1=%q sid2=%q", sid1, sid2)
	}

	got := allOut.String()
	if !strings.Contains(got, `"category":"thought_level"`) || !strings.Contains(got, `"currentValue":"high"`) {
		t.Fatalf("expected thought_level configOption with currentValue=high, got:\n%s", got)
	}
	if seenModel != "gemini-4-neon-high" {
		t.Fatalf("expected upstream model resolved to gemini-4-neon-high, got %q", seenModel)
	}
}

// With [acp] expose_modes off (the default), apx shows no Mode menu, starts
// sessions in "default" (forward permission prompts to the host), still honors
// a mode the host sets, and resets sessions saved with the old "auto" default.
func TestACPBridgeModesHiddenByDefault(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{{
		ID: "a", Name: "a", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true,
		BaseURL: "http://127.0.0.1:1/v1", AuthStyle: config.AuthNone, ExposeMode: config.ExposePool,
		Models: []string{"m1"}, MaxConcurrency: 1,
	}}
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	gw := gateway.New(dir, cfg, sec, reg, nil)
	t.Cleanup(func() { _ = gw.Usage().Close() })

	// A session saved by an older apx with the old "auto" default.
	New(gw).saveSession(&bridgeSession{id: "legacy", model: "m1", mode: "auto"})

	var sid string
	bridge := New(gw)
	runBridge(t, bridge, func(send func(string), readLine func() map[string]any) {
		send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
		_ = readLine()
		send(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/tmp"}}`)
		res := readLine()
		raw, _ := json.Marshal(res)
		if strings.Contains(string(raw), `"modes"`) || strings.Contains(string(raw), `"category":"mode"`) {
			t.Fatalf("expected no Mode menu in session/new, got: %s", raw)
		}
		sid, _ = res["result"].(map[string]any)["sessionId"].(string)
		if m := bridge.sess[sid].mode; m != "default" {
			t.Fatalf("expected new session in default mode, got %q", m)
		}

		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/set_mode","params":{"sessionId":%q,"modeId":"plan"}}`, sid))
		_ = readLine() // config_option_update
		_ = readLine() // reply

		send(`{"jsonrpc":"2.0","id":4,"method":"session/load","params":{"sessionId":"legacy","cwd":"/tmp"}}`)
		raw4, _ := json.Marshal(readLine())
		if strings.Contains(string(raw4), `"modes"`) {
			t.Fatalf("expected no Mode menu in session/load, got: %s", raw4)
		}
	})

	if legacy := bridge.sess["legacy"]; legacy == nil || legacy.mode != "default" {
		t.Fatalf("expected legacy auto session reset to default on load, got %+v", legacy)
	}
	// Persist the host-set mode, then reload it in a fresh bridge.
	bridge.saveSession(bridge.sess[sid])
	reloaded, ok := New(gw).loadOrGetSession(sid)
	if !ok || reloaded.mode != "plan" || !reloaded.hostMode {
		t.Fatalf("expected host-set mode plan kept across reload, got %+v", reloaded)
	}
}

func TestACPBridgeCleanModelDisplayNames(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{
			ID: "agy-bb", Name: "bb", Kind: config.KindAPIKey, Backend: "agy", Enabled: true,
			BaseURL: "http://127.0.0.1:1/v1", AuthStyle: config.AuthNone, ExposeMode: config.ExposePool,
			Models:      []string{"gemini-4-neon", "claude-opus-5-5"},
			ModelLabels: map[string]string{"gemini-4-neon": "Gemini 4 Neon", "claude-opus-5-5": "Claude Opus 5.5"},
		},
		{
			ID: "claude-main", Name: "main", Kind: config.KindAPIKey, Backend: "claude", Enabled: true,
			BaseURL: "http://127.0.0.1:1/v1", AuthStyle: config.AuthNone, ExposeMode: config.ExposePool,
			Models:      []string{"fable", "claude-opus-5-5"},
			ModelLabels: map[string]string{"fable": "Fable 5.2", "claude-opus-5-5": "Claude Opus 5.5"},
		},
		{
			ID: "gemini-web:default", Name: "default", Kind: config.KindWebChat, Backend: "gemini-web",
			Enabled: true, ExposeMode: config.ExposePool,
			Models:       []string{"4-neon"},
			ModelLabels:  map[string]string{"4-neon": "4 Neon"},
			ModelEfforts: map[string][]string{"4-neon": {"low", "medium", "high"}},
		},
	}
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	gw := gateway.New(dir, cfg, sec, reg, nil)
	t.Cleanup(func() { _ = gw.Usage().Close() })

	var avail []any
	runBridgeInteractive(t, gw, func(send func(string), readLine func() map[string]any) {
		send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
		_ = readLine()
		send(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/tmp"}}`)
		res := readLine()
		modelsObj := res["result"].(map[string]any)["models"].(map[string]any)
		avail = modelsObj["availableModels"].([]any)
	})

	byID := make(map[string]string)
	for _, raw := range avail {
		m := raw.(map[string]any)
		id := m["modelId"].(string)
		byID[id] = m["name"].(string)
		if id == "gemini-web/4-neon" {
			meta := m["_meta"].(map[string]any)
			levels := meta["reasoningEfforts"].([]any)
			var values []string
			for _, level := range levels {
				values = append(values, level.(map[string]any)["value"].(string))
			}
			if meta["supportsReasoningEffort"] != true || strings.Join(values, ",") != "low,medium,high" {
				t.Fatalf("unexpected Gemini Web reasoning metadata: %v", meta)
			}
		}
	}
	if byID["gemini-web/4-neon"] != "Gemini Web 4 Neon" {
		t.Fatalf("unexpected Gemini Web name: %q", byID["gemini-web/4-neon"])
	}
	if byID["agy/gemini-4-neon"] != "AGY Gemini 4 Neon" {
		t.Fatalf("expected name 'AGY Gemini 4 Neon', got %q", byID["agy/gemini-4-neon"])
	}
	if byID["claude/fable"] != "Claude Fable 5.2" {
		t.Fatalf("expected name 'Claude Fable 5.2', got %q", byID["claude/fable"])
	}
	if byID["agy/claude-opus-5-5"] != "AGY Claude Opus 5.5" {
		t.Fatalf("expected name 'AGY Claude Opus 5.5', got %q", byID["agy/claude-opus-5-5"])
	}
	if byID["claude/claude-opus-5-5"] != "Claude Opus 5.5" {
		t.Fatalf("expected name 'Claude Opus 5.5', got %q", byID["claude/claude-opus-5-5"])
	}
}

func TestACPBridgeAPIKeyToolMarkup(t *testing.T) {
	const fence = "```"
	cases := []struct {
		name   string
		chunks []string
		fail   bool
		// text is assistant text that must be present. absent must not be streamed.
		text   string
		absent string
	}{
		{
			name:   "tool_call",
			chunks: []string{"<tool_call>{\"name\":\"read_file\"}</tool_call>"},
			fail:   true,
			absent: "<tool_call>",
		},
		{
			name:   "function_calls",
			chunks: []string{"<function_calls>\n<invoke name=\"read_file\">\n</invoke>\n</function_calls>"},
			fail:   true,
			absent: "<function_calls>",
		},
		{
			name:   "deepseek",
			chunks: []string{"<｜tool▁calls▁begin｜><｜tool▁call▁begin｜>read_file<｜tool▁calls▁end｜>"},
			fail:   true,
			absent: "tool▁calls▁begin",
		},
		{
			name:   "normal",
			chunks: []string{"the answer is 4"},
			text:   "the answer is 4",
		},
		{
			name:   "fenced",
			chunks: []string{"Example:\n" + fence + "\n<tool_call>{\"name\":\"read_file\"}</tool_call>\n" + fence + "\n"},
			text:   "<tool_call>",
		},
		{
			name:   "split",
			chunks: []string{"<tool_", "call>{\"name\":\"read_file\"}</tool_call>"},
			fail:   true,
			absent: "<tool_",
		},
		{
			name:   "mid sentence",
			chunks: []string{"Wrap the call in a ", "<tool_call> tag like this."},
			text:   "Wrap the call in a <tool_call> tag like this.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				for _, c := range tc.chunks {
					payload, _ := json.Marshal(c)
					_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%s}}]}\n\n", payload)
				}
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"))
				_, _ = w.Write([]byte("data: [DONE]\n\n"))
			}))
			defer up.Close()

			dir := t.TempDir()
			cfg := config.Default()
			cfg.ACP.APIKeyHarness = config.APIKeyHarnessBuiltin
			cfg.Accounts = []config.AccountConfig{{
				ID: "ds", Name: "main", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true,
				BaseURL: up.URL + "/v1", AuthStyle: config.AuthNone, ExposeMode: config.ExposePool,
				Models: []string{"deepseek-chat"}, MaxConcurrency: 2,
			}}
			sec := secrets.NewFileOnly(dir)
			reg, _ := descriptors.LoadRegistry(dir)
			gw := gateway.New(dir, cfg, sec, reg, nil)
			t.Cleanup(func() { _ = gw.Usage().Close() })

			var lines []map[string]any
			runBridgeInteractive(t, gw, func(send func(string), readLine func() map[string]any) {
				send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
				_ = readLine()
				send(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/tmp"}}`)
				newRes := readLine()
				sid, _ := newRes["result"].(map[string]any)["sessionId"].(string)
				send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/set_config_option","params":{"sessionId":%q,"configId":"model","value":"deepseek/deepseek-chat"}}`, sid))
				_ = readLine()
				send(fmt.Sprintf(`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"read the file"}]}}`, sid))
				for {
					m := readLine()
					lines = append(lines, m)
					if id, ok := m["id"].(float64); ok && id == 4 {
						break
					}
				}
			})

			var streamed strings.Builder
			var result map[string]any
			for _, m := range lines {
				if id, ok := m["id"].(float64); ok && id == 4 {
					result = m
					continue
				}
				params, _ := m["params"].(map[string]any)
				update, _ := params["update"].(map[string]any)
				content, _ := update["content"].(map[string]any)
				if text, _ := content["text"].(string); text != "" {
					streamed.WriteString(text)
				}
			}
			got := streamed.String()
			if tc.absent != "" && strings.Contains(got, tc.absent) {
				t.Fatalf("streamed markup %q in:\n%s", tc.absent, got)
			}
			if tc.text != "" && !strings.Contains(got, tc.text) {
				t.Fatalf("missing %q in:\n%s", tc.text, got)
			}
			errObj, _ := result["error"].(map[string]any)
			resObj, _ := result["result"].(map[string]any)
			if tc.fail {
				msg, _ := errObj["message"].(string)
				if msg != toolMarkupMessage {
					t.Fatalf("prompt error %q, result %#v", msg, result)
				}
				if resObj != nil {
					t.Fatalf("failed turn still has a result: %#v", result)
				}
				return
			}
			if errObj != nil {
				t.Fatalf("turn failed: %#v", result)
			}
			if resObj["stopReason"] != "end_turn" {
				t.Fatalf("stopReason %#v", result)
			}
		})
	}
}

func TestACPBridgePerModelThoughtLevelOptions(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{{
		ID:         "claude-main",
		Name:       "main",
		Kind:       config.KindACP,
		Backend:    "claude",
		Enabled:    true,
		ExposeMode: config.ExposePool,
		Models:     []string{"opus", "sonnet", "haiku"},
		ModelEfforts: map[string][]string{
			"opus":   {"low", "medium", "high", "max"},
			"sonnet": {"low", "high"},
		},
	}, {
		ID: "codex-work", Name: "work", Kind: config.KindACP, Backend: "codex", Enabled: true, ExposeMode: config.ExposePool,
		Models:       []string{"gpt-6.3-astra"},
		ModelEfforts: map[string][]string{"gpt-6.3-astra": {"low", "medium", "high", "xhigh", "max", "ultra", "persistent"}},
	}}
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	gw := gateway.New(dir, cfg, sec, reg, nil)

	t.Cleanup(func() { _ = gw.Usage().Close() })

	findThoughtOption := func(opts []any) map[string]any {
		for _, raw := range opts {
			m, _ := raw.(map[string]any)
			if m["category"] == "thought_level" {
				return m
			}
		}
		return nil
	}
	optionValues := func(opt map[string]any) []string {
		rawOpts, _ := opt["options"].([]any)
		vals := make([]string, 0, len(rawOpts))
		for _, raw := range rawOpts {
			m, _ := raw.(map[string]any)
			if m["name"] == "" {
				t.Fatalf("expected non-empty display name on thought_level option %+v", m)
			}
			vals = append(vals, m["value"].(string))
		}
		return vals
	}

	runBridgeInteractive(t, gw, func(send func(string), readLine func() map[string]any) {
		send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
		_ = readLine()

		// session/new defaults to the first sorted model (claude/haiku), which has no reasoning support.
		send(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/tmp"}}`)
		newRes := readLine()["result"].(map[string]any)
		sid := newRes["sessionId"].(string)
		if thought := findThoughtOption(newRes["configOptions"].([]any)); thought != nil {
			t.Fatalf("expected no thought_level configOption for claude/haiku, got %+v", thought)
		}

		// The model list carries each model's own levels, whichever is selected.
		meta := map[string]map[string]any{}
		for _, raw := range newRes["models"].(map[string]any)["availableModels"].([]any) {
			m := raw.(map[string]any)
			meta[m["modelId"].(string)], _ = m["_meta"].(map[string]any)
		}
		if got := meta["claude/haiku"]; got["supportsReasoningEffort"] != false || got["reasoningEfforts"] != nil {
			t.Fatalf("claude/haiku _meta = %+v, want supportsReasoningEffort false and no levels", got)
		}
		wantLevels := map[string][]string{
			"codex/gpt-6.3-astra": {"low", "medium", "high", "xhigh", "max", "ultra", "persistent"},
			"claude/opus":         {"low", "medium", "high", "max"},
			"claude/sonnet":       {"low", "high"},
		}
		wantCurrent := map[string]string{"codex/gpt-6.3-astra": "medium", "claude/opus": "medium", "claude/sonnet": "high"}
		for id, want := range wantLevels {
			got := meta[id]
			levels, _ := got["reasoningEfforts"].([]any)
			var values []string
			for _, raw := range levels {
				level := raw.(map[string]any)
				if level["label"] == "" || level["label"] == nil {
					t.Fatalf("%s level %+v has no label", id, level)
				}
				values = append(values, level["value"].(string))
			}
			if got["supportsReasoningEffort"] != true || strings.Join(values, ",") != strings.Join(want, ",") || got["reasoningEffort"] != wantCurrent[id] {
				t.Fatalf("%s _meta = %+v, want levels %v and current %q", id, got, want, wantCurrent[id])
			}
		}

		// Switching to claude/opus adds thought_level with low,medium,high,max.
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"session/set_config_option","params":{"sessionId":%q,"configId":"model","value":"claude/opus"}}`, sid))
		opusRes := readLine()["result"].(map[string]any)
		thought := findThoughtOption(opusRes["configOptions"].([]any))
		if thought == nil {
			t.Fatalf("expected thought_level configOption for claude/opus, got %+v", opusRes["configOptions"])
		}
		if thought["id"] != "thought_level" || thought["type"] != "select" || thought["currentValue"] == "" {
			t.Fatalf("unexpected thought_level fields: %+v", thought)
		}
		if got := strings.Join(optionValues(thought), ","); got != "low,medium,high,max" {
			t.Fatalf("expected opus effort options low,medium,high,max, got %q", got)
		}

		// Switching to claude/sonnet narrows thought_level to low,high.
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":4,"method":"session/set_config_option","params":{"sessionId":%q,"configId":"model","value":"claude/sonnet"}}`, sid))
		sonnetRes := readLine()["result"].(map[string]any)
		thought = findThoughtOption(sonnetRes["configOptions"].([]any))
		if thought == nil {
			t.Fatalf("expected thought_level configOption for claude/sonnet, got %+v", sonnetRes["configOptions"])
		}
		if got := strings.Join(optionValues(thought), ","); got != "low,high" {
			t.Fatalf("expected sonnet effort options low,high, got %q", got)
		}

		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":6,"method":"session/set_config_option","params":{"sessionId":%q,"configId":"model","value":"codex/gpt-6.3-astra"}}`, sid))
		astra := readLine()["result"].(map[string]any)
		thought = findThoughtOption(astra["configOptions"].([]any))
		if thought == nil || strings.Join(optionValues(thought), ",") != "low,medium,high,xhigh,max,ultra,persistent" {
			t.Fatalf("unexpected Astra thought_level: %+v", thought)
		}

		// Switching back to claude/haiku via session/set_model omits thought_level in config_option_update.
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":5,"method":"session/set_model","params":{"sessionId":%q,"modelId":"claude/haiku"}}`, sid))
		upd := readLine()
		if upd["method"] != "session/update" {
			t.Fatalf("expected session/update on session/set_model, got %+v", upd)
		}
		updObj := upd["params"].(map[string]any)["update"].(map[string]any)
		if updObj["sessionUpdate"] != "config_option_update" {
			t.Fatalf("expected config_option_update, got %+v", updObj)
		}
		if thought := findThoughtOption(updObj["configOptions"].([]any)); thought != nil {
			t.Fatalf("expected no thought_level configOption for claude/haiku, got %+v", thought)
		}
		_ = readLine() // reply for id=5
	})
}

func TestACPBridgeListsSelfPrefixedModelShortID(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{
			ID: "opencode-main", Name: "main", Kind: config.KindAPIKey, Backend: "opencode", Enabled: true,
			BaseURL: "http://127.0.0.1:1/v1", AuthStyle: config.AuthNone, ExposeMode: config.ExposePool,
			Models: []string{"opencode/beam-free", "ollama/dolphin-llama3:8b"},
		},
	}
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	gw := gateway.New(dir, cfg, sec, reg, nil)
	t.Cleanup(func() { _ = gw.Usage().Close() })

	var avail []any
	runBridgeInteractive(t, gw, func(send func(string), readLine func() map[string]any) {
		send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
		_ = readLine()
		send(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/tmp"}}`)
		res := readLine()
		avail = res["result"].(map[string]any)["models"].(map[string]any)["availableModels"].([]any)
	})

	byID := make(map[string]bool)
	for _, raw := range avail {
		byID[raw.(map[string]any)["modelId"].(string)] = true
	}
	if !byID["opencode/beam-free"] {
		t.Fatalf("expected short ID opencode/beam-free in apx acp model list, got %v", byID)
	}
	if byID["opencode/opencode/beam-free"] {
		t.Fatalf("doubled ID must not be listed by apx acp")
	}
	if !byID["opencode/ollama/dolphin-llama3:8b"] {
		t.Fatalf("expected non-matching prefix untouched, got %v", byID)
	}
}

// TestACPBridgeAcceptsSavedDoubledModelID covers hosts that saved the old
// doubled ID. Each model path must accept it, report the listed ID, and route
// to the same account with the agent's own model ID upstream.
func TestACPBridgeAcceptsSavedDoubledModelID(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{
			ID: "opencode-main", Name: "main", Kind: config.KindAPIKey, Backend: "opencode", Enabled: true,
			BaseURL: "http://127.0.0.1:1/v1", AuthStyle: config.AuthNone, ExposeMode: config.ExposePool,
			Models: []string{"opencode/beam-free", "ollama/dolphin-llama3:8b"},
		},
	}
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	gw := gateway.New(dir, cfg, sec, reg, nil)
	t.Cleanup(func() { _ = gw.Usage().Close() })

	const oldID = "opencode/opencode/beam-free"
	const listed = "opencode/beam-free"

	plan, err := gw.Router().Resolve(oldID)
	if err != nil {
		t.Fatalf("Resolve(%s): %v", oldID, err)
	}
	if plan.UpstreamModel != listed || len(plan.CandidateIDs) != 1 || plan.CandidateIDs[0] != "opencode-main" {
		t.Fatalf("old ID routes to upstream %q via %v, want %q via [opencode-main]", plan.UpstreamModel, plan.CandidateIDs, listed)
	}

	// currentValue reports the model option's value from a config_option list.
	currentValue := func(opts any) string {
		t.Helper()
		list, ok := opts.([]any)
		if !ok || len(list) == 0 {
			t.Fatalf("no configOptions in %v", opts)
		}
		return list[0].(map[string]any)["currentValue"].(string)
	}
	assertNoDoubledRow := func(opts any) {
		t.Helper()
		for _, raw := range opts.([]any)[0].(map[string]any)["options"].([]any) {
			if raw.(map[string]any)["value"] == oldID {
				t.Fatalf("doubled ID listed as an option")
			}
		}
	}

	runBridgeInteractive(t, gw, func(send func(string), readLine func() map[string]any) {
		send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
		_ = readLine()
		send(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/tmp"}}`)
		newRes := readLine()["result"].(map[string]any)
		sid := newRes["sessionId"].(string)

		// session/set_model: the host sends the old ID. The update carries the
		// listed ID, then the reply comes back.
		send(`{"jsonrpc":"2.0","id":3,"method":"session/set_model","params":{"sessionId":"` + sid + `","modelId":"` + oldID + `"}}`)
		update := readLine()
		opts := update["params"].(map[string]any)["update"].(map[string]any)["configOptions"]
		if got := currentValue(opts); got != listed {
			t.Fatalf("session/set_model reported current %q, want %q", got, listed)
		}
		assertNoDoubledRow(opts)
		if reply := readLine(); reply["error"] != nil {
			t.Fatalf("session/set_model rejected the old ID: %v", reply["error"])
		}

		// session/set_config_option with configId "model".
		send(`{"jsonrpc":"2.0","id":4,"method":"session/set_config_option","params":{"sessionId":"` + sid + `","configId":"model","value":"` + oldID + `"}}`)
		setOpt := readLine()
		if setOpt["error"] != nil {
			t.Fatalf("session/set_config_option rejected the old ID: %v", setOpt["error"])
		}
		optRes := setOpt["result"].(map[string]any)["configOptions"]
		if got := currentValue(optRes); got != listed {
			t.Fatalf("session/set_config_option reported current %q, want %q", got, listed)
		}
		assertNoDoubledRow(optRes)

		// session/load: a host reopening the session with the old ID stored.
		send(`{"jsonrpc":"2.0","id":5,"method":"session/load","params":{"sessionId":"` + sid + `","cwd":"/tmp"}}`)
		var loadRes map[string]any
		for {
			msg := readLine()
			if msg["id"] != nil {
				loadRes = msg
				break
			}
		}
		if loadRes["error"] != nil {
			t.Fatalf("session/load failed: %v", loadRes["error"])
		}
		models := loadRes["result"].(map[string]any)["models"].(map[string]any)
		if got := models["currentModelId"]; got != listed {
			t.Fatalf("session/load reported current %v, want %q", got, listed)
		}
	})
}
