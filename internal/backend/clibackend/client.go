package clibackend

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/plugins"
	"github.com/bberka/agentpassage/internal/procutil"
	"github.com/bberka/agentpassage/internal/sharing"
	"github.com/bberka/agentpassage/internal/skills"
)

// cliSession is a CLI conversation that later turns can resume.
type cliSession struct {
	id            string
	history       string // see backend.ContinueSession
	ctx           cliContext
	idleTimer     *time.Timer
	compacting    bool
	compactDone   chan struct{}
	compactCancel context.CancelFunc
	idleCompacted bool
}

// Manager executes direct CLI proxy requests (claude -p, codex exec, agy --print, opencode run, etc.)
// without requiring an external ACP adapter.
type Manager struct {
	mu         sync.Mutex
	dataDir    string
	registry   *descriptors.Registry
	logs       *logbuf.Buffer
	sessions   map[string]*cliSession // by "<accountID>:<sessionKey>"
	silence    time.Duration
	builtInMCP func() (string, string)
	closed     bool

	compactPct, compactTokens int           // see SetAutoCompact
	compactIdle               time.Duration // see SetAutoCompactIdle
}

// SetAutoCompact sets when a resumed session is compacted before its next
// turn: at percent of its context window or at a token count. 0 turns either
// off. It only applies to agents that report their context use.
func (m *Manager) SetAutoCompact(percent, tokens int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.compactPct, m.compactTokens = percent, tokens
}

// SetAutoCompactIdle sets how long a CLI session sits idle before apx compacts
// it proactively while the provider's prompt cache is still warm. Zero turns
// it off.
func (m *Manager) SetAutoCompactIdle(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d < 0 {
		d = 0
	}
	m.compactIdle = d
}

// Close stops pending idle-compact timers and cancels any running background
// compaction.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	for _, s := range m.sessions {
		if s.idleTimer != nil {
			s.idleTimer.Stop()
			s.idleTimer = nil
		}
		if s.compactCancel != nil {
			s.compactCancel()
		}
	}
}

func NewManager(dataDir string, reg *descriptors.Registry, logs *logbuf.Buffer) *Manager {
	return &Manager{
		dataDir:  dataDir,
		registry: reg,
		logs:     logs,
		sessions: make(map[string]*cliSession),
		silence:  config.DefaultAgentSilenceTimeout,
	}
}

// SetSilenceTimeout sets how long a CLI agent may go without output. Zero
// disables the limit.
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

// SetBuiltInMCP sets a lookup for apx's HTTP /mcp endpoint (url, bearer).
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

func (m *Manager) LoginCommand(acct config.AccountConfig) (*exec.Cmd, string, error) {
	desc, ok := m.registry.GetCLI(acct.Backend)
	if !ok {
		return nil, "", fmt.Errorf("unknown CLI backend %q", acct.Backend)
	}
	if len(desc.LoginCmd) == 0 && len(acct.CustomLogin) == 0 {
		return nil, "", fmt.Errorf("backend %q has no login command configured", acct.Backend)
	}
	loginArgs := desc.LoginCmd
	if len(acct.CustomLogin) > 0 {
		loginArgs = acct.CustomLogin
	}
	profileDir := ""
	var extraEnv []string
	if !acct.UseHostProfile {
		var err error
		profileDir, err = config.EnsureProfileDir(m.dataDir, acct.Backend, acct.Name)
		if err != nil {
			return nil, "", err
		}
		extraEnv = desc.ExpandEnv(profileDir, acct.Name, acct.CustomEnv)
	}
	expanded := make([]string, len(loginArgs))
	for i, s := range loginArgs {
		s = strings.ReplaceAll(s, "{profile}", profileDir)
		s = strings.ReplaceAll(s, "{account}", acct.Name)
		expanded[i] = s
	}
	cmd := exec.Command(expanded[0], expanded[1:]...)
	// Signing in runs outside the sandbox and needs the browser, so it keeps
	// the full environment, as it does for ACP accounts.
	loginAcct := acct
	loginAcct.Sandbox = ""
	cmd.Env = backend.SanitizeChildEnv(os.Environ(), extraEnv, loginAcct)
	return cmd, profileDir, nil
}

