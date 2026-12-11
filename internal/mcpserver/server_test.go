package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
	"github.com/bberka/agentpassage/internal/testaddr"
)

// Minimal valid 1x1 PNG bytes.
var tinyPNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
	0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
	0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
	0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
	0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
	0x42, 0x60, 0x82,
}

// fakeBackend is an image backend that records what it is asked.
type fakeBackend struct {
	*httptest.Server
	mu       sync.Mutex
	payloads []map[string]any
	// answer builds the "data" items of a response; nil returns one PNG as b64_json.
	answer func(payload map[string]any) []map[string]any
	// hold keeps a request open until its client gives up, then signals aborted.
	hold    func(payload map[string]any) bool
	aborted chan struct{}
	stop    chan struct{}
	// files are extra GET paths: the body to serve, or a redirect target.
	files     map[string][]byte
	redirects map[string]string
}

func (f *fakeBackend) calls() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.payloads...)
}

func newFakeBackend(t *testing.T) *fakeBackend {
	t.Helper()
	f := &fakeBackend{aborted: make(chan struct{}, 4), stop: make(chan struct{}), files: map[string][]byte{}, redirects: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/images/generations", func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("backend got a body that is not JSON: %v", err)
		}
		f.mu.Lock()
		f.payloads = append(f.payloads, payload)
		answer, hold := f.answer, f.hold
		f.mu.Unlock()
		if hold != nil && hold(payload) {
			select {
			case <-r.Context().Done():
				f.aborted <- struct{}{}
			case <-f.stop:
			}
			return
		}
		data := []map[string]any{{"b64_json": base64.StdEncoding.EncodeToString(tinyPNG)}}
		if answer != nil {
			data = answer(payload)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"created": 1, "data": data})
	})
	mux.HandleFunc("/files/cat.png", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(tinyPNG) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if body, ok := f.files[r.URL.Path]; ok {
			_, _ = w.Write(body)
			return
		}
		if target, ok := f.redirects[r.URL.Path]; ok {
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		t.Errorf("backend got an unexpected request to %s", r.URL.Path)
		http.NotFound(w, r)
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(func() {
		close(f.stop)
		f.Close()
	})
	return f
}

// newServer returns an MCP server over a gateway in a temp data directory with
// one working image account, one whose server is down, and one chat account.
func newServer(t *testing.T) (srv *Server, backend *fakeBackend, dataDir, deadAddr string) {
	t.Helper()
	backend = newFakeBackend(t)
	deadAddr = testaddr.Free(t)

	dataDir = t.TempDir()
	account := func(id, name, backendID, baseURL, model string) config.AccountConfig {
		return config.AccountConfig{
			ID: id, Name: name, Kind: config.KindAPIKey, Backend: backendID, BaseURL: baseURL,
			AuthStyle: config.AuthNone, Enabled: true, MaxConcurrency: 32, Models: []string{model},
		}
	}
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		account("comfyui-local", "local", "comfyui", backend.URL+"/v1", "sdxl"),
		account("comfyui-dead", "dead", "comfyui", "http://"+deadAddr+"/v1", "offline-model"),
		account("openai-main", "main", "openai", backend.URL+"/v1", "gpt-4o"),
	}
	sec := secrets.NewFileOnly(dataDir)
	reg, _ := descriptors.LoadRegistry(dataDir)
	logs := logbuf.New(50, dataDir, sec.KnownSecrets)
	t.Cleanup(func() { _ = logs.Close() })
	return New(gateway.New(dataDir, cfg, sec, reg, logs)), backend, dataDir, deadAddr
}

// session is one running Serve with its input and output as pipes.
type session struct {
	t     *testing.T
	in    *io.PipeWriter
	lines chan map[string]any
	done  chan error
}

func open(t *testing.T, ctx context.Context, srv *Server) *session {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s := &session{t: t, in: inW, lines: make(chan map[string]any, 64), done: make(chan error, 1)}
	go func() {
		err := srv.Serve(ctx, inR, outW)
		_ = outW.Close()
		s.done <- err
	}()
	go func() {
		defer close(s.lines)
		scanner := bufio.NewScanner(outR)
		scanner.Buffer(make([]byte, 64*1024), 1<<20)
		for scanner.Scan() {
			var resp map[string]any
			if err := json.Unmarshal(scanner.Bytes(), &resp); err != nil {
				t.Errorf("response %q is not JSON: %v", scanner.Text(), err)
				continue
			}
			if resp["jsonrpc"] != "2.0" {
				t.Errorf("response without jsonrpc 2.0: %s", scanner.Text())
			}
			s.lines <- resp
		}
	}()
	t.Cleanup(func() { _ = inW.Close() })
	return s
}

