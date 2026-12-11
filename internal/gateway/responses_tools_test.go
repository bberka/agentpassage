package gateway_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/secrets"
)

// responsesToolGateway serves one API-key model whose upstream records every
// request and replies with the SSE events reply returns for that turn.
func responsesToolGateway(t *testing.T, reply func(turn int) []map[string]any) (string, func() []map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var bodies []map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		bodies = append(bodies, body)
		turn := len(bodies) - 1
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ev := range reply(turn) {
			raw, _ := json.Marshal(ev)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(upstream.Close)

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Server.LocalKey = "admin-key"
	cfg.Accounts = []config.AccountConfig{{
		ID: "openai-main", Name: "main", Kind: config.KindAPIKey, Backend: "openai",
		BaseURL: upstream.URL + "/v1", AuthStyle: config.AuthNone, Enabled: true,
		Models: []string{"m"}, MaxConcurrency: 4,
	}}
	reg, _ := descriptors.LoadRegistry(dir)
	ts := httptest.NewServer(gateway.New(dir, cfg, secrets.NewFileOnly(dir), reg, nil).Handler())
	t.Cleanup(ts.Close)
	return ts.URL, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return append([]map[string]any(nil), bodies...)
	}
}

func textDelta(text string) map[string]any {
	return map[string]any{"choices": []any{map[string]any{
		"delta": map[string]any{"content": text},
	}}}
}

func toolCallDelta(index int, id, name, arguments string) map[string]any {
	fn := map[string]any{"arguments": arguments}
	if name != "" {
		fn["name"] = name
	}
	call := map[string]any{"index": index, "function": fn}
	if id != "" {
		call["id"], call["type"] = id, "function"
	}
	return map[string]any{"choices": []any{map[string]any{
		"delta": map[string]any{"tool_calls": []any{call}},
	}}}
}

func finishDelta(reason string) map[string]any {
	return map[string]any{"choices": []any{map[string]any{
		"delta": map[string]any{}, "finish_reason": reason,
	}}}
}

func shellTools() []any {
	return []any{map[string]any{
		"type": "function", "name": "shell", "description": "run a command",
		"parameters": map[string]any{
			"type":       "object",
			"properties": map[string]any{"cmd": map[string]any{"type": "string"}},
			"required":   []any{"cmd"},
		},
	}}
}

type responsesEvent struct {
	name string
	data map[string]any
}

func parseResponsesEvents(t *testing.T, out string) []responsesEvent {
	t.Helper()
	var events []responsesEvent
	name := ""
	for line := range strings.SplitSeq(out, "\n") {
		if n, ok := strings.CutPrefix(line, "event: "); ok {
			name = n
			continue
		}
		raw, ok := strings.CutPrefix(line, "data: ")
		if !ok || raw == "[DONE]" {
			continue
		}
		var data map[string]any
		if err := json.Unmarshal([]byte(raw), &data); err != nil {
			t.Fatalf("bad event JSON %q: %v", raw, err)
		}
		events = append(events, responsesEvent{name: name, data: data})
	}
	return events
}

func eventIndex(events []responsesEvent, name string) int {
	for i, ev := range events {
		if ev.name == name {
			return i
		}
	}
	return -1
}

func object(t *testing.T, v any, what string) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%s = %#v, want an object", what, v)
	}
	return m
}

func array(t *testing.T, v any, what string) []any {
	t.Helper()
	a, ok := v.([]any)
	if !ok {
		t.Fatalf("%s = %#v, want an array", what, v)
	}
	return a
}

func stringField(t *testing.T, m map[string]any, key, what string) string {
	t.Helper()
	s, _ := m[key].(string)
	if s == "" {
		t.Fatalf("%s has no %q: %#v", what, key, m)
	}
	return s
}

func responseOutputItems(t *testing.T, body map[string]any) []any {
	t.Helper()
	return array(t, body["output"], "response.output")
}

