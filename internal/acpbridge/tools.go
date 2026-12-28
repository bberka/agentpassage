package acpbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/procutil"
)

const (
	maxToolOutBytes = 64 * 1024
)

// maxToolRounds caps how many tool-calling rounds one API-key ACP turn may run
// before apx forces a final wrap-up response with tools disabled.
var maxToolRounds = 100

type clientCaps struct {
	ReadTextFile  bool
	WriteTextFile bool
	Terminal      bool
}

type hostCallFunc func(ctx context.Context, method string, params any) (json.RawMessage, error)
type notifyFunc func(method string, params any)

type toolRuntime struct {
	sessionID   string
	cwd         string
	dataDir     string
	guard       *pathGuard
	caps        clientCaps
	callHost    hostCallFunc
	notify      notifyFunc
	permMode    string
	acpMode     string
	permHandler func(context.Context, backend.PermissionRequest) backend.PermissionDecision
	allowAlways map[string]bool

	ownsMCP    bool
	mcpClients []*mcpClient
	mcpTools   map[string]mcpToolRef
}

func mcpCacheKey(specs []mcpSpec, cwd string) string {
	raw, _ := json.Marshal(struct {
		Cwd   string    `json:"cwd"`
		Specs []mcpSpec `json:"specs"`
	}{Cwd: cwd, Specs: specs})
	return string(raw)
}

func mcpClientsAlive(clients []*mcpClient) bool {
	for _, c := range clients {
		if c.done != nil {
			select {
			case <-c.done:
				return false
			default:
			}
		}
	}
	return true
}

func newToolRuntimeForSession(
	mcpCtx context.Context,
	bs *bridgeSession,
	sessionID, cwd, dataDir string,
	caps clientCaps,
	callHost hostCallFunc,
	notify notifyFunc,
	permMode, acpMode string,
	permHandler func(context.Context, backend.PermissionRequest) backend.PermissionDecision,
	allowAlways map[string]bool,
	mcpServers []any,
) *toolRuntime {
	if allowAlways == nil {
		allowAlways = make(map[string]bool)
	}
	rt := &toolRuntime{
		sessionID:   sessionID,
		cwd:         cwd,
		dataDir:     dataDir,
		guard:       newPathGuard(dataDir),
		caps:        caps,
		callHost:    callHost,
		notify:      notify,
		permMode:    permMode,
		acpMode:     acpMode,
		permHandler: permHandler,
		allowAlways: allowAlways,
		ownsMCP:     bs == nil,
		mcpTools:    make(map[string]mcpToolRef),
	}
	specs := parseMCPSpecs(mcpServers)
	if len(specs) == 0 {
		if bs != nil {
			bs.closeMCPCache()
		}
		return rt
	}
	key := mcpCacheKey(specs, cwd)
	if bs != nil {
		bs.mcpCacheMu.Lock()
		if bs.mcpCacheKey == key && len(bs.mcpClients) > 0 && mcpClientsAlive(bs.mcpClients) {
			rt.mcpClients = bs.mcpClients
			rt.mcpTools = bs.mcpTools
			bs.mcpCacheMu.Unlock()
			return rt
		}
		oldClients := bs.mcpClients
		bs.mcpClients = nil
		bs.mcpTools = nil
		bs.mcpCacheKey = ""
		bs.mcpCacheMu.Unlock()
		for _, c := range oldClients {
			c.close()
		}
	}
	used := make(map[string]bool)
	for _, t := range rt.builtinTools() {
		used[t.Name] = true
	}
	for _, spec := range specs {
		client, tools, err := startMCPClient(mcpCtx, spec, cwd)
		if err != nil {
			continue
		}
		rt.mcpClients = append(rt.mcpClients, client)
		for _, t := range tools {
			exposed := sanitizeToolName(spec.Name, t.Name, used)
			orig := t.Name
			t.Name = exposed
			rt.mcpTools[exposed] = mcpToolRef{client: client, origName: orig, tool: t}
		}
	}
	if bs != nil && len(rt.mcpClients) > 0 {
		bs.mcpCacheMu.Lock()
		if bs.mcpCacheKey == key && len(bs.mcpClients) > 0 && mcpClientsAlive(bs.mcpClients) {
			dups := rt.mcpClients
			rt.mcpClients = bs.mcpClients
			rt.mcpTools = bs.mcpTools
			bs.mcpCacheMu.Unlock()
			for _, c := range dups {
				c.close()
			}
			return rt
		}
		oldClients := bs.mcpClients
		bs.mcpCacheKey = key
		bs.mcpClients = rt.mcpClients
		bs.mcpTools = rt.mcpTools
		bs.mcpCacheMu.Unlock()
		for _, c := range oldClients {
			c.close()
		}
	}
	return rt
}