var _ backend.Backend = (*Manager)(nil)

// Discover implements backend.Backend.
func (m *Manager) Discover(ctx context.Context, acct config.AccountConfig, _ backend.DiscoverOptions) (backend.DiscoveryResult, error) {
	models, err := m.TestAccount(ctx, acct)
	return backend.DiscoveryResult{Models: models}, err
}

// Test implements backend.Backend.
func (m *Manager) Test(ctx context.Context, acct config.AccountConfig) ([]string, error) {
	return m.TestAccount(ctx, acct)
}

// TestAccount verifies the CLI binary exists and fetches live models when supported (e.g. `agy models`, `opencode models`).
func (m *Manager) TestAccount(ctx context.Context, acct config.AccountConfig) ([]string, error) {
	desc, ok := m.registry.GetCLI(acct.Backend)
	if !ok {
		return nil, fmt.Errorf("unknown CLI backend %q", acct.Backend)
	}

	bin := desc.Binary
	if len(acct.CustomCommand) > 0 {
		bin = acct.CustomCommand[0]
	}
	if bin == "" {
		return nil, fmt.Errorf("no CLI binary configured for %s", acct.Name)
	}
	if _, err := exec.LookPath(bin); err != nil {
		return nil, fmt.Errorf("CLI binary %q not found on PATH", bin)
	}

	var profileDir string
	var extraEnv []string
	if !acct.UseHostProfile {
		var err error
		profileDir, err = config.EnsureProfileDir(m.dataDir, acct.Backend, acct.Name)
		if err != nil {
			return nil, err
		}
		extraEnv = desc.ExpandEnv(profileDir, acct.Name, acct.CustomEnv)
	}
	// The test runs the agent's own program, so it gets the account's sandbox.
	start := backend.SandboxStart{DataDir: m.dataDir, ProfileDir: profileDir}

	// If descriptor supports a models command (e.g. `agy models`, `opencode models`), run it to discover real models.
	if len(desc.ModelsCmd) > 0 {
		tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		argv, sandboxEnv, err := backend.SandboxCommand(acct, start, desc.ModelsCmd)
		if err != nil {
			return nil, err
		}
		cmd := procutil.HideWindow(exec.CommandContext(tctx, argv[0], argv[1:]...))
		cmd.Env = backend.SanitizeChildEnv(os.Environ(), append(extraEnv, sandboxEnv...), acct)
		out, err := cmd.CombinedOutput()
		if err != nil {
			msg := strings.TrimSpace(string(out))
			if msg == "" {
				msg = err.Error()
			}
			return nil, backend.ClassifyAgentError(errors.New(msg))
		}
		outStr := string(out)
		lowerOut := strings.ToLower(outStr)
		if strings.Contains(lowerOut, "not authenticated") || strings.Contains(lowerOut, "not logged in") || strings.Contains(lowerOut, "authentication required") {
			return nil, backend.ClassifyAgentError(errors.New(strings.TrimSpace(outStr)))
		}
		parsed := parseModelsCLIOutput(outStr)
		if len(parsed) > 0 {
			return parsed, nil
		}
	}

	// Fallback: verify binary runs `--version`.
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	argv, sandboxEnv, err := backend.SandboxCommand(acct, start, []string{bin, "--version"})
	if err != nil {
		return nil, err
	}
	cmd := procutil.HideWindow(exec.CommandContext(tctx, argv[0], argv[1:]...))
	cmd.Env = backend.SanitizeChildEnv(os.Environ(), append(extraEnv, sandboxEnv...), acct)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("%s --version failed: %s (%w)", bin, strings.TrimSpace(string(out)), err)
	}
	return acct.Models, nil
}

