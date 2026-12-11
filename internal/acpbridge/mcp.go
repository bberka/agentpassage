package acpbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/procutil"
)

type mcpSpec struct {
	Name    string
	Type    string // "stdio", "http" or "sse"
	Command string
	Args    []string
	Env     map[string]string
	URL     string
	Headers map[string]string
}

type mcpToolRef struct {
	client   *mcpClient
	origName string
	tool     backend.Tool
}

type mcpClient struct {
	name      string
	transport string
	url       string
	headers   map[string]string

	cmd    *exec.Cmd
	stdin  io.WriteCloser
	writeM sync.Mutex

	http      *http.Client
	sessMu    sync.Mutex
	sessionID string
	stream    io.ReadCloser
	cancel    context.CancelFunc

	sseMu    sync.Mutex
	ssePost  string
	sseReady chan struct{}
	sseOnce  sync.Once
	doneOnce sync.Once
	nextID   atomic.Int64
	pendMu   sync.Mutex
	pending  map[int64]chan mcpResp
	done     chan struct{}
}

type mcpResp struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func parseMCPSpecs(raw []any) []mcpSpec {
	var out []mcpSpec
	seen := make(map[string]bool)
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := m["name"].(string)
		if name == "" || seen[name] {
			continue
		}
		command, _ := m["command"].(string)
		addr, _ := m["url"].(string)
		if addr == "" {
			addr, _ = m["serverUrl"].(string)
		}
		if addr == "" {
			addr, _ = m["httpUrl"].(string)
		}
		kind, _ := m["type"].(string)
		transport := normalizeMCPType(kind, addr)
		if transport == "stdio" {
			if command == "" {
				continue
			}
		} else if addr == "" {
			continue
		}
		seen[name] = true
		var args []string
		if rawArgs, ok := m["args"].([]any); ok {
			for _, a := range rawArgs {
				if s, ok := a.(string); ok {
					args = append(args, s)
				}
			}
		} else if strArgs, ok := m["args"].([]string); ok {
			args = append(args, strArgs...)
		}
		out = append(out, mcpSpec{
			Name:    name,
			Type:    transport,
			Command: command,
			Args:    args,
			Env:     parseMCPEnv(m["env"]),
			URL:     addr,
			Headers: parseMCPHeaders(m["headers"]),
		})
	}
	return out
}

// normalizeMCPType maps the transport names hosts and configs use onto the
// three apx implements. A URL means a remote server even without a type.
func normalizeMCPType(kind, addr string) string {
	kind = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(kind), "-", ""))
	switch kind {
	case "sse":
		return "sse"
	case "http", "streamablehttp":
		return "http"
	case "stdio":
		return "stdio"
	}
	if addr != "" {
		return "http"
	}
	return "stdio"
}

func parseMCPEnv(raw any) map[string]string { return parseMCPPairs(raw) }

func parseMCPHeaders(raw any) map[string]string { return parseMCPPairs(raw) }

func parseMCPPairs(raw any) map[string]string {
	out := make(map[string]string)
	switch v := raw.(type) {
	case []any:
		for _, item := range v {
			if pair, ok := item.(map[string]any); ok {
				k, _ := pair["name"].(string)
				val, _ := pair["value"].(string)
				if k != "" {
					out[k] = val
				}
			}
		}
	case []map[string]string:
		for _, pair := range v {
			if k := pair["name"]; k != "" {
				out[k] = pair["value"]
			}
		}
	case map[string]any:
		for k, val := range v {
			if s, ok := val.(string); ok {
				out[k] = s
			}
		}
	case map[string]string:
		maps.Copy(out, v)
	}
	return out
}

func startMCPClient(ctx context.Context, spec mcpSpec, cwd string) (*mcpClient, []backend.Tool, error) {
	var (
		c   *mcpClient
		err error
	)
	switch spec.Type {
	case "http", "sse":
		c, err = startRemoteMCPClient(ctx, spec)
	default:
		c, err = startStdioMCPClient(spec, cwd)
	}
	if err != nil {
		return nil, nil, err
	}

	initCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := c.call(initCtx, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]string{"name": "apx", "version": "0.1.0"},
	}); err != nil {
		c.close()
		return nil, nil, err
	}
	_ = c.notify("notifications/initialized", nil)

	listRes, err := c.call(initCtx, "tools/list", map[string]any{})
	if err != nil {
		c.close()
		return nil, nil, err
	}
	var listed struct {
		Tools []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(listRes, &listed); err != nil {
		c.close()
		return nil, nil, err
	}
	tools := make([]backend.Tool, 0, len(listed.Tools))
	for _, t := range listed.Tools {
		if t.Name == "" {
			continue
		}
		tools = append(tools, backend.Tool{
			Name:        t.Name,
			Description: t.Description,
			Schema:      t.InputSchema,
		})
	}
	return c, tools, nil
}