func (s *session) sendRaw(line []byte) {
	s.t.Helper()
	if _, err := s.in.Write(append(line, '\n')); err != nil {
		s.t.Fatalf("write to the server: %v", err)
	}
}

func (s *session) send(m map[string]any) {
	s.t.Helper()
	m["jsonrpc"] = "2.0"
	line, err := json.Marshal(m)
	if err != nil {
		s.t.Fatal(err)
	}
	s.sendRaw(line)
}

// next returns the next response.
func (s *session) next() map[string]any {
	s.t.Helper()
	select {
	case resp, ok := <-s.lines:
		if !ok {
			s.t.Fatal("the server stopped before it answered")
		}
		return resp
	case <-time.After(20 * time.Second):
		s.t.Fatal("no answer from the server")
	}
	return nil
}

// close ends the input, waits for Serve and returns what it returned along
// with any responses nobody read.
func (s *session) close() ([]map[string]any, error) {
	s.t.Helper()
	_ = s.in.Close()
	var err error
	select {
	case err = <-s.done:
	case <-time.After(10 * time.Second):
		s.t.Fatal("Serve kept running after its input was closed")
	}
	var extra []map[string]any
	for resp := range s.lines {
		extra = append(extra, resp)
	}
	return extra, err
}

// rpc sends the messages, reads one response for each that has an id, closes
// the input and returns the responses by id.
func rpc(t *testing.T, srv *Server, messages ...map[string]any) map[float64]map[string]any {
	t.Helper()
	s := open(t, context.Background(), srv)
	want := 0
	for _, m := range messages {
		if _, ok := m["id"]; ok {
			want++
		}
		s.send(m)
	}
	responses := make(map[float64]map[string]any)
	for range want {
		resp := s.next()
		id, _ := resp["id"].(float64)
		responses[id] = resp
	}
	if extra, err := s.close(); err != nil || len(extra) != 0 {
		t.Fatalf("Serve = %v with %d unexpected responses: %v", err, len(extra), extra)
	}
	return responses
}

func call(id int, arguments map[string]any) map[string]any {
	return map[string]any{"id": id, "method": "tools/call", "params": map[string]any{"name": "generate_image", "arguments": arguments}}
}

// toolText returns the text and isError of a tools/call response.
func toolText(t *testing.T, resp map[string]any) (string, bool) {
	t.Helper()
	result, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("no result in %v", resp)
	}
	items, _ := result["content"].([]any)
	if len(items) != 1 {
		t.Fatalf("content = %v, want one item", result["content"])
	}
	item := items[0].(map[string]any)
	if item["type"] != "text" {
		t.Errorf("content type = %v, want text", item["type"])
	}
	isError, isBool := result["isError"].(bool)
	if !isBool {
		t.Errorf("isError = %v, want a boolean", result["isError"])
	}
	text, _ := item["text"].(string)
	return text, isError
}

func imageFiles(t *testing.T, dataDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dataDir, "images"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestInitializeNegotiatesVersionAndNotificationsGetNoAnswer(t *testing.T) {
	srv, _, _, _ := newServer(t)
	resps := rpc(t, srv,
		map[string]any{"id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-03-26"}},
		map[string]any{"method": "notifications/initialized"},
		map[string]any{"id": 2, "method": "initialize", "params": map[string]any{"protocolVersion": "1999-01-01"}},
		map[string]any{"id": 3, "method": "ping"},
		map[string]any{"id": 4, "method": "resources/list"},
		map[string]any{"method": "tools/list"}, // no id: a notification
		map[string]any{"id": 5, "method": "tools/call", "params": map[string]any{"name": "delete_everything"}},
	)
	if len(resps) != 5 {
		t.Fatalf("got %d responses, want 5 (notifications get none): %v", len(resps), resps)
	}
	first := resps[1]["result"].(map[string]any)
	if first["protocolVersion"] != "2025-03-26" {
		t.Errorf("protocolVersion = %v, want the asked 2025-03-26", first["protocolVersion"])
	}
	if _, ok := first["capabilities"].(map[string]any)["tools"]; !ok {
		t.Errorf("capabilities = %v, want tools", first["capabilities"])
	}
	if info := first["serverInfo"].(map[string]any); info["name"] != "apx" || info["version"] == "" {
		t.Errorf("serverInfo = %v", info)
	}
	if v := resps[2]["result"].(map[string]any)["protocolVersion"]; v != fallbackVersion {
		t.Errorf("unknown version answered with %v, want %s", v, fallbackVersion)
	}
	if result, ok := resps[3]["result"].(map[string]any); !ok || len(result) != 0 {
		t.Errorf("ping result = %v, want {}", resps[3]["result"])
	}
	if code := resps[4]["error"].(map[string]any)["code"]; code != float64(-32601) {
		t.Errorf("unknown method code = %v, want -32601", code)
	}
	if code := resps[5]["error"].(map[string]any)["code"]; code != float64(-32602) {
		t.Errorf("unknown tool code = %v, want -32602", code)
	}
}

