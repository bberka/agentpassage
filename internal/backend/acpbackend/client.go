package acpbackend

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/hostmcp"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/plugins"
	"github.com/bberka/agentpassage/internal/procutil"
	"github.com/bberka/agentpassage/internal/sandbox"
	"github.com/bberka/agentpassage/internal/sharing"
	"github.com/bberka/agentpassage/internal/skills"
)

type PermissionHandler func(ctx context.Context, req backend.PermissionRequest) backend.PermissionDecision

// Manager manages isolated ACP child processes per account.
type Manager struct {
	mu              sync.Mutex
	dataDir         string
	registry        *descriptors.Registry
	logs            *logbuf.Buffer
	toolActivity    string
	autoCompact     int           // percent of the context window that triggers /compact, 0 = off
	compactAt       int           // context tokens that trigger /compact, 0 = off
	autoCompactIdle time.Duration // idle time before proactive /compact, 0 = off
	permHandler     PermissionHandler
	builtInMCP      func() (string, string)
	silence         time.Duration
	workers         map[string]*worker
	starting        sync.Map // account ID -> *sync.Mutex held while its process starts
}

func NewManager(dataDir string, reg *descriptors.Registry, logs *logbuf.Buffer, toolActivity string) *Manager {
	if toolActivity == "" {
		toolActivity = config.ToolActivityDrop
	}
	return &Manager{
		dataDir:      dataDir,
		registry:     reg,
		logs:         logs,
		toolActivity: toolActivity,
		silence:      config.DefaultAgentSilenceTimeout,
		workers:      make(map[string]*worker),
	}
}

// SetSilenceTimeout sets how long a turn may go without output. Zero disables
// the limit.
func (m *Manager) SetSilenceTimeout(limit time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.silence = limit
}

func (m *Manager) silenceTimeout() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.silence
}

// SetAutoCompact sets the context fill, as a percent of the window or a token
// count, at which a session is compacted before its next turn. Zero turns
// either off.
func (m *Manager) SetAutoCompact(percent, tokens int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.autoCompact = percent
	m.compactAt = tokens
}

// SetAutoCompactIdle sets how long a session sits idle before apx compacts it
// proactively while the provider's prompt cache is still warm. Zero turns it
// off.
func (m *Manager) SetAutoCompactIdle(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d < 0 {
		d = 0
	}
	m.autoCompactIdle = d
}

func (m *Manager) autoCompactSettings() (percent, tokens int, idle time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.autoCompact, m.compactAt, m.autoCompactIdle
}

func (m *Manager) SetToolActivity(mode string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if mode == config.ToolActivityText || mode == config.ToolActivityDrop {
		m.toolActivity = mode
	}
}

func (m *Manager) SetPermissionHandler(fn PermissionHandler) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.permHandler = fn
}

