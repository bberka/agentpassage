// Package mcpserver is `apx mcp`: an MCP server over stdio and HTTP with one
// tool, generate_image.
package mcpserver

import (
	"bufio"
	"bytes"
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
	gw  *gateway.Server
	dir string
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

// conn is one Serve call: its output and the tool calls it is running.
type conn struct {
	srv *Server
	ctx context.Context

	// One goroutine writes. A writer hands it a message on out and waits for
	// written, and gives up on either when ctx ends, so a client that has
	// stopped reading can't keep the server from stopping.
	out     chan []byte
	written chan struct{}

	calls   sync.WaitGroup
	mu      sync.Mutex
	running map[string]context.CancelFunc // tools/call in progress, by request id
}

type inputLine struct {
	text    []byte
	tooLong bool
}

// Serve answers the requests on r until it ends or ctx is cancelled. Tool calls
// run beside the read loop, so a ping is answered while an image is made.
// Either way of ending stops the calls still running: nobody is left to read
// their answer, and the files of an unfinished call are removed.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	c := &conn{srv: s, ctx: ctx, out: make(chan []byte), written: make(chan struct{}), running: make(map[string]context.CancelFunc)}
	// Stop the calls first, then wait for them to clean up.
	defer c.calls.Wait()
	defer cancel()
	go c.writeLoop(w)

	lines := make(chan inputLine)
	var readErr error // set before lines is closed, read after
	go func() {
		defer close(lines)
		br := bufio.NewReaderSize(r, 64*1024)
		for {
			line, err := readLine(br)
			if line.tooLong || len(line.text) > 0 {
				select {
				case lines <- line:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					readErr = err
				}
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case line, ok := <-lines:
			if !ok {
				if err := ctx.Err(); err != nil {
					return err
				}
				return readErr
			}
			c.handle(line)
		}
	}
}

// readLine reads one line without its surrounding space. A line over maxLine
// is read to its end and dropped, so the next line starts clean.
func readLine(br *bufio.Reader) (inputLine, error) {
	var line inputLine
	for {
		chunk, err := br.ReadSlice('\n')
		if !line.tooLong {
			line.text = append(line.text, chunk...)
			if len(line.text) > maxLine {
				line = inputLine{tooLong: true}
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		line.text = bytes.TrimSpace(line.text)
		return line, err
	}
}

func (c *conn) writeLoop(w io.Writer) {
	for {
		select {
		case data := <-c.out:
			_, _ = w.Write(data)
			select {
			case c.written <- struct{}{}:
			case <-c.ctx.Done():
				return
			}
		case <-c.ctx.Done():
			return
		}
	}
}

func (c *conn) write(resp response) {
	resp.JSONRPC = "2.0"
	data, err := json.Marshal(resp)
	if err != nil {
		return
	}
	select {
	case c.out <- append(data, '\n'):
	case <-c.ctx.Done():
		return
	}
	select {
	case <-c.written:
	case <-c.ctx.Done():
	}
}

func (c *conn) handle(line inputLine) {
	null := json.RawMessage("null")
	if line.tooLong {
		c.write(response{ID: null, Error: &rpcError{Code: -32600, Message: fmt.Sprintf("The message is longer than %d MB and was skipped.", maxLine>>20)}})
		return
	}
	var req request
	if err := json.Unmarshal(line.text, &req); err != nil {
		c.write(response{ID: null, Error: &rpcError{Code: -32700, Message: "The message is not valid JSON."}})
		return
	}
	// A notification has no id and gets no answer.
	if len(req.ID) == 0 {
		if req.Method == "notifications/cancelled" {
			var params struct {
				RequestID json.RawMessage `json:"requestId"`
			}
			if json.Unmarshal(req.Params, &params) == nil {
				c.mu.Lock()
				stop := c.running[string(params.RequestID)]
				c.mu.Unlock()
				if stop != nil {
					stop()
				}
			}
		}
		return
	}
	reply := func(result any) { c.write(response{ID: req.ID, Result: result}) }
	fail := func(code int, message string) {
		c.write(response{ID: req.ID, Error: &rpcError{Code: code, Message: message}})
	}

	switch req.Method {
	case "initialize":
		reply(c.srv.initializeResult(req.Params))
	case "ping":
		reply(map[string]any{})
	case "tools/list":
		reply(map[string]any{"tools": []any{c.srv.tool()}})
	case "tools/call":
		args, code, msg := parseToolCall(req.Params)
		if code != 0 {
			fail(code, msg)
			return
		}
		callCtx, stop := context.WithCancel(c.ctx)
		id := string(req.ID)
		c.mu.Lock()
		c.running[id] = stop
		c.mu.Unlock()
		c.calls.Add(1)
		go func() {
			defer c.calls.Done()
			result := c.srv.generate(callCtx, args)
			c.mu.Lock()
			delete(c.running, id)
			c.mu.Unlock()
			// A cancelled call gets no answer, as MCP asks.
			cancelled := callCtx.Err() != nil
			stop()
			if !cancelled {
				reply(result)
			}
		}()
	default:
		fail(-32601, fmt.Sprintf("Method not found: %s", req.Method))
	}
}

func (s *Server) initializeResult(raw json.RawMessage) map[string]any {
	var params struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(raw, &params)
	version := fallbackVersion
	if slices.Contains(protocolVersions, params.ProtocolVersion) {
		version = params.ProtocolVersion
	}
	return map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      map[string]any{"name": "apx", "version": gateway.Version},
	}
}

func parseToolCall(raw json.RawMessage) (json.RawMessage, int, string) {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, -32602, "The tool call parameters are not valid."
	}
	if params.Name != toolName {
		return nil, -32602, fmt.Sprintf("Unknown tool: %s", params.Name)
	}
	return params.Arguments, 0, ""
}

// ServeHTTP answers MCP Streamable HTTP requests (JSON-RPC 2.0 over POST) so
// agents can call apx's built-in MCP server without spawning a child process.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodDelete:
		w.WriteHeader(http.StatusOK)
		return
	case http.MethodPost:
	default:
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	writeResp := func(status int, resp response) {
		resp.JSONRPC = "2.0"
		data, err := json.Marshal(resp)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(data)
	}

	null := json.RawMessage("null")
	body, err := io.ReadAll(io.LimitReader(r.Body, maxLine+1))
	if err != nil {
		writeResp(http.StatusBadRequest, response{ID: null, Error: &rpcError{Code: -32700, Message: "The message could not be read."}})
		return
	}
	if len(body) > maxLine {
		writeResp(http.StatusRequestEntityTooLarge, response{ID: null, Error: &rpcError{Code: -32600, Message: fmt.Sprintf("The message is longer than %d MB and was skipped.", maxLine>>20)}})
		return
	}
	var req request
	if err := json.Unmarshal(bytes.TrimSpace(body), &req); err != nil {
		writeResp(http.StatusBadRequest, response{ID: null, Error: &rpcError{Code: -32700, Message: "The message is not valid JSON."}})
		return
	}
	// Notifications have no id and expect 202 Accepted with an empty body.
	if len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	switch req.Method {
	case "initialize":
		writeResp(http.StatusOK, response{ID: req.ID, Result: s.initializeResult(req.Params)})
	case "ping":
		writeResp(http.StatusOK, response{ID: req.ID, Result: map[string]any{}})
	case "tools/list":
		writeResp(http.StatusOK, response{ID: req.ID, Result: map[string]any{"tools": []any{s.tool()}}})
	case "tools/call":
		args, code, msg := parseToolCall(req.Params)
		if code != 0 {
			writeResp(http.StatusOK, response{ID: req.ID, Error: &rpcError{Code: code, Message: msg}})
			return
		}
		result := s.generate(r.Context(), args)
		if r.Context().Err() != nil {
			return
		}
		writeResp(http.StatusOK, response{ID: req.ID, Result: result})
	default:
		writeResp(http.StatusOK, response{ID: req.ID, Error: &rpcError{Code: -32601, Message: fmt.Sprintf("Method not found: %s", req.Method)}})
	}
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
	// n is read apart from the rest to tell a missing n from n: 0.
	var args struct {
		gateway.ImageRequest
		N *int `json:"n"`
	}
	if len(arguments) > 0 {
		if err := json.Unmarshal(arguments, &args); err != nil {
			return failed("The arguments are not valid: prompt, model, size and negative_prompt are text, seed and n are whole numbers.")
		}
	}
	req := args.ImageRequest
	req.Prompt = strings.TrimSpace(req.Prompt)
	req.Model = strings.TrimSpace(req.Model)
	req.N = 1
	if args.N != nil {
		req.N = *args.N
	}
	switch {
	case req.Prompt == "":
		return failed("A prompt is required.")
	case req.Model == "":
		return failed("A model is required. " + s.imageModels())
	case req.N < 1 || req.N > maxImages:
		return failed(fmt.Sprintf("n must be between 1 and %d.", maxImages))
	}

	body, err := s.gw.GenerateImage(ctx, req)
	if err != nil {
		return failed(s.explain(req.Model, err))
	}
	paths, problem := s.save(ctx, body)
	if problem != "" {
		return failed(problem)
	}
	if ctx.Err() != nil {
		// Stopped while saving: nobody will be told the paths.
		for _, path := range paths {
			_ = os.Remove(path)
		}
		return failed("The call was cancelled.")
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

const (
	unreadable = "The image backend answered with an image that can't be read."
	notAnImage = "The image backend answered with something that is not a PNG, JPEG, WebP, GIF or BMP image."
)

var errTooLarge = errors.New("image over the size limit")

// imageExt is the file extension for image data, or "" when the data is not
// one of the image formats this server saves.
func imageExt(data []byte) string {
	switch http.DetectContentType(data) {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "image/bmp":
		return ".bmp"
	}
	return ""
}

// save writes every image of an OpenAI-style images response to its own file
// and returns the paths, or a sentence saying what went wrong. When one image
// fails, the files already written for this response are removed.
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
	defer func() {
		if problem != "" {
			for _, path := range paths {
				_ = os.Remove(path)
			}
			paths = nil
		}
	}()
	for _, item := range parsed.Data {
		var data []byte
		var err error
		switch {
		case item.B64JSON != "":
			data, err = base64.StdEncoding.DecodeString(strings.TrimSpace(item.B64JSON))
		case item.URL != "":
			data, err = download(ctx, item.URL)
		}
		switch {
		case errors.Is(err, errTooLarge):
			return paths, fmt.Sprintf("The image backend answered with an image larger than %d MB.", maxImageSize>>20)
		case err != nil || len(data) == 0:
			return paths, unreadable
		}
		ext := imageExt(data)
		if ext == "" {
			return paths, notAnImage
		}
		path, err := writeImage(s.dir, ext, data)
		if err != nil {
			return paths, fmt.Sprintf("Can't save the image in %s.", s.dir)
		}
		paths = append(paths, path)
	}
	return paths, ""
}

// imageClient fetches linked images. It follows a redirect only within the
// host the backend named.
var imageClient = &http.Client{
	Timeout: 2 * time.Minute,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || req.URL.Host != via[0].URL.Host {
			return errors.New("redirect to another host")
		}
		return nil
	},
}

// download fetches an image the backend returned as a link. The link comes
// from the configured image backend, which is trusted to name it.
func download(ctx context.Context, address string) ([]byte, error) {
	if !strings.HasPrefix(address, "http://") && !strings.HasPrefix(address, "https://") {
		return nil, errors.New("not an http address")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	resp, err := imageClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	// One byte past the limit tells an image of exactly the limit from a larger one.
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxImageSize {
		return nil, errTooLarge
	}
	return data, nil
}

// writeImage saves data under a new name made of the time and random bytes.
// No part of the name comes from the request, and an existing file is never
// overwritten. Only the user can read the file.
func writeImage(dir, ext string, data []byte) (string, error) {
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
