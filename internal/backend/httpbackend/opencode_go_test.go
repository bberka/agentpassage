package httpbackend

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
)

// goModelList has the shape of GET https://opencode.ai/inference/go/v1/models
// (read 2026-11-29), cut down to the fields apx reads and one model per case.
const goModelList = `{"object":"list","data":[
 {"id":"kimi-k3","object":"model","name":"Kimi K3","type":"chat",
  "capabilities":{"reasoning":{"supported":true,"effort":["max"]}},"limit":{"context":262144},
  "cost":{"text":{"input":{"price":3},"output":{"price":15}}},
  "api":{"chat-completions":{"base_url":"https://opencode.ai/inference/go/openai/v1"}}},
 {"id":"claude-haiku-5-5","object":"model","name":"Claude Haiku 5.5","type":"chat",
  "capabilities":{"reasoning":{"supported":true,"toggle":true,"effort":["low","medium","high","xhigh","max"]}},
  "cost":{"text":{"input":{"price":0.1},"output":{"price":0.5}}},
  "api":{"messages":{"base_url":"https://opencode.ai/inference/go/anthropic/v1"}}},
 {"id":"kimi-k2.7-code","object":"model","name":"Kimi K2.7 Code","type":"chat",
  "capabilities":{"reasoning":{"supported":true}},
  "cost":{"text":{"input":{"price":0.95},"output":{"price":4}}},
  "api":{"chat-completions":{"base_url":"https://opencode.ai/inference/go/openai/v1"}}},
 {"id":"beam-free","object":"model","name":"Beam Free","type":"chat",
  "capabilities":{"reasoning":{"supported":true}},
  "cost":{"text":{"input":{"price":0},"output":{"price":0}}},
  "go":{"training":false},
  "api":{"chat-completions":{"base_url":"https://opencode.ai/inference/go/openai/v1"}}},
 {"id":"iceman-contributor-free","object":"model","name":"Iceman Contributor Free","type":"chat",
  "capabilities":{"reasoning":{"supported":true}},
  "cost":{"text":{"input":{"price":0},"output":{"price":0}}},
  "go":{"training":true},
  "api":{"chat-completions":{"base_url":"https://opencode.ai/inference/go/openai/v1"}}},
 {"id":"jev-1.14","object":"model","name":"Jev 1.14","type":"decision",
  "capabilities":{"reasoning":{"supported":false}},
  "cost":{"text":{"input":{"price":0.042},"output":{"price":0}}},
  "api":{"systemone":{"base_url":"https://opencode.ai/inference/go/systemone/v1"}}},
 {"id":"text-embedding-3-small","object":"model","name":"text-embedding-3-small","type":"embedding",
  "capabilities":{"reasoning":{"supported":false}},
  "cost":{"text":{"input":{"price":0.02},"output":{"price":0}}},
  "api":{"embeddings":{"base_url":"https://opencode.ai/inference/go/openai/v1"}}},
 {"id":"go-vector-1","object":"model","name":"Go Vector 1","type":"embedding",
  "capabilities":{"reasoning":{"supported":false}},
  "cost":{"text":{"input":{"price":0.01},"output":{"price":0}}},
  "api":{"embeddings":{"base_url":"https://opencode.ai/inference/go/openai/v1"}}}
]}`

// goUpstream is a fake OpenCode Go. It records every request it gets.
type goUpstream struct {
	*httptest.Server
	reqs []*http.Request
}

