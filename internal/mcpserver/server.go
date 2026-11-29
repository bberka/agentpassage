// Package mcpserver implements the built-in `apx mcp` stdio MCP server.
package mcpserver

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/gateway"
)

const (
	defaultProtocolVersion = "2024-11-05"
	toolGenerateImage      = "generate_image"
)

// Server serves the built-in apx MCP tools over stdio (JSON-RPC 2.0, newline-delimited).
type Server struct {
	gw        *gateway.Server
	outputDir string
	writeMu   sync.Mutex
}

// New creates a new MCP server backed by gw. Generated images are saved under
// filepath.Join(gw.DataDir(), "images").
func New(gw *gateway.Server) *Server {
	return &Server{
		gw:        gw,
		outputDir: filepath.Join(gw.DataDir(), "images"),
	}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolCallResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError"`
}

// Serve reads newline-delimited JSON-RPC 2.0 messages from r and writes responses to w
// until EOF or ctx cancellation.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	br := bufio.NewReader(r)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(string(line))
			if trimmed != "" {
				s.handleLine(ctx, []byte(trimmed), w)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func (s *Server) handleLine(ctx context.Context, line []byte, w io.Writer) {
	var req rpcRequest
	if err := json.Unmarshal(line, &req); err != nil {
		s.writeResponse(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &rpcError{Code: -32700, Message: "Invalid JSON."},
		})
		return
	}

	isNotification := len(req.ID) == 0 || string(req.ID) == "null"

	switch req.Method {
	case "initialize":
		proto := defaultProtocolVersion
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if json.Unmarshal(req.Params, &params) == nil {
			switch params.ProtocolVersion {
			case "2024-11-05", "2025-03-26", "2025-06-18":
				proto = params.ProtocolVersion
			}
		}
		s.writeResponse(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": proto,
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "apx",
					"version": gateway.Version,
				},
			},
		})

	case "notifications/initialized", "notifications/cancelled":
		// Notifications receive no response.
		return

	case "ping":
		if !isNotification {
			s.writeResponse(w, rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result:  map[string]any{},
			})
		}

	case "tools/list":
		s.writeResponse(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": []map[string]any{s.generateImageToolDef()},
			},
		})

	case "tools/call":
		res, rpcErr := s.handleToolCall(ctx, req.Params)
		if rpcErr != nil {
			s.writeResponse(w, rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   rpcErr,
			})
			return
		}
		s.writeResponse(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		})

	default:
		if !isNotification {
			s.writeResponse(w, rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32601, Message: fmt.Sprintf("Method %q is not supported.", req.Method)},
			})
		}
	}
}

func (s *Server) writeResponse(w io.Writer, resp rpcResponse) {
	data, err := json.Marshal(resp)
	if err != nil {
		return
	}
	data = append(data, '\n')
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, _ = w.Write(data)
}

func (s *Server) availableImageModels() []string {
	entries := s.gw.Router().ListImageModels(false)
	ids := make([]string, 0, len(entries))
	for _, e := range entries {
		ids = append(ids, e.ID)
	}
	return ids
}

func (s *Server) generateImageToolDef() map[string]any {
	models := s.availableImageModels()
	desc := "Generate an image and save it to a file, returning the file path."
	if len(models) == 0 {
		desc += " No image models are configured."
	} else {
		shown := models
		suffix := ""
		if len(shown) > 12 {
			suffix = fmt.Sprintf(" (+%d more)", len(shown)-12)
			shown = shown[:12]
		}
		desc += " Available image models: " + strings.Join(shown, ", ") + suffix + "."
	}

	return map[string]any{
		"name":        toolGenerateImage,
		"description": desc,
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"prompt": map[string]any{
					"type":        "string",
					"description": "Text description of the image to generate.",
				},
				"model": map[string]any{
					"type":        "string",
					"description": "Image model ID to use.",
				},
				"size": map[string]any{
					"type":        "string",
					"description": "Image dimensions, for example 1024x1024.",
				},
				"negative_prompt": map[string]any{
					"type":        "string",
					"description": "Elements to avoid in the generated image.",
				},
				"seed": map[string]any{
					"type":        "integer",
					"description": "Random seed for reproducible output.",
				},
				"n": map[string]any{
					"type":        "integer",
					"description": "Number of images to generate.",
				},
			},
			"required": []string{"prompt", "model"},
		},
	}
}

