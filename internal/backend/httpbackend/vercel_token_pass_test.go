package httpbackend

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/bberka/agentpassage/internal/backend"
)

// vercelModelList mirrors GET https://ai-gateway.vercel.sh/v1/models with
// featured Token Pass models, a non-featured language model, a video model,
// and an embedding model.
const vercelModelList = `{"object":"list","data":[
 {"id":"alibaba/happywan","object":"model","name":"HappyWan","type":"video"},
 {"id":"openai/gpt-4.1","object":"model","name":"GPT-4.1","type":"language"},
 {"id":"openai/text-embedding-3-small","object":"model","name":"Text Embedding 3 Small","type":"embedding"},
 {"id":"amazon/ergo-1.0","object":"model","name":"Ergo 1.0","type":"language",
  "reasoning_options":[{"type":"effort","values":["low","medium","high","xhigh","max"]}]},
 {"id":"deepseek/deepseek-v4.1-flash","object":"model","name":"DeepSeek V4.1 Flash","type":"language",
  "reasoning_options":[{"type":"toggle"},{"type":"effort","values":"none low high max"}]},
 {"id":"moonshotai/kimi-k3","object":"model","name":"Kimi K3","type":"language",
  "reasoning_options":[{"type":"effort","values":["low","high","max"]}]},
 {"id":"zai/glm-5.3","object":"model","name":"GLM 5.3","type":"language",
  "reasoning_options":[{"type":"effort","values":["low","high","max"]}]}
]}`

func newVercelUpstream(t *testing.T, creditsHandler http.HandlerFunc, chatHandler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch r.URL.Path {
		case "/v1/models":
			_, _ = io.WriteString(w, vercelModelList)
		case "/v1/credits":
			if creditsHandler != nil {
				creditsHandler(w, r)
				return
			}
			switch r.Header.Get("Authorization") {
			case "Bearer vck_standard":
				_, _ = io.WriteString(w, `{"balance":"42.50","total_used":"7.50"}`)
			case "Bearer vck_token_pass":
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"error":{"message":"Forbidden","type":"access_denied"}}`)
			case "Bearer vck_suspended":
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"error":{"message":"Account suspended for terms of service violation","type":"access_denied"}}`)
			default:
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"error":{"message":"Authentication failed","type":"authentication_error"}}`)
			}
		case "/v1/chat/completions":
			if chatHandler != nil {
				chatHandler(w, r)
				return
			}
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestVercelTokenPassDiscoverFiltersModelsAndParsesEfforts(t *testing.T) {
	srv := newVercelUpstream(t, nil, nil)
	acct := account(t, "vercel-token-pass", srv.URL)

	res, err := New().DiscoverAccount(context.Background(), acct, "vck_token_pass")
	if err != nil {
		t.Fatalf("DiscoverAccount with Token Pass-scoped key failed: %v", err)
	}
	wantModels := []string{
		"amazon/ergo-1.0",
		"deepseek/deepseek-v4.1-flash",
		"moonshotai/kimi-k3",
		"zai/glm-5.3",
	}
	if !reflect.DeepEqual(res.Models, wantModels) {
		t.Errorf("models = %v, want %v", res.Models, wantModels)
	}
	wantLabels := map[string]string{
		"amazon/ergo-1.0":              "Ergo 1.0",
		"deepseek/deepseek-v4.1-flash": "DeepSeek V4.1 Flash",
		"moonshotai/kimi-k3":           "Kimi K3",
		"zai/glm-5.3":                  "GLM 5.3",
	}
	if !reflect.DeepEqual(res.Labels, wantLabels) {
		t.Errorf("labels = %v, want %v", res.Labels, wantLabels)
	}
	wantEfforts := map[string][]string{
		"amazon/ergo-1.0":              {"low", "medium", "high", "xhigh", "max"},
		"deepseek/deepseek-v4.1-flash": {"low", "high", "max"},
		"moonshotai/kimi-k3":           {"low", "high", "max"},
		"zai/glm-5.3":                  {"low", "high", "max"},
	}
	if !reflect.DeepEqual(res.Efforts, wantEfforts) {
		t.Errorf("efforts = %v, want %v", res.Efforts, wantEfforts)
	}
}

func TestVercelTokenPassKeyValidation(t *testing.T) {
	srv := newVercelUpstream(t, nil, nil)
	acct := account(t, "vercel-token-pass", srv.URL)

	if _, err := New().TestAccount(context.Background(), acct, "vck_standard"); err != nil {
		t.Errorf("standard key failed TestAccount: %v", err)
	}
	if _, err := New().TestAccount(context.Background(), acct, "vck_token_pass"); err != nil {
		t.Errorf("Token Pass-scoped key (403 on /v1/credits) failed TestAccount: %v", err)
	}
	_, err := New().TestAccount(context.Background(), acct, "vck_bad")
	be, ok := backend.AsBackendError(err)
	if !ok || be.StatusCode != http.StatusUnauthorized || be.Kind != backend.ErrKindAuth {
		t.Errorf("invalid key: err = %v, want 401 auth error", err)
	}
	_, err = New().TestAccount(context.Background(), acct, "vck_suspended")
	be, ok = backend.AsBackendError(err)
	if !ok || be.Kind != backend.ErrKindRestricted {
		t.Errorf("suspended account: err = %v, want restricted error", err)
	}
}

func TestVercelTokenPassChatErrors(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		retryHdr string
		body     string
		wantKind backend.ErrorKind
		wantWait int
	}{
		{
			name:     "5h window 429",
			status:   http.StatusTooManyRequests,
			retryHdr: "180",
			body:     `{"error":{"message":"Rate limit exceeded","type":"rate_limit_exceeded"}}`,
			wantKind: backend.ErrKindRateLimit,
			wantWait: 180,
		},
		{
			name:     "monthly allowance exhausted 403",
			status:   http.StatusForbidden,
			body:     `{"error":{"message":"Your Vercel Token Pass credits are used up until your next billing cycle.","type":"no_providers_available"}}`,
			wantKind: backend.ErrKindRateLimit,
		},
		{
			name:     "non-featured model 403",
			status:   http.StatusForbidden,
			body:     `{"error":{"message":"This API key is scoped to Vercel Token Pass and can only be used with Token Pass models.","type":"no_providers_available"}}`,
			wantKind: backend.ErrKindClient,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newVercelUpstream(t, nil, func(w http.ResponseWriter, r *http.Request) {
				if tc.retryHdr != "" {
					w.Header().Set("Retry-After", tc.retryHdr)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			acct := account(t, "vercel-token-pass", srv.URL)
			_, err := New().Complete(context.Background(), acct, "vck_token_pass", backend.ChatRequest{
				Model:         "vercel-token-pass/moonshotai/kimi-k3",
				UpstreamModel: "moonshotai/kimi-k3",
				Messages:      []backend.Message{{Role: "user", Content: "hi"}},
			})
			be, ok := backend.AsBackendError(err)
			if !ok || be.Kind != tc.wantKind {
				t.Fatalf("Complete err = %v, want kind %q", err, tc.wantKind)
			}
			if tc.wantWait > 0 && be.RetryAfter != tc.wantWait {
				t.Errorf("RetryAfter = %d, want %d", be.RetryAfter, tc.wantWait)
			}
		})
	}
}
