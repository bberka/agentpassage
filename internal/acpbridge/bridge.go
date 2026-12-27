package acpbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/gateway"
)

type rpcMsg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcErr         `json:"error,omitempty"`
}

type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type bridgeSession struct {
	id           string
	cwd          string
	model        string
	effort       string
	mode         string
	hostMode     bool // mode was set by the host (set_mode / set_config_option)
	title        string
	updatedAt    time.Time
	mcpServers   []any
	history      []backend.Message
	agentSession *backend.AgentSession // the agent's own session; replaced, never changed in place

	promptMu sync.Mutex
	saveMu   sync.Mutex // serializes disk writes for this session
	cancel   context.CancelFunc
	turnDone chan struct{} // closed when the newest turn has ended

	cmdMu       sync.Mutex
	commands    []map[string]any // the agent's own slash commands
	cmdModel    int              // counts model switches, to drop a left model's list
	prepared    chan struct{}    // closed when the upstream session is ready; guarded by sessMu
	allowAlways map[string]bool  // tools approved with allow_always for API-key turns

	mcpCacheMu  sync.Mutex
	mcpCacheKey string
	mcpClients  []*mcpClient
	mcpTools    map[string]mcpToolRef
}

func (bs *bridgeSession) closeMCPCache() {
	bs.mcpCacheMu.Lock()
	clients := bs.mcpClients
	bs.mcpClients = nil
	bs.mcpTools = nil
	bs.mcpCacheKey = ""
	bs.mcpCacheMu.Unlock()
	for _, c := range clients {
		c.close()
	}
}

type persistedToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments,omitempty"`
}

type persistedMessage struct {
	Role       string              `json:"role"`
	Content    string              `json:"content"`
	ToolCalls  []persistedToolCall `json:"tool_calls,omitempty"`
	ToolCallID string              `json:"tool_call_id,omitempty"`
}

type persistedSession struct {
	ID        string             `json:"id"`
	Cwd       string             `json:"cwd,omitempty"`
	Model     string             `json:"model,omitempty"`
	Effort    string             `json:"effort,omitempty"`
	Mode      string             `json:"mode,omitempty"`
	HostMode  bool               `json:"host_mode,omitempty"`
	Title     string             `json:"title,omitempty"`
	UpdatedAt time.Time          `json:"updated_at"`
	History   []persistedMessage `json:"history,omitempty"`
	// AgentSession is dropped when the conversation's file is, and ignored
	// once older than backend.MaxAgentSessionAge.
	AgentSession *backend.AgentSession `json:"agent_session,omitempty"`
}

// Server exposes apx itself as an ACP JSON-RPC 2.0 stdio server (`apx acp`).
// Any ACP host (T3 Code, Zed, Delta, JetBrains, etc.) can register `apx acp` and
// immediately select pooled rotated models or account-prefixed models with full
// native ACP passthrough (thoughts, tools, usage, images, permissions, cancel, live reload).
type Server struct {
	gw         *gateway.Server
	sessMu     sync.Mutex
	nextID     atomic.Int64
	nextCallID atomic.Int64
	sess       map[string]*bridgeSession
	caps       clientCaps

	loopbackMu  sync.Mutex
	loopbackSrv *http.Server
	loopbackURL string
	harnessDirs map[string]string // profileDir -> per-Server isolated config dir
}

func New(gw *gateway.Server) *Server {
	return &Server{
		gw:   gw,
		sess: make(map[string]*bridgeSession),
	}
}

// bridgeServer holds the per-connection transport, outgoing host RPC tracking,
// and in-flight turn waitgroups for a Serve invocation.
type bridgeServer struct {
	*Server
	ctx       context.Context
	w         io.Writer
	writeMu   sync.Mutex
	pendingMu sync.Mutex
	pending   map[string]chan rpcMsg
	promptWG  sync.WaitGroup
	prepareWG sync.WaitGroup
}

func newBridgeServer(s *Server, ctx context.Context, w io.Writer) *bridgeServer {
	return &bridgeServer{
		Server:  s,
		ctx:     ctx,
		w:       w,
		pending: make(map[string]chan rpcMsg),
	}
}

