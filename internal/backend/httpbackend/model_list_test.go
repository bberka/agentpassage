package httpbackend

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
)

// llama.cpp lists "capabilities" as an array, which must not fail the list.
func TestLlamaCppModelListIsRead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"models":[{"name":"inkling-2-mini","model":"inkling-2-mini","type":"model","capabilities":["completion"]}],
			"object":"list","data":[{"id":"inkling-2-mini","object":"model","owned_by":"llamacpp"}]}`)
	}))
	t.Cleanup(srv.Close)
	acct := config.AccountConfig{ID: "llamacpp-inkling", Backend: "llamacpp", Name: "inkling", Kind: config.KindAPIKey,
		BaseURL: srv.URL + "/v1", AuthStyle: config.AuthNone}

	models, err := New().TestAccount(context.Background(), acct, "")

	if err != nil || !slices.Equal(models, []string{"inkling-2-mini"}) {
		t.Fatalf("models = %v, err = %v", models, err)
	}
}

// DeepSeek's list names no reasoning levels, so the preset supplies them,
// except for the old chat and reasoner names.
func TestDeepSeekModelListGetsPresetEfforts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"deepseek-v4-pro","object":"model","owned_by":"deepseek"},{"id":"deepseek-chat","object":"model","owned_by":"deepseek"}]}`)
	}))
	t.Cleanup(srv.Close)
	acct := config.AccountConfig{ID: "deepseek-default", Backend: "deepseek", Name: "default", Kind: config.KindAPIKey,
		BaseURL: srv.URL + "/v1", AuthStyle: config.AuthBearer}

	res, err := New().DiscoverAccount(context.Background(), acct, "k")

	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Efforts["deepseek-v4-pro"], []string{"low", "high", "max"}) {
		t.Fatalf("efforts = %v", res.Efforts)
	}
	if _, ok := res.Efforts["deepseek-chat"]; ok {
		t.Fatalf("deepseek-chat got efforts: %v", res.Efforts)
	}
}

// OpenRouter says per model whether it takes reasoning_effort.
func TestOpenRouterEffortsFromSupportedParameters(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":[{"id":"a/think","supported_parameters":["reasoning","reasoning_effort"]},{"id":"a/plain","supported_parameters":["tools"]}]}`)
	}))
	t.Cleanup(srv.Close)
	acct := config.AccountConfig{ID: "openrouter-x", Backend: "openrouter", Name: "x", Kind: config.KindAPIKey,
		BaseURL: srv.URL + "/v1", AuthStyle: config.AuthBearer}

	res, err := New().DiscoverAccount(context.Background(), acct, "k")

	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Efforts["a/think"], []string{"low", "medium", "high"}) || len(res.Efforts["a/plain"]) != 0 {
		t.Fatalf("efforts = %v", res.Efforts)
	}
}

func TestPresetEffortsMatchGlobs(t *testing.T) {
	p := descriptors.ProviderPreset{
		ModelEfforts: map[string][]string{"gpt-5*": {"low", "high"}},
		NoEfforts:    []string{"gpt-5-chat*"},
	}
	if got := presetEfforts(p, "gpt-5.2"); !slices.Equal(got, []string{"low", "high"}) {
		t.Fatalf("gpt-5.2 = %v", got)
	}
	if got := presetEfforts(p, "gpt-5-chat-latest"); got != nil {
		t.Fatalf("chat = %v", got)
	}
	if got := presetEfforts(p, "gpt-4o"); got != nil {
		t.Fatalf("gpt-4o = %v", got)
	}
}
