package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/router"
)

// imageToolName is the name of the generate_image tool offered to a
// prompt-writer model. It matches the tool the `apx mcp` server exposes.
const imageToolName = "generate_image"

// imageChatError is a client error (HTTP 400) explaining why a chat request to
// an image model could not be answered.
func imageChatError(format string, args ...any) error {
	return &backend.BackendError{
		Kind:       backend.ErrKindClient,
		StatusCode: http.StatusBadRequest,
		Message:    fmt.Sprintf(format, args...),
		Plain:      true,
	}
}

// runImageChat answers a chat request that names an image model. It returns
// the assistant text to hand back to the client: a markdown data URL for a
// generated image, or the prompt-writer's plain reply.
func (s *Server) runImageChat(ctx context.Context, plan *router.Plan, project string, principal *authPrincipal, req backend.ChatRequest) (string, error) {
	writer := strings.TrimSpace(s.Config().Images.PromptWriter)
	if writer == "" {
		// No writer: the last user message is the prompt.
		prompt := lastUserText(req.Messages)
		if prompt == "" {
			return "", imageChatError("an image prompt is required")
		}
		return s.generateImageText(ctx, plan, ImageRequest{Prompt: prompt})
	}

	writerPlan, err := s.router.ResolveForProject(writer, project)
	if err != nil {
		return "", imageChatError("the image prompt writer %q is not available: %v", writer, err)
	}
	if writerPlan.IsImage() {
		return "", imageChatError("the image prompt writer %q is an image model; pick a text model", writer)
	}
	if err := s.writerAccessError(principal, writerPlan, writer); err != nil {
		return "", err
	}

	outcome, err := s.askWriter(ctx, writerPlan, req)
	if err != nil {
		return "", err
	}
	if outcome.text != "" {
		return outcome.text, nil
	}
	call := outcome.call
	if call == nil || call.Prompt == "" {
		return "", imageChatError("the image prompt writer made a generate_image call without a prompt")
	}
	// Run the writer's one call on the image model the user picked.
	call.Model = plan.RequestedModel
	return s.generateImageText(ctx, plan, *call)
}

// writerAccessError enforces that the caller's key may use the writer model and
// that the writer is an API-key or local (HTTP) model, not an agent account.
func (s *Server) writerAccessError(principal *authPrincipal, plan *router.Plan, writer string) error {
	if principal != nil && principal.Client != nil && !principal.Client.AllowsModel(writer) {
		return &backend.BackendError{
			Kind:       backend.ErrKindClient,
			StatusCode: http.StatusForbidden,
			Message:    fmt.Sprintf("API key %q is not allowed to access the image prompt writer model %q", principal.KeyName, writer),
			Plain:      true,
		}
	}
	if err := s.agentAccessError(principal, plan); err != nil {
		return &backend.BackendError{
			Kind:       backend.ErrKindClient,
			StatusCode: http.StatusForbidden,
			Message:    err.Error(),
			Plain:      true,
		}
	}
	cfg := s.Config()
	for _, id := range plan.CandidateIDs {
		if a := cfg.FindAccount(id); a != nil && a.Kind != config.KindAPIKey {
			return imageChatError("the image prompt writer %q runs on an agent account (%s); pick an API-key or local model", writer, a.Backend+"/"+a.Name)
		}
	}
	return nil
}

// writerOutcome is what a prompt-writer turn produced: either a plain text
// reply, or a single generate_image call.
type writerOutcome struct {
	text string
	call *ImageRequest
}