func newGoUpstream(t *testing.T) *goUpstream {
	t.Helper()
	up := &goUpstream{}
	up.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		up.reqs = append(up.reqs, r)
		switch r.URL.Path {
		case "/inference/go/v1/models":
			_, _ = io.WriteString(w, goModelList)
		case "/inference/go/v1/usage":
			if r.Header.Get("Authorization") != "Bearer sk-test" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = io.WriteString(w, `{"usage":{"rolling":{"status":"ok","percent":30,"resetsAt":"2026-11-21T15:00:00.000Z"}}}`)
		case "/inference/go/openai/v1/chat/completions":
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(up.Close)
	return up
}

// account is an account made from a built-in preset, with the preset's path
// kept and its host swapped for the fake upstream.
func account(t *testing.T, presetID, upstream string) config.AccountConfig {
	t.Helper()
	p, ok := descriptors.PresetForBackend(presetID)
	if !ok {
		t.Fatalf("preset %q missing", presetID)
	}
	path := p.BaseURL[strings.Index(p.BaseURL, "://")+3:]
	path = path[strings.Index(path, "/"):]
	return config.AccountConfig{ID: presetID + "-main", Name: "main", Kind: config.KindAPIKey,
		Backend: p.BackendID(), BaseURL: upstream + path, AuthStyle: p.AuthStyle}
}

func (up *goUpstream) chat(t *testing.T, acct config.AccountConfig, req backend.ChatRequest) *http.Request {
	t.Helper()
	req.Model, req.UpstreamModel = "opencode-go/kimi-k3", "kimi-k3"
	if _, err := New().Complete(context.Background(), acct, "sk-test", req); err != nil {
		t.Fatal(err)
	}
	return up.reqs[len(up.reqs)-1]
}

func turns(texts ...string) []backend.Message {
	msgs := []backend.Message{{Role: "system", Content: "You are a coding agent."}}
	for i, text := range texts {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, backend.Message{Role: role, Content: text})
	}
	return msgs
}

// The list is not under the OpenAI base URL, and it also holds decision and
// embedding models, which a chat picker must not offer.
func TestOpenCodeGoModelListURLAndChatOnly(t *testing.T) {
	up := newGoUpstream(t)
	res, err := New().DiscoverAccount(context.Background(), account(t, "opencode-go", up.URL), "sk-test")
	if err != nil {
		t.Fatal(err)
	}
	if got := up.reqs[0].URL.Path; got != "/inference/go/v1/models" {
		t.Errorf("model list path = %q, want /inference/go/v1/models", got)
	}
	if got := up.reqs[0].Header.Get("User-Agent"); got != userAgent {
		t.Errorf("model list User-Agent = %q, want %q", got, userAgent)
	}
	if want := []string{"beam-free", "claude-haiku-5-5", "go-vector-1", "iceman-contributor-free", "kimi-k2.7-code", "kimi-k3", "text-embedding-3-small"}; !reflect.DeepEqual(res.Models, want) {
		t.Errorf("models = %v, want the chat models plus the typed embeddings %v", res.Models, want)
	}
	if !res.ModelMeta["text-embedding-3-small"].Embedding || !res.ModelMeta["go-vector-1"].Embedding {
		t.Errorf("embedding meta = %+v, want both embedding models marked", res.ModelMeta)
	}
	if res.ModelMeta["kimi-k3"].Embedding {
		t.Errorf("chat model marked embedding: %+v", res.ModelMeta["kimi-k3"])
	}
	if want := map[string]string{"kimi-k3": "Kimi K3", "claude-haiku-5-5": "Claude Haiku 5.5", "kimi-k2.7-code": "Kimi K2.7 Code", "beam-free": "Beam Free", "iceman-contributor-free": "Iceman Contributor Free", "go-vector-1": "Go Vector 1"}; !reflect.DeepEqual(res.Labels, want) {
		t.Errorf("labels = %v, want %v", res.Labels, want)
	}
	want := map[string][]string{"kimi-k3": {"max"}, "claude-haiku-5-5": {"low", "medium", "high", "xhigh", "max"}}
	if !reflect.DeepEqual(res.Efforts, want) {
		t.Errorf("efforts = %v, want %v", res.Efforts, want)
	}
	if !res.ModelMeta["beam-free"].Free || res.ModelMeta["beam-free"].TrainsOnPrompts {
		t.Errorf("beam-free meta = %+v, want free without training", res.ModelMeta["beam-free"])
	}
	if !res.ModelMeta["iceman-contributor-free"].Free || !res.ModelMeta["iceman-contributor-free"].TrainsOnPrompts {
		t.Errorf("iceman meta = %+v, want free with training", res.ModelMeta["iceman-contributor-free"])
	}
	if res.ModelMeta["kimi-k3"].Free {
		t.Errorf("paid model meta = %+v, want not free", res.ModelMeta["kimi-k3"])
	}
}