// shareSkills links the user's skills for this agent into its profile. It runs
// per request, so skills added later are picked up.
func (m *Manager) shareSkills(acct config.AccountConfig, profileDir string) {
	home, err := os.UserHomeDir()
	if err == nil {
		choices, _ := sharing.Load(m.dataDir)
		err = skills.ShareWithProfile(acct.Backend, home, profileDir, choices.SkillsOff)
	}
	if err != nil && m.logs != nil {
		m.logs.Warn("cli", fmt.Sprintf("share skills with %s/%s: %v", acct.Backend, acct.Name, err))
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
		choices, _ := sharing.Load(m.dataDir)
		err = plugins.ShareWithProfile(acct.Backend, home, profileDir, choices.AllowsPlugin)
	}
	if err != nil && m.logs != nil {
		m.logs.Warn("cli", fmt.Sprintf("share plugins with %s/%s: %v", acct.Backend, acct.Name, err))
	}
}

func (m *Manager) Complete(ctx context.Context, acct config.AccountConfig, req backend.ChatRequest) (*backend.ChatResponse, error) {
	var sb strings.Builder
	var sessionID string
	var used *backend.Usage
	err := m.Stream(ctx, acct, req, func(ch backend.StreamChunk) error {
		if ch.Delta != "" {
			sb.WriteString(ch.Delta)
		}
		if ch.SessionID != "" {
			sessionID = ch.SessionID
		}
		if ch.Usage != nil {
			used = ch.Usage
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	resp := &backend.ChatResponse{
		ID:           fmt.Sprintf("cli_%d", time.Now().UnixNano()),
		Model:        req.Model,
		Content:      sb.String(),
		FinishReason: "stop",
		ToolsIgnored: req.HasTools,
		SessionID:    sessionID,
	}
	if used != nil {
		resp.Usage = *used
	}
	return resp, nil
}

func (m *Manager) Stream(ctx context.Context, acct config.AccountConfig, req backend.ChatRequest, cb backend.StreamCallback) (err error) {
	desc, ok := m.registry.GetCLI(acct.Backend)
	if !ok {
		return fmt.Errorf("unknown CLI backend %q", acct.Backend)
	}

	cwd := strings.TrimSpace(req.Cwd)
	if cwd == "" {
		cwd = strings.TrimSpace(acct.DefaultCwd)
	}
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	// Before anything is written or started for a run that will be refused.
	if err := backend.SandboxCheck(acct, nil); err != nil {
		return err
	}
	if err := backend.SandboxFolder(acct, cwd); err != nil {
		return err
	}

	var profileDir string
	var extraEnv []string
	if acct.UseHostProfile {
		for k, v := range acct.CustomEnv {
			extraEnv = append(extraEnv, k+"="+v)
		}
	} else {
		var err error
		profileDir, err = config.EnsureProfileDir(m.dataDir, acct.Backend, acct.Name)
		if err != nil {
			return err
		}
		_ = os.MkdirAll(filepath.Join(profileDir, ".config"), 0o700)
		_ = os.MkdirAll(filepath.Join(profileDir, ".gemini"), 0o700)
		extraEnv = desc.ExpandEnv(profileDir, acct.Name, acct.CustomEnv)
		m.shareSkills(acct, profileDir)
		// A sandboxed agent cannot read plugins: they live in the home
		// folder it is kept out of, and nothing makes them readable.
		if acct.Sandbox == "" {
			m.sharePlugins(acct, profileDir)
		}
		if err := recoverProfileMCP(ctx, acct.Backend, profileDir); err != nil && m.logs != nil {
			m.logs.Warn("cli", fmt.Sprintf("recover MCP servers for %s/%s: %v", acct.Backend, acct.Name, err))
		}
	}

	var existingSID, history string
	var lastCtx cliContext
	useDelta := false
	var delta backend.SwitchDelta
	sessMapKey := ""
	if req.SessionKey != "" {
		sessMapKey = acct.ID + ":" + req.SessionKey
		delta, useDelta = backend.DeltaReplay(req.SessionKey, acct.ID, req)
		for {
			m.mu.Lock()
			if backend.AnsweredElsewhere(req.SessionKey, acct.ID) && !useDelta {
				if prev := m.sessions[sessMapKey]; prev != nil && prev.idleTimer != nil {
					prev.idleTimer.Stop()
					prev.idleTimer = nil
				}
				delete(m.sessions, sessMapKey)
			}
			kept := m.sessions[sessMapKey]
			if kept != nil && kept.compacting && kept.compactDone != nil {
				done := kept.compactDone
				m.mu.Unlock()
				select {
				case <-done:
					continue
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			if kept != nil {
				if kept.idleTimer != nil {
					kept.idleTimer.Stop()
					kept.idleTimer = nil
				}
				if kept.id != "" {
					if useDelta && kept.history == delta.Seen {
						existingSID, history, lastCtx = kept.id, kept.history, kept.ctx
					} else if _, ok := backend.ContinueSession(kept.history, req); ok {
						existingSID, history, lastCtx = kept.id, kept.history, kept.ctx
						useDelta = false
					} else {
						delete(m.sessions, sessMapKey)
						useDelta = false
					}
				} else {
					useDelta = false
				}
			} else {
				useDelta = false
			}
			m.mu.Unlock()
			break
		}
	}
	effectiveAcct := acct
	switch {
	case req.PermissionMode != "":
		effectiveAcct.PermissionMode = req.PermissionMode
	case req.HostDecidesPermissions && !acct.PermissionModeExplicit:
		effectiveAcct.PermissionMode = config.PermAsk
	}
	var discoveredSID string
	defer func() {
		if sessMapKey == "" {
			return
		}
		m.mu.Lock()
		if prev := m.sessions[sessMapKey]; prev != nil && prev.idleTimer != nil {
			prev.idleTimer.Stop()
			prev.idleTimer = nil
		}
		if err != nil {
			// The session may not hold this turn; replay full history next time.
			delete(m.sessions, sessMapKey)
		} else if discoveredSID != "" {
			next, _ := backend.ContinueSession(history, req)
			s := &cliSession{id: discoveredSID, history: next, ctx: lastCtx}
			m.sessions[sessMapKey] = s
			if !m.closed && m.compactIdle > 0 && desc.CompactCmd != "" && len(acct.CustomCommand) == 0 && needsIdleCompact(lastCtx, m.compactPct, m.compactTokens) {
				reqCopy := backend.ChatRequest{
					UpstreamModel:   req.UpstreamModel,
					ReasoningEffort: req.ReasoningEffort,
					ACPMode:         req.ACPMode,
				}
				envCopy := append([]string(nil), extraEnv...)
				s.idleTimer = time.AfterFunc(m.compactIdle, func() {
					m.runIdleCompact(sessMapKey, s, desc, effectiveAcct, reqCopy, cwd, profileDir, envCopy)
				})
			}
		}
		m.mu.Unlock()
		if err == nil {
			backend.RecordAnswerFor(req.SessionKey, acct.ID, req)
		}
	}()

	var promptText string
	var promptAtts []backend.Attachment
	if useDelta && existingSID != "" {
		promptText = backend.AppendContinuation(delta.Prompt, req.PartialReply)
		promptAtts = backend.PromptAttachments(delta.Messages, false)
	} else {
		promptText = backend.AppendContinuation(backend.FormatPrompt(req.Messages, existingSID != ""), req.PartialReply)
		promptAtts = backend.PromptAttachments(req.Messages, existingSID != "")
	}
	promptText += attachmentNotes(ctx, promptAtts)
	m.mu.Lock()
	pct, tokens := m.compactPct, m.compactTokens
	m.mu.Unlock()
	if existingSID != "" && desc.CompactCmd != "" && len(acct.CustomCommand) == 0 && needsCompact(lastCtx, pct, tokens) {
		m.compactSession(ctx, desc, effectiveAcct, req, existingSID, cwd, profileDir, extraEnv)
		lastCtx.used = 0
	}
	argv, err := buildCLIArgs(desc, effectiveAcct, req.UpstreamModel, req.ReasoningEffort, promptText, existingSID, cwd, profileDir, req.ACPMode)
	if err != nil {
		return err
	}

	if req.HostTools && !acct.UseHostProfile && len(acct.CustomCommand) == 0 {
		args, env, cleanup := m.hostMCP(ctx, acct, profileDir, cwd)
		defer cleanup()
		argv = slices.Insert(argv, 1, args...)
		extraEnv = append(extraEnv, env...)
	}

	var watch *backend.SilenceWatch
	if limit := m.silenceTimeout(); limit > 0 {
		var cancel context.CancelCauseFunc
		ctx, cancel = context.WithCancelCause(ctx)
		defer cancel(nil)
		watch = backend.NewSilenceWatch(limit, func() {
			cancel(backend.SilenceLimitError(limit))
		})
		defer watch.Stop()
	}

	cmd, stdout, stderrBuf, argv, err := m.startProcess(ctx, acct, profileDir, cwd, extraEnv, argv)
	if err != nil {
		return err
	}

	emittedText := false
	var streamErr error
	var lastUsage *backend.Usage

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		watch.Touch()
		if desc.CompactCmd != "" {
			if used, window := parseContextLine(line); used > 0 || window > 0 {
				if used > 0 {
					lastCtx.used = used
				}
				if window > 0 {
					lastCtx.window = window
				}
			}
		}
		delta, sid, isFinalFallback := parseCLIOutputLine(desc.OutputFormat, line)
		if sid != "" {
			discoveredSID = sid
		}
		if u := parseUsageLine(line); u != nil {
			lastUsage = u
		}
		// Avoid duplicating text if a final `result` summary repeats already-streamed deltas.
		if isFinalFallback && emittedText {
			continue
		}
		if delta != "" {
			emittedText = true
			if err := cb(backend.StreamChunk{
				Delta:        delta,
				ToolsIgnored: req.HasTools,
				SessionID:    discoveredSID,
			}); err != nil {
				streamErr = err
				_ = cmd.Process.Kill()
				break
			}
		}
	}

	scanErr := scanner.Err()
	if scanErr != nil {
		// Unblock a child still writing to a full stdout pipe before Wait.
		_ = stdout.Close()
	}
	waitErr := cmd.Wait()
	if streamErr != nil {
		return streamErr
	}
	if cause := context.Cause(ctx); errors.Is(cause, backend.ErrSilent) {
		return backend.ClassifyAgentError(cause)
	}
	if scanErr != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return ctx.Err()
		}
		return backend.ClassifyAgentError(fmt.Errorf("%s output error: %w", argv[0], scanErr))
	}
	if waitErr != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return ctx.Err()
		}
		errMsg := strings.TrimSpace(stderrBuf.String())
		if errMsg == "" {
			errMsg = waitErr.Error()
		}
		return backend.ClassifyAgentError(fmt.Errorf("%s failed: %s", argv[0], errMsg))
	}

	return cb(backend.StreamChunk{
		FinishReason: "stop",
		ToolsIgnored: req.HasTools,
		SessionID:    discoveredSID,
		Usage:        lastUsage,
	})
}