// SetBuiltInMCP sets a lookup for apx's HTTP /mcp endpoint (url, bearer).
// When it returns a non-empty URL and the agent accepts HTTP MCP, the agent
// talks to the gateway over HTTP instead of spawning an `apx mcp` subprocess.
func (m *Manager) SetBuiltInMCP(fn func() (string, string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.builtInMCP = fn
}

func (m *Manager) builtInMCPTarget() (string, string) {
	m.mu.Lock()
	fn := m.builtInMCP
	m.mu.Unlock()
	if fn == nil {
		return "", ""
	}
	return fn()
}

func (m *Manager) SetRegistry(reg *descriptors.Registry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.registry = reg
}

func (m *Manager) Close() {
	m.mu.Lock()
	ws := make([]*worker, 0, len(m.workers))
	for _, w := range m.workers {
		ws = append(ws, w)
	}
	m.workers = make(map[string]*worker)
	m.mu.Unlock()

	for _, w := range ws {
		w.close()
	}
}

func (m *Manager) StopAccount(accountID string) {
	m.mu.Lock()
	w, ok := m.workers[accountID]
	delete(m.workers, accountID)
	m.mu.Unlock()
	if ok && w != nil {
		w.close()
	}
}

// LoginCommand returns the exec.Cmd to run an account's interactive login in its isolated profile dir (or host profile if configured).
func (m *Manager) LoginCommand(acct config.AccountConfig) (*exec.Cmd, string, error) {
	desc, ok := m.registry.GetACP(acct.Backend)
	if !ok {
		return nil, "", fmt.Errorf("unknown ACP backend %q", acct.Backend)
	}
	profileDir := ""
	var extraEnv []string
	if acct.UseHostProfile {
		for k, v := range acct.CustomEnv {
			extraEnv = append(extraEnv, k+"="+v)
		}
	} else {
		var err error
		profileDir, err = config.EnsureProfileDir(m.dataDir, acct.Backend, acct.Name)
		if err != nil {
			return nil, "", err
		}
		extraEnv = desc.ExpandEnv(profileDir, acct.CustomEnv)
	}
	loginArgs := desc.ExpandLogin(profileDir, acct.CustomLogin)
	if len(loginArgs) == 0 {
		return nil, profileDir, fmt.Errorf("backend %q has no login command configured", acct.Backend)
	}
	cmd := exec.Command(loginArgs[0], loginArgs[1:]...)
	// Signing in runs outside the sandbox and needs the browser, so it keeps
	// the full environment.
	loginAcct := acct
	loginAcct.Sandbox = ""
	cmd.Env = backend.SanitizeChildEnv(os.Environ(), extraEnv, loginAcct)
	return cmd, profileDir, nil
}

var _ backend.Backend = (*Manager)(nil)

// Discover implements backend.Backend.
func (m *Manager) Discover(ctx context.Context, acct config.AccountConfig, opts backend.DiscoverOptions) (backend.DiscoveryResult, error) {
	return m.DiscoverAccount(ctx, acct, opts.ShouldProbe)
}

// Test implements backend.Backend.
func (m *Manager) Test(ctx context.Context, acct config.AccountConfig) ([]string, error) {
	return m.TestAccount(ctx, acct)
}

// TestAccount launches the ACP worker, runs initialize + session/new, and returns discovered models.
func (m *Manager) TestAccount(ctx context.Context, acct config.AccountConfig) ([]string, error) {
	models, _, err := m.TestAccountWithLabels(ctx, acct)
	return models, err
}

// TestAccountWithLabels launches the ACP worker, runs initialize + session/new, and returns
// both discovered model IDs and upstream human labels (e.g. "fable" -> "Fable 5.2").
func (m *Manager) TestAccountWithLabels(ctx context.Context, acct config.AccountConfig) ([]string, map[string]string, error) {
	models, labels, _, err := m.TestAccountDiscovery(ctx, acct)
	return models, labels, err
}

// TestAccountDiscovery launches the ACP worker, runs initialize + session/new, and returns
// discovered model IDs, upstream human labels, and ACP thought_level/effort options.
func (m *Manager) TestAccountDiscovery(ctx context.Context, acct config.AccountConfig) ([]string, map[string]string, map[string][]string, error) {
	res, err := m.DiscoverAccount(ctx, acct, nil)
	return res.Models, res.Labels, res.Efforts, err
}

// DiscoverAccount launches the ACP worker, runs initialize + session/new, and
// probes per-model effort options when shouldProbe is nil or returns true for
// the discovered model list.
func (m *Manager) DiscoverAccount(ctx context.Context, acct config.AccountConfig, shouldProbe func(models []string) bool) (backend.DiscoveryResult, error) {
	cwd := acct.DefaultCwd
	if folders := sandbox.ExpandPaths(acct.SandboxFolders); cwd == "" && acct.Sandbox != "" && len(folders) > 0 {
		cwd = folders[0]
	}
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	if err := backend.SandboxFolder(acct, cwd); err != nil {
		return backend.DiscoveryResult{}, err
	}
	w, err := m.getOrStartWorker(ctx, acct, false)
	if err != nil {
		return backend.DiscoveryResult{}, err
	}
	testCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	sess, err := w.newSession(testCtx, cwd, nil)
	if err != nil {
		return backend.DiscoveryResult{}, err
	}
	defer w.closeSession(sess)

	res := backend.DiscoveryResult{
		Models: sess.availableModels,
		Labels: sess.modelLabels,
	}
	if shouldProbe == nil || shouldProbe(sess.availableModels) {
		res.Efforts, res.EffortsComplete = w.discoverModelEfforts(testCtx, sess)
	}
	return res, nil
}

func (m *Manager) Complete(ctx context.Context, acct config.AccountConfig, req backend.ChatRequest) (*backend.ChatResponse, error) {
	var sb strings.Builder
	var sessionID string
	var finishReason string
	var used *backend.Usage
	err := m.Stream(ctx, acct, req, func(ch backend.StreamChunk) error {
		if ch.Delta != "" {
			sb.WriteString(ch.Delta)
		}
		if ch.SessionID != "" {
			sessionID = ch.SessionID
		}
		if ch.FinishReason != "" {
			finishReason = ch.FinishReason
		}
		if ch.Usage != nil {
			used = ch.Usage
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if finishReason == "" {
		finishReason = "stop"
	}
	resp := &backend.ChatResponse{
		ID:           "acp_" + fmt.Sprintf("%d", time.Now().UnixNano()),
		Model:        req.Model,
		Content:      sb.String(),
		FinishReason: finishReason,
		ToolsIgnored: req.HasTools,
		SessionID:    sessionID,
	}
	if used != nil {
		resp.Usage = *used
	}
	return resp, nil
}

func (m *Manager) Stream(ctx context.Context, acct config.AccountConfig, req backend.ChatRequest, cb backend.StreamCallback) (err error) {
	w, sess, reused, delta, err := m.openSession(ctx, acct, req, false)
	if err != nil {
		return err
	}
	cancelled := false // the agent ended the turn with stop reason "cancelled"
	defer func() {
		if sess == nil {
			return
		}
		// A failed turn may be missing from the session, so a later request
		// replays the full history into a fresh one. A turn the agent reports
		// as cancelled is in the session, so it stays.
		ref, kept := w.releaseSession(req, sess, err == nil || (cancelled && w.alive()))
		if kept {
			backend.RecordAnswerFor(req.SessionKey, acct.ID, req)
			if req.OnSession != nil {
				req.OnSession(ref)
			}
		}
	}()

	var promptText string
	if delta != nil {
		promptText = backend.AppendContinuation(delta.Prompt, req.PartialReply)
	} else {
		promptText = backend.AppendContinuation(backend.FormatPrompt(req.Messages, reused), req.PartialReply)
	}

	m.mu.Lock()
	toolMode := m.toolActivity
	compactPct, compactTokens := m.autoCompact, m.compactAt
	m.mu.Unlock()

	if reused && !w.hasPendingHandoff(sess) && w.needsCompact(sess, compactPct, compactTokens) {
		m.compactSession(ctx, w, sess)
	}
	if reused {
		if summary := w.takePendingHandoff(sess); summary != "" {
			if req.SessionKey != "" {
				w.sessMu.Lock()
				if w.sessions[req.SessionKey] == sess {
					delete(w.sessions, req.SessionKey)
				}
				w.sessMu.Unlock()
			}
			w.closeSession(sess)
			sess = nil
			freshReq := req
			freshReq.ResumeSession = nil
			newW, newSess, _, _, rotErr := m.openSession(ctx, acct, freshReq, false)
			if rotErr != nil {
				return rotErr
			}
			w, sess = newW, newSess
			w.sessMu.Lock()
			sess.estTokens = int64(len(summary) / 4)
			w.sessMu.Unlock()
			promptText = formatHandoffPrompt(summary, promptText)
		}
	}

	var cbErr error
	var cbMu sync.Mutex
	var quotaReply string
	var replyChars int
	unregister := w.registerStream(sess.id, func(update json.RawMessage) {
		if ctx.Err() != nil {
			return // the caller stopped listening; the agent is winding down
		}
		delta, thought, passthrough := extractUpdateParts(update, toolMode)
		if delta == "" && thought == "" && !passthrough {
			return
		}
		cbMu.Lock()
		defer cbMu.Unlock()
		if delta != "" {
			replyChars += len(delta)
		}
		if acct.Backend == "agy" && isAgyQuotaReply(delta) {
			quotaReply = strings.TrimSpace(delta)
			return
		}
		if cbErr != nil {
			return
		}
		chunk := backend.StreamChunk{
			Delta:        delta,
			Reasoning:    thought,
			ToolsIgnored: req.HasTools,
			SessionID:    sess.id,
		}
		if passthrough {
			chunk.RawACPUpdate = append(json.RawMessage(nil), update...)
		}
		if err := cb(chunk); err != nil {
			cbErr = err
		}
	})
	defer unregister()

	var atts []backend.Attachment
	if delta != nil {
		atts = backend.PromptAttachments(delta.Messages, false)
	} else {
		atts = backend.PromptAttachments(req.Messages, reused)
	}
	blocks := make([]promptBlock, 0, 1+len(atts))
	if promptText != "" || len(atts) == 0 {
		blocks = append(blocks, promptBlock{Type: "text", Text: promptText})
	}
	blocks = append(blocks, attachmentBlocks(ctx, atts, w.promptCaps)...)

	resRaw, cancelled, err := w.prompt(ctx, sessionPromptParams{
		SessionID: sess.id,
		Prompt:    blocks,
	})
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return ctx.Err()
		}
		return backend.ClassifyAgentError(err)
	}

	cbMu.Lock()
	firstErr := cbErr
	quotaMsg := quotaReply
	gotReplyChars := replyChars
	cbMu.Unlock()
	if quotaMsg != "" {
		return backend.ClassifyAgentError(errors.New(quotaMsg))
	}
	if firstErr != nil {
		return firstErr
	}

	var res sessionPromptResult
	_ = json.Unmarshal(resRaw, &res)
	finish := "stop"
	switch strings.ToLower(res.StopReason) {
	case "max_tokens", "length":
		finish = "length"
	case "cancelled":
		finish = "stop"
	}
	var used *backend.Usage
	if u := res.Usage; u != nil && u.InputTokens+u.OutputTokens+u.CachedReadTokens+u.CachedWriteTokens > 0 {
		prompt := u.InputTokens + u.CachedReadTokens + u.CachedWriteTokens
		used = &backend.Usage{
			PromptTokens:     prompt,
			CompletionTokens: u.OutputTokens,
			TotalTokens:      prompt + u.OutputTokens,
			CacheReadTokens:  u.CachedReadTokens,
			CacheWriteTokens: u.CachedWriteTokens,
		}
	}
	w.sessMu.Lock()
	if used != nil && used.TotalTokens > 0 {
		sess.estTokens = int64(used.TotalTokens)
	} else {
		add := int64((len(promptText) + gotReplyChars) / 4)
		if add < 1 && (len(promptText) > 0 || gotReplyChars > 0) {
			add = 1
		}
		sess.estTokens += add
	}
	w.sessMu.Unlock()
	return cb(backend.StreamChunk{
		Usage:        used,
		FinishReason: finish,
		ToolsIgnored: req.HasTools,
		SessionID:    sess.id,
	})
}

// openSession returns the account's agent process and the session req runs in.
// reused says the session already holds the earlier turns. prepare says no
// prompt follows, so req.Messages is the whole conversation so far.
func (m *Manager) openSession(ctx context.Context, acct config.AccountConfig, req backend.ChatRequest, prepare bool) (*worker, *acpSession, bool, *backend.SwitchDelta, error) {
	if acct.Backend == "pi" && !acct.UseHostProfile {
		m.dropWorkerUnless(acct.ID, req.HostTools)
	}
	cwd := strings.TrimSpace(req.Cwd)
	if cwd == "" {
		cwd = strings.TrimSpace(acct.DefaultCwd)
	}
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	if err := backend.SandboxFolder(acct, cwd); err != nil {
		return nil, nil, false, nil, err
	}

	w, err := m.getOrStartWorker(ctx, acct, req.HostTools)
	if err != nil {
		return nil, nil, false, nil, err
	}

	var delta *backend.SwitchDelta
	if d, ok := backend.DeltaReplay(req.SessionKey, acct.ID, req); ok {
		delta = &d
	}
	if backend.AnsweredElsewhere(req.SessionKey, acct.ID) && delta == nil {
		w.forgetSession(req.SessionKey)
	}
	mcpServers := req.MCPServers
	if !acct.UseHostProfile {
		// Each request, so skills, plugins and MCP servers added later are picked up.
		if dir, err := config.ProfileDir(m.dataDir, acct.Backend, acct.Name); err == nil {
			m.shareSkills(acct, dir)
			// A sandboxed agent cannot read plugins: they live in the home
			// folder it is kept out of, and nothing makes them readable.
			if acct.Sandbox == "" {
				m.sharePlugins(acct, dir)
			}
		}
		if req.HostTools {
			mcpServers = m.withHostMCP(mcpServers, acct, cwd, w.mcpCaps)
		}
	}
	sess, reused, err := w.acquireSession(ctx, req, cwd, mcpServers, prepare, delta)
	if err != nil {
		return nil, nil, false, nil, err
	}
	var usedDelta *backend.SwitchDelta
	if delta != nil && reused {
		w.sessMu.Lock()
		matched := sess.history == delta.Seen
		w.sessMu.Unlock()
		if matched {
			usedDelta = delta
		}
	}
	w.listenCommands(sess.id, req.OnCommands)
	return w, sess, reused, usedDelta, nil
}

// withHostMCP adds the MCP servers configured in the user's own copy of the
// agent. A server the host sent wins over one with the same name.
func (m *Manager) withHostMCP(sent []any, acct config.AccountConfig, cwd string, caps hostmcp.Capabilities) []any {
	home, err := os.UserHomeDir()
	if err != nil {
		return sent
	}
	servers, err := hostmcp.Load(home, acct.Backend, cwd)
	if err != nil && m.logs != nil {
		m.logs.Warn("acp", err.Error())
	}
	mcpURL, mcpBearer := m.builtInMCPTarget()
	servers = hostmcp.Keep(hostmcp.WithBuiltInHTTP(servers, mcpURL, mcpBearer), m.choices().Allows)
	if acct.Sandbox != "" {
		servers = hostmcp.Sandboxed(servers)
	}
	return hostmcp.Merge(sent, servers, caps)
}

// choices reads which tools the user shares. When that can't be read, no MCP
// server is allowed.
func (m *Manager) choices() sharing.Choices {
	c, err := sharing.Load(m.dataDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) && m.logs != nil {
		m.logs.Warn("acp", err.Error())
	}
	return c
}

// shareSkills links the user's skills for this agent into its profile, which
// hides the folders the agent would normally read them from.
func (m *Manager) shareSkills(acct config.AccountConfig, profileDir string) {
	home, err := os.UserHomeDir()
	if err == nil {
		err = skills.ShareWithProfile(acct.Backend, home, profileDir, m.choices().SkillsOff)
	}
	if err != nil && m.logs != nil {
		m.logs.Warn("acp", fmt.Sprintf("share skills with %s/%s: %v", acct.Backend, acct.Name, err))
	}
}

// sharePlugins shares approved host plugins for this agent into its isolated
// profile. Sandboxed and host-profile accounts never call this.
func (m *Manager) sharePlugins(acct config.AccountConfig, profileDir string) {
	if acct.UseHostProfile || acct.Sandbox != "" {
		return
	}
	home, err := os.UserHomeDir()
	if err == nil {
		err = plugins.ShareWithProfile(acct.Backend, home, profileDir, m.choices().AllowsPlugin)
	}
	if err != nil && m.logs != nil {
		m.logs.Warn("acp", fmt.Sprintf("share plugins with %s/%s: %v", acct.Backend, acct.Name, err))
	}
}

// getOrStartWorker returns the account's running agent process, starting one if
// needed. hostTools says whether a new process may use the user's MCP servers.
func (m *Manager) getOrStartWorker(ctx context.Context, acct config.AccountConfig, hostTools bool) (*worker, error) {
	// One start at a time per account: a second process would replace the first
	// and end its sessions.
	startLock, _ := m.starting.LoadOrStore(acct.ID, &sync.Mutex{})
	startLock.(*sync.Mutex).Lock()
	defer startLock.(*sync.Mutex).Unlock()

	// Read on each request: the agent's rules are fixed when it starts, so a
	// skill or MCP server shared later has to replace it. Servers kept for a
	// single project are not counted, because one process serves every folder
	// of the account.
	shared, left := backend.SandboxShared(acct, m.dataDir, "")
	key := workerKey(acct, shared)

	m.mu.Lock()
	if existing, ok := m.workers[acct.ID]; ok && existing.alive() && existing.sandboxKey == key {
		existing.setAccount(acct)
		m.mu.Unlock()
		return existing, nil
	}
	desc, ok := m.registry.GetACP(acct.Backend)
	m.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("unknown ACP backend %q", acct.Backend)
	}

	var profileDir string
	var argv []string
	var extraEnv []string
	if acct.UseHostProfile {
		if len(acct.CustomCommand) > 0 {
			argv = append([]string(nil), acct.CustomCommand...)
		} else {
			argv = append([]string(nil), desc.Command...)
		}
		for k, v := range acct.CustomEnv {
			extraEnv = append(extraEnv, k+"="+v)
		}
	} else {
		var err error
		profileDir, err = config.EnsureProfileDir(m.dataDir, acct.Backend, acct.Name)
		if err != nil {
			return nil, err
		}
		// Ensure standard subdirs used by profile flags/env exist.
		_ = os.MkdirAll(filepath.Join(profileDir, ".gemini"), 0o700)
		_ = os.MkdirAll(filepath.Join(profileDir, ".config"), 0o700)
		if acct.Sandbox == "" {
			m.sharePlugins(acct, profileDir)
		}

		argv = desc.ExpandCommand(profileDir, acct.CustomCommand)
		extraEnv = desc.ExpandEnv(profileDir, acct.CustomEnv)
		if acct.Backend == "pi" {
			env, err := piMCPEnv(profileDir, acct.CustomEnv["PI_ACP_PI_COMMAND"], hostTools, m.choices().Allows)
			if err != nil {
				return nil, err
			}
			extraEnv = append(extraEnv, env...)
		}
	}
	if len(argv) == 0 {
		return nil, fmt.Errorf("ACP backend %q has no command configured", acct.Backend)
	}

	if desc.ManagedCodex() {
		extraEnv = codexCLIEnv(acct, extraEnv)
		extraEnv = codexModeEnv(acct, extraEnv)
	}
	launch := launchSum(argv, extraEnv, hostTools, sandboxKey(acct))
	if len(left) > 0 && m.logs != nil {
		m.logs.Warn("acp", fmt.Sprintf("sandbox of %s/%s: not shared, because it would open the sandbox: %s", acct.Backend, acct.Name, strings.Join(left, ", ")))
	}
	argv, sandboxEnv, err := backend.SandboxCommand(acct, backend.SandboxStart{DataDir: m.dataDir, ProfileDir: profileDir, Shared: shared}, argv)
	if err != nil {
		return nil, err
	}
	extraEnv = append(extraEnv, sandboxEnv...)

	w, err := startWorker(ctx, acct, argv, extraEnv, agyLogDir(acct, profileDir), m)
	if err != nil {
		return nil, err
	}
	w.hostTools = hostTools
	w.sandboxKey = key
	w.launch = launch

	m.mu.Lock()
	if old, ok := m.workers[acct.ID]; ok && old != w {
		old.close()
	}
	m.workers[acct.ID] = w
	m.mu.Unlock()
	return w, nil
}

// Use the login CLI for model discovery and turns. The adapter can bundle an
// older Codex that lacks newer models and their reasoning levels.
func codexCLIEnv(acct config.AccountConfig, env []string) []string {
	if acct.Sandbox != "" || len(acct.CustomCommand) > 0 || os.Getenv("CODEX_PATH") != "" {
		return env
	}
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if strings.EqualFold(key, "CODEX_PATH") {
			return env
		}
	}
	path, err := exec.LookPath("codex")
	if err != nil {
		return env
	}
	// On Windows, exec.LookPath("codex") resolves to npm's codex.cmd shim.
	// Passing a .cmd path via CODEX_PATH forces codex-acp's cross-spawn to
	// launch cmd.exe (flashing a console window) -> node.exe -> codex.exe.
	// Unwrap to the native codex.exe when available.
	if exe, prefix, ok := procutil.ResolveShim(path); ok && len(prefix) == 0 {
		path = exe
	}
	return append(env, "CODEX_PATH="+path)
}

