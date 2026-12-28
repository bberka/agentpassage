package webchat

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/logbuf"
)

// ModelInfo describes one model reported by a browser site's model selector.
type ModelInfo struct {
	ID          string   `json:"id"`
	DisplayName string   `json:"display_name,omitempty"`
	Efforts     []string `json:"efforts,omitempty"`
}

// BridgeStatus summarizes the live browser extension connection and tracked threads.
type BridgeStatus struct {
	Connected        bool                   `json:"connected"`
	ExtensionVersion string                 `json:"extension_version,omitempty"`
	ConnectedAt      time.Time              `json:"connected_at,omitempty"`
	Sites            []string               `json:"sites,omitempty"`
	Models           map[string][]ModelInfo `json:"models,omitempty"`
	Threads          []ThreadRecord         `json:"threads,omitempty"`
}

// Wire messages exchanged between apx and the browser extension over WebSocket.
type wireEnvelope struct {
	Type string `json:"type"`

	// Extension -> apx
	Version   string                 `json:"version,omitempty"`
	Sites     []string               `json:"sites,omitempty"`
	Site      string                 `json:"site,omitempty"`
	Models    []ModelInfo            `json:"models,omitempty"`
	AllModels map[string][]ModelInfo `json:"all_models,omitempty"`

	// Turn / RPC correlation
	RequestID   string           `json:"request_id,omitempty"`
	TurnID      string           `json:"turn_id,omitempty"`
	ThreadID    string           `json:"thread_id,omitempty"`
	Model       string           `json:"model,omitempty"`
	Effort      string           `json:"effort,omitempty"`
	RemoteURL   string           `json:"remote_url,omitempty"`
	TabID       int              `json:"tab_id,omitempty"`
	Title       string           `json:"title,omitempty"`
	TitleHint   string           `json:"title_hint,omitempty"`
	Prompt      string           `json:"prompt,omitempty"`
	Attachments []WireAttachment `json:"attachments,omitempty"`
	IsNew       bool             `json:"is_new,omitempty"`

	// Streaming / result fields
	Delta     string `json:"delta,omitempty"`
	Text      string `json:"text,omitempty"`
	ErrorCode string `json:"error_code,omitempty"`
	Error     string `json:"error,omitempty"`
}

var errStreamDeltaOverflow = errors.New("webchat stream delta buffer overflowed")

type turnStream struct {
	ch         chan wireEnvelope
	doneCh     chan wireEnvelope
	owner      *extClient
	overflowed atomic.Bool
}

func (ts *turnStream) sendTerminal(ev wireEnvelope) {
	select {
	case ts.doneCh <- ev:
	default:
	}
}

type rpcWaiter struct {
	ch    chan wireEnvelope
	owner *extClient
}

type extClient struct {
	conn        *wsConn
	version     string
	sites       []string
	connectedAt time.Time
}

// Manager implements backend.Backend for KindWebChat accounts and hosts the
// localhost WebSocket hub that talks to the browser extension.
type Manager struct {
	mu           sync.RWMutex
	cfg          config.WebChatConfig
	sessionsCfg  config.SessionsConfig
	logs         *logbuf.Buffer
	threads      *ThreadStore
	tokenCheck   func(string) bool
	client       *extClient
	modelsBySite map[string][]ModelInfo
	daemonURL    string
	daemonKey    string
	localServer  bool

	turnsMu sync.Mutex
	turns   map[string]*turnStream
	rpcs    map[string]*rpcWaiter
}

func NewManager(dataDir string, logs *logbuf.Buffer) *Manager {
	return &Manager{
		logs:         logs,
		threads:      NewThreadStore(dataDir),
		modelsBySite: make(map[string][]ModelInfo),
		turns:        make(map[string]*turnStream),
		rpcs:         make(map[string]*rpcWaiter),
	}
}

func (m *Manager) SetConfig(wc config.WebChatConfig, sessions config.SessionsConfig) {
	m.mu.Lock()
	m.cfg = wc
	m.sessionsCfg = sessions
	m.mu.Unlock()
}

func (m *Manager) SetTokenCheck(fn func(token string) bool) {
	m.mu.Lock()
	m.tokenCheck = fn
	m.mu.Unlock()
}