func TestToolsListHasOneToolNamingOnlyImageModels(t *testing.T) {
	srv, _, _, _ := newServer(t)
	resps := rpc(t, srv, map[string]any{"id": 1, "method": "tools/list"})
	tools := resps[1]["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("%d tools, want 1", len(tools))
	}
	tool := tools[0].(map[string]any)
	if tool["name"] != "generate_image" {
		t.Errorf("name = %v", tool["name"])
	}
	desc := tool["description"].(string)
	if !strings.Contains(desc, "comfyui/sdxl") || !strings.Contains(desc, "comfyui/offline-model") || strings.Contains(desc, "gpt-4o") {
		t.Errorf("description must name the image models and no chat model: %q", desc)
	}
	schema := tool["inputSchema"].(map[string]any)
	if schema["type"] != "object" {
		t.Errorf("inputSchema type = %v", schema["type"])
	}
	props := schema["properties"].(map[string]any)
	for _, name := range []string{"prompt", "model", "size", "negative_prompt", "seed", "n"} {
		if _, ok := props[name]; !ok {
			t.Errorf("inputSchema has no %q", name)
		}
	}
	if len(props) != 6 {
		t.Errorf("inputSchema has %d properties, want 6", len(props))
	}
	if required := schema["required"].([]any); len(required) != 2 || required[0] != "prompt" || required[1] != "model" {
		t.Errorf("required = %v, want [prompt model]", required)
	}
}

func TestGenerateImageSavesPrivateFilesAndReturnsTheirPaths(t *testing.T) {
	srv, backend, dataDir, _ := newServer(t)
	resps := rpc(t, srv,
		call(1, map[string]any{"prompt": "a mountain lake at dawn", "model": "comfyui/sdxl", "size": "512x768", "negative_prompt": "blurry", "seed": 42, "n": 1}),
		call(2, map[string]any{"prompt": "another lake", "model": "comfyui/sdxl"}),
	)
	var paths []string
	for id := 1; id <= 2; id++ {
		text, isError := toolText(t, resps[float64(id)])
		if isError {
			t.Fatalf("call %d failed: %s", id, text)
		}
		if strings.Contains(text, base64.StdEncoding.EncodeToString(tinyPNG)) {
			t.Fatalf("call %d returned image data, want a path", id)
		}
		if filepath.Dir(text) != filepath.Join(dataDir, "images") || filepath.Ext(text) != ".png" {
			t.Errorf("call %d path = %q, want a .png in %s", id, text, filepath.Join(dataDir, "images"))
		}
		saved, err := os.ReadFile(text)
		if err != nil || !bytes.Equal(saved, tinyPNG) {
			t.Errorf("call %d: file at %q does not hold the image (%v)", id, text, err)
		}
		info, err := os.Stat(text)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("file mode = %o, want 600", perm)
		}
		paths = append(paths, text)
	}
	if paths[0] == paths[1] {
		t.Errorf("both calls wrote %q", paths[0])
	}
	if info, err := os.Stat(filepath.Join(dataDir, "images")); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("images folder mode = %v (%v), want 700", info.Mode().Perm(), err)
	}

	calls := backend.calls()
	if len(calls) != 2 {
		t.Fatalf("backend got %d requests, want 2", len(calls))
	}
	var full map[string]any
	for _, c := range calls {
		if c["prompt"] == "a mountain lake at dawn" {
			full = c
		}
	}
	// The upstream model name, and every argument, as /v1/images/generations sends them.
	want := map[string]any{"model": "sdxl", "prompt": "a mountain lake at dawn", "size": "512x768", "negative_prompt": "blurry", "seed": float64(42), "n": float64(1)}
	for k, v := range want {
		if full[k] != v {
			t.Errorf("backend got %s = %v, want %v", k, full[k], v)
		}
	}
}

