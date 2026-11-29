// Package mcpserver is `apx mcp`: an MCP server over stdio with one tool,
// generate_image.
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
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/gateway"
)

const toolName = "generate_image"

// protocolVersions are the MCP revisions this server answers, oldest first.
// The tool calls it serves have the same shape in all of them.
var protocolVersions = []string{"2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25"}

// fallbackVersion answers a client that asks for a revision not listed above.
const fallbackVersion = "2025-06-18"

const (
	maxLine      = 4 << 20 // one JSON-RPC message
	maxImages    = 10      // per call
	maxImageSize = 32 << 20
	maxListed    = 12 // model IDs in the tool description
)

// Server answers MCP requests with newline-delimited JSON-RPC 2.0.
type Server struct {
	gw      *gateway.Server
	dir     string
	writeMu sync.Mutex
}

// New returns a server that generates images through gw and saves them in the
// "images" folder of gw's data directory.
func New(gw *gateway.Server) *Server {
	return &Server{gw: gw, dir: filepath.Join(gw.DataDir(), "images")}
}

type request struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolResult struct {
	Content []content `json:"content"`
	IsError bool      `json:"isError"`
}

// Serve answers the requests on r until it ends or ctx is cancelled. Tool calls
// run beside the read loop, so a ping is answered while an image is made. When
// r ends, running calls finish first; when ctx is cancelled, they are stopped.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	lines := make(chan []byte)
	readErr := make(chan error, 1)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 64*1024), maxLine)
		for scanner.Scan() {
			if line := strings.TrimSpace(scanner.Text()); line != "" {
				select {
				case lines <- []byte(line):
				case <-ctx.Done():
					return
				}
			}
		}
		readErr <- scanner.Err()
	}()

	var calls sync.WaitGroup
	defer calls.Wait()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case line, ok := <-lines:
			if !ok {
				calls.Wait()
				return <-readErr
			}
			s.handle(ctx, line, w, &calls)
		}
	}
}

func (s *Server) handle(ctx context.Context, line []byte, w io.Writer, calls *sync.WaitGroup) {
	var req request
	if err := json.Unmarshal(line, &req); err != nil {
		s.write(w, response{ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "The message is not valid JSON."}})
		return
	}
	// A notification has no id and gets no answer.
	if len(req.ID) == 0 || string(req.ID) == "null" {
		return
	}
	reply := func(result any) { s.write(w, response{ID: req.ID, Result: result}) }
	fail := func(code int, message string) {
		s.write(w, response{ID: req.ID, Error: &rpcError{Code: code, Message: message}})
	}

	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &params)
		version := fallbackVersion
		if slices.Contains(protocolVersions, params.ProtocolVersion) {
			version = params.ProtocolVersion
		}
		reply(map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "apx", "version": gateway.Version},
		})
	case "ping":
		reply(map[string]any{})
	case "tools/list":
		reply(map[string]any{"tools": []any{s.tool()}})
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			fail(-32602, "The tool call parameters are not valid.")
			return
		}
		if params.Name != toolName {
			fail(-32602, fmt.Sprintf("Unknown tool: %s", params.Name))
			return
		}
		calls.Add(1)
		go func() {
			defer calls.Done()
			reply(s.generate(ctx, params.Arguments))
		}()
	default:
		fail(-32601, fmt.Sprintf("Method not found: %s", req.Method))
	}
}

func (s *Server) write(w io.Writer, resp response) {
	resp.JSONRPC = "2.0"
	data, err := json.Marshal(resp)
	if err != nil {
		return
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, _ = w.Write(append(data, '\n'))
}

// imageModels names the enabled image models, as a sentence for the tool
// description and the errors.
func (s *Server) imageModels() string {
	var ids []string
	for _, m := range s.gw.Router().ListImageModels(false) {
		ids = append(ids, m.ID)
	}
	if len(ids) == 0 {
		return "No image model is set up in apx."
	}
	more := ""
	if len(ids) > maxListed {
		more = fmt.Sprintf(" and %d more", len(ids)-maxListed)
		ids = ids[:maxListed]
	}
	return "Image models: " + strings.Join(ids, ", ") + more + "."
}

func (s *Server) tool() map[string]any {
	text := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	return map[string]any{
		"name":        toolName,
		"description": "Generate images from a text prompt. Saves each image to a file and returns its path. " + s.imageModels(),
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"prompt":          text("What the image shows."),
				"model":           text("One of the image models in this tool's description."),
				"size":            text("Width x height in pixels, for example 1024x1024."),
				"negative_prompt": text("What the image must not show."),
				"seed":            map[string]any{"type": "integer", "description": "The same seed and prompt give the same image."},
				"n":               map[string]any{"type": "integer", "minimum": 1, "maximum": maxImages, "description": "How many images. Default 1."},
			},
			"required": []string{"prompt", "model"},
		},
	}
}