func (m *Manager) Status() BridgeStatus {
	m.mu.RLock()
	st := BridgeStatus{
		Models:  make(map[string][]ModelInfo, len(m.modelsBySite)),
		Threads: m.threads.List(),
	}
	if m.client != nil {
		st.Connected = true
		st.ExtensionVersion = m.client.version
		st.ConnectedAt = m.client.connectedAt
		st.Sites = append([]string(nil), m.client.sites...)
	}
	for k, v := range m.modelsBySite {
		st.Models[k] = append([]ModelInfo(nil), v...)
	}
	m.mu.RUnlock()
	return st
}

func (m *Manager) Threads() []ThreadRecord {
	return m.threads.List()
}

func (m *Manager) ForgetThread(accountID, threadID string) error {
	return m.threads.Delete(accountID, threadID)
}

// ServeWS handles the localhost-only WebSocket connection from the browser extension.
func (m *Manager) ServeWS(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackRemote(r.RemoteAddr) {
		http.Error(w, "webchat bridge is localhost-only", http.StatusForbidden)
		return
	}
	m.mu.RLock()
	check := m.tokenCheck
	m.mu.RUnlock()
	if check != nil {
		tok := extractBearerOrQueryToken(r)
		if !check(tok) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}

	conn, err := upgradeWebSocket(w, r)
	if err != nil {
		return
	}
	ec := &extClient{
		conn:        conn,
		connectedAt: time.Now().UTC(),
	}

	m.mu.Lock()
	prev := m.client
	m.client = ec
	m.mu.Unlock()
	if prev != nil {
		_ = prev.conn.Close()
		m.failPendingForClient(prev, "browser extension replaced")
	}

	if m.logs != nil {
		m.logs.Info("webchat", "browser extension connected")
	}

	// Keepalive pings so Chrome MV3 service worker stays awake while connected.
	stopPing := make(chan struct{})
	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stopPing:
				return
			case <-ticker.C:
				if err := conn.WritePing(); err != nil {
					return
				}
			}
		}
	}()

	defer func() {
		close(stopPing)
		_ = conn.Close()
		m.mu.Lock()
		if m.client == ec {
			m.client = nil
		}
		m.mu.Unlock()
		m.failPendingForClient(ec, "browser extension disconnected")
		if m.logs != nil {
			m.logs.Info("webchat", "browser extension disconnected")
		}
	}()

	for {
		raw, err := conn.ReadText()
		if err != nil {
			return
		}
		var env wireEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			continue
		}
		m.handleWireMessage(ec, env)
	}
}

func (m *Manager) handleWireMessage(ec *extClient, env wireEnvelope) {
	switch env.Type {
	case "hello":
		m.mu.Lock()
		ec.version = env.Version
		ec.sites = append([]string(nil), env.Sites...)
		for site, models := range env.AllModels {
			m.modelsBySite[strings.ToLower(site)] = append([]ModelInfo(nil), models...)
		}
		m.mu.Unlock()
		_ = ec.conn.WriteText([]byte(`{"type":"hello_ack"}`))

	case "models_update":
		site := strings.ToLower(strings.TrimSpace(env.Site))
		if site != "" {
			m.mu.Lock()
			m.modelsBySite[site] = append([]ModelInfo(nil), env.Models...)
			m.mu.Unlock()
		}

	case "list_models_result":
		site := strings.ToLower(strings.TrimSpace(env.Site))
		if site != "" && len(env.Models) > 0 {
			m.mu.Lock()
			m.modelsBySite[site] = append([]ModelInfo(nil), env.Models...)
			m.mu.Unlock()
		}
		m.turnsMu.Lock()
		w := m.rpcs[env.RequestID]
		delete(m.rpcs, env.RequestID)
		m.turnsMu.Unlock()
		if w != nil {
			select {
			case w.ch <- env:
			default:
			}
		}

	case "stream_delta":
		m.turnsMu.Lock()
		ts := m.turns[env.TurnID]
		m.turnsMu.Unlock()
		if ts != nil {
			select {
			case ts.ch <- env:
			default:
				ts.overflowed.Store(true)
			}
		}

	case "turn_done", "turn_error":
		m.turnsMu.Lock()
		ts := m.turns[env.TurnID]
		m.turnsMu.Unlock()
		if ts != nil {
			ts.sendTerminal(env)
		}

	case "forget_thread":
		tid := strings.TrimSpace(env.ThreadID)
		if tid != "" {
			for _, rec := range m.threads.List() {
				if rec.ThreadID == tid {
					_ = m.threads.Delete(rec.AccountID, rec.ThreadID)
				}
			}
		}

	case "forget_all_threads":
		for _, rec := range m.threads.List() {
			_ = m.threads.Delete(rec.AccountID, rec.ThreadID)
		}

	case "ping":
		_ = ec.conn.WriteText([]byte(`{"type":"pong"}`))
	}
}