func TestGenerateImageDownloadsLinkedImagesAndSavesEachOne(t *testing.T) {
	srv, backend, dataDir, _ := newServer(t)
	backend.answer = func(map[string]any) []map[string]any {
		return []map[string]any{
			{"url": backend.URL + "/files/cat.png"},
			{"b64_json": base64.StdEncoding.EncodeToString(tinyPNG)},
		}
	}
	text, isError := toolText(t, rpc(t, srv, call(1, map[string]any{"prompt": "two cats", "model": "comfyui/sdxl", "n": 2}))[1])
	if isError {
		t.Fatalf("call failed: %s", text)
	}
	paths := strings.Split(text, "\n")
	if len(paths) != 2 || paths[0] == paths[1] {
		t.Fatalf("paths = %q, want two different files", paths)
	}
	for _, p := range paths {
		if saved, err := os.ReadFile(p); err != nil || !bytes.Equal(saved, tinyPNG) {
			t.Errorf("%s does not hold the image (%v)", p, err)
		}
	}
	if n := len(imageFiles(t, dataDir)); n != 2 {
		t.Errorf("%d files in the images folder, want 2", n)
	}
}

func TestGenerateImageErrorsArePlainSentencesAndWriteNothing(t *testing.T) {
	srv, backend, dataDir, deadAddr := newServer(t)
	backend.answer = func(payload map[string]any) []map[string]any {
		good := map[string]any{"b64_json": base64.StdEncoding.EncodeToString(tinyPNG)}
		switch payload["prompt"] {
		case "not a link":
			return []map[string]any{{"url": "file:///etc/hostname"}}
		case "second is bad":
			return []map[string]any{good, good, {"url": "file:///etc/hostname"}}
		case "error page":
			return []map[string]any{good, {"url": backend.URL + "/files/error.html"}}
		case "text as base64":
			return []map[string]any{{"b64_json": base64.StdEncoding.EncodeToString([]byte("workflow failed: out of memory"))}}
		case "too big":
			return []map[string]any{good, {"url": backend.URL + "/files/huge.png"}}
		case "other host":
			return []map[string]any{{"url": backend.URL + "/files/elsewhere.png"}}
		}
		return nil
	}
	backend.files["/files/error.html"] = []byte("<html><body>502 Bad Gateway</body></html>")
	backend.files["/files/huge.png"] = append(append([]byte(nil), tinyPNG...), make([]byte, maxImageSize)...)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(tinyPNG) }))
	t.Cleanup(other.Close)
	backend.redirects["/files/elsewhere.png"] = other.URL + "/cat.png"
	cases := []struct {
		name      string
		arguments map[string]any
		want      string
	}{
		{"unknown model", map[string]any{"prompt": "x", "model": "no-such-model"}, `Unknown model "no-such-model". Image models: comfyui/offline-model, comfyui/sdxl.`},
		{"chat model", map[string]any{"prompt": "x", "model": "openai/gpt-4o"}, `openai/gpt-4o is not an image model. Image models: comfyui/offline-model, comfyui/sdxl.`},
		{"backend down", map[string]any{"prompt": "x", "model": "comfyui/offline-model"}, "Can't reach comfyui/dead at " + deadAddr + ". Check that its server is running."},
		{"model is a path", map[string]any{"prompt": "x", "model": "../../../../tmp/evil"}, `Unknown model "../../../../tmp/evil".`},
		{"no prompt", map[string]any{"prompt": "  ", "model": "comfyui/sdxl"}, "A prompt is required."},
		{"no model", map[string]any{"prompt": "x"}, "A model is required. Image models:"},
		{"too many", map[string]any{"prompt": "x", "model": "comfyui/sdxl", "n": 11}, "n must be between 1 and 10."},
		{"none", map[string]any{"prompt": "x", "model": "comfyui/sdxl", "n": 0}, "n must be between 1 and 10."},
		{"second image is bad", map[string]any{"prompt": "second is bad", "model": "comfyui/sdxl"}, "The image backend answered with an image that can't be read."},
		{"error page as image", map[string]any{"prompt": "error page", "model": "comfyui/sdxl"}, "The image backend answered with something that is not a PNG, JPEG, WebP, GIF or BMP image."},
		{"text as base64", map[string]any{"prompt": "text as base64", "model": "comfyui/sdxl"}, "The image backend answered with something that is not a PNG, JPEG, WebP, GIF or BMP image."},
		{"image over the limit", map[string]any{"prompt": "too big", "model": "comfyui/sdxl"}, "The image backend answered with an image larger than 32 MB."},
		{"link that moves to another host", map[string]any{"prompt": "other host", "model": "comfyui/sdxl"}, "The image backend answered with an image that can't be read."},
		{"wrong type", map[string]any{"prompt": "x", "model": "comfyui/sdxl", "seed": "lucky"}, "The arguments are not valid"},
		{"no image in answer", map[string]any{"prompt": "x", "model": "comfyui/sdxl"}, "The image backend answered without an image."},
		{"link that is not http", map[string]any{"prompt": "not a link", "model": "comfyui/sdxl"}, "The image backend answered with an image that can't be read."},
	}
	var messages []map[string]any
	for i, c := range cases {
		messages = append(messages, call(i+1, c.arguments))
	}
	resps := rpc(t, srv, messages...)
	for i, c := range cases {
		text, isError := toolText(t, resps[float64(i+1)])
		if !isError {
			t.Errorf("%s: isError is false, text %q", c.name, text)
		}
		if !strings.HasPrefix(text, c.want) {
			t.Errorf("%s: text = %q, want it to start with %q", c.name, text, c.want)
		}
		if !strings.HasSuffix(text, ".") || strings.ContainsAny(text, "{}\n") {
			t.Errorf("%s: %q is not a plain sentence", c.name, text)
		}
	}
	if files := imageFiles(t, dataDir); len(files) != 0 {
		t.Errorf("failed calls wrote files: %v", files)
	}
	if _, err := os.Stat("/tmp/evil"); err == nil {
		t.Errorf("a model argument wrote outside the images folder")
	}
}