// Go's model list needs no key, so a wrong key would pass the account test if
// the list were all it read.
func TestOpenCodeGoAccountTestRejectsBadKey(t *testing.T) {
	up := newGoUpstream(t)
	_, err := New().TestAccount(context.Background(), account(t, "opencode-go", up.URL), "sk-wrong")
	be, ok := backend.AsBackendError(err)
	if !ok || be.StatusCode != http.StatusUnauthorized || be.Kind != backend.ErrKindAuth {
		t.Fatalf("TestAccount with a wrong key = %v, want the 401 as an auth error", err)
	}
	if got := up.reqs[1].URL.Path; got != "/inference/go/v1/usage" {
		t.Errorf("key check path = %q, want /inference/go/v1/usage", got)
	}
}

// Chat goes to the OpenAI-compatible API with the key as a bearer token and
// apx's own user agent, which the provider asks for.
func TestOpenCodeGoChatRequest(t *testing.T) {
	up := newGoUpstream(t)
	r := up.chat(t, account(t, "opencode-go", up.URL), backend.ChatRequest{Messages: turns("hi")})
	if r.URL.Path != "/inference/go/openai/v1/chat/completions" {
		t.Errorf("chat path = %q", r.URL.Path)
	}
	if got := r.Header.Get("Authorization"); got != "Bearer sk-test" {
		t.Errorf("Authorization = %q", got)
	}
	if got := r.Header.Get("User-Agent"); !regexp.MustCompile(`^apx/\d+\.\d+\.\d+$`).MatchString(got) {
		t.Errorf("User-Agent = %q, want apx/<version>", got)
	}
}

// A client that already sends the session header keeps its own ID.
func TestOpenCodeGoForwardsClientSession(t *testing.T) {
	up := newGoUpstream(t)
	r := up.chat(t, account(t, "opencode-go", up.URL), backend.ChatRequest{
		Messages:         turns("hi"),
		Conversation:     "key:pi:abc",
		ProviderSessions: map[string]string{"x-opencode-session": "ses_from_client"},
	})
	if got := r.Header.Get("x-opencode-session"); got != "ses_from_client" {
		t.Errorf("x-opencode-session = %q, want the client's own ID", got)
	}
}

// With a conversation ID the header is a hash of it: the same on every turn,
// different for another conversation or another account, and never the ID.
func TestOpenCodeGoSessionFromConversationID(t *testing.T) {
	up := newGoUpstream(t)
	acct := account(t, "opencode-go", up.URL)
	session := func(acct config.AccountConfig, conversation string, texts ...string) string {
		return up.chat(t, acct, backend.ChatRequest{Messages: turns(texts...), Conversation: conversation}).Header.Get("x-opencode-session")
	}
	first := session(acct, "bridge-session-1", "fix the bug")
	if !regexp.MustCompile(`^apx-[0-9a-f]{32}$`).MatchString(first) {
		t.Fatalf("x-opencode-session = %q, want apx-<32 hex>", first)
	}
	if strings.Contains(first, "bridge-session-1") {
		t.Errorf("the local session ID left the machine: %q", first)
	}
	if second := session(acct, "bridge-session-1", "fix the bug", "done", "now the tests"); second != first {
		t.Errorf("turn 2 = %q, turn 1 = %q: one conversation must keep one ID", second, first)
	}
	if other := session(acct, "bridge-session-2", "fix the bug"); other == first {
		t.Errorf("two conversations share the ID %q", first)
	}
	spare := acct
	spare.ID = "opencode-go-spare"
	if other := session(spare, "bridge-session-1", "fix the bug"); other == first {
		t.Errorf("two accounts show the provider the same ID %q", first)
	}
}