// Tool definitions, tool_choice and prior function calls and their outputs all
// reach an API-key backend in its chat completions shape.
func TestResponsesPassesToolDefinitionsAndFunctionCallOutput(t *testing.T) {
	url, bodies := responsesToolGateway(t, func(int) []map[string]any {
		return []map[string]any{textDelta("done"), finishDelta("stop")}
	})
	body := map[string]any{
		"model": "openai/m",
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": []any{
				map[string]any{"type": "input_text", "text": "list files"},
			}},
			map[string]any{"type": "function_call", "call_id": "call_old", "name": "shell", "arguments": `{"cmd":"ls"}`},
			map[string]any{"type": "function_call_output", "call_id": "call_old", "output": "a.go\nb.go"},
		},
		"tools":       shellTools(),
		"tool_choice": map[string]any{"type": "function", "name": "shell"},
	}
	raw, _ := json.Marshal(body)
	status, out := call(t, "POST", url+"/v1/responses", "admin-key", string(raw))
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, out)
	}

	sent := bodies()
	if len(sent) != 1 {
		t.Fatalf("upstream got %d requests, want 1", len(sent))
	}
	tools := array(t, sent[0]["tools"], "upstream tools")
	if len(tools) != 1 {
		t.Fatalf("upstream tools = %#v, want one function", tools)
	}
	fn := object(t, object(t, tools[0], "upstream tool")["function"], "upstream tool function")
	if fn["name"] != "shell" || fn["description"] != "run a command" {
		t.Errorf("upstream tool = %#v", fn)
	}
	params := object(t, fn["parameters"], "upstream tool parameters")
	if params["type"] != "object" {
		t.Errorf("upstream tool parameters = %#v", params)
	}
	choice := object(t, sent[0]["tool_choice"], "upstream tool_choice")
	if name := stringField(t, object(t, choice["function"], "tool_choice function"), "name", "tool_choice function"); name != "shell" {
		t.Errorf("tool_choice = %#v", choice)
	}

	msgs := array(t, sent[0]["messages"], "upstream messages")
	if len(msgs) != 3 {
		t.Fatalf("upstream messages = %#v, want user, assistant tool call and tool result", msgs)
	}
	if role := object(t, msgs[0], "message 0")["role"]; role != "user" {
		t.Errorf("message 0 role = %v, want user", role)
	}
	assistant := object(t, msgs[1], "message 1")
	toolCalls := array(t, assistant["tool_calls"], "assistant tool_calls")
	if assistant["role"] != "assistant" || len(toolCalls) != 1 {
		t.Fatalf("message 1 = %#v, want one assistant tool call", assistant)
	}
	callFn := object(t, object(t, toolCalls[0], "assistant tool call")["function"], "assistant tool call function")
	if toolCalls[0].(map[string]any)["id"] != "call_old" || callFn["name"] != "shell" || callFn["arguments"] != `{"cmd":"ls"}` {
		t.Errorf("assistant tool call = %#v", toolCalls[0])
	}
	result := object(t, msgs[2], "message 2")
	if result["role"] != "tool" || result["tool_call_id"] != "call_old" || result["content"] != "a.go\nb.go" {
		t.Errorf("tool result = %#v", result)
	}

	var reply map[string]any
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatal(err)
	}
	if reply["output_text"] != "done" {
		t.Errorf("response.output_text = %v, want done", reply["output_text"])
	}
}

// A non-streaming response carries a function_call item the host can run.
func TestResponsesNonStreamingFunctionCall(t *testing.T) {
	url, _ := responsesToolGateway(t, func(int) []map[string]any {
		return []map[string]any{
			toolCallDelta(0, "call_new", "shell", `{"cmd":`),
			toolCallDelta(0, "", "", `"ls"}`),
			finishDelta("tool_calls"),
		}
	})
	body := map[string]any{"model": "openai/m", "input": "list files", "tools": shellTools()}
	raw, _ := json.Marshal(body)
	status, out := call(t, "POST", url+"/v1/responses", "admin-key", string(raw))
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, out)
	}

	var reply map[string]any
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatal(err)
	}
	items := responseOutputItems(t, reply)
	if len(items) != 1 {
		t.Fatalf("response.output = %#v, want only the function call", items)
	}
	item := object(t, items[0], "response.output[0]")
	if item["type"] != "function_call" || item["status"] != "completed" {
		t.Fatalf("response.output[0] = %#v, want a completed function_call", item)
	}
	if item["call_id"] != "call_new" || item["name"] != "shell" {
		t.Errorf("function call = %#v", item)
	}
	if item["arguments"] != `{"cmd":"ls"}` {
		t.Errorf("function arguments = %v", item["arguments"])
	}
	if stringField(t, item, "id", "function call") == "" {
		t.Errorf("function call has no item id: %#v", item)
	}
}

