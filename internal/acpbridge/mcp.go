package acpbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
)

type mcpSpec struct {
	Name    string
	Command string
	Args    []string
	Env     map[string]string
}

type mcpToolRef struct {
	client   *mcpClient
	origName string
	tool     backend.Tool
}

type mcpClient struct {
	name   string
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	writeM sync.Mutex
	nextID atomic.Int64

	pendMu  sync.Mutex
	pending map[int64]chan mcpResp
	done    chan struct{}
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
		command, _ := m["command"].(string)
		if name == "" || command == "" || seen[name] {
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
		env := parseMCPEnv(m["env"])
		out = append(out, mcpSpec{Name: name, Command: command, Args: args, Env: env})
	}
	return out
}

func parseMCPEnv(raw any) map[string]string {
	env := make(map[string]string)
	switch v := raw.(type) {
	case []any:
		for _, item := range v {
			if pair, ok := item.(map[string]any); ok {
				k, _ := pair["name"].(string)
				val, _ := pair["value"].(string)
				if k != "" {
					env[k] = val
				}
			}
		}
	case []map[string]string:
		for _, pair := range v {
			if k := pair["name"]; k != "" {
				env[k] = pair["value"]
			}
		}
	case map[string]any:
		for k, val := range v {
			if s, ok := val.(string); ok {
				env[k] = s
			}
		}
	case map[string]string:
		for k, val := range v {
			env[k] = val
		}
	}
	return env
}

func startMCPClient(ctx context.Context, spec mcpSpec, cwd string) (*mcpClient, []backend.Tool, error) {
	cmd := exec.Command(spec.Command, spec.Args...)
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
		return nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}

	c := &mcpClient{
		name:    spec.Name,
		cmd:     cmd,
		stdin:   stdin,
		pending: make(map[int64]chan mcpResp),
		done:    make(chan struct{}),
	}
	go c.readLoop(stdout)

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

func (c *mcpClient) readLoop(r io.Reader) {
	defer close(c.done)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(line), &msg) != nil || len(msg.ID) == 0 {
			continue
		}
		var id int64
		if json.Unmarshal(msg.ID, &id) != nil {
			continue
		}
		c.pendMu.Lock()
		ch, ok := c.pending[id]
		delete(c.pending, id)
		c.pendMu.Unlock()
		if ok {
			ch <- mcpResp{Result: msg.Result, Error: msg.Error}
		}
	}
	c.pendMu.Lock()
	for id, ch := range c.pending {
		delete(c.pending, id)
		close(ch)
	}
	c.pendMu.Unlock()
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
	ch := make(chan mcpResp, 1)
	c.pendMu.Lock()
	c.pending[id] = ch
	c.pendMu.Unlock()

	c.writeM.Lock()
	_, err = c.stdin.Write(append(raw, '\n'))
	c.writeM.Unlock()
	if err != nil {
		c.pendMu.Lock()
		delete(c.pending, id)
		c.pendMu.Unlock()
		return nil, err
	}

	select {
	case <-ctx.Done():
		c.pendMu.Lock()
		delete(c.pending, id)
		c.pendMu.Unlock()
		return nil, ctx.Err()
	case resp, ok := <-ch:
		if !ok {
			return nil, errors.New("mcp server closed")
		}
		if resp.Error != nil {
			return nil, fmt.Errorf("mcp error %d: %s", resp.Error.Code, resp.Error.Message)
		}
		return resp.Result, nil
	}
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
	_ = c.stdin.Close()
	select {
	case <-c.done:
	case <-time.After(500 * time.Millisecond):
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
	}
	_ = c.cmd.Wait()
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