func (m *Manager) failPendingForClient(ec *extClient, reason string) {
	m.turnsMu.Lock()
	defer m.turnsMu.Unlock()
	for id, ts := range m.turns {
		if ts.owner != ec {
			continue
		}
		ts.sendTerminal(wireEnvelope{Type: "turn_error", TurnID: id, ErrorCode: "disconnected", Error: reason})
		delete(m.turns, id)
	}
	for id, w := range m.rpcs {
		if w.owner != ec {
			continue
		}
		select {
		case w.ch <- wireEnvelope{Type: "list_models_result", RequestID: id, Error: reason}:
		default:
		}
		delete(m.rpcs, id)
	}
}

func (m *Manager) activeClient() *extClient {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.client
}

func (m *Manager) discoverLocalInfos(ctx context.Context, backendID string) []ModelInfo {
	siteDef, _ := SiteForBackend(backendID)
	site := siteDef.Site

	var infos []ModelInfo
	if ec := m.activeClient(); ec != nil {
		if fetched, err := m.requestModels(ctx, ec, site); err == nil && len(fetched) > 0 {
			infos = fetched
		}
	}
	if len(infos) == 0 {
		m.mu.RLock()
		infos = append([]ModelInfo(nil), m.modelsBySite[site]...)
		m.mu.RUnlock()
	}
	return infos
}

// Discover returns models reported by the connected browser extension's model
// selector for acct's site, delegating to the running apx daemon if this
// process is a client (e.g. apx acp, attached TUI, CLI), and falling back to
// built-in defaults only when offline.
func (m *Manager) Discover(ctx context.Context, acct config.AccountConfig, _ backend.DiscoverOptions) (backend.DiscoveryResult, error) {
	siteDef, _ := SiteForBackend(acct.Backend)

	infos := m.discoverLocalInfos(ctx, acct.Backend)
	if len(infos) == 0 && m.activeClient() == nil {
		if proxied, _, err := m.discoverViaDaemon(ctx, acct.Backend, false); err == nil && len(proxied) > 0 {
			infos = proxied
		}
	}

	res := backend.DiscoveryResult{
		Labels:  make(map[string]string),
		Efforts: make(map[string][]string),
	}
	if len(infos) > 0 {
		for _, mi := range infos {
			id := strings.TrimSpace(mi.ID)
			if id == "" {
				continue
			}
			res.Models = append(res.Models, id)
			if mi.DisplayName != "" {
				res.Labels[id] = mi.DisplayName
			}
			if len(mi.Efforts) > 0 {
				res.Efforts[id] = mi.Efforts
			}
		}
		return res, nil
	}

	// Only fall back to built-in defaults if the account has no saved models yet,
	// so an offline refresh doesn't overwrite a previously discovered live list.
	if len(acct.AvailableModels) == 0 && len(acct.Models) == 0 {
		res.Models = append([]string(nil), siteDef.DefaultModels...)
	}
	return res, nil
}

// Test verifies that the browser extension is connected and lists available models.
func (m *Manager) Test(ctx context.Context, acct config.AccountConfig) ([]string, error) {
	if m.activeClient() == nil {
		if infos, connected, err := m.discoverViaDaemon(ctx, acct.Backend, true); err == nil && connected {
			if len(infos) > 0 {
				out := make([]string, 0, len(infos))
				for _, mi := range infos {
					if id := strings.TrimSpace(mi.ID); id != "" {
						out = append(out, id)
					}
				}
				return out, nil
			}
			siteDef, _ := SiteForBackend(acct.Backend)
			return append([]string(nil), siteDef.DefaultModels...), nil
		} else if _, ok := err.(*backend.BackendError); ok {
			return nil, err
		}
		return nil, &backend.BackendError{
			Kind:    backend.ErrKindTransient,
			Message: "No browser extension connected. Load extensions/apx-webchat in Chrome/Edge and connect it to apx.",
			Plain:   true,
		}
	}
	res, err := m.Discover(ctx, acct, backend.DiscoverOptions{})
	if err != nil {
		return nil, err
	}
	return res.Models, nil
}

