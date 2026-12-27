package httpbackend

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
)

const anthropicVersion = "2023-06-01"

var scanBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 64*1024)
		return &b
	},
}

type Client struct {
	httpClient *http.Client
	// How long a provider may stay silent, before or during its answer.
	streamIdle time.Duration
	replyIdle  time.Duration
	hookMu     sync.RWMutex
	onHeaders  func(config.AccountConfig, http.Header)
	start      starter
	compact    compactState
}

func New() *Client {
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          128,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &Client{
		streamIdle: 5 * time.Minute,
		replyIdle:  10 * time.Minute, // a whole non-streaming answer is silent until done
		httpClient: &http.Client{
			Transport: tr,
			Timeout:   0, // per-request context controls deadline; streaming can be long-lived
		},
	}
}

// post sends a JSON request to path under the account's base URL and reports
// the response headers to the header hook. The caller closes the body.
func (c *Client) post(ctx context.Context, acct config.AccountConfig, apiKey, path string, body []byte, accept string) (*http.Response, error) {
	return c.send(ctx, acct, apiKey, path, body, accept, "", "")
}

// postChat is post for a chat request, which also carries the provider's
// session header when it asks for one.
func (c *Client) postChat(ctx context.Context, acct config.AccountConfig, apiKey, path string, body []byte, accept string, chat backend.ChatRequest) (*http.Response, error) {
	name, value := sessionHeader(acct, chat)
	return c.send(ctx, acct, apiKey, path, body, accept, name, value)
}

// send posts body to the account. When the account has a start command and
// its server is not listening, it starts the server and posts once more. A
// request to a server apx may stop when idle also marks the whole time it is
// being answered as use, so the server is not stopped under it.
func (c *Client) send(ctx context.Context, acct config.AccountConfig, apiKey, path string, body []byte, accept, header, value string) (*http.Response, error) {
	endUse := c.noteUse(acct)
	resp, err := c.sendOnce(ctx, acct, apiKey, path, body, accept, header, value)
	if err != nil {
		retry, startErr := c.StartIfDown(ctx, acct, apiKey, err)
		if startErr != nil {
			endUse()
			return nil, startErr
		}
		if retry {
			resp, err = c.sendOnce(ctx, acct, apiKey, path, body, accept, header, value)
		}
	}
	if err != nil {
		endUse()
		return nil, sendError(acct, err)
	}
	resp.Body = &useEndBody{ReadCloser: resp.Body, end: endUse}
	return resp, nil
}

func (c *Client) sendOnce(ctx context.Context, acct config.AccountConfig, apiKey, path string, body []byte, accept, header, value string) (*http.Response, error) {
	limit := c.replyIdle
	if accept == "text/event-stream" {
		limit = c.streamIdle
	}
	ctx, watch := watchStall(ctx, limit)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, trimBaseURL(acct.BaseURL)+path, bytes.NewReader(body))
	if err != nil {
		watch.stop()
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	applyAuth(req, acct, apiKey)
	identify(req, acct)
	if header != "" {
		req.Header.Set(header, value)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		err = watch.explain(err)
		watch.stop()
		return nil, err
	}
	watch.body = resp.Body
	resp.Body = watch
	c.emitHeaders(acct, resp.Header)
	return resp, nil
}

// sendError describes a request that got no response.
func sendError(acct config.AccountConfig, err error) *backend.BackendError {
	if down := Unreachable(acct, err); down != nil {
		return down
	}
	return &backend.BackendError{Kind: backend.ErrKindTransient, Message: err.Error(), Cause: err}
}

// Unreachable explains a failure to connect to the account's server, which for
// a local one usually means it isn't started. It returns nil for other errors.
func Unreachable(acct config.AccountConfig, err error) *backend.BackendError {
	if !backend.IsDialError(err) {
		return nil
	}
	host := acct.BaseURL
	if u, parseErr := url.Parse(acct.BaseURL); parseErr == nil && u.Host != "" {
		host = u.Host
	}
	return &backend.BackendError{
		Kind:    backend.ErrKindTransient,
		Message: fmt.Sprintf("Can't reach %s/%s at %s. Check that its server is running.", acct.Backend, acct.Name, host),
		Cause:   err,
		Plain:   true,
	}
}