func buildCLIArgs(desc descriptors.CLIDescriptor, acct config.AccountConfig, model, effort, prompt, sessionID, cwd, profileDir, acpMode string) ([]string, error) {
	if len(acct.CustomCommand) > 0 {
		out := make([]string, 0, len(acct.CustomCommand)+1)
		hasPromptPlaceholder := false
		for _, tok := range acct.CustomCommand {
			if strings.Contains(tok, "{prompt}") {
				hasPromptPlaceholder = true
			}
			tok = strings.ReplaceAll(tok, "{prompt}", prompt)
			tok = strings.ReplaceAll(tok, "{model}", model)
			tok = strings.ReplaceAll(tok, "{effort}", effort)
			tok = strings.ReplaceAll(tok, "{session}", sessionID)
			tok = strings.ReplaceAll(tok, "{profile}", profileDir)
			tok = strings.ReplaceAll(tok, "{cwd}", cwd)
			out = append(out, tok)
		}
		if !hasPromptPlaceholder {
			out = append(out, prompt)
		}
		return out, nil
	}

	if desc.Binary == "" {
		return nil, fmt.Errorf("CLI backend %q has no binary configured", desc.ID)
	}

	args := []string{desc.Binary}

	// Special subcommand resume form for Codex: `codex exec resume <sid> --json --skip-git-repo-check ...`
	if desc.ResumeSubcmd && sessionID != "" {
		args = append(args, "exec", "resume", sessionID, "--json", "--skip-git-repo-check")
	} else {
		args = append(args, desc.BaseArgs...)
		if desc.ResumeFlag != "" && sessionID != "" {
			args = append(args, desc.ResumeFlag, sessionID)
		}
	}

	if desc.CwdFlag != "" && cwd != "" && !desc.ResumeSubcmd {
		args = append(args, desc.CwdFlag, cwd)
	}
	if desc.ModelFlag != "" && model != "" && model != "default" {
		args = append(args, desc.ModelFlag, model)
	}
	if desc.EffortFlag != "" && effort != "" {
		args = append(args, desc.EffortFlag, effort)
	}
	switch strings.ToLower(strings.TrimSpace(acpMode)) {
	case "plan":
		if len(desc.PlanArgs) > 0 {
			args = append(args, desc.PlanArgs...)
		}
	case "acceptedits", "accept-edits", "auto-accept-edits":
		if len(desc.AcceptEditsArgs) > 0 {
			args = append(args, desc.AcceptEditsArgs...)
		}
	case "default", "approval-required", "manual":
		// Ask / default mode: never attach auto-approve flags.
	default:
		if acct.PermissionMode == config.PermAutoApprove && len(desc.AutoApproveArgs) > 0 {
			args = append(args, desc.AutoApproveArgs...)
		}
	}

	if desc.PromptFlag != "" {
		args = append(args, desc.PromptFlag, prompt)
	} else {
		args = append(args, prompt)
	}
	return args, nil
}