func (m *Manager) requestModels(ctx context.Context, ec *extClient, site string) ([]ModelInfo, error) {
	reqID := newRandomID("mdl_")
	waiter := &rpcWaiter{ch: make(chan wireEnvelope, 1), owner: ec}
	m.turnsMu.Lock()
	m.rpcs[reqID] = waiter
	m.turnsMu.Unlock()
	defer func() {
		m.turnsMu.Lock()
		delete(m.rpcs, reqID)
		m.turnsMu.Unlock()
	}()

	payload, _ := json.Marshal(wireEnvelope{
		Type:      "list_models",
		RequestID: reqID,
		Site:      site,
	})
	if err := ec.conn.WriteText(payload); err != nil {
		return nil, err
	}

	timeoutCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	select {
	case <-timeoutCtx.Done():
		return nil, timeoutCtx.Err()
	case resp := <-waiter.ch:
		if resp.Error != "" {
			return nil, errors.New(resp.Error)
		}
		return resp.Models, nil
	}
}

func (m *Manager) Complete(ctx context.Context, acct config.AccountConfig, req backend.ChatRequest) (*backend.ChatResponse, error) {
	var text strings.Builder
	var calls []backend.ToolCall
	finishReason := "stop"
	err := m.Stream(ctx, acct, req, func(ch backend.StreamChunk) error {
		if ch.Delta != "" {
			text.WriteString(ch.Delta)
		}
		for _, tc := range ch.ToolCalls {
			calls = backend.MergeToolCall(calls, tc)
		}
		if ch.FinishReason != "" {
			finishReason = ch.FinishReason
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(calls) > 0 && finishReason == "stop" {
		finishReason = "tool_calls"
	}
	return &backend.ChatResponse{
		ID:           newRandomID("webchat_"),
		Model:        req.Model,
		Content:      text.String(),
		FinishReason: finishReason,
		ToolCalls:    calls,
	}, nil
}

func (m *Manager) Stream(ctx context.Context, acct config.AccountConfig, req backend.ChatRequest, cb backend.StreamCallback) error {
	if m.activeClient() == nil {
		if usedDaemon, err := m.streamViaDaemon(ctx, acct, req, cb); usedDaemon {
			return err
		}
	}
	return m.streamLocal(ctx, acct, req, cb)
}

func (m *Manager) streamLocal(ctx context.Context, acct config.AccountConfig, req backend.ChatRequest, cb backend.StreamCallback) error {
	ec := m.activeClient()
	if ec == nil {
		return &backend.BackendError{
			Kind:       backend.ErrKindTransient,
			StatusCode: http.StatusServiceUnavailable,
			Message:    "WebChat browser extension is not connected. Open Chrome/Edge with the apx-webchat extension enabled.",
			Plain:      true,
		}
	}

	m.mu.RLock()
	wcCfg := m.cfg
	sessCfg := m.sessionsCfg
	m.mu.RUnlock()

	siteDef, _ := SiteForBackend(acct.Backend)
	modelID := strings.TrimSpace(req.UpstreamModel)
	if modelID == "" {
		modelID = strings.TrimSpace(req.Model)
	}

	threadID := resolveThreadID(req)
	rec, hasRec := m.threads.Get(acct.ID, threadID)

	// Check explicit /compact command or automatic context-handoff threshold.
	explicitCompact := isExplicitCompact(req.Messages)
	autoCompactLimit := autoCompactCharLimit(sessCfg, acct)
	needsCompact := hasRec && rec.RemoteURL != "" && rec.LastMsgCount > 0 &&
		(explicitCompact || (autoCompactLimit > 0 && rec.EstChars >= autoCompactLimit))

	var handoffSummary string
	if needsCompact {
		summary, err := m.runRawTurn(ctx, ec, wireEnvelope{
			Type:      "run_turn",
			TurnID:    newRandomID("cmp_"),
			ThreadID:  threadID,
			Site:      siteDef.Site,
			Model:     modelID,
			RemoteURL: rec.RemoteURL,
			TabID:     rec.TabID,
			Prompt:    BuildCompactPrompt(),
			IsNew:     false,
		}, nil)
		if err == nil && strings.TrimSpace(summary.Text) != "" {
			handoffSummary = strings.TrimSpace(summary.Text)
			// Reset tab binding so the next turn opens a fresh browser tab with the handoff summary.
			rec.RemoteURL = ""
			rec.TabID = 0
			rec.LastMsgCount = 0
			rec.EstChars = 0
			rec.Compactions++
			hasRec = false
			if explicitCompact {
				// Persist the handoff by opening a fresh tab seeded with the summary?
				// Even simpler: save cleared record and reply immediately; next user turn seeds fresh tab,
				// or seed now so the new tab is ready. Let's reply cleanly with the summary.
				_ = m.threads.Upsert(rec)
				_ = cb(backend.StreamChunk{
					Delta:        "Compacted web chat thread into a fresh context handoff:\n\n" + handoffSummary,
					FinishReason: "stop",
					SessionID:    threadID,
				})
				return nil
			}
		}
	}

	isNew := !hasRec || rec.RemoteURL == "" || len(req.Messages) <= rec.LastMsgCount
	var prompt string
	var attachments []WireAttachment
	if isNew {
		prompt, attachments = BuildBootstrapPromptWithAttachments(wcCfg, acct, req, handoffSummary)
	} else {
		prompt, attachments = BuildDeltaPromptWithAttachments(req.Messages, rec.LastMsgCount, EffectiveMaxToolOutputChars(wcCfg))
		if prompt == "" {
			prompt, attachments = BuildBootstrapPromptWithAttachments(wcCfg, acct, req, handoffSummary)
			isNew = true
		}
	}

	titleHint := rec.Title
	if titleHint == "" || isNew {
		titleHint = TitleHint(threadID, req.Messages)
	}

	parser := NewStreamParser(req.Tools, req.ToolChoice)
	var emittedCalls int
	var fullOutChars int

	turnRes, err := m.runRawTurn(ctx, ec, wireEnvelope{
		Type:        "run_turn",
		TurnID:      newRandomID("trn_"),
		ThreadID:    threadID,
		Site:        siteDef.Site,
		Model:       modelID,
		Effort:      req.ReasoningEffort,
		RemoteURL:   rec.RemoteURL,
		TabID:       rec.TabID,
		TitleHint:   titleHint,
		Prompt:      prompt,
		Attachments: attachments,
		IsNew:       isNew,
	}, func(delta string) error {
		fullOutChars += len(delta)
		vis, calls := parser.Push(delta)
		if vis != "" || len(calls) > 0 {
			emittedCalls += len(calls)
			return cb(backend.StreamChunk{
				Delta:     vis,
				ToolCalls: calls,
				SessionID: threadID,
			})
		}
		return nil
	})
	if err != nil {
		return err
	}

	tail, tailCalls := parser.Finish()
	if tail != "" || len(tailCalls) > 0 {
		emittedCalls += len(tailCalls)
		if err := cb(backend.StreamChunk{
			Delta:     tail,
			ToolCalls: tailCalls,
			SessionID: threadID,
		}); err != nil {
			return err
		}
	}

	// 1-shot JSON self-repair if the model emitted broken <apx_tool_call> JSON
	// and produced no valid tool calls.
	if emittedCalls == 0 && len(parser.BadCalls) > 0 {
		repairParser := NewStreamParser(req.Tools, req.ToolChoice)
		repairPrompt := BuildRepairPrompt(strings.Join(parser.BadCalls, "; "))
		repairRes, rerr := m.runRawTurn(ctx, ec, wireEnvelope{
			Type:      "run_turn",
			TurnID:    newRandomID("rep_"),
			ThreadID:  threadID,
			Site:      siteDef.Site,
			Model:     modelID,
			RemoteURL: turnRes.RemoteURL,
			TabID:     turnRes.TabID,
			Prompt:    repairPrompt,
			IsNew:     false,
		}, func(delta string) error {
			fullOutChars += len(delta)
			vis, calls := repairParser.Push(delta)
			if vis != "" || len(calls) > 0 {
				emittedCalls += len(calls)
				return cb(backend.StreamChunk{
					Delta:     vis,
					ToolCalls: calls,
					SessionID: threadID,
				})
			}
			return nil
		})
		if rerr == nil {
			if repairRes.RemoteURL != "" {
				turnRes.RemoteURL = repairRes.RemoteURL
			}
			if repairRes.TabID != 0 {
				turnRes.TabID = repairRes.TabID
			}
			rtail, rcalls := repairParser.Finish()
			if rtail != "" || len(rcalls) > 0 {
				emittedCalls += len(rcalls)
				_ = cb(backend.StreamChunk{
					Delta:     rtail,
					ToolCalls: rcalls,
					SessionID: threadID,
				})
			}
		}
	}

	// Persist thread-to-tab mapping for recovery and delta-only follow-ups.
	// Next request from the caller/tool loop will include the assistant message
	// we just produced, so advance LastMsgCount by +1.
	updated := ThreadRecord{
		ThreadID:     threadID,
		AccountID:    acct.ID,
		Site:         siteDef.Site,
		Model:        modelID,
		RemoteURL:    firstNonEmpty(turnRes.RemoteURL, rec.RemoteURL),
		TabID:        firstNonZero(turnRes.TabID, rec.TabID),
		Title:        firstNonEmpty(turnRes.Title, titleHint),
		LastMsgCount: len(req.Messages) + 1,
		EstChars:     rec.EstChars + len(prompt) + fullOutChars,
		Compactions:  rec.Compactions,
		UpdatedAt:    time.Now().UTC(),
	}
	_ = m.threads.Upsert(updated)

	finishReason := "stop"
	if emittedCalls > 0 {
		finishReason = "tool_calls"
	}
	return cb(backend.StreamChunk{
		FinishReason: finishReason,
		SessionID:    threadID,
	})
}

func (m *Manager) runRawTurn(
	ctx context.Context,
	ec *extClient,
	reqEnv wireEnvelope,
	onDelta func(string) error,
) (wireEnvelope, error) {
	ts := &turnStream{
		ch:     make(chan wireEnvelope, 128),
		doneCh: make(chan wireEnvelope, 1),
		owner:  ec,
	}
	m.turnsMu.Lock()
	m.turns[reqEnv.TurnID] = ts
	m.turnsMu.Unlock()
	defer func() {
		m.turnsMu.Lock()
		delete(m.turns, reqEnv.TurnID)
		m.turnsMu.Unlock()
	}()

	payload, err := json.Marshal(reqEnv)
	if err != nil {
		return wireEnvelope{}, err
	}
	if err := ec.conn.WriteText(payload); err != nil {
		return wireEnvelope{}, &backend.BackendError{
			Kind:    backend.ErrKindTransient,
			Message: fmt.Sprintf("failed to send turn to browser extension: %v", err),
			Cause:   err,
		}
	}

	var accumulated strings.Builder
	for {
		select {
		case <-ctx.Done():
			cancelMsg, _ := json.Marshal(wireEnvelope{
				Type:     "cancel_turn",
				TurnID:   reqEnv.TurnID,
				ThreadID: reqEnv.ThreadID,
				Site:     reqEnv.Site,
				TabID:    reqEnv.TabID,
			})
			_ = ec.conn.WriteText(cancelMsg)
			return wireEnvelope{}, ctx.Err()

		case ev := <-ts.doneCh:
			if ev.Type == "turn_done" && ts.overflowed.Load() {
				return wireEnvelope{}, streamOverflowError()
			}
			for {
				select {
				case d := <-ts.ch:
					if d.Type == "stream_delta" && d.Delta != "" {
						accumulated.WriteString(d.Delta)
						if onDelta != nil {
							if err := onDelta(d.Delta); err != nil {
								return wireEnvelope{}, err
							}
						}
					}
				default:
					if ev.Type == "turn_done" {
						if ts.overflowed.Load() {
							return wireEnvelope{}, streamOverflowError()
						}
						if ev.Text != "" && accumulated.Len() == 0 && onDelta != nil {
							if err := onDelta(ev.Text); err != nil {
								return wireEnvelope{}, err
							}
						}
						if ev.Text == "" {
							ev.Text = accumulated.String()
						}
						return ev, nil
					}
					return wireEnvelope{}, classifyTurnError(ev.ErrorCode, ev.Error)
				}
			}

		case ev := <-ts.ch:
			switch ev.Type {
			case "stream_delta":
				if ev.Delta != "" {
					accumulated.WriteString(ev.Delta)
					if onDelta != nil {
						if err := onDelta(ev.Delta); err != nil {
							return wireEnvelope{}, err
						}
					}
				}
			case "turn_done":
				if ts.overflowed.Load() {
					return wireEnvelope{}, streamOverflowError()
				}
				// If the extension didn't stream deltas and sent everything in turn_done.Text,
				// emit the missing suffix.
				if ev.Text != "" && accumulated.Len() == 0 && onDelta != nil {
					if err := onDelta(ev.Text); err != nil {
						return wireEnvelope{}, err
					}
				}
				if ev.Text == "" {
					ev.Text = accumulated.String()
				}
				return ev, nil
			case "turn_error":
				return wireEnvelope{}, classifyTurnError(ev.ErrorCode, ev.Error)
			}
		}
	}
}

func streamOverflowError() error {
	return &backend.BackendError{
		Kind:       backend.ErrKindTransient,
		StatusCode: http.StatusBadGateway,
		Message:    "browser extension sent more stream deltas than apx could consume; response would be truncated",
		Cause:      errStreamDeltaOverflow,
		Plain:      true,
	}
}

func classifyTurnError(code, msg string) error {
	if msg == "" {
		msg = "browser webchat turn failed"
	}
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "rate_limited":
		return &backend.BackendError{
			Kind:       backend.ErrKindRateLimit,
			StatusCode: http.StatusTooManyRequests,
			Message:    msg,
			RetryAfter: backend.ParseResetDurationSeconds(msg),
			Plain:      true,
		}
	case "needs_login", "captcha_required":
		return &backend.BackendError{
			Kind:       backend.ErrKindAuth,
			StatusCode: http.StatusUnauthorized,
			Message:    msg,
			Plain:      true,
		}
	case "model_not_found":
		return &backend.BackendError{
			Kind:       backend.ErrKindClient,
			StatusCode: http.StatusBadRequest,
			Message:    msg,
			Plain:      true,
		}
	default:
		return &backend.BackendError{
			Kind:       backend.ErrKindTransient,
			StatusCode: http.StatusBadGateway,
			Message:    msg,
			Plain:      true,
		}
	}
}

func resolveThreadID(req backend.ChatRequest) string {
	if s := strings.TrimSpace(req.Conversation); s != "" {
		return s
	}
	if s := strings.TrimSpace(req.SessionKey); s != "" {
		return s
	}
	return newRandomID("thr_")
}

func isExplicitCompact(msgs []backend.Message) bool {
	if len(msgs) == 0 {
		return false
	}
	last := msgs[len(msgs)-1]
	if !strings.EqualFold(last.Role, "user") {
		return false
	}
	txt := strings.TrimSpace(last.Content)
	return txt == "/compact" || strings.HasPrefix(txt, "/compact ")
}

// autoCompactCharLimit converts SessionsConfig compaction thresholds into an
// approximate character budget (~4 chars per token).
func autoCompactCharLimit(sess config.SessionsConfig, acct config.AccountConfig) int {
	tokLimit := sess.AutoCompactTokens
	if sess.AutoCompactPercent >= 50 && sess.AutoCompactPercent <= 95 && acct.ContextWindow > 0 {
		pctLimit := (acct.ContextWindow * sess.AutoCompactPercent) / 100
		if tokLimit == 0 || pctLimit < tokLimit {
			tokLimit = pctLimit
		}
	}
	if tokLimit <= 0 {
		return 0
	}
	return tokLimit * 4
}

func isLoopbackRemote(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func extractBearerOrQueryToken(r *http.Request) string {
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); auth != "" {
		if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			return strings.TrimSpace(auth[7:])
		}
	}
	return strings.TrimSpace(r.URL.Query().Get("token"))
}

func newRandomID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func firstNonZero(a, b int) int {
	if a != 0 {
		return a
	}
	return b
}