func TestGenerateImageAcceptsAnImageOfExactlyTheLimitAndASameHostRedirect(t *testing.T) {
	srv, backend, dataDir, _ := newServer(t)
	full := append(append([]byte(nil), tinyPNG...), make([]byte, maxImageSize-len(tinyPNG))...)
	backend.files["/files/full.png"] = full
	backend.redirects["/files/moved.png"] = "/files/cat.png"
	backend.answer = func(map[string]any) []map[string]any {
		return []map[string]any{{"url": backend.URL + "/files/full.png"}, {"url": backend.URL + "/files/moved.png"}}
	}
	text, isError := toolText(t, rpc(t, srv, call(1, map[string]any{"prompt": "big", "model": "comfyui/sdxl"}))[1])
	if isError {
		t.Fatalf("call failed: %s", text)
	}
	paths := strings.Split(text, "\n")
	if len(paths) != 2 || len(imageFiles(t, dataDir)) != 2 {
		t.Fatalf("paths = %q, want two files", paths)
	}
	if info, err := os.Stat(paths[0]); err != nil || info.Size() != int64(maxImageSize) {
		t.Errorf("first file: %v, want %d bytes", err, maxImageSize)
	}
	if saved, err := os.ReadFile(paths[1]); err != nil || !bytes.Equal(saved, tinyPNG) {
		t.Errorf("redirected image was not saved (%v)", err)
	}
}

func TestPingIsAnsweredWhileAnImageIsGenerated(t *testing.T) {
	srv, backend, _, _ := newServer(t)
	release := make(chan struct{})
	backend.answer = func(map[string]any) []map[string]any {
		<-release
		return []map[string]any{{"b64_json": base64.StdEncoding.EncodeToString(tinyPNG)}}
	}
	s := open(t, context.Background(), srv)
	s.send(call(1, map[string]any{"prompt": "slow", "model": "comfyui/sdxl"}))
	s.send(map[string]any{"id": 2, "method": "ping"})
	if resp := s.next(); resp["id"] != float64(2) {
		t.Fatalf("first answer = %v, want the ping while the image is still being made", resp)
	}
	close(release)
	resp := s.next()
	if resp["id"] != float64(1) {
		t.Fatalf("second answer = %v, want the image", resp)
	}
	if text, isError := toolText(t, resp); isError {
		t.Errorf("image call failed: %s", text)
	}
	if extra, err := s.close(); err != nil || len(extra) != 0 {
		t.Errorf("Serve after input closed = %v, extra %v", err, extra)
	}
}