// askWriter sends the conversation to the writer model with the generate_image
// tool. One tool call per turn: only the first generate_image call is kept.
func (s *Server) askWriter(ctx context.Context, writerPlan *router.Plan, req backend.ChatRequest) (writerOutcome, error) {
	privSess := s.newPrivacySession()
	writerReq := backend.ChatRequest{
		Model:         writerPlan.RequestedModel,
		UpstreamModel: writerPlan.UpstreamModel,
		Messages:      stripImages(req.Messages),
		HasTools:      true,
		Tools:         []backend.Tool{imageTool()},
		ToolChoice:    backend.ToolChoice{Mode: backend.ToolChoiceAuto},
	}
	writerReq = applyPrivacyToRequest(privSess, writerReq)

	// Run the writer directly, without model fallback, so only the verified
	// API-key/local accounts above serve it.
	resp, _, _, _, err := s.executeNonStream(ctx, writerPlan, writerReq)
	if err != nil {
		return writerOutcome{}, err
	}
	if resp == nil {
		return writerOutcome{}, imageChatError("the image prompt writer answered nothing")
	}
	for _, c := range resp.ToolCalls {
		if c.Name != imageToolName {
			continue
		}
		var call ImageRequest
		if err := json.Unmarshal([]byte(privSess.RestoreJSON(c.Arguments)), &call); err != nil {
			return writerOutcome{}, imageChatError("the image prompt writer made a generate_image call that can't be read")
		}
		return writerOutcome{call: &call}, nil
	}
	text := strings.TrimSpace(privSess.RestoreText(resp.Content))
	if text == "" {
		return writerOutcome{}, imageChatError("the image prompt writer answered without a prompt or text")
	}
	return writerOutcome{text: text}, nil
}

// imageTool is the generate_image tool given to a prompt-writer model. It has
// no model argument: the user's chosen image model is used.
func imageTool() backend.Tool {
	schema := json.RawMessage(`{"type":"object","properties":{
		"prompt":{"type":"string","description":"What the image shows."},
		"size":{"type":"string","description":"Width x height in pixels, for example 1024x1024."},
		"negative_prompt":{"type":"string","description":"What the image must not show."},
		"seed":{"type":"integer","description":"The same seed and prompt give the same image."},
		"n":{"type":"integer","minimum":1,"maximum":10,"description":"How many images. Default 1."}
	},"required":["prompt"]}`)
	return backend.Tool{
		Name:        imageToolName,
		Description: "Generate an image from a text prompt. Call this once to draw the image the user asked for.",
		Schema:      schema,
	}
}

// lastUserText returns the last user message's text, or "".
func lastUserText(msgs []backend.Message) string {
	for _, msg := range slices.Backward(msgs) {
		if msg.Role == "user" {
			return strings.TrimSpace(msg.Content)
		}
	}
	return ""
}

// stripImages removes image attachments from every message, so the writer sees
// the conversation without earlier images.
func stripImages(msgs []backend.Message) []backend.Message {
	out := make([]backend.Message, len(msgs))
	for i, m := range msgs {
		if len(m.Attachments) > 0 {
			atts := make([]backend.Attachment, 0, len(m.Attachments))
			for _, a := range m.Attachments {
				if a.Kind != backend.AttachImage {
					atts = append(atts, a)
				}
			}
			m.Attachments = atts
		}
		out[i] = m
	}
	return out
}

// generateImageText runs one image generation on the user's model and returns
// the image as a markdown data URL (or URLs).
func (s *Server) generateImageText(ctx context.Context, plan *router.Plan, req ImageRequest) (string, error) {
	req.Model = plan.RequestedModel
	if req.N == 0 {
		req.N = 1
	}
	body, err := s.GenerateImage(ctx, req)
	if err != nil {
		return "", err
	}
	urls, err := imageDataURLs(ctx, body)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	for _, u := range urls {
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString("![image](" + u + ")")
	}
	return sb.String(), nil
}

// handleImageChatCompletion writes a chat completion that answers a request to
// an image model, as an image (or the writer's text) in the assistant content.
func (s *Server) handleImageChatCompletion(w http.ResponseWriter, r *http.Request, plan *router.Plan, project string, principal *authPrincipal, req backend.ChatRequest, start time.Time) {
	text, err := s.runImageChat(r.Context(), plan, project, principal, req)
	if err != nil {
		status := httpStatusFromError(err)
		s.logRequest(r, req.Model, "", status, start, err)
		writeOpenAIError(w, status, "invalid_request_error", err.Error())
		return
	}
	model := req.Model
	if model == "" {
		model = plan.RequestedModel
	}
	id := fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	created := time.Now().Unix()

	if req.Stream {
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeOpenAIError(w, http.StatusInternalServerError, "server_error", "streaming unsupported")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.WriteHeader(http.StatusOK)
		writeSSE(w, map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant"}, "finish_reason": nil}},
		})
		writeSSE(w, map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{"content": text}, "finish_reason": nil}},
		})
		writeSSE(w, map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
		})
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	} else {
		writeJSON(w, http.StatusOK, map[string]any{
			"id": id, "object": "chat.completion", "created": created, "model": model,
			"choices": []map[string]any{
				{"index": 0, "message": map[string]any{"role": "assistant", "content": text}, "finish_reason": "stop"},
			},
		})
	}
	s.logRequest(r, req.Model, "", http.StatusOK, start, nil)
}