// A plain HTTP request names no conversation. Its ID comes from how the
// conversation opens, which later turns repeat.
func TestOpenCodeGoSessionFromOpening(t *testing.T) {
	up := newGoUpstream(t)
	acct := account(t, "opencode-go", up.URL)
	session := func(req backend.ChatRequest) string {
		return up.chat(t, acct, req).Header.Get("x-opencode-session")
	}
	first := session(backend.ChatRequest{Messages: turns("fix the bug")})
	if !regexp.MustCompile(`^apx-[0-9a-f]{32}$`).MatchString(first) {
		t.Fatalf("x-opencode-session = %q, want apx-<32 hex>", first)
	}
	if second := session(backend.ChatRequest{Messages: turns("fix the bug", "done", "now the tests")}); second != first {
		t.Errorf("turn 2 = %q, turn 1 = %q: one conversation must keep one ID", second, first)
	}
	if other := session(backend.ChatRequest{Messages: turns("write the docs")}); other == first {
		t.Errorf("two conversations share the ID %q", first)
	}
	// A key made up for one request (the Responses API's fallback) must not change the ID.
	if again := session(backend.ChatRequest{Messages: turns("fix the bug"), SessionKey: "resp_123"}); again != first {
		t.Errorf("a per-request session key changed the ID: %q, want %q", again, first)
	}
	// The same opening from two end users is two conversations.
	alice := session(backend.ChatRequest{Messages: turns("fix the bug"), SessionKey: "alice", SharedSession: true})
	bob := session(backend.ChatRequest{Messages: turns("fix the bug"), SessionKey: "bob", SharedSession: true})
	if alice == bob {
		t.Errorf("two end users share the ID %q", alice)
	}
	if got := session(backend.ChatRequest{}); got != "" {
		t.Errorf("x-opencode-session = %q for a request with no text, want none", got)
	}
}

// Embedding requests don't need the session header.
func TestOpenCodeGoEmbeddingHasNoSessionHeader(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header
		_, _ = io.WriteString(w, `{"data":[],"usage":{"prompt_tokens":1}}`)
	}))
	defer srv.Close()
	if _, _, err := New().Embed(context.Background(), account(t, "opencode-go", srv.URL), "sk-test", "text-embedding-3-small", []byte(`{"input":"hi"}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["X-Opencode-Session"]; ok {
		t.Errorf("embedding request carries a session header: %v", got)
	}
	if got.Get("User-Agent") != userAgent {
		t.Errorf("User-Agent = %q, want %q", got.Get("User-Agent"), userAgent)
	}
}

// What apx sends to other providers must not change: the same headers as
// before, with no session header and Go's default user agent, and the list
// read from <base>/models with every model in it.
func TestOtherProvidersGetNoSessionHeader(t *testing.T) {
	var reqs []*http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		reqs = append(reqs, r)
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"data":[{"id":"openai/gpt-4.1","name":"GPT-4.1","type":"chat"},{"id":"some/embedder","type":"embedding"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	defer srv.Close()
	acct := account(t, "openrouter", srv.URL)

	_, err := New().Complete(context.Background(), acct, "sk-test", backend.ChatRequest{
		Model: "m", UpstreamModel: "m", Messages: turns("hi"),
		Conversation:     "bridge-session-1",
		ProviderSessions: map[string]string{"x-opencode-session": "ses_from_client"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := http.Header{
		"Accept-Encoding": {"gzip"},
		"Authorization":   {"Bearer sk-test"},
		"Content-Length":  {reqs[0].Header.Get("Content-Length")},
		"Content-Type":    {"application/json"},
		"User-Agent":      {"Go-http-client/1.1"},
	}
	if !reflect.DeepEqual(reqs[0].Header, want) {
		t.Errorf("chat headers = %v\nwant %v", reqs[0].Header, want)
	}

	res, err := New().DiscoverAccount(context.Background(), acct, "sk-test")
	if err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want one chat and one model list", len(reqs))
	}
	if got := reqs[1].URL.Path; got != "/api/v1/models" {
		t.Errorf("model list path = %q, want /api/v1/models", got)
	}
	if got := reqs[1].Header.Get("User-Agent"); got != "Go-http-client/1.1" {
		t.Errorf("model list User-Agent = %q", got)
	}
	if want := []string{"openai/gpt-4.1", "some/embedder"}; !reflect.DeepEqual(res.Models, want) || res.Labels != nil || res.Efforts != nil {
		t.Errorf("list = %+v, want models %v and no labels or levels", res, want)
	}
}
