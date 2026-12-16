package webchat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
)

type proxyMessage struct {
	Role       string             `json:"role"`
	Content    string             `json:"content"`
	ToolCalls  []backend.ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string             `json:"tool_call_id,omitempty"`
}

type proxyTurnRequest struct {
	Account       config.AccountConfig `json:"account"`
	Model         string               `json:"model,omitempty"`
	UpstreamModel string               `json:"upstream_model,omitempty"`
	Effort        string               `json:"effort,omitempty"`
	Messages      []proxyMessage       `json:"messages"`
	SessionKey    string               `json:"session_key,omitempty"`
	Conversation  string               `json:"conversation,omitempty"`
	Cwd           string               `json:"cwd,omitempty"`
	HasTools      bool                 `json:"has_tools,omitempty"`
	Tools         []backend.Tool       `json:"tools,omitempty"`
	Stream        bool                 `json:"stream,omitempty"`
}

type proxyModelsResponse struct {
	Connected bool        `json:"connected"`
	Models    []ModelInfo `json:"models,omitempty"`
	Error     string      `json:"error,omitempty"`
}

type proxyStreamEvent struct {
	Chunk     *backend.StreamChunk `json:"chunk,omitempty"`
	Error     string               `json:"error,omitempty"`
	ErrorKind string               `json:"error_kind,omitempty"`
	Status    int                  `json:"status,omitempty"`
	Plain     bool                 `json:"plain,omitempty"`
}

func (m *Manager) SetDaemonTarget(baseURL, localKey string) {
	m.mu.Lock()
	m.daemonURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	m.daemonKey = strings.TrimSpace(localKey)
	m.mu.Unlock()
}

func (m *Manager) SetLocalServer(serving bool) {
	m.mu.Lock()
	m.localServer = serving
	m.mu.Unlock()
}

func (m *Manager) daemonTarget() (string, string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.localServer || m.daemonURL == "" {
		return "", "", false
	}
	return m.daemonURL, m.daemonKey, true
}

func (m *Manager) authorizeLoopbackRequest(w http.ResponseWriter, r *http.Request) bool {
	if !isLoopbackRemote(r.RemoteAddr) {
		http.Error(w, "webchat proxy accepts loopback connections only", http.StatusForbidden)
		return false
	}
	tok := ""
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		tok = strings.TrimSpace(auth[7:])
	}
	m.mu.RLock()
	check := m.tokenCheck
	m.mu.RUnlock()
	if check != nil && !check(tok) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	return true
}

// ServeProxyModels serves GET /_apx/webchat/models on the running apx daemon so
// sibling apx processes (apx acp, attached TUI, CLI commands) can discover live
// browser models from the extension connected to the daemon.
func (m *Manager) ServeProxyModels(w http.ResponseWriter, r *http.Request) {
	if !m.authorizeLoopbackRequest(w, r) {
		return
	}
	backendID := strings.TrimSpace(r.URL.Query().Get("backend"))
	requireConn := r.URL.Query().Get("require_connected") == "1"

	w.Header().Set("Content-Type", "application/json")
	connected := m.activeClient() != nil
	if requireConn && !connected {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(proxyModelsResponse{
			Connected: false,
			Error:     "WebChat browser extension is not connected. Open Chrome/Edge with the apx-webchat extension enabled.",
		})
		return
	}

	infos := m.discoverLocalInfos(r.Context(), backendID)
	_ = json.NewEncoder(w).Encode(proxyModelsResponse{
		Connected: connected,
		Models:    infos,
	})
}