// checkChat rejects a chat with an account or model that only makes images or
// embeddings. The gateway refuses these before it picks an account; this is the
// same rule for a caller that reaches the client another way.
func checkChat(acct config.AccountConfig, req backend.ChatRequest) error {
	upstream := req.UpstreamModel
	if upstream == "" {
		upstream = req.Model
	}
	if acct.IsEmbeddingModel(upstream) {
		return backend.EmbeddingChatRefusal(req.Model)
	}
	if !config.IsImageModel(acct.Backend, upstream) {
		return nil
	}
	return backend.ImageChatRefusal(req.Model)
}

// readBody reads up to limit bytes of a response, turning a read failure or a
// non-2xx status into an error.
func readBody(resp *http.Response, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, &backend.BackendError{Kind: backend.ErrKindTransient, Message: err.Error(), Cause: err}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, makeHTTPError(resp, body)
	}
	return body, nil
}

// SetHeaderHook registers a callback invoked with upstream HTTP response headers
// (used to capture live provider rate-limit windows such as Anthropic 5h/7d or x-ratelimit-*).
func (c *Client) SetHeaderHook(fn func(config.AccountConfig, http.Header)) {
	c.hookMu.Lock()
	c.onHeaders = fn
	c.hookMu.Unlock()
}

func (c *Client) emitHeaders(acct config.AccountConfig, h http.Header) {
	if h == nil {
		return
	}
	c.hookMu.RLock()
	fn := c.onHeaders
	c.hookMu.RUnlock()
	if fn != nil {
		fn(acct, h)
	}
}

func applyAuth(req *http.Request, acct config.AccountConfig, apiKey string) {
	switch acct.AuthStyle {
	case config.AuthAnthropic:
		if apiKey != "" {
			req.Header.Set("x-api-key", apiKey)
		}
		req.Header.Set("anthropic-version", anthropicVersion)
	case config.AuthNone:
		// No auth header needed (e.g. local Ollama).
	default:
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
	}
}

func trimBaseURL(base string) string {
	return strings.TrimRight(strings.TrimSpace(base), "/")
}

func parseRetryAfter(h string) int {
	h = strings.TrimSpace(h)
	if h == "" {
		return 0
	}
	if secs, err := strconv.Atoi(h); err == nil && secs > 0 {
		return secs
	}
	if t, err := http.ParseTime(h); err == nil {
		d := int(time.Until(t).Seconds())
		if d > 0 {
			return d
		}
	}
	return 0
}

func makeHTTPError(resp *http.Response, body []byte) *backend.BackendError {
	msg := strings.TrimSpace(string(body))
	if len(msg) > 400 {
		msg = msg[:400] + "..."
	}
	// Try to extract structured error message from OpenAI/Anthropic JSON error payloads.
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err == nil && parsed.Error.Message != "" {
		msg = parsed.Error.Message
	}
	kind := backend.ClassifyHTTPStatus(resp.StatusCode, string(body))
	retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
	if retryAfter == 0 && kind == backend.ErrKindRateLimit {
		retryAfter = backend.ParseResetDurationSeconds(msg)
	}
	return &backend.BackendError{
		Kind:       kind,
		StatusCode: resp.StatusCode,
		Message:    msg,
		RetryAfter: retryAfter,
	}
}

// FetchModels fetches the account's available model IDs.
func (c *Client) FetchModels(ctx context.Context, acct config.AccountConfig, apiKey string) ([]string, error) {
	res, err := c.fetchModelList(ctx, acct, apiKey)
	return res.Models, err
}