// compactSession resumes the session with the agent's compact command and
// drops what it prints. A failure is logged, and the turn goes on without it.
func (m *Manager) compactSession(ctx context.Context, desc descriptors.CLIDescriptor, acct config.AccountConfig, req backend.ChatRequest, sid, cwd, profileDir string, extraEnv []string) {
	m.compactSessionWithReason(ctx, desc, acct, req, sid, cwd, profileDir, extraEnv, "auto compacted a session near its context limit")
}

func (m *Manager) compactSessionWithReason(ctx context.Context, desc descriptors.CLIDescriptor, acct config.AccountConfig, req backend.ChatRequest, sid, cwd, profileDir string, extraEnv []string, reason string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	argv, err := buildCLIArgs(desc, acct, req.UpstreamModel, req.ReasoningEffort, desc.CompactCmd, sid, cwd, profileDir, req.ACPMode)
	if err == nil {
		var cmd *exec.Cmd
		var stdout io.ReadCloser
		var stderr *cappedBuffer
		cmd, stdout, stderr, _, err = m.startProcess(ctx, acct, profileDir, cwd, append([]string(nil), extraEnv...), argv)
		if err == nil {
			sc := bufio.NewScanner(stdout)
			sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
			drain(ctx, sc)
			if werr := cmd.Wait(); werr != nil {
				err = fmt.Errorf("%s: %s", werr, strings.TrimSpace(stderr.String()))
			}
		}
	}
	if m.logs == nil {
		return
	}
	if err != nil {
		m.logs.Warn("cli", "auto compact failed: "+err.Error())
		return
	}
	m.logs.Info("cli", reason)
}