func TestServeStopsWhenCancelledWithInputStillOpen(t *testing.T) {
	srv, _, _, _ := newServer(t)
	inR, inW := io.Pipe()
	defer inW.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, inR, io.Discard) }()
	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Errorf("Serve = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve kept waiting for input after it was cancelled")
	}
}

// The client has stopped reading answers and more input is waiting when the
// server is told to stop.
func TestServeStopsWhenCancelledWithALineInFlightAndABlockedWriter(t *testing.T) {
	for range 20 {
		srv, _, _, _ := newServer(t)
		inR, inW := io.Pipe()
		_, outW := io.Pipe() // nobody reads: the first answer blocks
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- srv.Serve(ctx, inR, outW) }()
		ping := []byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n")
		for range 2 {
			if _, err := inW.Write(ping); err != nil {
				t.Fatal(err)
			}
		}
		// Both lines are read: one is being answered, one waits its turn.
		cancel()
		select {
		case err := <-done:
			if err != context.Canceled {
				t.Errorf("Serve = %v, want context.Canceled", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Serve did not stop")
		}
		_ = inW.Close()
	}
}

func TestClosingInputStopsARunningCallAndWritesNothing(t *testing.T) {
	srv, backend, dataDir, _ := newServer(t)
	backend.hold = func(map[string]any) bool { return true }
	s := open(t, context.Background(), srv)
	s.send(call(1, map[string]any{"prompt": "slow", "model": "comfyui/sdxl"}))
	for deadline := time.Now().Add(5 * time.Second); len(backend.calls()) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the call never reached the backend")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if extra, err := s.close(); err != nil || len(extra) != 0 {
		t.Errorf("Serve = %v, extra %v; want a clean stop without an answer", err, extra)
	}
	select {
	case <-backend.aborted:
	case <-time.After(5 * time.Second):
		t.Error("the backend request was left running")
	}
	if files := imageFiles(t, dataDir); len(files) != 0 {
		t.Errorf("a stopped call wrote files: %v", files)
	}
}

func TestCancelledNotificationStopsOnlyThatCall(t *testing.T) {
	srv, backend, dataDir, _ := newServer(t)
	backend.hold = func(payload map[string]any) bool { return payload["prompt"] == "slow" }
	s := open(t, context.Background(), srv)
	s.send(call(1, map[string]any{"prompt": "slow", "model": "comfyui/sdxl"}))
	for deadline := time.Now().Add(5 * time.Second); len(backend.calls()) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the call never reached the backend")
		}
		time.Sleep(5 * time.Millisecond)
	}
	s.send(map[string]any{"method": "notifications/cancelled", "params": map[string]any{"requestId": 7, "reason": "not running"}})
	s.send(map[string]any{"method": "notifications/cancelled", "params": map[string]any{"requestId": 1, "reason": "user gave up"}})
	select {
	case <-backend.aborted:
	case <-time.After(5 * time.Second):
		t.Fatal("the cancelled call kept running")
	}
	s.send(call(2, map[string]any{"prompt": "quick", "model": "comfyui/sdxl"}))
	resp := s.next()
	if resp["id"] != float64(2) {
		t.Fatalf("answer = %v, want only the second call's", resp)
	}
	if text, isError := toolText(t, resp); isError {
		t.Errorf("the other call failed: %s", text)
	}
	if extra, err := s.close(); err != nil || len(extra) != 0 {
		t.Errorf("Serve = %v, extra %v; a cancelled call gets no answer", err, extra)
	}
	if n := len(imageFiles(t, dataDir)); n != 1 {
		t.Errorf("%d files, want 1", n)
	}
}

func TestALineOverTheLimitGetsAnErrorAndTheServerKeepsServing(t *testing.T) {
	srv, _, _, _ := newServer(t)
	s := open(t, context.Background(), srv)
	huge := []byte(`{"jsonrpc":"2.0","id":1,"method":"ping","params":{"pad":"` + strings.Repeat("x", maxLine) + `"}}`)
	s.sendRaw(huge)
	resp := s.next()
	rpcErr, _ := resp["error"].(map[string]any)
	if id, has := resp["id"]; !has || id != nil || rpcErr["code"] != float64(-32600) || rpcErr["message"] != "The message is longer than 4 MB and was skipped." {
		t.Fatalf("answer to an oversized line = %v", resp)
	}
	s.send(map[string]any{"id": 2, "method": "ping"})
	if resp := s.next(); resp["id"] != float64(2) || resp["result"] == nil {
		t.Fatalf("ping after an oversized line = %v", resp)
	}
	if extra, err := s.close(); err != nil || len(extra) != 0 {
		t.Errorf("Serve = %v, extra %v", err, extra)
	}
}