// fetchModelList reads the provider's model list, at <baseURL>/models unless
// its preset names another place. For a provider whose list gives each model a
// type, only the preset's type is kept, with the names and reasoning levels
// the list gives.
func (c *Client) fetchModelList(ctx context.Context, acct config.AccountConfig, apiKey string) (backend.DiscoveryResult, error) {
	var res backend.DiscoveryResult
	if trimBaseURL(acct.BaseURL) == "" {
		return res, fmt.Errorf("base URL is empty")
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, modelsURL(acct), nil)
	if err != nil {
		return res, err
	}
	applyAuth(req, acct, apiKey)
	identify(req, acct)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return res, sendError(acct, err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return res, makeHTTPError(resp, body)
	}

	type price struct {
		Price *float64 `json:"price"`
	}
	type listed struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Type string `json:"type"`
		// Each server shapes this its own way: Go sends an object, llama.cpp a list.
		Capabilities json.RawMessage `json:"capabilities"`
		Cost         struct {
			Text struct {
				Input  price `json:"input"`
				Output price `json:"output"`
			} `json:"text"`
		} `json:"cost"`
		// OpenRouter says which request fields each model honors.
		SupportedParameters []string `json:"supported_parameters"`
		// Vercel AI Gateway reports reasoning levels in reasoning_options.
		ReasoningOptions []reasoningOption `json:"reasoning_options"`
		Go               *struct {
			Training bool `json:"training"`
		} `json:"go"`
		ContextWindow       int `json:"context_window"`
		ContextLength       int `json:"context_length"`
		MaxContextTokens    int `json:"max_context_tokens"`
		MaxTokens           int `json:"max_tokens"`
		MaxOutputTokens     int `json:"max_output_tokens"`
		MaxCompletionTokens int `json:"max_completion_tokens"`
		TopProvider         *struct {
			ContextLength       int `json:"context_length"`
			MaxCompletionTokens int `json:"max_completion_tokens"`
		} `json:"top_provider"`
	}
	var parsed struct {
		Data   []listed `json:"data"`
		Models []listed `json:"models"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		var bare []listed
		if err2 := json.Unmarshal(body, &bare); err2 != nil {
			return res, fmt.Errorf("decode /models response: %w", err)
		}
		parsed.Models = bare
	}
	preset, _ := descriptors.PresetForBackend(acct.Backend)
	seen := make(map[string]bool)
	add := func(m listed, id string) {
		if id == "" || seen[id] {
			return
		}
		if preset.DefaultModelsOnly && !slices.Contains(preset.DefaultModels, id) {
			return
		}
		// A provider that types its list gets its chat models, plus any model it
		// calls an embedding model even when the name doesn't say so.
		embedding := strings.EqualFold(strings.TrimSpace(m.Type), config.ModelTypeEmbedding) || config.IsEmbeddingModel(acct.Backend, id)
		if preset.ModelType != "" && m.Type != preset.ModelType && !embedding {
			return
		}
		seen[id] = true
		res.Models = append(res.Models, id)
		input, output := m.Cost.Text.Input.Price, m.Cost.Text.Output.Price
		ctxWin := m.ContextWindow
		if ctxWin <= 0 {
			ctxWin = m.ContextLength
		}
		if ctxWin <= 0 {
			ctxWin = m.MaxContextTokens
		}
		if ctxWin <= 0 && m.TopProvider != nil {
			ctxWin = m.TopProvider.ContextLength
		}
		maxTok := m.MaxTokens
		if maxTok <= 0 {
			maxTok = m.MaxOutputTokens
		}
		if maxTok <= 0 {
			maxTok = m.MaxCompletionTokens
		}
		if maxTok <= 0 && m.TopProvider != nil {
			maxTok = m.TopProvider.MaxCompletionTokens
		}
		if ctxWin < 0 {
			ctxWin = 0
		}
		if maxTok < 0 {
			maxTok = 0
		}
		meta := config.ModelMeta{
			Free:            input != nil && *input == 0 && output != nil && *output == 0,
			TrainsOnPrompts: m.Go != nil && m.Go.Training,
			Embedding:       embedding,
			ContextWindow:   ctxWin,
			MaxTokens:       maxTok,
		}
		if meta != (config.ModelMeta{}) {
			if res.ModelMeta == nil {
				res.ModelMeta = make(map[string]config.ModelMeta)
			}
			res.ModelMeta[id] = meta
		}
		lv := presetEfforts(preset, id)
		if len(lv) == 0 && acct.Backend == "openrouter" && slices.Contains(m.SupportedParameters, "reasoning_effort") {
			lv = []string{"low", "medium", "high"}
		}
		if len(lv) > 0 {
			if res.Efforts == nil {
				res.Efforts = make(map[string][]string)
			}
			res.Efforts[id] = lv
		}
		if preset.ModelType == "" {
			return
		}
		if m.Name != "" && m.Name != id {
			if res.Labels == nil {
				res.Labels = make(map[string]string)
			}
			res.Labels[id] = m.Name
		}
		var caps struct {
			Reasoning struct {
				Effort []string `json:"effort"`
			} `json:"reasoning"`
		}
		// Any other shape means the list names no reasoning levels.
		efforts := []string(nil)
		if json.Unmarshal(m.Capabilities, &caps) == nil && len(caps.Reasoning.Effort) > 0 {
			efforts = caps.Reasoning.Effort
		} else if parsed := parseReasoningOptions(m.ReasoningOptions); len(parsed) > 0 {
			efforts = parsed
		}
		if len(efforts) > 0 {
			if res.Efforts == nil {
				res.Efforts = make(map[string][]string)
			}
			res.Efforts[id] = efforts
		}
	}
	for _, m := range parsed.Data {
		add(m, m.ID)
	}
	for _, m := range parsed.Models {
		add(m, cmp.Or(m.ID, m.Name))
	}
	sort.Strings(res.Models)
	return res, nil
}

type reasoningOption struct {
	Type   string          `json:"type"`
	Values json.RawMessage `json:"values"`
}

// parseReasoningOptions extracts reasoning effort levels from Vercel AI
// Gateway's reasoning_options entries, where values may be a JSON string array
// or a space-separated string.
func parseReasoningOptions(opts []reasoningOption) []string {
	var out []string
	seen := make(map[string]bool)
	for _, opt := range opts {
		if !strings.EqualFold(strings.TrimSpace(opt.Type), "effort") || len(opt.Values) == 0 {
			continue
		}
		var raw []string
		if err := json.Unmarshal(opt.Values, &raw); err != nil {
			var joined string
			if err2 := json.Unmarshal(opt.Values, &joined); err2 == nil {
				raw = strings.Fields(joined)
			}
		}
		for _, v := range raw {
			v = strings.ToLower(strings.TrimSpace(v))
			if v == "" || v == "none" || v == "off" || seen[v] {
				continue
			}
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// presetEfforts returns the reasoning levels a preset gives a model when the
// provider's own list names none.
func presetEfforts(p descriptors.ProviderPreset, id string) []string {
	for _, pat := range p.NoEfforts {
		if ok, _ := path.Match(pat, id); ok {
			return nil
		}
	}
	if lv, ok := p.ModelEfforts[id]; ok {
		return slices.Clone(lv)
	}
	pats := make([]string, 0, len(p.ModelEfforts))
	for pat := range p.ModelEfforts {
		if pat != "*" {
			pats = append(pats, pat)
		}
	}
	sort.Strings(pats)
	for _, pat := range pats {
		if ok, _ := path.Match(pat, id); ok {
			return slices.Clone(p.ModelEfforts[pat])
		}
	}
	return slices.Clone(p.ModelEfforts["*"])
}

// AsBackend returns a backend.Backend adapter backed by c that resolves each
// account's API key via lookupKey.
func (c *Client) AsBackend(lookupKey func(accountID string) string) backend.Backend {
	return &backendAdapter{client: c, lookupKey: lookupKey}
}

type backendAdapter struct {
	client    *Client
	lookupKey func(accountID string) string
}

var _ backend.Backend = (*backendAdapter)(nil)

func (a *backendAdapter) keyFor(accountID string) string {
	if a.lookupKey == nil {
		return ""
	}
	return a.lookupKey(accountID)
}

func (a *backendAdapter) Discover(ctx context.Context, acct config.AccountConfig, opts backend.DiscoverOptions) (backend.DiscoveryResult, error) {
	key := opts.APIKey
	if key == "" {
		key = a.keyFor(acct.ID)
	}
	return a.client.DiscoverAccount(ctx, acct, key)
}

func (a *backendAdapter) Test(ctx context.Context, acct config.AccountConfig) ([]string, error) {
	return a.client.TestAccount(ctx, acct, a.keyFor(acct.ID))
}

func (a *backendAdapter) Complete(ctx context.Context, acct config.AccountConfig, req backend.ChatRequest) (*backend.ChatResponse, error) {
	return a.client.Complete(ctx, acct, a.keyFor(acct.ID), req)
}

func (a *backendAdapter) Stream(ctx context.Context, acct config.AccountConfig, req backend.ChatRequest, cb backend.StreamCallback) error {
	return a.client.Stream(ctx, acct, a.keyFor(acct.ID), req, cb)
}

// TestAccount checks that the endpoint and API key work with a single request.
func (c *Client) TestAccount(ctx context.Context, acct config.AccountConfig, apiKey string) ([]string, error) {
	res, err := c.DiscoverAccount(ctx, acct, apiKey)
	return res.Models, err
}

// DiscoverAccount is TestAccount that also returns the model names and
// reasoning levels a provider's list gives.
func (c *Client) DiscoverAccount(ctx context.Context, acct config.AccountConfig, apiKey string) (backend.DiscoveryResult, error) {
	res, err := c.fetchModelList(ctx, acct, apiKey)
	if err == nil {
		if err := c.checkKey(ctx, acct, apiKey); err != nil {
			return backend.DiscoveryResult{}, err
		}
		return res, nil
	}
	// If /models returned 404 (some compatible endpoints omit /models), try a tiny completion if we have a model.
	if be, ok := backend.AsBackendError(err); ok && be.StatusCode == http.StatusNotFound && len(acct.Models) > 0 {
		testCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		probed := acct
		probed.StartCommand = nil // a probe never starts the server
		_, err2 := c.Complete(testCtx, probed, apiKey, backend.ChatRequest{
			Model:         acct.Models[0],
			UpstreamModel: acct.Models[0],
			Messages:      []backend.Message{{Role: "user", Content: "ping"}},
			MaxTokens:     1,
		})
		if err2 == nil {
			return backend.DiscoveryResult{Models: acct.Models}, nil
		}
		return backend.DiscoveryResult{}, err2
	}
	return backend.DiscoveryResult{}, err
}

func (c *Client) Complete(ctx context.Context, acct config.AccountConfig, apiKey string, req backend.ChatRequest) (resp *backend.ChatResponse, err error) {
	defer func() {
		if err == nil {
			backend.RecordAnswer(req.SessionKey, acct.ID)
		}
	}()
	if err := checkChat(acct, req); err != nil {
		return nil, err
	}
	origReq := req
	req = c.compactRequest(ctx, acct, apiKey, req)
	if acct.AuthStyle == config.AuthAnthropic {
		resp, err = c.completeAnthropic(ctx, acct, apiKey, req)
	} else {
		resp, err = c.completeOpenAI(ctx, acct, apiKey, req)
	}
	if err == nil && resp != nil {
		c.scheduleIdleCompact(acct, apiKey, origReq, req, resp.Content, len(resp.ToolCalls) > 0)
	}
	return resp, err
}

func (c *Client) Stream(ctx context.Context, acct config.AccountConfig, apiKey string, req backend.ChatRequest, cb backend.StreamCallback) (err error) {
	defer func() {
		if err == nil {
			backend.RecordAnswer(req.SessionKey, acct.ID)
		}
	}()
	if err := checkChat(acct, req); err != nil {
		return err
	}
	origReq := req
	req = c.compactRequest(ctx, acct, apiKey, req)
	var assistantText strings.Builder
	var hasToolCalls bool
	wrappedCB := cb
	if req.SessionKey != "" && c.idleCompactEnabled() {
		wrappedCB = func(chunk backend.StreamChunk) error {
			if chunk.Delta != "" {
				assistantText.WriteString(chunk.Delta)
			}
			if len(chunk.ToolCalls) > 0 {
				hasToolCalls = true
			}
			return cb(chunk)
		}
	}
	if acct.AuthStyle == config.AuthAnthropic {
		err = c.streamAnthropic(ctx, acct, apiKey, req, wrappedCB)
	} else {
		err = c.streamOpenAI(ctx, acct, apiKey, req, wrappedCB)
	}
	if err == nil {
		c.scheduleIdleCompact(acct, apiKey, origReq, req, assistantText.String(), hasToolCalls)
	}
	return err
}

func buildOpenAIPayload(req backend.ChatRequest, stream bool) ([]byte, error) {
	if len(req.RawOpenAIBody) > 0 {
		var raw map[string]any
		if err := json.Unmarshal(req.RawOpenAIBody, &raw); err == nil {
			raw["model"] = req.UpstreamModel
			raw["stream"] = stream
			if stream {
				// Ask for the final usage chunk without replacing options the client sent.
				opts, _ := raw["stream_options"].(map[string]any)
				if opts == nil {
					opts = map[string]any{}
				}
				opts["include_usage"] = true
				raw["stream_options"] = opts
			}
			return json.Marshal(raw)
		}
	}
	payload := map[string]any{
		"model":    req.UpstreamModel,
		"messages": openAIMessages(req.Messages),
		"stream":   stream,
	}
	if stream {
		// OpenAI-compatible providers only send usage (including prompt-cache
		// hits) in a final chunk when asked; without it usage falls back to 0.
		payload["stream_options"] = map[string]any{"include_usage": true}
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}
	if req.MaxTokens > 0 {
		payload["max_tokens"] = req.MaxTokens
	}
	if req.ReasoningEffort != "" {
		payload["reasoning_effort"] = req.ReasoningEffort
	}
	addOpenAITools(payload, req)
	return json.Marshal(payload)
}

func (c *Client) completeOpenAI(ctx context.Context, acct config.AccountConfig, apiKey string, req backend.ChatRequest) (*backend.ChatResponse, error) {
	bodyBytes, err := buildOpenAIPayload(req, false)
	if err != nil {
		return nil, err
	}
	resp, err := c.postChat(ctx, acct, apiKey, "/chat/completions", bodyBytes, "", req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, err := readBody(resp, 16<<20)
	if err != nil {
		return nil, err
	}

	var parsed struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content   string           `json:"content"`
				ToolCalls []openAIToolCall `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage backend.Usage `json:"usage"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("decode completion response: %w", err)
	}
	out := &backend.ChatResponse{
		ID:           parsed.ID,
		Model:        req.Model,
		FinishReason: "stop",
		Usage:        parsed.Usage,
	}
	if len(parsed.Choices) > 0 {
		out.Content = parsed.Choices[0].Message.Content
		for _, tc := range parsed.Choices[0].Message.ToolCalls {
			out.ToolCalls = append(out.ToolCalls, backend.ToolCall{ID: tc.ID, Name: tc.Function.Name, Arguments: tc.Function.Arguments})
		}
		if parsed.Choices[0].FinishReason != "" {
			out.FinishReason = parsed.Choices[0].FinishReason
		}
	}
	return out, nil
}

func (c *Client) streamOpenAI(ctx context.Context, acct config.AccountConfig, apiKey string, req backend.ChatRequest, cb backend.StreamCallback) error {
	bodyBytes, err := buildOpenAIPayload(req, true)
	if err != nil {
		return err
	}
	resp, err := c.postChat(ctx, acct, apiKey, "/chat/completions", bodyBytes, "text/event-stream", req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		return makeHTTPError(resp, respBody)
	}

	bufPtr := scanBufPool.Get().(*[]byte)
	defer scanBufPool.Put(bufPtr)
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(*bufPtr, 4*1024*1024)
	finished := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			return nil
		}
		var ev struct {
			Choices []struct {
				Delta struct {
					Content          string           `json:"content"`
					ReasoningContent string           `json:"reasoning_content"`
					ToolCalls        []openAIToolCall `json:"tool_calls"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Usage *backend.Usage `json:"usage"`
			Error *providerError `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			continue
		}
		if ev.Error != nil {
			return ev.Error.backendError()
		}
		chunk := backend.StreamChunk{Usage: ev.Usage}
		if len(ev.Choices) > 0 {
			chunk.Delta = ev.Choices[0].Delta.Content
			chunk.Reasoning = ev.Choices[0].Delta.ReasoningContent
			chunk.FinishReason = ev.Choices[0].FinishReason
			finished = finished || chunk.FinishReason != ""
			for i, tc := range ev.Choices[0].Delta.ToolCalls {
				if tc.Index != nil {
					i = *tc.Index
				}
				chunk.ToolCalls = append(chunk.ToolCalls, backend.ToolCallDelta{Index: i, ID: tc.ID, Name: tc.Function.Name, Arguments: tc.Function.Arguments})
			}
		}
		if chunk.Delta != "" || chunk.Reasoning != "" || chunk.FinishReason != "" || chunk.Usage != nil || len(chunk.ToolCalls) > 0 {
			if err := cb(chunk); err != nil {
				return err
			}
		}
	}
	return streamEnd(ctx, finished, scanner.Err())
}

// --- Outbound Anthropic Messages API translation ---

func buildAnthropicPayload(req backend.ChatRequest, stream bool) ([]byte, error) {
	var systemParts []string
	for _, m := range req.Messages {
		if m.Role == "system" {
			systemParts = append(systemParts, m.Content)
		}
	}
	msgs := anthropicMessages(req.Messages)
	if len(msgs) == 0 {
		msgs = append(msgs, map[string]any{"role": "user", "content": ""})
	}
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 4096
	}
	payload := map[string]any{
		"model":      req.UpstreamModel,
		"messages":   msgs,
		"max_tokens": maxTokens,
		"stream":     stream,
	}
	if len(systemParts) > 0 {
		payload["system"] = strings.Join(systemParts, "\n\n")
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}
	addAnthropicTools(payload, req)
	return json.Marshal(payload)
}

func mapAnthropicStopReason(r string) string {
	switch r {
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	default:
		return "stop"
	}
}

// anthropicUsage is the Messages API usage block, where input_tokens counts
// only the uncached input.
type anthropicUsage struct {
	InputTokens   int `json:"input_tokens"`
	OutputTokens  int `json:"output_tokens"`
	CacheRead     int `json:"cache_read_input_tokens"`
	CacheCreation int `json:"cache_creation_input_tokens"`
}

func (a anthropicUsage) usage() backend.Usage {
	prompt := a.InputTokens + a.CacheRead + a.CacheCreation
	return backend.Usage{
		PromptTokens:     prompt,
		CompletionTokens: a.OutputTokens,
		TotalTokens:      prompt + a.OutputTokens,
		CacheReadTokens:  a.CacheRead,
		CacheWriteTokens: a.CacheCreation,
	}
}

func (c *Client) completeAnthropic(ctx context.Context, acct config.AccountConfig, apiKey string, req backend.ChatRequest) (*backend.ChatResponse, error) {
	bodyBytes, err := buildAnthropicPayload(req, false)
	if err != nil {
		return nil, err
	}
	resp, err := c.postChat(ctx, acct, apiKey, "/messages", bodyBytes, "", req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, err := readBody(resp, 16<<20)
	if err != nil {
		return nil, err
	}

	var parsed struct {
		ID         string `json:"id"`
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
		Usage anthropicUsage `json:"usage"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("decode anthropic response: %w", err)
	}
	var sb strings.Builder
	var calls []backend.ToolCall
	for _, b := range parsed.Content {
		switch b.Type {
		case "text":
			sb.WriteString(b.Text)
		case "tool_use":
			calls = append(calls, backend.ToolCall{ID: b.ID, Name: b.Name, Arguments: string(b.Input)})
		}
	}
	return &backend.ChatResponse{
		ToolCalls:    calls,
		ID:           parsed.ID,
		Model:        req.Model,
		Content:      sb.String(),
		FinishReason: mapAnthropicStopReason(parsed.StopReason),
		Usage:        parsed.Usage.usage(),
	}, nil
}

