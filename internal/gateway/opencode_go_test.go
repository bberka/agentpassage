package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

// goGateway is apx serving one OpenCode Go account whose upstream is a fake.
// sessions holds the x-opencode-session header of each chat request it got.
type goGateway struct {
	t        *testing.T
	url      string
	mu       sync.Mutex
	sessions []string
	agents   []string
}

func newGoGateway(t *testing.T) *goGateway {
	t.Helper()
	g := &goGateway{t: t}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.URL.Path != "/inference/go/openai/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		g.mu.Lock()
		g.sessions = append(g.sessions, r.Header.Get("x-opencode-session"))
		g.agents = append(g.agents, r.Header.Get("User-Agent"))
		g.mu.Unlock()
		if body.Stream {
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		_, _ = io.WriteString(w, `{"id":"x","choices":[{"message":{"role":"assistant","content":"done"}}]}`)
	}))
	t.Cleanup(upstream.Close)

	dir := t.TempDir()
	preset, _ := descriptors.PresetForBackend("opencode-go")
	cfg := config.Default()
	cfg.Server.LocalKey = "apx-test-key"
	cfg.Accounts = []config.AccountConfig{{
		ID: "opencode-go-main", Name: "main", Kind: config.KindAPIKey, Backend: preset.BackendID(),
		BaseURL: upstream.URL + "/inference/go/openai/v1", AuthStyle: preset.AuthStyle,
		Enabled: true, MaxConcurrency: 4, Models: []string{"kimi-k3"}, ExposeMode: config.ExposePool,
	}}
	sec := secrets.NewFileOnly(dir)
	if err := sec.Set("opencode-go-main", "sk-test"); err != nil {
		t.Fatal(err)
	}
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	t.Cleanup(func() { _ = logs.Close() })
	ts := httptest.NewServer(New(dir, cfg, sec, reg, logs).Handler())
	t.Cleanup(ts.Close)
	g.url = ts.URL
	return g
}

// send posts body to path and returns the session header the upstream got and
// the decoded reply.
func (g *goGateway) send(path string, headers map[string]string, body map[string]any) (string, map[string]any) {
	g.t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, g.url+path, bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer apx-test-key")
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		g.t.Fatalf("%s: HTTP %d: %s", path, resp.StatusCode, out)
	}
	var reply map[string]any
	_ = json.Unmarshal(out, &reply)
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.sessions[len(g.sessions)-1], reply
}

func chatBody(texts ...string) map[string]any {
	msgs := []map[string]string{{"role": "system", "content": "You are a coding agent."}}
	for i, text := range texts {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, map[string]string{"role": role, "content": text})
	}
	return map[string]any{"model": "opencode-go/kimi-k3", "max_tokens": 16, "messages": msgs}
}

var derivedSession = regexp.MustCompile(`^apx-[0-9a-f]{32}$`)

// The model is listed under the ID the OpenCode CLI itself uses for it.
func TestOpenCodeGoModelIsListedAsOpenCodeGoSlashID(t *testing.T) {
	g := newGoGateway(t)
	req, _ := http.NewRequest(http.MethodGet, g.url+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer apx-test-key")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range list.Data {
		ids = append(ids, m.ID)
	}
	if len(ids) != 1 || ids[0] != "opencode-go/kimi-k3" {
		t.Fatalf("listed models = %v, want [opencode-go/kimi-k3]", ids)
	}
}