// codexModeEnv starts @agentclientprotocol/codex-acp in full-access mode only
// when the account has an explicit auto-approve override. When permissions are
// host-owned (PermissionModeExplicit == false), session-level mode resolution
// selects the mode once the host's choice arrives.
func codexModeEnv(acct config.AccountConfig, env []string) []string {
	if !acct.PermissionModeExplicit || acct.PermissionMode != config.PermAutoApprove || os.Getenv("INITIAL_AGENT_MODE") != "" {
		return env
	}
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if strings.EqualFold(key, "INITIAL_AGENT_MODE") {
			return env
		}
	}
	return append(env, "INITIAL_AGENT_MODE=agent-full-access")
}

// launchSum identifies how an agent process was started: its command,
// environment, MCP access and sandbox settings. A stored session is resumed
// only in a process started the same way.
func launchSum(argv, env []string, hostTools bool, sandboxKey string) string {
	env = append([]string(nil), env...)
	sort.Strings(env)
	h := sha256.New()
	for _, part := range [][]string{argv, env, {sandboxKey}} {
		for _, v := range part {
			h.Write([]byte(v))
			h.Write([]byte{0})
		}
		h.Write([]byte{1})
	}
	if hostTools {
		h.Write([]byte{2})
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// --- ACP stdio worker ---

type acpSession struct {
	id               string
	cwd              string
	modelConfigID    string
	effortConfigID   string
	modeConfigID     string
	useSetModel      bool
	currentModel     string
	currentEffort    string
	currentMode      string
	availableModels  []string
	availableEfforts []string
	availableModes   []string
	hasDefaultEffort bool
	modelLabels      map[string]string

	// Guarded by worker.sessMu.
	history        string // sum of the user turns sent, see backend.ContinueSession
	busy           bool   // a turn is running
	host           bool   // belongs to a local ACP host, which keeps it open
	fresh          bool   // no turn has run in it yet
	lastUsed       time.Time
	idleTimer      *time.Timer
	compacting     bool
	compactDone    chan struct{}
	idleCompacted  bool
	estTokens      int64  // fallback context token estimate when usage_update is absent
	handoffSummary string // synthetic compaction summary waiting for fresh session rotation
}

type worker struct {
	mgr     *Manager
	acctMu  sync.RWMutex
	acct    config.AccountConfig
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	writeMu sync.Mutex

	nextID atomic.Int64

	pendingMu sync.Mutex
	pending   map[string]chan rpcMessage
	late      map[string]func(rpcMessage) // replies nobody waits for that still need handling

	streamMu sync.RWMutex
	streams  map[string]func(json.RawMessage)

	replayMu  sync.Mutex
	replaying map[string]bool // upstream sessionId -> session/load replay still runs, until a prompt starts

	silenceMu sync.Mutex
	silence   map[string]*backend.SilenceWatch // upstream sessionId -> active turn watch

	turnMu    sync.Mutex
	turns     map[string]context.CancelCauseFunc // upstream sessionId -> running turn
	turnCtxs  map[string]context.Context         // upstream sessionId -> running turn context
	quotaDone map[string]bool                    // upstream sessionId -> quota retry already cancelled it

	sessMu          sync.Mutex
	sessions        map[string]*acpSession
	permByID        map[string]string            // upstream ACP sessionId -> per-request permissionMode override
	acpModeByID     map[string]string            // upstream ACP sessionId -> canonical host ACP mode (acceptEdits, plan, ...)
	permHandlerByID map[string]PermissionHandler // upstream ACP sessionId -> per-request interactive permission handler

	hostTools  bool                 // set once at start
	sandboxKey string               // set once at start, see workerKey
	launch     string               // set once at start, see launchSum
	promptCaps promptCapabilities   // set once at initialize
	mcpCaps    hostmcp.Capabilities // set once at initialize
	canClose   bool                 // set once at initialize
	canResume  bool                 // set once at initialize: session/resume
	canLoad    bool                 // set once at initialize: session/load

	cmdMu     sync.Mutex
	commands  map[string]json.RawMessage       // upstream sessionId -> latest command list
	listeners map[string]func(json.RawMessage) // upstream sessionId -> command receiver
	ctxUse    map[string]ctxUsage              // upstream sessionId -> latest context fill, guarded by cmdMu

	cfgMu      sync.Mutex
	configOpts map[string][]configOption // upstream sessionId -> latest config_option_update

	closed atomic.Bool
	doneCh chan struct{}
}

func startWorker(ctx context.Context, acct config.AccountConfig, argv []string, extraEnv []string, logDir string, mgr *Manager) (*worker, error) {
	cmd := procutil.HideWindow(exec.Command(argv[0], argv[1:]...))
	cmd.Env = backend.SanitizeChildEnv(os.Environ(), extraEnv, acct)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}

	if err := cmd.Start(); err != nil {
		return nil, &backend.BackendError{
			Kind:    backend.ErrKindTransient,
			Message: fmt.Sprintf("failed to launch %s: %v", argv[0], err),
			Cause:   err,
		}
	}

	started := time.Now()
	w := &worker{
		mgr:             mgr,
		acct:            acct,
		cmd:             cmd,
		stdin:           stdin,
		pending:         make(map[string]chan rpcMessage),
		late:            make(map[string]func(rpcMessage)),
		streams:         make(map[string]func(json.RawMessage)),
		replaying:       make(map[string]bool),
		silence:         make(map[string]*backend.SilenceWatch),
		turns:           make(map[string]context.CancelCauseFunc),
		turnCtxs:        make(map[string]context.Context),
		quotaDone:       make(map[string]bool),
		sessions:        make(map[string]*acpSession),
		permByID:        make(map[string]string),
		acpModeByID:     make(map[string]string),
		permHandlerByID: make(map[string]PermissionHandler),
		commands:        make(map[string]json.RawMessage),
		listeners:       make(map[string]func(json.RawMessage)),
		ctxUse:          make(map[string]ctxUsage),
		configOpts:      make(map[string][]configOption),
		doneCh:          make(chan struct{}),
	}

	go w.readStdout(stdout)
	go w.readStderr(stderr)
	go w.watchAgyLog(logDir, cmd.Process.Pid, started)
	go func() {
		_ = cmd.Wait()
		w.markClosed()
	}()

	initCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	initRaw, err := w.call(initCtx, "initialize", initializeParams{
		ProtocolVersion: 1,
		ClientInfo: clientInfo{
			Name:    "apx",
			Version: "0.1.0",
		},
		ClientCapabilities: map[string]any{},
	})
	if err != nil {
		w.close()
		return nil, backend.ClassifyAgentError(fmt.Errorf("ACP initialize failed: %w", err))
	}

	var initRes initializeResult
	_ = json.Unmarshal(initRaw, &initRes)
	w.promptCaps = initRes.AgentCapabilities.PromptCapabilities
	w.mcpCaps = initRes.AgentCapabilities.MCPCapabilities
	w.canClose = hasCapability(initRes.AgentCapabilities.Session.Close)
	w.canResume = hasCapability(initRes.AgentCapabilities.Session.Resume)
	w.canLoad = initRes.AgentCapabilities.LoadSession

	if mgr.logs != nil {
		c := w.promptCaps
		mgr.logs.Info("acp", fmt.Sprintf("started ACP worker for %s (%s; accepts image=%v audio=%v files=%v)", acct.Name, argv[0], c.Image, c.Audio, c.EmbeddedContext))
	}
	return w, nil
}

func (w *worker) setAccount(acct config.AccountConfig) {
	w.acctMu.Lock()
	defer w.acctMu.Unlock()
	w.acct = acct
}

func (w *worker) account() config.AccountConfig {
	w.acctMu.RLock()
	defer w.acctMu.RUnlock()
	return w.acct
}

func (w *worker) alive() bool {
	return !w.closed.Load()
}

func (w *worker) markClosed() {
	if w.closed.Swap(true) {
		return
	}
	close(w.doneCh)
	w.pendingMu.Lock()
	for id, ch := range w.pending {
		delete(w.pending, id)
		close(ch)
	}
	clear(w.late)
	w.pendingMu.Unlock()
}

func (w *worker) close() {
	if w.closed.Load() {
		return
	}
	w.sessMu.Lock()
	for _, s := range w.sessions {
		if s.idleTimer != nil {
			s.idleTimer.Stop()
			s.idleTimer = nil
		}
	}
	w.sessMu.Unlock()
	_ = w.stdin.Close()
	if w.cmd.Process != nil {
		_ = w.cmd.Process.Kill()
	}
	w.markClosed()
}

func (w *worker) writeJSON(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	if w.closed.Load() {
		return errors.New("ACP worker closed")
	}
	_, err = w.stdin.Write(raw)
	return err
}

func (w *worker) notify(method string, params any) error {
	pRaw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return w.writeJSON(rpcMessage{
		JSONRPC: "2.0",
		Method:  method,
		Params:  pRaw,
	})
}

// send writes a request and returns the channel its reply arrives on.
func (w *worker) send(method string, params any) (id string, reply chan rpcMessage, err error) {
	id = fmt.Sprintf("%d", w.nextID.Add(1))
	pRaw, err := json.Marshal(params)
	if err != nil {
		return "", nil, err
	}

	reply = make(chan rpcMessage, 1)
	w.pendingMu.Lock()
	if w.closed.Load() {
		w.pendingMu.Unlock()
		return "", nil, errors.New("ACP worker exited")
	}
	w.pending[id] = reply
	w.pendingMu.Unlock()

	if err := w.writeJSON(rpcMessage{
		JSONRPC: "2.0",
		ID:      json.RawMessage(id),
		Method:  method,
		Params:  pRaw,
	}); err != nil {
		w.abandon(id)
		return "", nil, err
	}
	return id, reply, nil
}

// abandon stops waiting for a request's reply.
func (w *worker) abandon(id string) {
	w.pendingMu.Lock()
	delete(w.pending, id)
	w.pendingMu.Unlock()
}

// abandonTo stops waiting for a request's reply and hands a reply that still
// arrives to late. No goroutine waits for it: the entry is dropped when the
// worker exits.
func (w *worker) abandonTo(id string, reply chan rpcMessage, late func(rpcMessage)) {
	w.pendingMu.Lock()
	_, waiting := w.pending[id]
	if waiting {
		delete(w.pending, id)
		if !w.closed.Load() {
			w.late[id] = late
		}
	}
	w.pendingMu.Unlock()
	if waiting {
		return
	}
	// The reader took the request off the list as the caller gave up, so the
	// reply is on its way into the channel, or the worker closed it.
	if resp, ok := <-reply; ok {
		late(resp)
	}
}

func replyResult(resp rpcMessage, ok bool) (json.RawMessage, error) {
	if !ok {
		return nil, errors.New("ACP worker closed")
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("RPC error %d: %s", resp.Error.Code, resp.Error.Message)
	}
	return resp.Result, nil
}

func (w *worker) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id, reply, err := w.send(method, params)
	if err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		w.abandon(id)
		return nil, ctx.Err()
	case <-w.doneCh:
		return nil, errors.New("ACP worker exited unexpectedly")
	case resp, ok := <-reply:
		return replyResult(resp, ok)
	}
}