// handleImageChatResponses answers an OpenAI Responses request to an image
// model.
func (s *Server) handleImageChatResponses(w http.ResponseWriter, r *http.Request, plan *router.Plan, project string, principal *authPrincipal, req backend.ChatRequest, respID, msgID string, createdAt int64, start time.Time) {
	text, err := s.runImageChat(r.Context(), plan, project, principal, req)
	if err != nil {
		status := httpStatusFromError(err)
		s.logRequest(r, req.Model, "", status, start, err)
		writeOpenAIError(w, status, "invalid_request_error", err.Error())
		return
	}
	model := req.Model
	if model == "" {
		model = plan.RequestedModel
	}

	if !req.Stream {
		writeJSON(w, http.StatusOK, buildOpenAIResponseObj(respID, msgID, model, text, createdAt, backend.Usage{}, nil))
		s.logRequest(r, req.Model, "", http.StatusOK, start, nil)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeOpenAIError(w, http.StatusInternalServerError, "server_error", "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	writeRespEvent := func(event string, data any) {
		b, _ := json.Marshal(data)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		flusher.Flush()
	}
	writeRespEvent("response.created", map[string]any{
		"type": "response.created",
		"response": map[string]any{
			"id": respID, "object": "response", "created_at": createdAt, "status": "in_progress", "model": model, "output": []any{},
		},
	})
	writeRespEvent("response.output_item.added", map[string]any{
		"type": "response.output_item.added", "output_index": 0,
		"item": map[string]any{"id": msgID, "type": "message", "role": "assistant", "status": "in_progress", "content": []any{}},
	})
	writeRespEvent("response.content_part.added", map[string]any{
		"type": "response.content_part.added", "item_id": msgID, "output_index": 0, "content_index": 0,
		"part": map[string]any{"type": "output_text", "text": ""},
	})
	writeRespEvent("response.output_text.delta", map[string]any{
		"type": "response.output_text.delta", "item_id": msgID, "output_index": 0, "content_index": 0, "delta": text,
	})
	obj := buildOpenAIResponseObj(respID, msgID, model, text, createdAt, backend.Usage{}, nil)
	writeRespEvent("response.output_text.done", map[string]any{
		"type": "response.output_text.done", "item_id": msgID, "output_index": 0, "content_index": 0, "text": text,
	})
	writeRespEvent("response.content_part.done", map[string]any{
		"type": "response.content_part.done", "item_id": msgID, "output_index": 0, "content_index": 0,
		"part": map[string]any{"type": "output_text", "text": text},
	})
	writeRespEvent("response.output_item.done", map[string]any{
		"type": "response.output_item.done", "output_index": 0,
		"item": obj["output"].([]map[string]any)[0],
	})
	writeRespEvent("response.completed", map[string]any{"type": "response.completed", "response": obj})
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	flusher.Flush()
	s.logRequest(r, req.Model, "", http.StatusOK, start, nil)
}

// handleImageChatAnthropic answers an Anthropic Messages request to an image
// model.
func (s *Server) handleImageChatAnthropic(w http.ResponseWriter, r *http.Request, plan *router.Plan, project string, principal *authPrincipal, req backend.ChatRequest, start time.Time) {
	text, err := s.runImageChat(r.Context(), plan, project, principal, req)
	if err != nil {
		status := httpStatusFromError(err)
		s.logRequest(r, req.Model, "", status, start, err)
		writeAnthropicError(w, status, "invalid_request_error", err.Error())
		return
	}
	model := req.Model
	if model == "" {
		model = plan.RequestedModel
	}
	msgID := fmt.Sprintf("msg_%d", time.Now().UnixNano())

	if !req.Stream {
		writeJSON(w, http.StatusOK, map[string]any{
			"id": msgID, "type": "message", "role": "assistant", "model": model,
			"stop_reason": "end_turn", "stop_sequence": nil,
			"content": []map[string]any{{"type": "text", "text": text}},
			"usage":   map[string]any{"input_tokens": 0, "output_tokens": 0},
		})
		s.logRequest(r, req.Model, "", http.StatusOK, start, nil)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeAnthropicError(w, http.StatusInternalServerError, "api_error", "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	writeAnthropicEvent(w, "message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id": msgID, "type": "message", "role": "assistant", "model": model,
			"content": []any{}, "usage": map[string]any{"input_tokens": 0, "output_tokens": 0},
		},
	})
	writeAnthropicEvent(w, "content_block_start", map[string]any{
		"type": "content_block_start", "index": 0,
		"content_block": map[string]any{"type": "text", "text": ""},
	})
	writeAnthropicEvent(w, "content_block_delta", map[string]any{
		"type": "content_block_delta", "index": 0,
		"delta": map[string]any{"type": "text_delta", "text": text},
	})
	writeAnthropicEvent(w, "content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	writeAnthropicEvent(w, "message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": 0},
	})
	writeAnthropicEvent(w, "message_stop", map[string]any{"type": "message_stop"})
	flusher.Flush()
	s.logRequest(r, req.Model, "", http.StatusOK, start, nil)
}