func (m *Manager) runIdleCompact(sessMapKey string, s *cliSession, desc descriptors.CLIDescriptor, acct config.AccountConfig, req backend.ChatRequest, cwd, profileDir string, extraEnv []string) {
	m.mu.Lock()
	if m.closed || m.compactIdle <= 0 || m.sessions[sessMapKey] != s || s.compacting || s.idleCompacted || !needsIdleCompact(s.ctx, m.compactPct, m.compactTokens) {
		s.idleTimer = nil
		m.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	done := make(chan struct{})
	s.compacting = true
	s.idleTimer = nil
	s.compactDone = done
	s.compactCancel = cancel
	sid := s.id
	m.mu.Unlock()

	m.compactSessionWithReason(ctx, desc, acct, req, sid, cwd, profileDir, extraEnv, "auto compacted an idle session before cache expiry")
	cancel()

	m.mu.Lock()
	s.compacting = false
	s.idleCompacted = true
	s.ctx.used = 0
	s.compactCancel = nil
	s.compactDone = nil
	close(done)
	m.mu.Unlock()
}

const maxStderrBytes = 64 * 1024

// cappedBuffer caps captured stderr so a runaway child process cannot exhaust
// memory. Writes beyond limit are discarded while reporting len(p).
type cappedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.limit - b.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = b.buf.Write(p[:rem])
			b.truncated = true
		} else {
			_, _ = b.buf.Write(p)
		}
	} else {
		b.truncated = true
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.truncated {
		return b.buf.String() + "\n... (stderr truncated)"
	}
	return b.buf.String()
}