// cancelWait is how long a cancelled turn waits for the agent to end it.
// Tests shorten it.
var cancelWait = 5 * time.Second

// prompt runs a turn. When ctx is cancelled it sends session/cancel and waits
// for the agent to end the turn; cancelled says the agent ended it with stop
// reason "cancelled", which leaves the session usable.
func (w *worker) prompt(ctx context.Context, params sessionPromptParams) (res json.RawMessage, cancelled bool, err error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	w.beginTurn(params.SessionID, ctx, cancel)
	defer w.endTurn(params.SessionID)
	if limit := w.mgr.silenceTimeout(); limit > 0 {
		watch := backend.NewSilenceWatch(limit, func() {
			cancel(backend.SilenceLimitError(limit))
		})
		w.setSilence(params.SessionID, watch)
		defer w.clearSilence(params.SessionID, watch)
		defer watch.Stop()
	}

	// A prompt is where live turn content starts. Until it is sent, anything a
	// reopened session sends is the session/load replay. One sent after this
	// cannot be told from the new turn's output.
	w.endLoadReplay(params.SessionID)
	id, reply, err := w.send("session/prompt", params)
	if err != nil {
		return nil, false, err
	}
	select {
	case <-w.doneCh:
		return nil, false, errors.New("ACP worker exited unexpectedly")
	case resp, ok := <-reply:
		res, err = replyResult(resp, ok)
		return res, false, err
	case <-ctx.Done():
	}
	cause := context.Cause(ctx)
	if errors.Is(cause, backend.ErrSilent) {
		// The agent may still answer the cancel, but a stuck one does not get
		// to keep its process.
		_ = w.notify("session/cancel", sessionCancelParams{SessionID: params.SessionID})
		timer := time.NewTimer(cancelWait)
		defer timer.Stop()
		select {
		case resp, ok := <-reply:
			var end sessionPromptResult
			if raw, err := replyResult(resp, ok); err == nil && json.Unmarshal(raw, &end) == nil {
				cancelled = strings.EqualFold(end.StopReason, "cancelled")
			}
		case <-w.doneCh:
		case <-timer.C:
			w.abandon(id)
			w.close()
		}
		return nil, false, cause
	}
	if ctx.Err() == nil {
		w.abandon(id)
		return nil, false, cause
	}
	_ = w.notify("session/cancel", sessionCancelParams{SessionID: params.SessionID})
	timer := time.NewTimer(cancelWait)
	defer timer.Stop()
	select {
	case resp, ok := <-reply:
		var end sessionPromptResult
		if raw, err := replyResult(resp, ok); err == nil && json.Unmarshal(raw, &end) == nil {
			cancelled = strings.EqualFold(end.StopReason, "cancelled")
		}
	case <-w.doneCh:
	case <-timer.C:
		w.abandon(id)
	}
	var quotaRetry *agyQuotaRetryError
	if errors.As(cause, &quotaRetry) {
		// The agent stopped the turn before it finished, so the session is
		// not reusable. apx replays the history into a fresh one on the next
		// account.
		cancelled = false
	}
	return nil, cancelled, cause
}

func (w *worker) setSilence(sessionID string, watch *backend.SilenceWatch) {
	w.silenceMu.Lock()
	w.silence[sessionID] = watch
	w.silenceMu.Unlock()
}

func (w *worker) clearSilence(sessionID string, watch *backend.SilenceWatch) {
	w.silenceMu.Lock()
	if w.silence[sessionID] == watch {
		delete(w.silence, sessionID)
	}
	w.silenceMu.Unlock()
}

func (w *worker) silenceWatch(sessionID string) *backend.SilenceWatch {
	w.silenceMu.Lock()
	defer w.silenceMu.Unlock()
	return w.silence[sessionID]
}

func (w *worker) touchSilence(sessionID string) {
	w.silenceWatch(sessionID).Touch()
}