func (b *bridgeServer) write(m rpcMsg) {
	raw, err := json.Marshal(m)
	if err != nil {
		return
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	_, _ = b.w.Write(append(raw, '\n'))
}

func (b *bridgeServer) replyOK(id json.RawMessage, res any) {
	raw, _ := json.Marshal(res)
	b.write(rpcMsg{JSONRPC: "2.0", ID: id, Result: raw})
}

func (b *bridgeServer) replyErr(id json.RawMessage, code int, msg string) {
	b.write(rpcMsg{JSONRPC: "2.0", ID: id, Error: &rpcErr{Code: code, Message: msg}})
}

func (b *bridgeServer) notify(method string, params any) {
	raw, _ := json.Marshal(params)
	b.write(rpcMsg{JSONRPC: "2.0", Method: method, Params: raw})
}

func (b *bridgeServer) notifyOptions(sessionID string, configOpts []map[string]any) {
	b.notify("session/update", map[string]any{
		"sessionId": sessionID,
		"update": map[string]any{
			"sessionUpdate": "config_option_update",
			"configOptions": configOpts,
		},
	})
}

func (b *bridgeServer) callHost(callCtx context.Context, method string, params any) (json.RawMessage, error) {
	callID := fmt.Sprintf("apx-req-%d", b.nextCallID.Add(1))
	idRaw, _ := json.Marshal(callID)
	pRaw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	ch := make(chan rpcMsg, 1)
	b.pendingMu.Lock()
	b.pending[callID] = ch
	b.pendingMu.Unlock()

	b.write(rpcMsg{JSONRPC: "2.0", ID: idRaw, Method: method, Params: pRaw})

	select {
	case <-callCtx.Done():
		b.pendingMu.Lock()
		delete(b.pending, callID)
		b.pendingMu.Unlock()
		return nil, callCtx.Err()
	case <-b.ctx.Done():
		b.pendingMu.Lock()
		delete(b.pending, callID)
		b.pendingMu.Unlock()
		return nil, b.ctx.Err()
	case resp, ok := <-ch:
		if !ok {
			return nil, errors.New("host connection closed")
		}
		if resp.Error != nil {
			return nil, fmt.Errorf("host RPC error %d: %s", resp.Error.Code, resp.Error.Message)
		}
		return resp.Result, nil
	}
}

func (b *bridgeServer) dispatchHostResponse(msg rpcMsg) {
	key := strings.Trim(strings.TrimSpace(string(msg.ID)), `"`)
	b.pendingMu.Lock()
	ch, ok := b.pending[key]
	delete(b.pending, key)
	b.pendingMu.Unlock()
	if ok {
		ch <- msg
	}
}

func (b *bridgeServer) prepare(bs *bridgeSession) {
	b.prepareSession(b.ctx, &b.prepareWG, bs, b.notify)
}

func (b *bridgeServer) dispatch(msg rpcMsg) {
	// Dispatch host responses to our outgoing requests (e.g. session/request_permission).
	if msg.Method == "" && len(msg.ID) > 0 {
		b.dispatchHostResponse(msg)
		return
	}

	switch msg.Method {
	case "initialize":
		b.handleInitialize(msg)
	case "session/new":
		b.handleSessionNew(msg)
	case "session/load", "session/resume":
		b.handleSessionLoad(msg)
	case "session/list":
		b.handleSessionList(msg)
	case "session/fork":
		b.handleSessionFork(msg)
	case "session/set_config_option":
		b.handleSetConfigOption(msg)
	case "session/set_mode":
		b.handleSetMode(msg)
	case "session/set_model":
		b.handleSetModel(msg)
	case "session/prompt":
		b.handlePrompt(msg)
	case "session/cancel":
		b.handleCancel(msg)
	default:
		if len(msg.ID) > 0 {
			b.replyErr(msg.ID, -32601, "method not found: "+msg.Method)
		}
	}
}

func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	serveCtx, serveCancel := context.WithCancel(ctx)
	defer serveCancel()
	defer s.closeLoopback()
	defer s.closeAllMCPCaches()

	b := newBridgeServer(s, serveCtx, w)

	// Background config.toml watcher: reloads config and pushes config_option_update to active sessions.
	if dataDir := s.gw.DataDir(); dataDir != "" {
		go b.watchConfig(dataDir)
	}

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 64*1024*1024) // prompts carry base64 images, audio and files

	for scanner.Scan() {
		if serveCtx.Err() != nil {
			break
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var msg rpcMsg
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}
		b.dispatch(msg)
	}

	// Wait for any in-flight prompts to complete before closing stdout.
	b.promptWG.Wait()
	serveCancel()
	b.prepareWG.Wait()
	return scanner.Err()
}

func (s *Server) closeAllMCPCaches() {
	s.sessMu.Lock()
	list := make([]*bridgeSession, 0, len(s.sess))
	for _, bs := range s.sess {
		list = append(list, bs)
	}
	s.sessMu.Unlock()
	for _, bs := range list {
		bs.closeMCPCache()
	}
}