// Streaming responses open the function call item, stream its arguments, close
// it and repeat it in response.completed, which is what Codex reads.
func TestResponsesStreamingFunctionCallEvents(t *testing.T) {
	url, _ := responsesToolGateway(t, func(int) []map[string]any {
		return []map[string]any{
			toolCallDelta(0, "call_new", "shell", `{"cmd":`),
			toolCallDelta(0, "", "", `"ls"}`),
			finishDelta("tool_calls"),
		}
	})
	body := map[string]any{"model": "openai/m", "input": "list files", "stream": true, "tools": shellTools()}
	raw, _ := json.Marshal(body)
	status, out := call(t, "POST", url+"/v1/responses", "admin-key", string(raw))
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, out)
	}
	events := parseResponsesEvents(t, out)

	var added, done map[string]any
	var deltaArgs, doneArgs string
	for _, ev := range events {
		switch ev.name {
		case "response.output_item.added":
			item := object(t, ev.data["item"], "added item")
			if item["type"] == "function_call" {
				added = item
			}
		case "response.function_call_arguments.delta":
			deltaArgs += stringField(t, ev.data, "delta", "arguments delta")
		case "response.function_call_arguments.done":
			doneArgs = stringField(t, ev.data, "arguments", "arguments done")
		case "response.output_item.done":
			item := object(t, ev.data["item"], "done item")
			if item["type"] == "function_call" {
				done = item
			}
		}
	}
	if added == nil || done == nil {
		t.Fatalf("no function_call item was opened and closed: %s", out)
	}
	if added["call_id"] != "call_new" || added["name"] != "shell" || added["status"] != "in_progress" {
		t.Errorf("opened item = %#v", added)
	}
	if deltaArgs != `{"cmd":"ls"}` {
		t.Errorf("streamed arguments = %q", deltaArgs)
	}
	if doneArgs != `{"cmd":"ls"}` || done["arguments"] != `{"cmd":"ls"}` {
		t.Errorf("finished arguments = %q, item = %#v", doneArgs, done)
	}
	if done["call_id"] != "call_new" || done["status"] != "completed" {
		t.Errorf("finished item = %#v", done)
	}
	if added["id"] != done["id"] || added["id"] == "" {
		t.Errorf("item ids changed: added %v, done %v", added["id"], done["id"])
	}

	addedPos := eventIndex(events, "response.output_item.added")
	deltaPos := eventIndex(events, "response.function_call_arguments.delta")
	donePos := eventIndex(events, "response.function_call_arguments.done")
	itemDonePos := eventIndex(events, "response.output_item.done")
	completedPos := eventIndex(events, "response.completed")
	if !(addedPos < deltaPos && deltaPos < donePos && donePos < itemDonePos && itemDonePos < completedPos) {
		t.Errorf("event order = added %d, delta %d, done %d, item done %d, completed %d",
			addedPos, deltaPos, donePos, itemDonePos, completedPos)
	}
	if eventIndex(events, "response.content_part.added") >= 0 {
		t.Errorf("a tool-only reply opened an empty message item")
	}

	completed := object(t, events[completedPos].data["response"], "completed response")
	items := responseOutputItems(t, completed)
	if len(items) != 1 {
		t.Fatalf("completed output = %#v, want the function call", items)
	}
	if item := object(t, items[0], "completed output[0]"); item["type"] != "function_call" || item["arguments"] != `{"cmd":"ls"}` {
		t.Errorf("completed function call = %#v", item)
	}
}

func functionCallFollowUp(previousID, callID string) map[string]any {
	return map[string]any{
		"model":                "openai/m",
		"previous_response_id": previousID,
		"input": []any{
			map[string]any{"type": "function_call_output", "call_id": callID, "output": "a.go\nb.go"},
		},
		"tools": shellTools(),
	}
}