// noteToolActivity pauses the silence limit while a tool call runs.
func (w *worker) noteToolActivity(sessionID string, raw json.RawMessage) {
	var u struct {
		SessionUpdate string `json:"sessionUpdate"`
		ToolCallID    string `json:"toolCallId"`
		Status        string `json:"status"`
	}
	if json.Unmarshal(raw, &u) != nil || u.ToolCallID == "" {
		return
	}
	if u.SessionUpdate != "tool_call" && u.SessionUpdate != "tool_call_update" {
		return
	}
	running := u.Status != "completed" && u.Status != "failed"
	if u.SessionUpdate == "tool_call_update" && u.Status == "" {
		return
	}
	w.silenceWatch(sessionID).ToolRunning(u.ToolCallID, running)
}

func (w *worker) pauseSilence(sessionID string) {
	w.silenceWatch(sessionID).Pause()
}

func (w *worker) resumeSilence(sessionID string) {
	w.silenceWatch(sessionID).Resume()
}

func hasCapability(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null" && s != "false"
}

func (w *worker) registerStream(sessionID string, fn func(json.RawMessage)) func() {
	w.streamMu.Lock()
	w.streams[sessionID] = fn
	w.streamMu.Unlock()
	return func() {
		w.streamMu.Lock()
		delete(w.streams, sessionID)
		w.streamMu.Unlock()
	}
}

// beginLoadReplay marks a session reopened with session/load. Until apx sends
// a prompt on it, its turn content is replayed history, not a live turn.
func (w *worker) beginLoadReplay(sessionID string) {
	w.replayMu.Lock()
	w.replaying[sessionID] = true
	w.replayMu.Unlock()
}

// endLoadReplay closes the replay window, which a prompt does.
func (w *worker) endLoadReplay(sessionID string) {
	w.replayMu.Lock()
	delete(w.replaying, sessionID)
	w.replayMu.Unlock()
}

func (w *worker) loadReplayOpen(sessionID string) bool {
	w.replayMu.Lock()
	defer w.replayMu.Unlock()
	return w.replaying[sessionID]
}

// turnContentUpdate reports whether an update is content a live turn produces,
// as opposed to session metadata, which may arrive at any time.
func turnContentUpdate(raw json.RawMessage) bool {
	var u struct {
		SessionUpdate string `json:"sessionUpdate"`
		Kind          string `json:"kind"`
	}
	if json.Unmarshal(raw, &u) != nil {
		return false
	}
	switch firstNonEmptyStr(u.SessionUpdate, u.Kind) {
	case "agent_message_chunk", "agent_thought_chunk", "user_message_chunk",
		"tool_call", "tool_call_update", "plan":
		return true
	}
	return false
}

func (w *worker) readStdout(r io.Reader) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var msg rpcMessage
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}

		// Response to one of our outgoing calls.
		if msg.Method == "" && len(msg.ID) > 0 {
			key := normalizeRPCID(msg.ID)
			w.pendingMu.Lock()
			ch, ok := w.pending[key]
			delete(w.pending, key)
			late := w.late[key]
			delete(w.late, key)
			w.pendingMu.Unlock()
			if ok {
				ch <- msg
			} else if late != nil {
				go late(msg) // off the reader, which must keep reading
			}
			continue
		}

		// Notification or server->client request.
		switch msg.Method {
		case "session/update":
			var p sessionUpdateParams
			if err := json.Unmarshal(msg.Params, &p); err == nil {
				w.touchSilence(p.SessionID)
				w.noteToolActivity(p.SessionID, p.Update)
				w.noteCommands(p.SessionID, p.Update)
				w.noteContextUsage(p.SessionID, p.Update)
				w.noteConfigOptions(p.SessionID, p.Update)
				if turnContentUpdate(p.Update) && w.loadReplayOpen(p.SessionID) {
					// The session was reopened with session/load and has not
					// taken a prompt yet: this is history the agent replayed
					// after its reply, not a live turn. Metadata (commands,
					// options, usage) above still lands.
					continue
				}
				w.streamMu.RLock()
				fn := w.streams[p.SessionID]
				w.streamMu.RUnlock()
				if fn != nil {
					fn(p.Update)
				}
			}

		case "session/request_permission":
			var p permissionParams
			_ = json.Unmarshal(msg.Params, &p)
			w.pauseSilence(p.SessionID)
			go w.handlePermission(msg)

		default:
			// If it's an unknown request with an ID, reply with method not found so agent doesn't hang.
			if len(msg.ID) > 0 {
				_ = w.writeJSON(rpcMessage{
					JSONRPC: "2.0",
					ID:      msg.ID,
					Error:   &rpcError{Code: -32601, Message: "method not supported by apx"},
				})
			}
		}
	}
	if err := scanner.Err(); err != nil && w.mgr.logs != nil {
		w.mgr.logs.Warn("acp", fmt.Sprintf("stdout reader stopped for %s: %v", w.account().Name, err))
	}
	w.close()
}

const maxStderrLogBytes = 4096

func (w *worker) readStderr(r io.Reader) {
	reader := bufio.NewReader(r)
	for {
		raw, err := reader.ReadBytes('\n')
		if len(raw) > 0 {
			line := strings.TrimSpace(string(raw))
			if line != "" && w.mgr.logs != nil {
				if len(line) > maxStderrLogBytes {
					r := []rune(line)
					if len(r) > maxStderrLogBytes {
						line = string(r[:maxStderrLogBytes]) + "...[truncated]"
					}
				}
				w.mgr.logs.Add(logbuf.Entry{
					Level:   logbuf.LevelInfo,
					Kind:    "acp",
					Account: w.account().Name,
					Message: line,
				})
			}
		}
		if err != nil {
			return
		}
	}
}

func (w *worker) handlePermission(msg rpcMessage) {
	var p permissionParams
	_ = json.Unmarshal(msg.Params, &p)
	defer w.resumeSilence(p.SessionID)
	acct := w.account()

	opts := make([]backend.PermissionOption, 0, len(p.Options))
	for _, o := range p.Options {
		id := o.OptionID
		if id == "" {
			id = o.ID
		}
		opts = append(opts, backend.PermissionOption{
			ID:   id,
			Name: o.Name,
			Kind: o.Kind,
		})
	}

	pickOption := func(approve bool) permissionOutcome {
		if id := permissionOption(opts, approve); id != "" {
			return permissionOutcome{Outcome: "selected", OptionID: id}
		}
		return permissionOutcome{Outcome: "cancelled"}
	}

	permMode := acct.PermissionMode
	var acpMode string
	var sessPermHandler PermissionHandler
	w.sessMu.Lock()
	if override := w.permByID[p.SessionID]; override != "" {
		permMode = override
	}
	acpMode = w.acpModeByID[p.SessionID]
	sessPermHandler = w.permHandlerByID[p.SessionID]
	w.sessMu.Unlock()

	var tc permissionToolCallMeta
	_ = json.Unmarshal(p.ToolCall, &tc)
	tcKind := strings.ToLower(strings.TrimSpace(tc.Kind))

	var outcome permissionOutcome
	switch {
	case strings.EqualFold(acpMode, "plan"):
		if tcKind == "read" || tcKind == "search" {
			outcome = pickOption(true)
		} else {
			outcome = pickOption(false)
			w.warnDenied(acct, "plan", p.ToolCall)
		}
	case strings.EqualFold(acpMode, "acceptEdits") && (tcKind == "edit" || tcKind == "read" || tcKind == "search"):
		outcome = pickOption(true)
	case permMode == config.PermAutoApprove:
		outcome = pickOption(true)
	case permMode == config.PermAsk:
		handler := sessPermHandler
		if handler == nil {
			w.mgr.mu.Lock()
			handler = w.mgr.permHandler
			w.mgr.mu.Unlock()
		}
		if handler != nil {
			args := string(tc.Arguments)
			if args == "" {
				args = string(tc.RawInput)
			}
			req := backend.PermissionRequest{
				ID:          normalizeRPCID(msg.ID),
				AccountID:   acct.ID,
				AccountName: acct.Name,
				SessionID:   p.SessionID,
				ToolCallID:  tc.ToolCallID,
				Kind:        tc.Kind,
				Title:       tc.Title,
				ToolName:    tc.Name,
				Arguments:   args,
				RawToolCall: append(json.RawMessage(nil), p.ToolCall...),
				Options:     opts,
			}
			ctx, cancel := w.permissionContext(p.SessionID)
			dec := handler(ctx, req)
			cancel()
			if dec.OptionID != "" {
				outcome = permissionOutcome{Outcome: "selected", OptionID: dec.OptionID}
			} else {
				outcome = pickOption(dec.Approved)
			}
		} else {
			outcome = pickOption(false)
			w.warnDenied(acct, permMode, p.ToolCall)
		}
	default: // PermDeny
		outcome = pickOption(false)
		w.warnDenied(acct, permMode, p.ToolCall)
	}

	resBytes, _ := json.Marshal(permissionResult{Outcome: outcome})
	_ = w.writeJSON(rpcMessage{
		JSONRPC: "2.0",
		ID:      msg.ID,
		Result:  resBytes,
	})
}

func (w *worker) newSession(ctx context.Context, cwd string, mcpServers []any) (*acpSession, error) {
	if mcpServers == nil {
		mcpServers = []any{}
	}
	id, reply, err := w.send("session/new", sessionNewParams{
		Cwd:        cwd,
		MCPServers: mcpServers,
	})
	if err != nil {
		return nil, backend.ClassifyAgentError(err)
	}
	var resRaw json.RawMessage
	select {
	case <-ctx.Done():
		// The agent may still create the session. Nothing will use it, so it
		// is closed when its ID arrives.
		w.abandonTo(id, reply, w.closeLateSession)
		return nil, backend.ClassifyAgentError(ctx.Err())
	case <-w.doneCh:
		return nil, backend.ClassifyAgentError(errors.New("ACP worker exited unexpectedly"))
	case resp, ok := <-reply:
		if resRaw, err = replyResult(resp, ok); err != nil {
			return nil, backend.ClassifyAgentError(err)
		}
	}
	var res sessionNewResult
	if err := json.Unmarshal(resRaw, &res); err != nil {
		return nil, fmt.Errorf("decode session/new response: %w", err)
	}
	if res.SessionID == "" {
		return nil, fmt.Errorf("ACP agent returned empty sessionId")
	}
	return w.buildSession(res.SessionID, cwd, res), nil
}