// ServeProxyTurn serves POST /_apx/webchat/turn on the running apx daemon so
// sibling apx processes (such as `apx acp` launched by T3 Code) can stream
// turns through the Chrome extension connected to the daemon.
func (m *Manager) ServeProxyTurn(w http.ResponseWriter, r *http.Request) {
	if !m.authorizeLoopbackRequest(w, r) {
		return
	}
	var p proxyTurnRequest
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}

	msgs := make([]backend.Message, 0, len(p.Messages))
	for _, pm := range p.Messages {
		msgs = append(msgs, backend.Message{
			Role:       pm.Role,
			Content:    pm.Content,
			ToolCalls:  pm.ToolCalls,
			ToolCallID: pm.ToolCallID,
		})
	}
	req := backend.ChatRequest{
		Model:           p.Model,
		UpstreamModel:   p.UpstreamModel,
		ReasoningEffort: p.Effort,
		Messages:        msgs,
		SessionKey:      p.SessionKey,
		Conversation:    p.Conversation,
		Cwd:             p.Cwd,
		HasTools:        p.HasTools,
		Tools:           p.Tools,
		Stream:          p.Stream,
	}

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	flusher, _ := w.(http.Flusher)
	enc := json.NewEncoder(w)

	err := m.streamLocal(r.Context(), p.Account, req, func(ch backend.StreamChunk) error {
		c := ch
		if encErr := enc.Encode(proxyStreamEvent{Chunk: &c}); encErr != nil {
			return encErr
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	})
	if err != nil {
		ev := proxyStreamEvent{Error: err.Error()}
		if be, ok := err.(*backend.BackendError); ok {
			ev.Error = be.Message
			ev.ErrorKind = string(be.Kind)
			ev.Status = be.StatusCode
			ev.Plain = be.Plain
		}
		_ = enc.Encode(ev)
		if flusher != nil {
			flusher.Flush()
		}
	}
}

func (m *Manager) discoverViaDaemon(ctx context.Context, backendID string, requireConnected bool) ([]ModelInfo, bool, error) {
	baseURL, key, ok := m.daemonTarget()
	if !ok {
		return nil, false, nil
	}
	q := url.Values{}
	q.Set("backend", backendID)
	if requireConnected {
		q.Set("require_connected", "1")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/_apx/webchat/models?"+q.Encode(), nil)
	if err != nil {
		return nil, false, err
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	client := &http.Client{Timeout: 12 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()

	var pr proxyModelsResponse
	if err := json.NewDecoder(resp.Body).Decode(&pr); err != nil {
		return nil, false, err
	}
	if resp.StatusCode >= 400 {
		msg := pr.Error
		if msg == "" {
			msg = fmt.Sprintf("daemon webchat proxy returned HTTP %d", resp.StatusCode)
		}
		return nil, pr.Connected, &backend.BackendError{
			Kind:       backend.ErrKindTransient,
			StatusCode: resp.StatusCode,
			Message:    msg,
			Plain:      true,
		}
	}
	return pr.Models, pr.Connected, nil
}

func (m *Manager) streamViaDaemon(ctx context.Context, acct config.AccountConfig, req backend.ChatRequest, cb backend.StreamCallback) (bool, error) {
	baseURL, key, ok := m.daemonTarget()
	if !ok {
		return false, nil
	}

	msgs := make([]proxyMessage, 0, len(req.Messages))
	for _, msg := range req.Messages {
		msgs = append(msgs, proxyMessage{
			Role:       msg.Role,
			Content:    msg.Content,
			ToolCalls:  msg.ToolCalls,
			ToolCallID: msg.ToolCallID,
		})
	}
	payload, err := json.Marshal(proxyTurnRequest{
		Account:       acct,
		Model:         req.Model,
		UpstreamModel: req.UpstreamModel,
		Effort:        req.ReasoningEffort,
		Messages:      msgs,
		SessionKey:    req.SessionKey,
		Conversation:  req.Conversation,
		Cwd:           req.Cwd,
		HasTools:      req.HasTools,
		Tools:         req.Tools,
		Stream:        req.Stream,
	})
	if err != nil {
		return true, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/_apx/webchat/turn", bytes.NewReader(payload))
	if err != nil {
		return true, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if key != "" {
		httpReq.Header.Set("Authorization", "Bearer "+key)
	}

	client := &http.Client{} // streaming turn; bounded by ctx
	resp, err := client.Do(httpReq)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		var body bytes.Buffer
		_, _ = body.ReadFrom(resp.Body)
		return true, &backend.BackendError{
			Kind:       backend.ErrKindTransient,
			StatusCode: resp.StatusCode,
			Message:    strings.TrimSpace(body.String()),
			Plain:      true,
		}
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev proxyStreamEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		if ev.Error != "" {
			kind := backend.ErrorKind(ev.ErrorKind)
			if kind == "" {
				kind = backend.ErrKindTransient
			}
			return true, &backend.BackendError{
				Kind:       kind,
				StatusCode: ev.Status,
				Message:    ev.Error,
				Plain:      ev.Plain,
			}
		}
		if ev.Chunk != nil {
			if err := cb(*ev.Chunk); err != nil {
				return true, err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return true, err
	}
	return true, nil
}
