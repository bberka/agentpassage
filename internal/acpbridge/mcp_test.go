package acpbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type testRPCRequest struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func testRPCResult(method string) any {
	switch method {
	case "initialize":
		return map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]string{"name": "demo", "version": "1.0"},
		}
	case "tools/list":
		return map[string]any{"tools": []map[string]any{{
			"name":        "ping",
			"description": "Echo a message",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{"msg": map[string]any{"type": "string"}},
			},
		}}}
	case "tools/call":
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": "pong:hi"}},
		}
	}
	return map[string]any{}
}

func decodeTestRPC(t *testing.T, r *http.Request) testRPCRequest {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	var req testRPCRequest
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatalf("decode body %q: %v", body, err)
	}
	return req
}

func writeTestRPC(w http.ResponseWriter, req testRPCRequest) {
	out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": testRPCResult(req.Method)})
	_, _ = w.Write(out)
}

func httpMCPSpec(url string) mcpSpec {
	return mcpSpec{Name: "demo", Type: "http", URL: url}
}

func TestMCPClientStreamableHTTPJSON(t *testing.T) {
	var mu sync.Mutex
	var auths, accepts, sessions []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := decodeTestRPC(t, r)
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		accepts = append(accepts, r.Header.Get("Accept"))
		if req.Method != "initialize" {
			sessions = append(sessions, r.Header.Get("Mcp-Session-Id"))
		}
		mu.Unlock()
		if len(req.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if req.Method == "initialize" {
			w.Header().Set("Mcp-Session-Id", "sess-json")
		}
		w.Header().Set("Content-Type", "application/json")
		writeTestRPC(w, req)
	}))
	defer srv.Close()

	specs := parseMCPSpecs([]any{map[string]any{
		"name": "demo", "type": "http", "url": srv.URL,
		"headers": []any{map[string]any{"name": "Authorization", "value": "Bearer tok"}},
	}})
	if len(specs) != 1 || specs[0].Type != "http" {
		t.Fatalf("parseMCPSpecs = %+v, want one http server", specs)
	}

	c, tools, err := startMCPClient(context.Background(), specs[0], "")
	if err != nil {
		t.Fatalf("startMCPClient: %v", err)
	}
	defer c.close()
	if len(tools) != 1 || tools[0].Name != "ping" {
		t.Fatalf("tools = %+v, want ping", tools)
	}
	out, err := c.callTool(context.Background(), "ping", json.RawMessage(`{"msg":"hi"}`))
	if err != nil || out != "pong:hi" {
		t.Fatalf("callTool = %q, %v; want pong:hi", out, err)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, a := range auths {
		if a != "Bearer tok" {
			t.Errorf("Authorization = %q, want Bearer tok", a)
		}
	}
	for _, a := range accepts {
		if !strings.Contains(a, "application/json") || !strings.Contains(a, "text/event-stream") {
			t.Errorf("Accept = %q, want JSON and event-stream", a)
		}
	}
	if len(sessions) == 0 {
		t.Fatal("expected a request after initialize")
	}
	for _, s := range sessions {
		if s != "sess-json" {
			t.Errorf("Mcp-Session-Id = %q, want sess-json", s)
		}
	}
}

func TestMCPClientStreamableHTTPEventStream(t *testing.T) {
	var mu sync.Mutex
	var sessions []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := decodeTestRPC(t, r)
		mu.Lock()
		if req.Method != "initialize" {
			sessions = append(sessions, r.Header.Get("Mcp-Session-Id"))
		}
		mu.Unlock()
		if len(req.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if req.Method == "initialize" {
			w.Header().Set("Mcp-Session-Id", "sess-sse-body")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": testRPCResult(req.Method)})
		fmt.Fprintf(w, "event: message\ndata: %s\n\n", out)
	}))
	defer srv.Close()

	c, tools, err := startMCPClient(context.Background(), httpMCPSpec(srv.URL), "")
	if err != nil {
		t.Fatalf("startMCPClient: %v", err)
	}
	defer c.close()
	if len(tools) != 1 {
		t.Fatalf("tools = %+v, want one", tools)
	}
	out, err := c.callTool(context.Background(), "ping", json.RawMessage(`{"msg":"hi"}`))
	if err != nil || out != "pong:hi" {
		t.Fatalf("callTool = %q, %v; want pong:hi", out, err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, s := range sessions {
		if s != "sess-sse-body" {
			t.Errorf("Mcp-Session-Id = %q, want sess-sse-body", s)
		}
	}
}

func TestMCPClientSSE(t *testing.T) {
	url, auths := newSSEMCPTestServer(t)
	c, tools, err := startMCPClient(context.Background(), mcpSpec{
		Name:    "demo",
		Type:    "sse",
		URL:     url,
		Headers: map[string]string{"Authorization": "Bearer sse-token"},
	}, "")
	if err != nil {
		t.Fatalf("startMCPClient: %v", err)
	}
	defer c.close()
	if len(tools) != 1 || tools[0].Name != "ping" {
		t.Fatalf("tools = %+v, want ping", tools)
	}
	out, err := c.callTool(context.Background(), "ping", json.RawMessage(`{"msg":"hi"}`))
	if err != nil || out != "pong:hi" {
		t.Fatalf("callTool = %q, %v; want pong:hi", out, err)
	}
	seen := auths()
	if len(seen) == 0 {
		t.Fatal("expected the SSE server to receive requests")
	}
	for _, a := range seen {
		if a != "Bearer sse-token" {
			t.Errorf("Authorization = %q, want Bearer sse-token", a)
		}
	}
}

// newSSEMCPTestServer serves the legacy HTTP+SSE transport: GET /sse opens the
// event stream and POST /messages carries JSON-RPC. The returned function
// reports the Authorization headers received so far.
func newSSEMCPTestServer(t *testing.T) (string, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	record := func(r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
	}
	messages := make(chan string, 16)

	mux := http.NewServeMux()
	mux.HandleFunc("/sse", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		fmt.Fprint(w, "event: endpoint\ndata: /messages\n\n")
		if fl != nil {
			fl.Flush()
		}
		for {
			select {
			case msg := <-messages:
				fmt.Fprintf(w, "event: message\ndata: %s\n\n", msg)
				if fl != nil {
					fl.Flush()
				}
			case <-r.Context().Done():
				return
			}
		}
	})
	mux.HandleFunc("/messages", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		req := decodeTestRPC(t, r)
		if len(req.ID) > 0 {
			out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": testRPCResult(req.Method)})
			messages <- string(out)
		}
		w.WriteHeader(http.StatusAccepted)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL + "/sse", func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}