// A follow-up turn answers the stored function call with its output, so the
// provider sees the assistant tool call and the tool result in order.
func TestResponsesFunctionCallOutputFollowUp(t *testing.T) {
	url, bodies := responsesToolGateway(t, func(turn int) []map[string]any {
		if turn == 0 {
			return []map[string]any{
				toolCallDelta(0, "call_new", "shell", `{"cmd":"ls"}`),
				finishDelta("tool_calls"),
			}
		}
		return []map[string]any{textDelta("all done"), finishDelta("stop")}
	})
	firstBody := map[string]any{"model": "openai/m", "input": "list files", "tools": shellTools()}
	raw, _ := json.Marshal(firstBody)
	status, out := call(t, "POST", url+"/v1/responses", "admin-key", string(raw))
	if status != http.StatusOK {
		t.Fatalf("first response: %d %s", status, out)
	}
	var first map[string]any
	if err := json.Unmarshal([]byte(out), &first); err != nil {
		t.Fatal(err)
	}
	respID := stringField(t, first, "id", "first response")
	items := responseOutputItems(t, first)
	callItem := object(t, items[0], "first response output[0]")
	callID := stringField(t, callItem, "call_id", "first function call")

	next := functionCallFollowUp(respID, callID)
	raw, _ = json.Marshal(next)
	status, out = call(t, "POST", url+"/v1/responses", "admin-key", string(raw))
	if status != http.StatusOK {
		t.Fatalf("follow-up: %d %s", status, out)
	}

	sent := bodies()
	if len(sent) != 2 {
		t.Fatalf("upstream got %d requests, want 2", len(sent))
	}
	msgs := array(t, sent[1]["messages"], "follow-up messages")
	if len(msgs) != 3 {
		t.Fatalf("follow-up messages = %#v, want user, assistant tool call and tool result", msgs)
	}
	assistant := object(t, msgs[1], "follow-up assistant")
	toolCalls := array(t, assistant["tool_calls"], "follow-up assistant tool_calls")
	if len(toolCalls) != 1 {
		t.Fatalf("follow-up assistant = %#v", assistant)
	}
	call := object(t, toolCalls[0], "follow-up tool call")
	if call["id"] != callID {
		t.Errorf("stored tool call id = %v, want %v", call["id"], callID)
	}
	result := object(t, msgs[2], "follow-up tool result")
	if result["role"] != "tool" || result["tool_call_id"] != callID || result["content"] != "a.go\nb.go" {
		t.Errorf("follow-up tool result = %#v", result)
	}

	var reply map[string]any
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatal(err)
	}
	if reply["output_text"] != "all done" {
		t.Errorf("follow-up output_text = %v", reply["output_text"])
	}
}

// The same follow-up works when the client streams its next turn.
func TestResponsesFunctionCallOutputFollowUpStreams(t *testing.T) {
	url, bodies := responsesToolGateway(t, func(turn int) []map[string]any {
		if turn == 0 {
			return []map[string]any{
				toolCallDelta(0, "call_new", "shell", `{"cmd":"ls"}`),
				finishDelta("tool_calls"),
			}
		}
		return []map[string]any{textDelta("all done"), finishDelta("stop")}
	})
	firstBody := map[string]any{"model": "openai/m", "input": "list files", "tools": shellTools()}
	raw, _ := json.Marshal(firstBody)
	status, out := call(t, "POST", url+"/v1/responses", "admin-key", string(raw))
	if status != http.StatusOK {
		t.Fatalf("first response: %d %s", status, out)
	}
	var first map[string]any
	if err := json.Unmarshal([]byte(out), &first); err != nil {
		t.Fatal(err)
	}
	respID := stringField(t, first, "id", "first response")
	callID := stringField(t, object(t, responseOutputItems(t, first)[0], "first response output[0]"), "call_id", "first function call")

	next := functionCallFollowUp(respID, callID)
	next["stream"] = true
	raw, _ = json.Marshal(next)
	status, out = call(t, "POST", url+"/v1/responses", "admin-key", string(raw))
	if status != http.StatusOK {
		t.Fatalf("follow-up: %d %s", status, out)
	}
	events := parseResponsesEvents(t, out)
	var delta string
	completedPos := -1
	for i, ev := range events {
		switch ev.name {
		case "response.output_text.delta":
			delta += stringField(t, ev.data, "delta", "text delta")
		case "response.completed":
			completedPos = i
		}
	}
	if delta != "all done" {
		t.Errorf("streamed follow-up text = %q", delta)
	}
	if completedPos < 0 {
		t.Fatalf("no response.completed: %s", out)
	}
	completed := object(t, events[completedPos].data["response"], "completed follow-up")
	if completed["output_text"] != "all done" {
		t.Errorf("completed follow-up output_text = %v", completed["output_text"])
	}

	sent := bodies()
	if len(sent) != 2 {
		t.Fatalf("upstream got %d requests, want 2", len(sent))
	}
	msgs := array(t, sent[1]["messages"], "follow-up messages")
	if len(msgs) != 3 {
		t.Fatalf("follow-up messages = %#v, want user, assistant tool call and tool result", msgs)
	}
	result := object(t, msgs[2], "follow-up tool result")
	if result["role"] != "tool" || result["tool_call_id"] != callID {
		t.Errorf("follow-up tool result = %#v", result)
	}
}