func startStdioMCPClient(spec mcpSpec, cwd string) (*mcpClient, error) {
	cmd := procutil.HideWindow(exec.Command(spec.Command, spec.Args...))
	if cwd != "" {
		cmd.Dir = cwd
	}
	if len(spec.Env) > 0 {
		env := os.Environ()
		for k, v := range spec.Env {
			env = append(env, k+"="+v)
		}
		cmd.Env = env
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &mcpClient{
		name:      spec.Name,
		transport: "stdio",
		cmd:       cmd,
		stdin:     stdin,
		pending:   make(map[int64]chan mcpResp),
		done:      make(chan struct{}),
	}
	go c.readLoop(stdout)
	return c, nil
}

// startRemoteMCPClient prepares a Streamable HTTP or SSE client. An SSE
// client opens the event stream first; its first endpoint event gives the URL
// that JSON-RPC messages are posted to.
func startRemoteMCPClient(ctx context.Context, spec mcpSpec) (*mcpClient, error) {
	c := &mcpClient{
		name:      spec.Name,
		transport: spec.Type,
		url:       spec.URL,
		headers:   spec.Headers,
		http:      &http.Client{},
		pending:   make(map[int64]chan mcpResp),
		done:      make(chan struct{}),
		sseReady:  make(chan struct{}),
	}
	if spec.Type != "sse" {
		return c, nil
	}
	streamCtx, cancel := context.WithCancel(ctx)
	c.cancel = cancel
	req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, spec.URL, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	for k, v := range spec.Headers {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("mcp SSE %s: %s", spec.URL, resp.Status)
	}
	c.stream = resp.Body
	go c.sseLoop(resp.Body)
	return c, nil
}

func (c *mcpClient) readLoop(r io.Reader) {
	defer c.closeDone()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line != "" {
			c.dispatch([]byte(line))
		}
	}
	c.failPending()
}

func (c *mcpClient) sseLoop(r io.Reader) {
	defer c.closeDone()
	_ = consumeSSE(r, func(event, data string) bool {
		switch event {
		case "endpoint":
			c.setEndpoint(data)
		case "message":
			if !json.Valid([]byte(data)) {
				c.setEndpoint(data)
				return false
			}
			c.dispatch([]byte(data))
		}
		return false
	})
	c.failPending()
}

func (c *mcpClient) setEndpoint(raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	target := raw
	if base, err := url.Parse(c.url); err == nil {
		if u, err := url.Parse(raw); err == nil {
			target = base.ResolveReference(u).String()
		}
	}
	c.sseMu.Lock()
	c.ssePost = target
	c.sseMu.Unlock()
	c.sseOnce.Do(func() { close(c.sseReady) })
}

func (c *mcpClient) dispatch(raw []byte) {
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &msg) != nil || len(msg.ID) == 0 {
		return
	}
	resp, ok := responseFor(msg.ID, msg.Result, msg.Error)
	if !ok {
		return
	}
	var id int64
	if json.Unmarshal(msg.ID, &id) != nil {
		return
	}
	c.pendMu.Lock()
	ch, waiting := c.pending[id]
	delete(c.pending, id)
	c.pendMu.Unlock()
	if waiting {
		ch <- resp
	}
}

func responseFor(rawID, result json.RawMessage, errResp *struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}) (mcpResp, bool) {
	var id int64
	if json.Unmarshal(rawID, &id) != nil {
		return mcpResp{}, false
	}
	return mcpResp{Result: result, Error: errResp}, true
}

func (c *mcpClient) failPending() {
	c.pendMu.Lock()
	for id, ch := range c.pending {
		delete(c.pending, id)
		close(ch)
	}
	c.pendMu.Unlock()
}

func (c *mcpClient) closeDone() {
	c.doneOnce.Do(func() { close(c.done) })
}

func (c *mcpClient) notify(method string, params any) error {
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		msg["params"] = params
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if c.transport != "stdio" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return c.post(ctx, raw)
	}
	c.writeM.Lock()
	defer c.writeM.Unlock()
	_, err = c.stdin.Write(append(raw, '\n'))
	return err
}

func (c *mcpClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	raw, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return nil, err
	}
	if c.transport == "http" {
		return c.httpCall(ctx, raw, id)
	}

	ch := make(chan mcpResp, 1)
	c.pendMu.Lock()
	c.pending[id] = ch
	c.pendMu.Unlock()

	if c.transport == "sse" {
		if err := c.post(ctx, raw); err != nil {
			c.forget(id)
			return nil, err
		}
	} else {
		c.writeM.Lock()
		_, err = c.stdin.Write(append(raw, '\n'))
		c.writeM.Unlock()
		if err != nil {
			c.forget(id)
			return nil, err
		}
	}

	select {
	case <-ctx.Done():
		c.forget(id)
		return nil, ctx.Err()
	case resp, ok := <-ch:
		if !ok {
			return nil, errors.New("mcp server closed")
		}
		return mcpResult(resp)
	}
}

func (c *mcpClient) forget(id int64) {
	c.pendMu.Lock()
	delete(c.pending, id)
	c.pendMu.Unlock()
}