// The session header a client sent reaches the provider unchanged on both
// chat endpoints, and wins over apx's own session header.
func TestOpenCodeGoClientSessionHeaderIsForwarded(t *testing.T) {
	g := newGoGateway(t)
	for _, path := range []string{"/v1/chat/completions", "/v1/messages"} {
		got, _ := g.send(path, map[string]string{"x-opencode-session": "ses_from_pi", "X-Apx-Session": "local-1"}, chatBody("fix the bug"))
		if got != "ses_from_pi" {
			t.Errorf("%s: x-opencode-session = %q, want the client's ses_from_pi", path, got)
		}
	}
	got, _ := g.send("/v1/responses", map[string]string{"x-opencode-session": "ses_from_codex"},
		map[string]any{"model": "opencode-go/kimi-k3", "input": "fix the bug"})
	if got != "ses_from_codex" {
		t.Errorf("/v1/responses: x-opencode-session = %q, want the client's ses_from_codex", got)
	}
	if g.agents[0] != "apx/"+Version {
		t.Errorf("User-Agent = %q, want apx/%s", g.agents[0], Version)
	}
}

// A client that names its session with X-Apx-Session gets one provider session
// for it, hashed, whatever the messages are.
func TestOpenCodeGoSessionFollowsApxSessionHeader(t *testing.T) {
	g := newGoGateway(t)
	for _, path := range []string{"/v1/chat/completions", "/v1/messages"} {
		first, _ := g.send(path, map[string]string{"X-Apx-Session": "local-1"}, chatBody("fix the bug"))
		second, _ := g.send(path, map[string]string{"X-Apx-Session": "local-1"}, chatBody("something else entirely"))
		other, _ := g.send(path, map[string]string{"X-Apx-Session": "local-2"}, chatBody("fix the bug"))
		if !derivedSession.MatchString(first) {
			t.Fatalf("%s: x-opencode-session = %q, want apx-<32 hex>", path, first)
		}
		if second != first {
			t.Errorf("%s: one session sent two IDs: %q, %q", path, first, second)
		}
		if other == first {
			t.Errorf("%s: two sessions share the ID %q", path, first)
		}
	}
}

// A plain request names no conversation, so the ID follows how the
// conversation opens: stable over its turns, different for another one.
func TestOpenCodeGoSessionForPlainRequests(t *testing.T) {
	g := newGoGateway(t)
	for _, path := range []string{"/v1/chat/completions", "/v1/messages"} {
		first, _ := g.send(path, nil, chatBody("fix the bug"))
		second, _ := g.send(path, nil, chatBody("fix the bug", "done", "now the tests"))
		other, _ := g.send(path, nil, chatBody("write the docs"))
		if !derivedSession.MatchString(first) {
			t.Fatalf("%s: x-opencode-session = %q, want apx-<32 hex>", path, first)
		}
		if second != first {
			t.Errorf("%s: turn 2 = %q, turn 1 = %q: one conversation must keep one ID", path, second, first)
		}
		if other == first {
			t.Errorf("%s: two conversations share the ID %q", path, first)
		}
	}
}