func (rt *toolRuntime) close() {
	if !rt.ownsMCP {
		return
	}
	for _, c := range rt.mcpClients {
		c.close()
	}
}

func (rt *toolRuntime) builtinTools() []backend.Tool {
	return []backend.Tool{
		{
			Name:        "read_file",
			Description: "Read the contents of a file. Use offset (1-based line number) and limit to read a slice of large files.",
			Schema:      json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"File path (absolute or relative to the working directory)"},"offset":{"type":"integer","description":"1-based starting line number"},"limit":{"type":"integer","description":"Maximum number of lines to return"}},"required":["path"]}`),
		},
		{
			Name:        "write_file",
			Description: "Create or overwrite a file with the given content.",
			Schema:      json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"File path (absolute or relative to the working directory)"},"content":{"type":"string","description":"Full file content to write"}},"required":["path","content"]}`),
		},
		{
			Name:        "edit_file",
			Description: "Replace an exact text block in an existing file.",
			Schema:      json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"File path (absolute or relative to the working directory)"},"old_string":{"type":"string","description":"Exact text to replace"},"new_string":{"type":"string","description":"Replacement text"},"replace_all":{"type":"boolean","description":"Replace every occurrence instead of requiring a single match"}},"required":["path","old_string","new_string"]}`),
		},
		{
			Name:        "list_dir",
			Description: "List files and subdirectories in a directory.",
			Schema:      json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"Directory path (defaults to the working directory)"}}}`),
		},
		{
			Name:        "search_files",
			Description: "Search for a text substring across files in a directory.",
			Schema:      json.RawMessage(`{"type":"object","properties":{"pattern":{"type":"string","description":"Text substring to search for"},"path":{"type":"string","description":"Directory or file path (defaults to the working directory)"}},"required":["pattern"]}`),
		},
		{
			Name:        "run_command",
			Description: "Run a shell command in the working directory and return its output and exit status.",
			Schema:      json.RawMessage(`{"type":"object","properties":{"command":{"type":"string","description":"Shell command to execute"},"cwd":{"type":"string","description":"Working directory (defaults to the session working directory)"}},"required":["command"]}`),
		},
	}
}

func (rt *toolRuntime) tools() []backend.Tool {
	out := rt.builtinTools()
	for _, ref := range rt.mcpTools {
		out = append(out, ref.tool)
	}
	return out
}

func (rt *toolRuntime) execute(ctx context.Context, tc backend.ToolCall) string {
	kind, title := rt.describeCall(tc)
	var rawInput any
	if json.Valid([]byte(tc.Arguments)) {
		rawInput = json.RawMessage(tc.Arguments)
	}
	rt.notify("session/update", map[string]any{
		"sessionId": rt.sessionID,
		"update": map[string]any{
			"sessionUpdate": "tool_call",
			"toolCallId":    tc.ID,
			"title":         title,
			"kind":          kind,
			"status":        "in_progress",
			"rawInput":      rawInput,
		},
	})

	if !rt.authorize(ctx, tc, kind, title) {
		msg := "Permission denied."
		rt.finishUpdate(tc.ID, "failed", msg)
		return msg
	}

	out, err := rt.runTool(ctx, tc)
	status := "completed"
	if err != nil {
		status = "failed"
		if out == "" {
			out = "Error: " + err.Error()
		} else {
			out = out + "\nError: " + err.Error()
		}
	}
	out = truncateToolOutput(out)
	rt.finishUpdate(tc.ID, status, out)
	return out
}