func (c *Client) streamAnthropic(ctx context.Context, acct config.AccountConfig, apiKey string, req backend.ChatRequest, cb backend.StreamCallback) error {
	bodyBytes, err := buildAnthropicPayload(req, true)
	if err != nil {
		return err
	}
	resp, err := c.postChat(ctx, acct, apiKey, "/messages", bodyBytes, "text/event-stream", req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		return makeHTTPError(resp, respBody)
	}

	bufPtr := scanBufPool.Get().(*[]byte)
	defer scanBufPool.Put(bufPtr)
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(*bufPtr, 4*1024*1024)
	var eventName string
	var started anthropicUsage
	finished := false
	calls := 0        // tool calls started
	hasInput := false // the current tool call received arguments
	inTool := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			eventName = ""
			continue
		}
		if after, ok := strings.CutPrefix(line, "event:"); ok {
			eventName = strings.TrimSpace(after)
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		switch eventName {
		case "message_start":
			var ev struct {
				Message struct {
					Usage anthropicUsage `json:"usage"`
				} `json:"message"`
			}
			if err := json.Unmarshal([]byte(data), &ev); err == nil {
				started = ev.Message.Usage
			}
		case "content_block_start":
			var ev struct {
				Block struct {
					Type string `json:"type"`
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"content_block"`
			}
			if err := json.Unmarshal([]byte(data), &ev); err == nil && ev.Block.Type == "tool_use" {
				inTool, hasInput = true, false
				calls++
				if err := cb(backend.StreamChunk{ToolCalls: []backend.ToolCallDelta{{Index: calls - 1, ID: ev.Block.ID, Name: ev.Block.Name}}}); err != nil {
					return err
				}
			}
		case "content_block_delta":
			var ev struct {
				Delta struct {
					Type    string `json:"type"`
					Text    string `json:"text"`
					Partial string `json:"partial_json"`
				} `json:"delta"`
			}
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				continue
			}
			chunk := backend.StreamChunk{Delta: ev.Delta.Text}
			if inTool && ev.Delta.Partial != "" {
				hasInput = true
				chunk.ToolCalls = []backend.ToolCallDelta{{Index: calls - 1, Arguments: ev.Delta.Partial}}
			}
			if chunk.Delta != "" || chunk.ToolCalls != nil {
				if err := cb(chunk); err != nil {
					return err
				}
			}
		case "content_block_stop":
			// A call without arguments streams none, but clients parse JSON.
			if inTool && !hasInput {
				if err := cb(backend.StreamChunk{ToolCalls: []backend.ToolCallDelta{{Index: calls - 1, Arguments: "{}"}}}); err != nil {
					return err
				}
			}
			inTool = false
		case "message_delta":
			var ev struct {
				Delta struct {
					StopReason string `json:"stop_reason"`
				} `json:"delta"`
				Usage struct {
					OutputTokens int `json:"output_tokens"`
				} `json:"usage"`
			}
			if err := json.Unmarshal([]byte(data), &ev); err == nil {
				if ev.Delta.StopReason != "" {
					finished = true
					started.OutputTokens = ev.Usage.OutputTokens
					u := started.usage()
					if err := cb(backend.StreamChunk{
						FinishReason: mapAnthropicStopReason(ev.Delta.StopReason),
						Usage:        &u,
					}); err != nil {
						return err
					}
				}
			}
		case "message_stop":
			return nil
		case "error":
			var ev struct {
				Error providerError `json:"error"`
			}
			_ = json.Unmarshal([]byte(data), &ev)
			return ev.Error.backendError()
		}
	}
	return streamEnd(ctx, finished, scanner.Err())
}