// Codex names its session with `session-id` (and `thread-id`) on its
// Responses API requests, and Claude Code names its with
// `X-Claude-Code-Session-Id` on /v1/messages. Either header makes one client
// session keep one provider ID however the turns differ, and it loses to the
// headers apx itself names.
func TestOpenCodeGoClientAgentSessionHeaders(t *testing.T) {
	g := newGoGateway(t)
	codex := map[string]string{"session-id": "codex-ses-a", "thread-id": "codex-thread-a"}
	first, _ := g.send("/v1/responses", codex, map[string]any{"model": "opencode-go/kimi-k3", "input": "fix the bug"})
	second, _ := g.send("/v1/responses", codex, map[string]any{"model": "opencode-go/kimi-k3", "input": "write the docs"})
	if !derivedSession.MatchString(first) {
		t.Fatalf("session-id: x-opencode-session = %q, want apx-<32 hex>", first)
	}
	if second != first {
		t.Errorf("session-id: one session sent two IDs: %q, %q", first, second)
	}
	other, _ := g.send("/v1/responses", map[string]string{"session-id": "codex-ses-b"}, map[string]any{"model": "opencode-go/kimi-k3", "input": "fix the bug"})
	if other == first {
		t.Errorf("session-id: two sessions share the ID %q", first)
	}
	thread, _ := g.send("/v1/responses", map[string]string{"thread-id": "codex-thread-c"}, map[string]any{"model": "opencode-go/kimi-k3", "input": "fix the bug"})
	if !derivedSession.MatchString(thread) || thread == first || thread == other {
		t.Errorf("thread-id: x-opencode-session = %q, want an ID of its own", thread)
	}
	claude := map[string]string{"X-Claude-Code-Session-Id": "cc-ses-1"}
	first, _ = g.send("/v1/messages", claude, chatBody("fix the bug"))
	second, _ = g.send("/v1/messages", claude, chatBody("write the docs"))
	if !derivedSession.MatchString(first) {
		t.Fatalf("X-Claude-Code-Session-Id: x-opencode-session = %q, want apx-<32 hex>", first)
	}
	if second != first {
		t.Errorf("X-Claude-Code-Session-Id: one session sent two IDs: %q, %q", first, second)
	}
	other, _ = g.send("/v1/messages", map[string]string{"X-Claude-Code-Session-Id": "cc-ses-2"}, chatBody("fix the bug"))
	if other == first {
		t.Errorf("X-Claude-Code-Session-Id: two sessions share the ID %q", first)
	}
	// The headers apx itself names keep their precedence.
	direct, _ := g.send("/v1/messages", map[string]string{"X-Claude-Code-Session-Id": "cc-ses-1", "x-opencode-session": "ses_from_client"}, chatBody("fix the bug"))
	if direct != "ses_from_client" {
		t.Errorf("x-opencode-session = %q, want the client's own header to win", direct)
	}
	named, _ := g.send("/v1/responses", map[string]string{"session-id": "codex-ses-a", "X-Apx-Session": "local-1"}, map[string]any{"model": "opencode-go/kimi-k3", "input": "fix the bug"})
	namedAgain, _ := g.send("/v1/responses", map[string]string{"session-id": "codex-ses-b", "X-Apx-Session": "local-1"}, map[string]any{"model": "opencode-go/kimi-k3", "input": "fix the bug"})
	if named != namedAgain {
		t.Errorf("X-Apx-Session did not decide the ID: %q, %q", named, namedAgain)
	}
}

// The Responses API makes up a session per response when the client names
// none. The provider must still see one ID per conversation, whether the
// client resends the history or continues with previous_response_id.
func TestOpenCodeGoSessionForResponses(t *testing.T) {
	g := newGoGateway(t)
	input := func(texts ...string) []map[string]string {
		var items []map[string]string
		for i, text := range texts {
			role := "user"
			if i%2 == 1 {
				role = "assistant"
			}
			items = append(items, map[string]string{"role": role, "content": text})
		}
		return items
	}
	first, reply := g.send("/v1/responses", nil, map[string]any{"model": "opencode-go/kimi-k3", "input": input("fix the bug")})
	if !derivedSession.MatchString(first) {
		t.Fatalf("x-opencode-session = %q, want apx-<32 hex>", first)
	}
	resent, _ := g.send("/v1/responses", nil, map[string]any{"model": "opencode-go/kimi-k3", "input": input("fix the bug", "done", "now the tests")})
	if resent != first {
		t.Errorf("history resent: ID %q, want %q", resent, first)
	}
	id, _ := reply["id"].(string)
	if id == "" {
		t.Fatalf("no response ID in %v", reply)
	}
	chained, _ := g.send("/v1/responses", nil, map[string]any{"model": "opencode-go/kimi-k3", "previous_response_id": id, "input": input("now the tests")})
	if chained != first {
		t.Errorf("previous_response_id: ID %q, want %q", chained, first)
	}
	other, _ := g.send("/v1/responses", nil, map[string]any{"model": "opencode-go/kimi-k3", "input": input("write the docs")})
	if other == first {
		t.Errorf("two conversations share the ID %q", first)
	}
}