// closeLateSession closes the session a session/new reply names when that
// reply arrives after its caller gave up.
func (w *worker) closeLateSession(resp rpcMessage) {
	var res sessionNewResult
	if resp.Error != nil || json.Unmarshal(resp.Result, &res) != nil || res.SessionID == "" {
		return
	}
	w.closeSession(&acpSession{id: res.SessionID})
}

// resumeSession reopens a session the agent stored. session/resume is
// preferred because session/load makes the agent replay the conversation.
// The protocol puts the whole replay before the reply, but an agent may send
// some of it afterwards. Until a prompt starts on the session, nothing but
// replayed history can be turn content, so it is dropped through the same
// window loadReplayOpen covers; metadata updates are kept.
//
// When ctx ends first the reply is dropped and the session is left open. It is
// the conversation's stored session, which a later prompt reopens, and closing
// it could make the agent discard it.
func (w *worker) resumeSession(ctx context.Context, sessionID, cwd string, mcpServers []any) (*acpSession, error) {
	method := "session/load"
	if w.canResume {
		method = "session/resume"
	}
	if mcpServers == nil {
		mcpServers = []any{}
	}
	reopened := method == "session/load"
	if reopened {
		// Before the request, because the replay may come before its reply.
		w.beginLoadReplay(sessionID)
	}
	resRaw, err := w.call(ctx, method, sessionLoadParams{
		SessionID:  sessionID,
		Cwd:        cwd,
		MCPServers: mcpServers,
	})
	if err != nil {
		if reopened {
			w.endLoadReplay(sessionID)
		}
		return nil, err
	}
	// The reply may carry the same model and option state as session/new.
	var res sessionNewResult
	_ = json.Unmarshal(resRaw, &res)
	// Options replayed by session/load are history, not the current state.
	w.clearConfigOptions(sessionID)
	return w.buildSession(sessionID, cwd, res), nil
}

func (w *worker) buildSession(sid, cwd string, res sessionNewResult) *acpSession {
	s := &acpSession{
		id:          sid,
		cwd:         cwd,
		modelLabels: make(map[string]string),
	}
	seenModels := make(map[string]bool)
	addModel := func(id, name string) {
		id = strings.TrimSpace(id)
		if id != "" && !seenModels[id] {
			seenModels[id] = true
			s.availableModels = append(s.availableModels, id)
		}
		name = strings.TrimSpace(name)
		if id != "" && name != "" && name != id && !strings.HasPrefix(strings.ToLower(name), "default (") {
			s.modelLabels[id] = name
		}
	}
	var collectOptionValues func(opts []configOptionValue)
	collectOptionValues = func(opts []configOptionValue) {
		for _, v := range opts {
			if len(v.Options) > 0 {
				collectOptionValues(v.Options)
			}
			if v.Value != "" {
				addModel(v.Value, v.Name)
			} else if v.ID != "" {
				addModel(v.ID, v.Name)
			}
		}
	}

	seenModes := make(map[string]bool)
	addMode := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && !seenModes[id] {
			seenModes[id] = true
			s.availableModes = append(s.availableModes, id)
		}
	}
	var collectModeValues func(opts []configOptionValue)
	collectModeValues = func(opts []configOptionValue) {
		for _, v := range opts {
			if len(v.Options) > 0 {
				collectModeValues(v.Options)
			}
			if v.Value != "" {
				addMode(v.Value)
			} else if v.ID != "" {
				addMode(v.ID)
			}
		}
	}

	cfgOpts := res.ConfigOptions
	if len(cfgOpts) == 0 {
		if latest, ok := w.takeConfigOptions(s.id); ok {
			cfgOpts = latest
		}
	}
	for _, opt := range cfgOpts {
		if opt.Category == "model" || opt.ID == "model" {
			s.modelConfigID = opt.ID
			s.currentModel = opt.CurrentValue
			collectOptionValues(opt.Options)
			continue
		}
		if isThoughtLevelOption(opt) {
			applyEffortConfigOption(s, opt)
			continue
		}
		if strings.EqualFold(opt.Category, "mode") || strings.EqualFold(opt.ID, "mode") {
			s.modeConfigID = opt.ID
			s.currentMode = strings.TrimSpace(opt.CurrentValue)
			collectModeValues(opt.Options)
		}
	}
	if res.Modes != nil {
		if s.currentMode == "" {
			s.currentMode = strings.TrimSpace(res.Modes.CurrentModeID)
		}
		for _, m := range res.Modes.AvailableModes {
			addMode(m.ID)
		}
	}
	if res.Models != nil {
		if s.modelConfigID == "" {
			s.useSetModel = true
		}
		if s.currentModel == "" {
			s.currentModel = res.Models.CurrentModelID
		}
		for _, m := range res.Models.AvailableModels {
			if m.ModelID != "" {
				addModel(m.ModelID, m.Name)
			} else if m.ID != "" {
				addModel(m.ID, m.Name)
			}
		}
	}
	return s
}

func isThoughtLevelOption(opt configOption) bool {
	cat := strings.ToLower(strings.TrimSpace(opt.Category))
	id := strings.ToLower(strings.TrimSpace(opt.ID))
	return cat == "thought_level" || id == "thought_level" || id == "effort" || id == "reasoning_effort"
}

func clearEffortConfigOption(s *acpSession) {
	s.effortConfigID = ""
	s.currentEffort = ""
	s.availableEfforts = nil
	s.hasDefaultEffort = false
}

func applyEffortConfigOption(s *acpSession, opt configOption) {
	s.effortConfigID = opt.ID
	s.currentEffort = strings.TrimSpace(opt.CurrentValue)
	s.availableEfforts, s.hasDefaultEffort = extractEffortsFromOptionValues(opt.Options)
}

func applySessionConfigOptions(s *acpSession, opts []configOption) {
	foundEffort := false
	for _, opt := range opts {
		if opt.Category == "model" || opt.ID == "model" {
			if opt.ID != "" {
				s.modelConfigID = opt.ID
			}
			if opt.CurrentValue != "" {
				s.currentModel = opt.CurrentValue
			}
			continue
		}
		if isThoughtLevelOption(opt) {
			applyEffortConfigOption(s, opt)
			foundEffort = true
			continue
		}
	}
	if !foundEffort {
		clearEffortConfigOption(s)
	}
}

func extractEffortsFromOptionValues(opts []configOptionValue) ([]string, bool) {
	var out []string
	var hasDefault bool
	seen := make(map[string]bool)
	var collect func(items []configOptionValue)
	collect = func(items []configOptionValue) {
		for _, v := range items {
			if len(v.Options) > 0 {
				collect(v.Options)
			}
			val := strings.ToLower(strings.TrimSpace(v.Value))
			if val == "" {
				val = strings.ToLower(strings.TrimSpace(v.ID))
			}
			if val == "" {
				continue
			}
			if val == "default" {
				hasDefault = true
				continue
			}
			if val == "auto" || val == "none" || val == "off" {
				continue
			}
			if !seen[val] {
				seen[val] = true
				out = append(out, val)
			}
		}
	}
	collect(opts)
	return out, hasDefault
}

func sameEffortSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]bool, len(a))
	for _, v := range a {
		seen[v] = true
	}
	for _, v := range b {
		if !seen[v] {
			return false
		}
	}
	return true
}

func (w *worker) noteConfigOptions(sessionID string, update json.RawMessage) {
	if !bytes.Contains(update, []byte("config_option_update")) {
		return
	}
	var u struct {
		SessionUpdate string         `json:"sessionUpdate"`
		Kind          string         `json:"kind"`
		ConfigOptions []configOption `json:"configOptions"`
	}
	if json.Unmarshal(update, &u) != nil {
		return
	}
	if u.SessionUpdate != "config_option_update" && u.Kind != "config_option_update" {
		return
	}
	opts := u.ConfigOptions
	if opts == nil {
		opts = []configOption{}
	}
	w.cfgMu.Lock()
	w.configOpts[sessionID] = opts
	w.cfgMu.Unlock()
}

func (w *worker) clearConfigOptions(sessionID string) {
	w.cfgMu.Lock()
	delete(w.configOpts, sessionID)
	w.cfgMu.Unlock()
}

func (w *worker) takeConfigOptions(sessionID string) ([]configOption, bool) {
	w.cfgMu.Lock()
	defer w.cfgMu.Unlock()
	opts, ok := w.configOpts[sessionID]
	if ok {
		delete(w.configOpts, sessionID)
	}
	return opts, ok
}