func TestARequestWithANullIDIsAnswered(t *testing.T) {
	srv, _, _, _ := newServer(t)
	s := open(t, context.Background(), srv)
	s.sendRaw([]byte(`{"jsonrpc":"2.0","id":null,"method":"ping"}`))
	resp := s.next()
	if id, has := resp["id"]; !has || id != nil || resp["result"] == nil {
		t.Fatalf("answer = %v, want a result with id null", resp)
	}
	if extra, err := s.close(); err != nil || len(extra) != 0 {
		t.Errorf("Serve = %v, extra %v", err, extra)
	}
}

func TestServeHTTPEndToEndViaGateway(t *testing.T) {
	srv, _, dataDir, _ := newServer(t)
	gw := srv.gw
	gw.SetMCPHandler(srv)

	ts := httptest.NewServer(gw.Handler())
	defer ts.Close()
	key := gw.Config().Server.LocalKey

	post := func(auth, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// Unauthenticated request is rejected.
	if resp := post("", `{"jsonrpc":"2.0","id":1,"method":"ping"}`); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	// Notification returns 202 Accepted with empty body.
	resp := post(key, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("notification status = %d, want 202", resp.StatusCode)
	}

	// GET returns 405 Method Not Allowed; DELETE returns 200 OK.
	getReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/mcp", nil)
	getReq.Header.Set("Authorization", "Bearer "+key)
	getResp, err := http.DefaultClient.Do(getReq)
	if err != nil {
		t.Fatal(err)
	}
	getResp.Body.Close()
	if getResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /mcp status = %d, want 405", getResp.StatusCode)
	}
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/mcp", nil)
	delReq.Header.Set("Authorization", "Bearer "+key)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /mcp status = %d, want 200", delResp.StatusCode)
	}

	// initialize + tools/list + tools/call work over HTTP.
	resp = post(key, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	var initBody map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&initBody); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initialize status = %d", resp.StatusCode)
	}
	resMap, _ := initBody["result"].(map[string]any)
	if resMap["protocolVersion"] != "2025-06-18" {
		t.Fatalf("protocolVersion = %v, want 2025-06-18", resMap["protocolVersion"])
	}

	resp = post(key, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"generate_image","arguments":{"prompt":"a red cube","model":"comfyui/sdxl"}}}`)
	var callBody map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&callBody); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	text, isErr := toolText(t, callBody)
	if isErr {
		t.Fatalf("tools/call failed: %s", text)
	}
	if !strings.HasPrefix(text, filepath.Join(dataDir, "images")) {
		t.Fatalf("unexpected saved image path: %s", text)
	}

	// Another gateway process (like `apx acp`) discovers the running daemon's /mcp
	// only when its LocalKey matches.
	port := ts.Listener.Addr().(*net.TCPAddr).Port
	cfgMatch := config.Default()
	cfgMatch.Server.Bind = "127.0.0.1"
	cfgMatch.Server.Port = port
	cfgMatch.Server.LocalKey = key
	reg, _ := descriptors.LoadRegistry(t.TempDir())
	clientMatch := gateway.New(t.TempDir(), cfgMatch, secrets.NewFileOnly(t.TempDir()), reg, nil)
	gotURL, gotKey := clientMatch.BuiltInMCPTarget()
	if gotURL != ts.URL+"/mcp" || gotKey != key {
		t.Fatalf("BuiltInMCPTarget (matching key) = (%q, %q), want (%q, %q)", gotURL, gotKey, ts.URL+"/mcp", key)
	}

	cfgWrong := config.Default()
	cfgWrong.Server.Bind = "127.0.0.1"
	cfgWrong.Server.Port = port
	cfgWrong.Server.LocalKey = "wrong_key"
	clientWrong := gateway.New(t.TempDir(), cfgWrong, secrets.NewFileOnly(t.TempDir()), reg, nil)
	if badURL, _ := clientWrong.BuiltInMCPTarget(); badURL != "" {
		t.Fatalf("BuiltInMCPTarget (wrong key) = %q, want empty", badURL)
	}
}