func (rt *toolRuntime) finishUpdate(toolCallID, status, text string) {
	rt.notify("session/update", map[string]any{
		"sessionId": rt.sessionID,
		"update": map[string]any{
			"sessionUpdate": "tool_call_update",
			"toolCallId":    toolCallID,
			"status":        status,
			"content": []map[string]any{{
				"type":    "content",
				"content": map[string]any{"type": "text", "text": text},
			}},
		},
	})
}

func (rt *toolRuntime) describeCall(tc backend.ToolCall) (kind, title string) {
	switch tc.Name {
	case "read_file":
		var p struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal([]byte(tc.Arguments), &p)
		return "read", "Read " + p.Path
	case "list_dir":
		var p struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal([]byte(tc.Arguments), &p)
		if p.Path == "" {
			return "read", "List directory"
		}
		return "read", "List " + p.Path
	case "search_files":
		var p struct {
			Pattern string `json:"pattern"`
		}
		_ = json.Unmarshal([]byte(tc.Arguments), &p)
		return "search", "Search " + p.Pattern
	case "write_file":
		var p struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal([]byte(tc.Arguments), &p)
		return "edit", "Write " + p.Path
	case "edit_file":
		var p struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal([]byte(tc.Arguments), &p)
		return "edit", "Edit " + p.Path
	case "run_command":
		var p struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal([]byte(tc.Arguments), &p)
		return "execute", "Run " + p.Command
	default:
		return "other", tc.Name
	}
}

func (rt *toolRuntime) authorize(ctx context.Context, tc backend.ToolCall, kind, title string) bool {
	mode := ""
	if rt.acpMode != "" {
		mode = normalizeBridgeMode(rt.acpMode)
	}
	switch mode {
	case "plan":
		// Plan mode allows read and search tools while denying all mutating
		// edits, shell commands, and external/MCP tool calls.
		return kind == "read" || kind == "search"
	case "acceptEdits":
		if kind == "read" || kind == "search" || kind == "edit" {
			return true
		}
		// Non-edit actions (execute, MCP/other) still ask the host below.
	default:
		if kind == "read" || kind == "search" {
			// Reads stay open in ask and auto modes so normal workspace use works.
			// An explicit deny still blocks them; sensitive paths are checked in resolvePath.
			return rt.permMode != config.PermDeny
		}
		switch rt.permMode {
		case config.PermAutoApprove:
			return true
		case config.PermDeny:
			return false
		}
	}
	if rt.allowAlways[tc.Name] {
		return true
	}
	if rt.permHandler == nil {
		return false
	}
	dec := rt.permHandler(ctx, backend.PermissionRequest{
		SessionID:  rt.sessionID,
		ToolCallID: tc.ID,
		Kind:       kind,
		Title:      title,
		ToolName:   tc.Name,
		Arguments:  tc.Arguments,
		Options: []backend.PermissionOption{
			{ID: "allow_once", Name: "Allow once", Kind: "allow_once"},
			{ID: "allow_always", Name: "Allow always", Kind: "allow_always"},
			{ID: "reject_once", Name: "Reject", Kind: "reject_once"},
		},
	})
	if dec.Approved && dec.OptionID == "allow_always" {
		rt.allowAlways[tc.Name] = true
	}
	return dec.Approved
}

func (rt *toolRuntime) checkPath(abs string) error {
	if rt.guard != nil {
		return rt.guard.check(abs)
	}
	return checkSensitivePath(abs, rt.dataDir)
}

// resolvePath turns a tool path into an absolute path and rejects paths that
// point into apx data or credential directories, including through symlinks.
func (rt *toolRuntime) resolvePath(p string) (string, error) {
	abs, err := rt.joinPath(p)
	if err != nil {
		return "", err
	}
	if err := rt.checkPath(abs); err != nil {
		return "", err
	}
	return abs, nil
}