func (c *mcpClient) post(ctx context.Context, raw []byte) error {
	target := c.url
	if c.transport == "sse" {
		select {
		case <-c.sseReady:
		case <-c.done:
			return errors.New("mcp server closed")
		case <-ctx.Done():
			return ctx.Err()
		}
		c.sseMu.Lock()
		target = c.ssePost
		c.sseMu.Unlock()
	}
	resp, err := c.doPost(ctx, target, raw)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	c.captureSession(resp)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("mcp POST %s: %s %s", target, resp.Status, strings.TrimSpace(string(body)))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

func (c *mcpClient) doPost(ctx context.Context, target string, raw []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	c.sessMu.Lock()
	sessionID := c.sessionID
	c.sessMu.Unlock()
	if sessionID != "" {
		req.Header.Set("Mcp-Session-Id", sessionID)
	}
	return c.http.Do(req)
}

func (c *mcpClient) captureSession(resp *http.Response) {
	if id := resp.Header.Get("Mcp-Session-Id"); id != "" {
		c.sessMu.Lock()
		c.sessionID = id
		c.sessMu.Unlock()
	}
}

func (c *mcpClient) httpCall(ctx context.Context, raw []byte, id int64) (json.RawMessage, error) {
	resp, err := c.doPost(ctx, c.url, raw)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	c.captureSession(resp)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("mcp POST %s: %s %s", c.url, resp.Status, strings.TrimSpace(string(body)))
	}
	if strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		var found *mcpResp
		err := consumeSSE(resp.Body, func(event, data string) bool {
			if event != "message" {
				return false
			}
			r, ok := decodeMCPResponse([]byte(data), id)
			if !ok {
				return false
			}
			found = &r
			return true
		})
		if err != nil {
			return nil, err
		}
		if found == nil {
			return nil, errors.New("mcp: no response in event stream")
		}
		return mcpResult(*found)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return nil, err
	}
	r, ok := decodeMCPResponse(body, id)
	if !ok {
		return nil, fmt.Errorf("mcp: response did not match request %d", id)
	}
	return mcpResult(r)
}

func decodeMCPResponse(raw []byte, id int64) (mcpResp, bool) {
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &msg) != nil {
		return mcpResp{}, false
	}
	var got int64
	if len(msg.ID) == 0 || json.Unmarshal(msg.ID, &got) != nil || got != id {
		return mcpResp{}, false
	}
	return mcpResp{Result: msg.Result, Error: msg.Error}, true
}

func mcpResult(resp mcpResp) (json.RawMessage, error) {
	if resp.Error != nil {
		return nil, fmt.Errorf("mcp error %d: %s", resp.Error.Code, resp.Error.Message)
	}
	return resp.Result, nil
}

// consumeSSE reads server-sent events until the stream ends or handle returns
// true.
func consumeSSE(r io.Reader, handle func(event, data string) bool) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	event := ""
	var data []string
	flush := func() bool {
		if len(data) == 0 {
			event = ""
			return false
		}
		payload := strings.Join(data, "\n")
		data = nil
		ev := event
		event = ""
		if ev == "" {
			ev = "message"
		}
		return handle(ev, payload)
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if flush() {
				return nil
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			event = value
		case "data":
			data = append(data, value)
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	flush()
	return nil
}

func (c *mcpClient) callTool(ctx context.Context, name string, args json.RawMessage) (string, error) {
	var parsed any = map[string]any{}
	if len(args) > 0 && json.Valid(args) {
		_ = json.Unmarshal(args, &parsed)
	}
	res, err := c.call(ctx, "tools/call", map[string]any{
		"name":      name,
		"arguments": parsed,
	})
	if err != nil {
		return "", err
	}
	var out struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			MimeType string `json:"mimeType"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return string(res), nil
	}
	var parts []string
	for _, block := range out.Content {
		switch block.Type {
		case "text":
			if block.Text != "" {
				parts = append(parts, block.Text)
			}
		case "image":
			parts = append(parts, fmt.Sprintf("[image: %s]", block.MimeType))
		default:
			if block.Text != "" {
				parts = append(parts, block.Text)
			}
		}
	}
	text := strings.Join(parts, "\n")
	if out.IsError {
		if text == "" {
			text = "tool returned an error"
		}
		return "", errors.New(text)
	}
	return text, nil
}

func (c *mcpClient) close() {
	if c.cancel != nil {
		c.cancel()
	}
	if c.stream != nil {
		_ = c.stream.Close()
	}
	if c.stdin != nil {
		_ = c.stdin.Close()
	}
	if c.cmd != nil {
		select {
		case <-c.done:
		case <-time.After(500 * time.Millisecond):
			if c.cmd.Process != nil {
				_ = c.cmd.Process.Kill()
			}
		}
		_ = c.cmd.Wait()
	}
	c.closeDone()
	c.failPending()
}

func sanitizeToolName(server, tool string, used map[string]bool) string {
	raw := "mcp__" + server + "__" + tool
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	name := b.String()
	if len(name) > 64 {
		name = name[:64]
	}
	base := name
	for i := 2; used[name]; i++ {
		suffix := fmt.Sprintf("_%d", i)
		if len(base)+len(suffix) > 64 {
			name = base[:64-len(suffix)] + suffix
		} else {
			name = base + suffix
		}
	}
	used[name] = true
	return name
}