// startProcess starts one agent run inside the account's sandbox rules and
// returns it with its output pipe, its stderr buffer and the argv it ran.
func (m *Manager) startProcess(ctx context.Context, acct config.AccountConfig, profileDir, cwd string, extraEnv, argv []string) (*exec.Cmd, io.ReadCloser, *cappedBuffer, []string, error) {
	// Each run is its own process, so its rules follow the folder it works in
	// and what is shared right now.
	shared, left := backend.SandboxShared(acct, m.dataDir, cwd)
	if len(left) > 0 && m.logs != nil {
		m.logs.Warn("cli", fmt.Sprintf("sandbox of %s/%s: not shared, because it would open the sandbox: %s", acct.Backend, acct.Name, strings.Join(left, ", ")))
	}
	argv, sandboxEnv, err := backend.SandboxCommand(acct, backend.SandboxStart{DataDir: m.dataDir, ProfileDir: profileDir, Dir: cwd, Shared: shared}, argv)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	extraEnv = append(extraEnv, sandboxEnv...)

	cmd := procutil.HideWindow(exec.CommandContext(ctx, argv[0], argv[1:]...))
	cmd.Dir = cwd
	cmd.Env = backend.SanitizeChildEnv(os.Environ(), extraEnv, acct)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	stderrBuf := &cappedBuffer{limit: maxStderrBytes}
	cmd.Stderr = stderrBuf

	if err := cmd.Start(); err != nil {
		return nil, nil, nil, nil, &backend.BackendError{
			Kind:    backend.ErrKindTransient,
			Message: fmt.Sprintf("failed to launch %s: %v", argv[0], err),
			Cause:   err,
		}
	}
	return cmd, stdout, stderrBuf, argv, nil
}