func (w *worker) setSessionModel(ctx context.Context, sess *acpSession, upstreamModel string) (bool, error) {
	w.clearConfigOptions(sess.id)
	var resRaw json.RawMessage
	var err error
	if sess.modelConfigID != "" {
		resRaw, err = w.call(ctx, "session/set_config_option", setConfigOptionParams{
			SessionID: sess.id,
			ConfigID:  sess.modelConfigID,
			Value:     upstreamModel,
		})
	} else if sess.useSetModel {
		resRaw, err = w.call(ctx, "session/set_model", setModelParams{
			SessionID: sess.id,
			ModelID:   upstreamModel,
		})
	} else {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	sess.currentModel = upstreamModel

	var cfgRes struct {
		ConfigOptions *[]configOption `json:"configOptions"`
	}
	if json.Unmarshal(resRaw, &cfgRes) == nil && cfgRes.ConfigOptions != nil {
		applySessionConfigOptions(sess, *cfgRes.ConfigOptions)
		w.clearConfigOptions(sess.id)
		return true, nil
	}
	if opts, ok := w.takeConfigOptions(sess.id); ok {
		applySessionConfigOptions(sess, opts)
		return true, nil
	}
	return false, nil
}

func (w *worker) discoverModelEfforts(ctx context.Context, sess *acpSession) (map[string][]string, bool) {
	// Probe only switches models via config/model RPCs and never sends session/prompt, so it spends no quota.
	initialModel := strings.TrimSpace(sess.currentModel)
	initialEfforts := append([]string(nil), sess.availableEfforts...)

	perModel := make(map[string][]string)
	sawModelSpecific := false
	sawEmptyModel := false
	complete := ctx.Err() == nil

	if initialModel != "" && initialModel != "default" && len(initialEfforts) > 0 {
		perModel[initialModel] = append([]string(nil), initialEfforts...)
	}

	nonDefaultModels := 0
	canSwitch := sess.modelConfigID != "" || sess.useSetModel
	if canSwitch {
		for _, mid := range sess.availableModels {
			mid = strings.TrimSpace(mid)
			if mid == "" || mid == "default" {
				continue
			}
			nonDefaultModels++
			if mid == initialModel && len(initialEfforts) > 0 {
				continue
			}
			if ctx.Err() != nil {
				complete = false
				break
			}
			updated, err := w.setSessionModel(ctx, sess, mid)
			if err != nil {
				complete = false
				if ctx.Err() != nil {
					break
				}
				continue
			}
			if updated {
				sawModelSpecific = true
				if len(sess.availableEfforts) > 0 {
					perModel[mid] = append([]string(nil), sess.availableEfforts...)
				} else {
					delete(perModel, mid)
					sawEmptyModel = true
				}
			} else if mid == initialModel && len(initialEfforts) == 0 {
				sawEmptyModel = true
			}
		}
	}
	if ctx.Err() != nil {
		complete = false
	}

	if sawModelSpecific {
		if len(perModel) == 0 {
			return nil, complete
		}
		// Keep "*" when every probed model reported the exact same non-empty levels so
		// account-wide agents still provide efforts for "default" and label aliases.
		if complete && !sawEmptyModel && nonDefaultModels > 0 && len(perModel) == nonDefaultModels {
			var shared []string
			uniform := true
			for _, vals := range perModel {
				if shared == nil {
					shared = vals
					continue
				}
				if !sameEffortSet(shared, vals) {
					uniform = false
					break
				}
			}
			if uniform && len(shared) > 0 && (len(initialEfforts) == 0 || sameEffortSet(shared, initialEfforts)) {
				perModel["*"] = append([]string(nil), shared...)
			}
		}
		return perModel, complete
	}
	if len(initialEfforts) == 0 {
		return nil, complete
	}
	efforts := map[string][]string{
		"*": initialEfforts,
	}
	if initialModel != "" && initialModel != "default" {
		efforts[initialModel] = append([]string(nil), initialEfforts...)
	}
	return efforts, complete
}

// sessionIdleLimit is how long an API conversation may sit unused before its
// upstream session is closed.
const sessionIdleLimit = time.Hour

// forgetSession drops a conversation's upstream session.
func (w *worker) forgetSession(sessionKey string) {
	w.sessMu.Lock()
	sess := w.sessions[sessionKey]
	if sess != nil && sess.fresh {
		sess = nil // it has missed nothing
	} else {
		delete(w.sessions, sessionKey)
	}
	idle := sess != nil && !sess.busy
	w.sessMu.Unlock()
	if idle {
		w.closeSession(sess)
	}
}

// releaseSession ends a turn. The session stays only if ok and it is still the
// one kept for the conversation; ref then names it for a later resume.
func (w *worker) releaseSession(req backend.ChatRequest, sess *acpSession, ok bool) (ref backend.AgentSession, kept bool) {
	w.sessMu.Lock()
	sess.busy = false
	kept = req.SessionKey != "" && w.sessions[req.SessionKey] == sess
	if kept && ok {
		sess.fresh = false
		sess.idleCompacted = false
		sess.history, _ = backend.ContinueSession(sess.history, req)
		sess.lastUsed = time.Now()
		ref = backend.AgentSession{
			AccountID: w.account().ID,
			SessionID: sess.id,
			Cwd:       sess.cwd,
			History:   sess.history,
			Launch:    w.launch,
			Model:     req.UpstreamModel,
			Effort:    req.ReasoningEffort,
			UpdatedAt: sess.lastUsed,
		}
	} else if kept {
		if sess.idleTimer != nil {
			sess.idleTimer.Stop()
			sess.idleTimer = nil
		}
		delete(w.sessions, req.SessionKey)
	}
	w.sessMu.Unlock()
	if !kept || !ok {
		w.closeSession(sess)
		return backend.AgentSession{}, false
	}
	w.scheduleIdleCompact(req.SessionKey, sess)
	return ref, true
}

// closeSession frees a session apx will not use again.
func (w *worker) closeSession(sess *acpSession) {
	w.sessMu.Lock()
	if sess.idleTimer != nil {
		sess.idleTimer.Stop()
		sess.idleTimer = nil
	}
	delete(w.permByID, sess.id)
	delete(w.acpModeByID, sess.id)
	delete(w.permHandlerByID, sess.id)
	w.sessMu.Unlock()
	w.forgetCommands(sess.id)
	w.clearConfigOptions(sess.id)
	w.endLoadReplay(sess.id)
	if w.canClose && w.alive() {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, _ = w.call(ctx, "session/close", map[string]string{"sessionId": sess.id})
		}()
	}
}

// takeSession returns the session to continue req in, or nil when it needs a
// new one. keep says whether that new one may be stored for the conversation.
// If background idle compaction holds the session, waitDone is non-nil so the
// caller can wait for it and retry.
func (w *worker) takeSession(req backend.ChatRequest, cwd string, prepare bool, delta *backend.SwitchDelta) (sess *acpSession, keep bool, waitDone <-chan struct{}) {
	var closing []*acpSession
	w.sessMu.Lock()
	for key, s := range w.sessions {
		if key != req.SessionKey && !s.busy && !s.host && s.idleTimer == nil && !s.compacting && time.Since(s.lastUsed) > sessionIdleLimit {
			delete(w.sessions, key)
			closing = append(closing, s)
		}
	}
	keep = req.SessionKey != ""
	if s, ok := w.sessions[req.SessionKey]; ok && keep {
		switch {
		case s.compacting && s.compactDone != nil:
			waitDone = s.compactDone
		case s.busy:
			// Another turn holds it; two prompts can't share a session.
			keep = false
		case s.cwd == cwd && (prepare || continues(s.history, req, false) || (delta != nil && s.history == delta.Seen)):
			// A prepare sends nothing, so it takes the session as it is; the
			// prompt that follows checks the history.
			if s.idleTimer != nil {
				s.idleTimer.Stop()
				s.idleTimer = nil
			}
			s.busy, sess = true, s
		default:
			if s.idleTimer != nil {
				s.idleTimer.Stop()
				s.idleTimer = nil
			}
			delete(w.sessions, req.SessionKey)
			closing = append(closing, s)
		}
	}
	w.sessMu.Unlock()
	for _, s := range closing {
		w.closeSession(s)
	}
	return sess, keep, waitDone
}

// continues reports whether a session that saw the turns summed in history may
// take req. A prepare has no new message, so the session must have seen them all.
func continues(history string, req backend.ChatRequest, prepare bool) bool {
	if prepare {
		return history == backend.HistorySum(req.Messages)
	}
	_, ok := backend.ContinueSession(history, req)
	return ok
}

// resumable reports whether the stored session may be reopened for req in this
// process: same account started the same way, same folder, and a history that
// req continues.
func (w *worker) resumable(ref *backend.AgentSession, req backend.ChatRequest, cwd string, prepare bool, delta *backend.SwitchDelta) bool {
	if ref == nil || ref.SessionID == "" || ref.History == "" || !(w.canResume || w.canLoad) {
		return false
	}
	acctID := w.account().ID
	if ref.AccountID != acctID || ref.Launch != w.launch || ref.Cwd != cwd || ref.Expired(time.Now()) {
		return false
	}
	if delta != nil && ref.History == delta.Seen {
		return true
	}
	return !backend.AnsweredElsewhere(req.SessionKey, acctID) && continues(ref.History, req, prepare)
}

// steerable reports whether a resumed session can be given req's model and
// effort. A resume reply may leave out the model and option state; the session
// then keeps what it last used, which is only right if req asks for the same.
func steerable(sess *acpSession, ref *backend.AgentSession, req backend.ChatRequest) bool {
	modelOK := sess.modelConfigID != "" || sess.useSetModel || req.UpstreamModel == ref.Model
	effortOK := sess.effortConfigID != "" || req.ReasoningEffort == ref.Effort
	return modelOK && effortOK
}