func (rt *toolRuntime) joinPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		if rt.cwd != "" {
			return filepath.Clean(rt.cwd), nil
		}
		return os.Getwd()
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p), nil
	}
	base := rt.cwd
	if base == "" {
		var err error
		base, err = os.Getwd()
		if err != nil {
			return "", err
		}
	}
	return filepath.Clean(filepath.Join(base, p)), nil
}

func (rt *toolRuntime) runTool(ctx context.Context, tc backend.ToolCall) (string, error) {
	if ref, ok := rt.mcpTools[tc.Name]; ok {
		return ref.client.callTool(ctx, ref.origName, json.RawMessage(tc.Arguments))
	}
	switch tc.Name {
	case "read_file":
		var p struct {
			Path   string `json:"path"`
			Offset int    `json:"offset"`
			Limit  int    `json:"limit"`
		}
		if err := json.Unmarshal([]byte(tc.Arguments), &p); err != nil {
			return "", err
		}
		return rt.readFile(ctx, p.Path, p.Offset, p.Limit)
	case "write_file":
		var p struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal([]byte(tc.Arguments), &p); err != nil {
			return "", err
		}
		return rt.writeFile(ctx, p.Path, p.Content)
	case "edit_file":
		var p struct {
			Path       string `json:"path"`
			OldString  string `json:"old_string"`
			NewString  string `json:"new_string"`
			ReplaceAll bool   `json:"replace_all"`
		}
		if err := json.Unmarshal([]byte(tc.Arguments), &p); err != nil {
			return "", err
		}
		return rt.editFile(ctx, p.Path, p.OldString, p.NewString, p.ReplaceAll)
	case "list_dir":
		var p struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal([]byte(tc.Arguments), &p)
		return rt.listDir(p.Path)
	case "search_files":
		var p struct {
			Pattern string `json:"pattern"`
			Path    string `json:"path"`
		}
		if err := json.Unmarshal([]byte(tc.Arguments), &p); err != nil {
			return "", err
		}
		return rt.searchFiles(p.Pattern, p.Path)
	case "run_command":
		var p struct {
			Command string `json:"command"`
			Cwd     string `json:"cwd"`
		}
		if err := json.Unmarshal([]byte(tc.Arguments), &p); err != nil {
			return "", err
		}
		return rt.runCommand(ctx, p.Command, p.Cwd)
	default:
		return "", fmt.Errorf("unknown tool: %s", tc.Name)
	}
}