// parseCLIOutputLine extracts streaming text delta and session/conversation ID from CLI NDJSON or text output.
func parseCLIOutputLine(format, line string) (delta string, sessionID string, isFinalFallback bool) {
	if format == "text" {
		return line + "\n", "", false
	}

	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "{") {
		// Non-JSON status/plain text fallback
		return "", "", false
	}

	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return "", "", false
	}

	// Extract session/conversation/thread ID across Claude, agy, Codex, OpenCode, Gemini
	for _, k := range []string{"session_id", "sessionId", "sessionID", "conversation_id", "conversationId", "thread_id", "threadId"} {
		if v, ok := obj[k].(string); ok && v != "" {
			sessionID = v
			break
		}
	}

	typ, _ := obj["type"].(string)

	switch format {
	case "codex-jsonl":
		// Codex exec --json events:
		// {"type":"thread.started","thread_id":"..."}
		// {"type":"item.completed","item":{"type":"agent_message","text":"..."}}
		if item, ok := obj["item"].(map[string]any); ok {
			if itemType, _ := item["type"].(string); itemType == "agent_message" || itemType == "message" {
				if t, ok := item["text"].(string); ok && t != "" {
					return t, sessionID, false
				}
			}
		}
		if d, ok := obj["delta"].(string); ok && d != "" {
			return d, sessionID, false
		}
		return "", sessionID, false

	case "opencode-json":
		// OpenCode run --format json: {"type":"text","sessionID":"...","part":{"type":"text","text":"..."}}
		if part, ok := obj["part"].(map[string]any); ok {
			if t, ok := part["text"].(string); ok && t != "" {
				return t, sessionID, false
			}
		}
		if t, ok := obj["text"].(string); ok && t != "" {
			return t, sessionID, false
		}
		return "", sessionID, false

	default: // "stream-json" (Claude Code, agy, Gemini CLI, Cursor)
		// 1. Anthropic/Claude stream_event -> content_block_delta -> delta.text
		if typ == "stream_event" {
			if ev, ok := obj["event"].(map[string]any); ok {
				if d, ok := ev["delta"].(map[string]any); ok {
					if t, ok := d["text"].(string); ok && t != "" {
						return t, sessionID, false
					}
				}
			}
		}
		// 2. Direct delta object: {"type":"content_block_delta","delta":{"text":"..."}} or {"delta":"..."}
		if d, ok := obj["delta"].(map[string]any); ok {
			if t, ok := d["text"].(string); ok && t != "" {
				return t, sessionID, false
			}
			if t, ok := d["content"].(string); ok && t != "" {
				return t, sessionID, false
			}
		}
		if d, ok := obj["delta"].(string); ok && d != "" {
			return d, sessionID, false
		}
		// 3. Assistant message event: {"type":"assistant","message":{"content":[{"type":"text","text":"..."}]}}
		if typ == "assistant" {
			if msg, ok := obj["message"].(map[string]any); ok {
				if blocks, ok := msg["content"].([]any); ok {
					var sb strings.Builder
					for _, rawB := range blocks {
						if b, ok := rawB.(map[string]any); ok {
							if bt, _ := b["type"].(string); bt == "text" {
								if t, _ := b["text"].(string); t != "" {
									sb.WriteString(t)
								}
							}
						}
					}
					if sb.Len() > 0 {
						return sb.String(), sessionID, true
					}
				}
			}
		}
		// 4. Final result summary: {"type":"result","result":"..."}
		if typ == "result" {
			if res, ok := obj["result"].(string); ok && res != "" {
				return res, sessionID, true
			}
		}
		// 5. Generic text/content field (Gemini CLI / agy text chunk)
		if typ == "message" || typ == "text" || typ == "chunk" {
			if t, ok := obj["content"].(string); ok && t != "" {
				return t, sessionID, false
			}
			if t, ok := obj["text"].(string); ok && t != "" {
				return t, sessionID, false
			}
		}
		return "", sessionID, false
	}
}

var modelTokenRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]{1,80}$`)

func parseModelsCLIOutput(out string) []string {
	seen := make(map[string]bool)
	var models []string
	for rawLine := range strings.SplitSeq(out, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "Fetching") || strings.HasPrefix(line, "Available") ||
			strings.HasPrefix(line, "Error") || strings.HasPrefix(line, "Default ") ||
			strings.HasPrefix(line, "You ") || strings.HasPrefix(line, "Note") ||
			strings.HasPrefix(line, "Warning") || strings.HasPrefix(line, "─") {
			continue
		}
		line = strings.TrimLeft(line, "•*- ")
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		tok := fields[0]
		if strings.HasSuffix(tok, ":") {
			continue
		}
		if modelTokenRe.MatchString(tok) && !seen[tok] {
			seen[tok] = true
			models = append(models, tok)
		}
	}
	return models
}

// attachmentNotes describes attachments for a CLI agent, which only takes a
// text prompt: text files are inlined, other content is saved to a private
// temp file whose path the agent can open with its file tools.
func attachmentNotes(ctx context.Context, atts []backend.Attachment) string {
	var sb strings.Builder
	for _, a := range atts {
		_ = a.Load(ctx)
		switch {
		case a.Text != "":
			fmt.Fprintf(&sb, "\n\n[Attached file %s]\n%s", a.Name, a.Text)
		case a.Data != "":
			if path, err := backend.SaveAttachment(a); err == nil {
				fmt.Fprintf(&sb, "\n\n[Attached %s saved at %s]", a.Label(), path)
			} else {
				fmt.Fprintf(&sb, "\n\n[Attached %s could not be saved: %v]", a.Label(), err)
			}
		case a.URI != "":
			fmt.Fprintf(&sb, "\n\n[Attached %s: %s]", a.Label(), a.URI)
		}
	}
	return sb.String()
}