func (s *Server) handleToolCall(ctx context.Context, rawParams json.RawMessage) (*toolCallResult, *rpcError) {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(rawParams, &params); err != nil {
		return nil, &rpcError{Code: -32602, Message: "Invalid tool call parameters."}
	}
	if params.Name != toolGenerateImage {
		return nil, &rpcError{Code: -32602, Message: fmt.Sprintf("Unknown tool %q.", params.Name)}
	}

	var args gateway.ImageRequest
	if len(params.Arguments) > 0 {
		if err := json.Unmarshal(params.Arguments, &args); err != nil {
			return toolError("Invalid arguments for generate_image."), nil
		}
	}
	args.Prompt = strings.TrimSpace(args.Prompt)
	args.Model = strings.TrimSpace(args.Model)
	if args.Prompt == "" {
		return toolError("Prompt is required."), nil
	}
	if args.Model == "" {
		return toolError("Model is required."), nil
	}

	respBody, err := s.gw.GenerateImage(ctx, args)
	if err != nil {
		return toolError(s.plainImageError(args.Model, err)), nil
	}

	paths, err := s.saveImages(ctx, respBody)
	if err != nil {
		return toolError(err.Error()), nil
	}
	return &toolCallResult{
		Content: []toolContent{{Type: "text", Text: strings.Join(paths, "\n")}},
		IsError: false,
	}, nil
}

func (s *Server) plainImageError(model string, err error) string {
	avail := s.availableImageModels()
	availHint := "No image models are configured."
	if len(avail) > 0 {
		availHint = "Available image models: " + strings.Join(avail, ", ") + "."
	}
	switch {
	case errors.Is(err, gateway.ErrUnknownImageModel):
		return fmt.Sprintf("Unknown model %q. %s", model, availHint)
	case errors.Is(err, gateway.ErrNotImageModel):
		return fmt.Sprintf("Model %q is not an image model. %s", model, availHint)
	}
	if be, ok := backend.AsBackendError(err); ok && be.Plain {
		return be.Message
	}
	return fmt.Sprintf("Image generation failed: %v.", err)
}

func (s *Server) saveImages(ctx context.Context, respBody []byte) ([]string, error) {
	var parsed struct {
		Data []struct {
			B64JSON string `json:"b64_json"`
			URL     string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("Image backend returned an invalid response.")
	}
	if len(parsed.Data) == 0 {
		return nil, fmt.Errorf("Image backend returned no images.")
	}
	if err := os.MkdirAll(s.outputDir, 0o700); err != nil {
		return nil, fmt.Errorf("Could not create image directory: %v.", err)
	}

	paths := make([]string, 0, len(parsed.Data))
	for _, item := range parsed.Data {
		var imgBytes []byte
		var err error
		switch {
		case strings.TrimSpace(item.B64JSON) != "":
			imgBytes, err = base64.StdEncoding.DecodeString(strings.TrimSpace(item.B64JSON))
			if err != nil {
				return nil, fmt.Errorf("Image backend returned invalid base64 image data.")
			}
		case strings.TrimSpace(item.URL) != "":
			imgBytes, err = downloadImage(ctx, strings.TrimSpace(item.URL))
			if err != nil {
				return nil, fmt.Errorf("Could not download generated image: %v.", err)
			}
		default:
			return nil, fmt.Errorf("Image backend returned an empty image entry.")
		}

		p, err := writeUniqueImage(s.outputDir, imgBytes)
		if err != nil {
			return nil, fmt.Errorf("Could not save generated image: %v.", err)
		}
		paths = append(paths, p)
	}
	return paths, nil
}

func downloadImage(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 32<<20))
}

func imageExtension(data []byte) string {
	switch http.DetectContentType(data) {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	default:
		return ".png"
	}
}

func writeUniqueImage(dir string, data []byte) (string, error) {
	ext := imageExtension(data)
	stamp := time.Now().UTC().Format("20060102-150405")
	for range 16 {
		var rnd [6]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return "", err
		}
		name := fmt.Sprintf("img-%s-%s%s", stamp, hex.EncodeToString(rnd[:]), ext)
		full := filepath.Join(dir, name)
		f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, writeErr := f.Write(data)
		closeErr := f.Close()
		if writeErr != nil {
			_ = os.Remove(full)
			return "", writeErr
		}
		if closeErr != nil {
			_ = os.Remove(full)
			return "", closeErr
		}
		return full, nil
	}
	return "", fmt.Errorf("could not allocate a unique file name")
}

func toolError(msg string) *toolCallResult {
	return &toolCallResult{
		Content: []toolContent{{Type: "text", Text: msg}},
		IsError: true,
	}
}