func failed(message string) toolResult {
	return toolResult{Content: []content{{Type: "text", Text: message}}, IsError: true}
}

// generate runs one generate_image call. A failure is a tool result with
// isError set, so the model reads why and can try again.
func (s *Server) generate(ctx context.Context, arguments json.RawMessage) toolResult {
	var args gateway.ImageRequest
	if len(arguments) > 0 {
		if err := json.Unmarshal(arguments, &args); err != nil {
			return failed("The arguments are not valid: prompt, model, size and negative_prompt are text, seed and n are whole numbers.")
		}
	}
	args.Prompt = strings.TrimSpace(args.Prompt)
	args.Model = strings.TrimSpace(args.Model)
	switch {
	case args.Prompt == "":
		return failed("A prompt is required.")
	case args.Model == "":
		return failed("A model is required. " + s.imageModels())
	case args.N < 0 || args.N > maxImages:
		return failed(fmt.Sprintf("n must be between 1 and %d.", maxImages))
	}

	body, err := s.gw.GenerateImage(ctx, args)
	if err != nil {
		return failed(s.explain(args.Model, err))
	}
	paths, problem := s.save(ctx, body)
	if problem != "" {
		return failed(problem)
	}
	return toolResult{Content: []content{{Type: "text", Text: strings.Join(paths, "\n")}}}
}

// explain turns a generation error into a plain sentence.
func (s *Server) explain(model string, err error) string {
	switch {
	case errors.Is(err, gateway.ErrUnknownImageModel):
		return fmt.Sprintf("Unknown model %q. %s", model, s.imageModels())
	case errors.Is(err, gateway.ErrNotImageModel):
		return fmt.Sprintf("%s is not an image model. %s", model, s.imageModels())
	}
	if be, ok := backend.AsBackendError(err); ok && be.Plain {
		return be.Message
	}
	return "The image was not generated: " + strings.TrimRight(err.Error(), ". \n") + "."
}

// save writes every image of an OpenAI-style images response to its own file
// and returns the paths, or a sentence saying what went wrong.
func (s *Server) save(ctx context.Context, body []byte) (paths []string, problem string) {
	var parsed struct {
		Data []struct {
			B64JSON string `json:"b64_json"`
			URL     string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || len(parsed.Data) == 0 {
		return nil, "The image backend answered without an image."
	}
	if len(parsed.Data) > maxImages {
		parsed.Data = parsed.Data[:maxImages]
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, fmt.Sprintf("Can't create the image folder %s.", s.dir)
	}
	for _, item := range parsed.Data {
		var data []byte
		var err error
		switch {
		case item.B64JSON != "":
			data, err = base64.StdEncoding.DecodeString(strings.TrimSpace(item.B64JSON))
		case item.URL != "":
			data, err = download(ctx, item.URL)
		}
		if err != nil || len(data) == 0 {
			return nil, "The image backend answered with an image that can't be read."
		}
		path, err := writeImage(s.dir, data)
		if err != nil {
			return nil, fmt.Sprintf("Can't save the image in %s.", s.dir)
		}
		paths = append(paths, path)
	}
	return paths, ""
}

// download fetches an image the backend returned as a link.
func download(ctx context.Context, address string) ([]byte, error) {
	if !strings.HasPrefix(address, "http://") && !strings.HasPrefix(address, "https://") {
		return nil, errors.New("not an http address")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxImageSize))
}

// writeImage saves data under a new name made of the time and random bytes.
// No part of the name comes from the request, and an existing file is never
// overwritten. Only the user can read the file.
func writeImage(dir string, data []byte) (string, error) {
	ext := ".png"
	switch http.DetectContentType(data) {
	case "image/jpeg":
		ext = ".jpg"
	case "image/webp":
		ext = ".webp"
	case "image/gif":
		ext = ".gif"
	}
	stamp := time.Now().Format("20060102-150405")
	for range 8 {
		var random [6]byte
		if _, err := rand.Read(random[:]); err != nil {
			return "", err
		}
		path := filepath.Join(dir, "image-"+stamp+"-"+hex.EncodeToString(random[:])+ext)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = f.Write(data)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(path)
			return "", err
		}
		return path, nil
	}
	return "", errors.New("no free file name")
}