func (w *worker) acquireSession(ctx context.Context, req backend.ChatRequest, cwd string, mcpServers []any, prepare bool, delta *backend.SwitchDelta) (*acpSession, bool, error) {
	upstreamModel, reasoningEffort, acpMode := req.UpstreamModel, req.ReasoningEffort, req.ACPMode
	var sess *acpSession
	var keep bool
	for {
		var waitDone <-chan struct{}
		sess, keep, waitDone = w.takeSession(req, cwd, prepare, delta)
		if waitDone == nil {
			break
		}
		select {
		case <-waitDone:
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
	reused := sess != nil && !sess.fresh

	if ref := req.ResumeSession; sess == nil && keep && w.resumable(ref, req, cwd, prepare, delta) {
		resumed, err := w.resumeSession(ctx, ref.SessionID, cwd, mcpServers)
		switch {
		case err == nil && steerable(resumed, ref, req):
			sess, reused = resumed, true
			w.sessMu.Lock()
			sess.busy, sess.host, sess.history, sess.lastUsed = true, req.HostTools, ref.History, time.Now()
			w.sessions[req.SessionKey] = sess
			w.sessMu.Unlock()
		case err == nil:
			w.closeSession(resumed)
		case ctx.Err() != nil:
			return nil, false, ctx.Err()
		default:
			// The agent may have pruned it. A new session gets the history as text.
			if w.mgr.logs != nil {
				w.mgr.logs.Warn("acp", fmt.Sprintf("could not resume the agent session, replaying the history instead: %v", err))
			}
		}
	}

	if sess == nil {
		var err error
		sess, err = w.newSession(ctx, cwd, mcpServers)
		if err != nil {
			return nil, false, err
		}
		w.sessMu.Lock()
		sess.busy, sess.fresh, sess.host, sess.lastUsed = true, true, req.HostTools, time.Now()
		if keep {
			w.sessions[req.SessionKey] = sess
		}
		w.sessMu.Unlock()
	}

	effectivePerm := w.account().PermissionMode
	w.sessMu.Lock()
	switch {
	case req.PermissionMode != "":
		w.permByID[sess.id] = req.PermissionMode
		effectivePerm = req.PermissionMode
	case req.HostDecidesPermissions && (!w.account().PermissionModeExplicit || w.account().PermissionMode == config.PermDeny):
		// No host mode and no account override: ask the host. An account left on
		// deny asks too, so a refusal comes from the host that can approve it
		// (Full access answers for itself) and not from a silent reject.
		w.permByID[sess.id] = config.PermAsk
		effectivePerm = config.PermAsk
	default:
		delete(w.permByID, sess.id)
	}
	w.acpModeByID[sess.id] = acpMode
	if req.PermissionHandler != nil {
		w.permHandlerByID[sess.id] = req.PermissionHandler
	} else {
		delete(w.permHandlerByID, sess.id)
	}
	w.sessMu.Unlock()

	w.applySessionMode(ctx, sess, acpMode, effectivePerm)

	if upstreamModel != "" && upstreamModel != "default" && upstreamModel != sess.currentModel {
		_, _ = w.setSessionModel(ctx, sess, upstreamModel)
	}

	if sess.effortConfigID != "" {
		targetEffort := strings.ToLower(strings.TrimSpace(reasoningEffort))
		if targetEffort == "" && sess.hasDefaultEffort && sess.currentEffort != "" && !strings.EqualFold(sess.currentEffort, "default") {
			targetEffort = "default"
		}
		if targetEffort != "" && !strings.EqualFold(targetEffort, strings.TrimSpace(sess.currentEffort)) {
			if _, err := w.call(ctx, "session/set_config_option", setConfigOptionParams{
				SessionID: sess.id,
				ConfigID:  sess.effortConfigID,
				Value:     targetEffort,
			}); err == nil {
				sess.currentEffort = targetEffort
			}
		}
	}
	return sess, reused, nil
}

// SetSessionMode forwards a host mode update immediately to any already-open
// upstream ACP session keyed by sessionKey.
func (m *Manager) SetSessionMode(ctx context.Context, sessionKey, acpMode, permMode string) {
	if sessionKey == "" {
		return
	}
	m.mu.Lock()
	workers := make([]*worker, 0, len(m.workers))
	for _, w := range m.workers {
		workers = append(workers, w)
	}
	m.mu.Unlock()

	for _, w := range workers {
		if !w.alive() {
			continue
		}
		w.sessMu.Lock()
		sess := w.sessions[sessionKey]
		if sess != nil {
			if permMode != "" {
				w.permByID[sess.id] = permMode
			}
			w.acpModeByID[sess.id] = acpMode
		}
		w.sessMu.Unlock()
		if sess != nil {
			effectivePerm := permMode
			if effectivePerm == "" {
				effectivePerm = w.account().PermissionMode
			}
			w.applySessionMode(ctx, sess, acpMode, effectivePerm)
		}
	}
}

func (w *worker) applySessionMode(ctx context.Context, sess *acpSession, acpMode, effectivePerm string) {
	w.sessMu.Lock()
	curMode := sess.currentMode
	snap := &acpSession{
		currentMode:    curMode,
		availableModes: sess.availableModes,
		modeConfigID:   sess.modeConfigID,
	}
	w.sessMu.Unlock()

	targetMode := resolveUpstreamMode(snap, acpMode, effectivePerm)
	if targetMode == "" || strings.EqualFold(targetMode, curMode) {
		return
	}
	if snap.modeConfigID != "" {
		if _, err := w.call(ctx, "session/set_config_option", setConfigOptionParams{
			SessionID: sess.id,
			ConfigID:  snap.modeConfigID,
			Value:     targetMode,
		}); err == nil {
			w.sessMu.Lock()
			sess.currentMode = targetMode
			w.sessMu.Unlock()
		}
		return
	}
	if _, err := w.call(ctx, "session/set_mode", map[string]string{
		"sessionId": sess.id,
		"modeId":    targetMode,
	}); err == nil {
		w.sessMu.Lock()
		sess.currentMode = targetMode
		w.sessMu.Unlock()
	}
}

// resolveUpstreamMode maps an apx ACP mode (or account permission mode) to an
// upstream agent's advertised mode ID. Agents like codex-acp use different IDs
// (such as "agent-full-access" instead of "bypassPermissions") and default to
// "agent" (Guardian auto-review) unless explicitly switched.
func resolveUpstreamMode(sess *acpSession, acpMode, permMode string) string {
	match := func(candidates ...string) string {
		for _, want := range candidates {
			for _, avail := range sess.availableModes {
				if strings.EqualFold(avail, want) {
					return avail
				}
			}
		}
		return ""
	}
	if acpMode != "" {
		if len(sess.availableModes) == 0 {
			return acpMode
		}
		if exact := match(acpMode); exact != "" {
			return exact
		}
		switch strings.ToLower(strings.TrimSpace(acpMode)) {
		case "bypasspermissions", "bypass", "full-access", "full_access":
			if m := match("bypassPermissions", "agent-full-access", "full-access", "full_access", "yolo", "auto-approve"); m != "" {
				return m
			}
		case "auto":
			if m := match("auto", "agent-full-access", "bypassPermissions", "full-access", "yolo"); m != "" {
				return m
			}
		case "acceptedits", "accept-edits", "auto-accept-edits":
			if m := match("acceptEdits", "auto_edit", "auto-edit", "workspace-write"); m != "" {
				return m
			}
		case "default", "approval-required", "manual":
			if m := match("default", "ask", "manual", "approval-required", "workspace-write"); m != "" {
				return m
			}
		case "plan":
			if m := match("plan", "read-only", "readonly", "architect"); m != "" {
				return m
			}
		}
		return acpMode
	}
	if permMode == config.PermAsk {
		switch strings.ToLower(strings.TrimSpace(sess.currentMode)) {
		case "bypasspermissions", "agent-full-access", "full-access", "full_access", "yolo", "auto-approve", "plan", "read-only", "readonly":
			if m := match("default", "ask", "manual", "agent", "workspace-write"); m != "" {
				return m
			}
		}
	}
	if permMode == config.PermAutoApprove && strings.EqualFold(sess.currentMode, "agent") {
		if m := match("agent-full-access"); m != "" {
			return m
		}
	}
	return ""
}

func normalizeRPCID(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	return strings.Trim(s, `"`)
}

func extractUpdateParts(raw json.RawMessage, toolMode string) (delta, thought string, passthrough bool) {
	var u struct {
		SessionUpdate string          `json:"sessionUpdate"`
		Kind          string          `json:"kind"`
		Title         string          `json:"title"`
		Status        string          `json:"status"`
		Content       json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &u); err != nil {
		return "", "", false
	}
	kind := u.SessionUpdate
	if kind == "" {
		kind = u.Kind
	}

	switch kind {
	case "agent_message_chunk":
		return extractTextFromContent(u.Content), "", false
	case "agent_thought_chunk":
		return "", extractTextFromContent(u.Content), true
	case "tool_call":
		if toolMode == config.ToolActivityText && u.Title != "" {
			return fmt.Sprintf("\n[tool: %s]\n", u.Title), "", true
		}
		return "", "", true
	case "tool_call_update":
		if toolMode == config.ToolActivityText && u.Title != "" && u.Status != "" {
			return fmt.Sprintf("\n[tool %s: %s]\n", u.Status, u.Title), "", true
		}
		return "", "", true
	case "plan", "usage_update":
		return "", "", true
	}
	return "", "", false
}

func extractTextFromContent(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	// Official ACP v1: content: { "type": "text", "text": "..." }
	var single struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &single); err == nil {
		if single.Text != "" {
			return single.Text
		}
		if len(single.Content) > 0 {
			var sb strings.Builder
			for _, b := range single.Content {
				if b.Text != "" {
					sb.WriteString(b.Text)
				}
			}
			return sb.String()
		}
	}
	// Array of content blocks.
	var arr []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &arr); err == nil {
		var sb strings.Builder
		for _, b := range arr {
			if b.Text != "" {
				sb.WriteString(b.Text)
			}
		}
		return sb.String()
	}
	return ""
}

var agyQuotaReplyRe = regexp.MustCompile(`(?i)(quota|(usage|weekly|daily|hourly|5[- ]?hour|rate)[ -]?limit).*(reached|exceeded|exhausted)|reached your (usage|weekly|daily|hourly|5[- ]?hour) limit|out of (quota|usage|credits)`)

// isAgyQuotaReply reports whether an agent message chunk is agy's quota notice.
// agy sends it as reply text and ends the turn normally, not as an RPC error.
func isAgyQuotaReply(delta string) bool {
	t := strings.TrimSpace(delta)
	return strings.HasPrefix(t, "⚠") && len(t) < 400 && !strings.Contains(t, "\n") &&
		agyQuotaReplyRe.MatchString(t)
}

// warnDenied logs a permission request that apx refused without asking
// anyone, so a silent "user denied permission" from the agent has a visible
// cause and a way to change it.
func (w *worker) warnDenied(acct config.AccountConfig, mode string, toolCall json.RawMessage) {
	if w.mgr.logs == nil {
		return
	}
	var tc permissionToolCallMeta
	_ = json.Unmarshal(toolCall, &tc)
	what := firstNonEmptyStr(tc.Title, tc.Name, "a tool call")
	w.mgr.logs.Add(logbuf.Entry{
		Level:   logbuf.LevelWarn,
		Kind:    "acp",
		Account: acct.Name,
		Message: fmt.Sprintf("denied %q without asking: permission_mode is %q. Change it with: apx accounts edit %s --permission auto-approve|ask", what, mode, acct.ID),
	})
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