func (rt *toolRuntime) readFile(ctx context.Context, path string, offset, limit int) (string, error) {
	if path == "" {
		return "", errors.New("path is required")
	}
	abs, err := rt.resolvePath(path)
	if err != nil {
		return "", err
	}
	if rt.caps.ReadTextFile && rt.callHost != nil {
		params := map[string]any{"sessionId": rt.sessionID, "path": abs}
		if offset > 0 {
			params["line"] = offset
		}
		if limit > 0 {
			params["limit"] = limit
		}
		res, err := rt.callHost(ctx, "fs/read_text_file", params)
		if err != nil {
			return "", err
		}
		var out struct {
			Content string `json:"content"`
		}
		if err := json.Unmarshal(res, &out); err != nil {
			return "", err
		}
		return out.Content, nil
	}
	if offset > 0 || limit > 0 {
		return readFileSlice(abs, offset, limit)
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// readFileSlice streams line-by-line so reading a slice of a huge file never
// loads the entire file into memory.
func readFileSlice(abs string, offset, limit int) (string, error) {
	f, err := os.Open(abs)
	if err != nil {
		return "", err
	}
	defer f.Close()
	start := 1
	if offset > 1 {
		start = offset
	}
	r := bufio.NewReader(f)
	var lines []string
	lineNo := 0
	for {
		line, rerr := r.ReadString('\n')
		if len(line) > 0 || rerr == nil {
			lineNo++
			if lineNo >= start {
				lines = append(lines, strings.TrimSuffix(line, "\n"))
				if limit > 0 && len(lines) >= limit {
					break
				}
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return "", rerr
		}
	}
	return strings.Join(lines, "\n"), nil
}

func (rt *toolRuntime) writeFile(ctx context.Context, path, content string) (string, error) {
	if path == "" {
		return "", errors.New("path is required")
	}
	abs, err := rt.resolvePath(path)
	if err != nil {
		return "", err
	}
	if rt.caps.WriteTextFile && rt.callHost != nil {
		if _, err := rt.callHost(ctx, "fs/write_text_file", map[string]any{
			"sessionId": rt.sessionID,
			"path":      abs,
			"content":   content,
		}); err != nil {
			return "", err
		}
		return "Wrote " + abs, nil
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		return "", err
	}
	return "Wrote " + abs, nil
}

func (rt *toolRuntime) editFile(ctx context.Context, path, oldStr, newStr string, replaceAll bool) (string, error) {
	if oldStr == "" {
		return "", errors.New("old_string is required")
	}
	content, err := rt.readFile(ctx, path, 0, 0)
	if err != nil {
		return "", err
	}
	count := strings.Count(content, oldStr)
	if count == 0 {
		return "", errors.New("old_string not found in file")
	}
	if count > 1 && !replaceAll {
		return "", fmt.Errorf("old_string matched %d times; provide more context or set replace_all=true", count)
	}
	updated := strings.Replace(content, oldStr, newStr, 1)
	if replaceAll {
		updated = strings.ReplaceAll(content, oldStr, newStr)
	}
	return rt.writeFile(ctx, path, updated)
}

func (rt *toolRuntime) listDir(path string) (string, error) {
	abs, err := rt.resolvePath(path)
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return "", err
	}
	var lines []string
	for i, e := range entries {
		if i >= 200 {
			lines = append(lines, fmt.Sprintf("... (%d more entries)", len(entries)-200))
			break
		}
		name := e.Name()
		if e.IsDir() {
			name += "/"
		}
		lines = append(lines, name)
	}
	if len(lines) == 0 {
		return "(empty directory)", nil
	}
	return strings.Join(lines, "\n"), nil
}

func (rt *toolRuntime) searchFiles(pattern, path string) (string, error) {
	if pattern == "" {
		return "", errors.New("pattern is required")
	}
	root, err := rt.resolvePath(path)
	if err != nil {
		return "", err
	}
	var matches []string
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		// Skip protected trees and symlinks that resolve into them.
		if rt.checkPath(p) != nil {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > 1024*1024 {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil || bytes.IndexByte(data, 0) >= 0 {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			rel = p
		}
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(make([]byte, 4096), 512*1024)
		lineNo := 0
		for sc.Scan() {
			lineNo++
			line := sc.Text()
			if strings.Contains(line, pattern) {
				matches = append(matches, fmt.Sprintf("%s:%d: %s", rel, lineNo, line))
				if len(matches) >= 100 {
					return fs.SkipAll
				}
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.SkipAll) {
		return "", err
	}
	if len(matches) == 0 {
		return "No matches found.", nil
	}
	return strings.Join(matches, "\n"), nil
}

func (rt *toolRuntime) runCommand(ctx context.Context, command, cwd string) (string, error) {
	if strings.TrimSpace(command) == "" {
		return "", errors.New("command is required")
	}
	workDir, err := rt.resolvePath(cwd)
	if err != nil {
		return "", err
	}
	if rt.caps.Terminal && rt.callHost != nil {
		return rt.runHostTerminal(ctx, command, workDir)
	}
	cmd := shellCommand(ctx, command)
	cmd.Dir = workDir
	out := newLimitedBuffer(maxToolOutBytes)
	cmd.Stdout = out
	cmd.Stderr = out
	err = cmd.Run()
	text := out.String()
	if err != nil {
		return text, err
	}
	if text == "" {
		return "(no output)", nil
	}
	return text, nil
}

// limitedBuffer caps captured stdout/stderr in memory so runaway commands
// cannot exhaust RAM. It is safe for concurrent writes from stdout and stderr.
type limitedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func newLimitedBuffer(limit int) *limitedBuffer {
	return &limitedBuffer{limit: limit}
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	rem := l.limit - l.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = l.buf.Write(p[:rem])
			l.truncated = true
		} else {
			_, _ = l.buf.Write(p)
		}
	} else {
		l.truncated = true
	}
	return len(p), nil
}

func (l *limitedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.truncated {
		return l.buf.String() + "\n... (output truncated)"
	}
	return l.buf.String()
}

func shellCommand(ctx context.Context, command string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		return procutil.HideWindow(exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", command))
	}
	return procutil.HideWindow(exec.CommandContext(ctx, "sh", "-c", command))
}

func (rt *toolRuntime) runHostTerminal(ctx context.Context, command, workDir string) (string, error) {
	shellBin := "sh"
	shellArgs := []string{"-c", command}
	if runtime.GOOS == "windows" {
		shellBin = "powershell.exe"
		shellArgs = []string{"-NoProfile", "-NonInteractive", "-Command", command}
	}
	res, err := rt.callHost(ctx, "terminal/create", map[string]any{
		"sessionId":       rt.sessionID,
		"command":         shellBin,
		"args":            shellArgs,
		"cwd":             workDir,
		"outputByteLimit": maxToolOutBytes,
	})
	if err != nil {
		return "", err
	}
	var created struct {
		TerminalID string `json:"terminalId"`
	}
	if err := json.Unmarshal(res, &created); err != nil || created.TerminalID == "" {
		return "", errors.New("host terminal/create returned no terminalId")
	}
	defer func() {
		relCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = rt.callHost(relCtx, "terminal/release", map[string]any{
			"sessionId":  rt.sessionID,
			"terminalId": created.TerminalID,
		})
	}()

	waitRes, waitErr := rt.callHost(ctx, "terminal/wait_for_exit", map[string]any{
		"sessionId":  rt.sessionID,
		"terminalId": created.TerminalID,
	})
	if waitErr != nil && ctx.Err() != nil {
		_, _ = rt.callHost(context.WithoutCancel(ctx), "terminal/kill", map[string]any{
			"sessionId":  rt.sessionID,
			"terminalId": created.TerminalID,
		})
	}
	outCtx, outCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	outRes, _ := rt.callHost(outCtx, "terminal/output", map[string]any{
		"sessionId":  rt.sessionID,
		"terminalId": created.TerminalID,
	})
	outCancel()
	var output struct {
		Output string `json:"output"`
	}
	_ = json.Unmarshal(outRes, &output)
	if waitErr != nil {
		return output.Output, waitErr
	}
	var exited struct {
		ExitCode *int   `json:"exitCode"`
		Signal   string `json:"signal"`
	}
	_ = json.Unmarshal(waitRes, &exited)
	if exited.ExitCode != nil && *exited.ExitCode != 0 {
		return output.Output, fmt.Errorf("exit status %d", *exited.ExitCode)
	}
	if exited.Signal != "" {
		return output.Output, fmt.Errorf("killed by signal %s", exited.Signal)
	}
	if output.Output == "" {
		return "(no output)", nil
	}
	return output.Output, nil
}

func truncateToolOutput(s string) string {
	if len(s) <= maxToolOutBytes {
		return s
	}
	return s[:maxToolOutBytes] + "\n... (output truncated)"
}

type toolCallAcc struct {
	calls []*backend.ToolCall
}

func (a *toolCallAcc) push(deltas []backend.ToolCallDelta) {
	for _, d := range deltas {
		idx := max(d.Index, 0)
		for len(a.calls) <= idx {
			a.calls = append(a.calls, &backend.ToolCall{})
		}
		c := a.calls[idx]
		if d.ID != "" {
			c.ID = d.ID
		}
		if d.Name != "" {
			c.Name = d.Name
		}
		if d.Arguments != "" {
			c.Arguments += d.Arguments
		}
	}
}

func (a *toolCallAcc) finish() []backend.ToolCall {
	out := make([]backend.ToolCall, 0, len(a.calls))
	for i, c := range a.calls {
		if c.Name == "" && c.ID == "" {
			continue
		}
		if c.ID == "" {
			c.ID = fmt.Sprintf("call_%d", i+1)
		}
		if strings.TrimSpace(c.Arguments) == "" {
			c.Arguments = "{}"
		}
		out = append(out, *c)
	}
	return out
}