// maxImageBytes caps a generated image downloaded from a link.
const maxImageBytes = 32 << 20

// imageLinkClient fetches images the image backend returned as links. The
// backend is trusted to name them.
var imageLinkClient = &http.Client{Timeout: 2 * time.Minute}

// imageDataURLs turns an image response body into data URLs. It reads the
// OpenAI JSON shape (b64_json or url) and a raw image body.
func imageDataURLs(ctx context.Context, body []byte) ([]string, error) {
	var parsed struct {
		Data []struct {
			B64JSON string `json:"b64_json"`
			URL     string `json:"url"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &parsed) == nil && len(parsed.Data) > 0 {
		var urls []string
		for _, item := range parsed.Data {
			data, mime, err := imageItemBytes(ctx, item.B64JSON, item.URL)
			if err != nil {
				return nil, err
			}
			if len(data) == 0 {
				continue
			}
			urls = append(urls, dataURL(data, mime))
		}
		if len(urls) == 0 {
			return nil, errors.New("the image model answered without an image")
		}
		return urls, nil
	}
	if !strings.HasPrefix(http.DetectContentType(body), "image/") {
		return nil, errors.New("the image model answered with something that is not an image")
	}
	return []string{dataURL(body, http.DetectContentType(body))}, nil
}

// imageItemBytes decodes one image from a b64_json or url field.
func imageItemBytes(ctx context.Context, b64, u string) ([]byte, string, error) {
	if b64 != "" {
		data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
		if err != nil {
			return nil, "", errors.New("the image model answered with an unreadable image")
		}
		return data, http.DetectContentType(data), nil
	}
	if u != "" {
		data, err := fetchImageURL(ctx, u)
		if err != nil {
			return nil, "", err
		}
		return data, http.DetectContentType(data), nil
	}
	return nil, "", nil
}

func dataURL(data []byte, mime string) string {
	if !strings.HasPrefix(mime, "image/") {
		mime = "image/png"
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

// fetchImageURL downloads an image the backend returned as a link, or reads a
// data: URL inline.
func fetchImageURL(ctx context.Context, address string) ([]byte, error) {
	if strings.HasPrefix(address, "data:") {
		_, b64, ok := backend.ParseDataURL(address)
		if !ok {
			return nil, errors.New("the image model answered with an unreadable image link")
		}
		return base64.StdEncoding.DecodeString(b64)
	}
	if !strings.HasPrefix(address, "http://") && !strings.HasPrefix(address, "https://") {
		return nil, errors.New("the image model answered with an unreadable image link")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	resp, err := imageLinkClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch the generated image: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxImageBytes {
		return nil, errors.New("the generated image is larger than the limit")
	}
	return data, nil
}
