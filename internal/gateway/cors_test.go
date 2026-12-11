package gateway

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestCORSAnswersPreflightWithoutAKeyOnAPIPathsOnly(t *testing.T) {
	reached := false
	h := withCORS(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusUnauthorized)
	}))
	call := func(method, path string) *httptest.ResponseRecorder {
		reached = false
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Origin", "https://app.example")
		if method == http.MethodOptions {
			r.Header.Set("Access-Control-Request-Method", "POST")
			r.Header.Set("Access-Control-Request-Headers", "authorization,x-api-key")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	w := call(http.MethodOptions, "/v1/chat/completions")
	if w.Code != http.StatusNoContent || reached ||
		w.Header().Get("Access-Control-Allow-Origin") != "*" ||
		w.Header().Get("Access-Control-Allow-Headers") != "authorization,x-api-key" {
		t.Fatalf("preflight: code %d, reached %v, headers %v", w.Code, reached, w.Header())
	}
	// A rejected request still needs the header, or the app can't read why.
	if w := call(http.MethodGet, "/v1/models"); !reached || w.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("GET /v1/models: reached %v, headers %v", reached, w.Header())
	}
	for _, path := range []string{"/admin/state", "/v0/management/auth-files", "/healthz"} {
		for _, method := range []string{http.MethodOptions, http.MethodGet} {
			if w := call(method, path); !reached || w.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Errorf("%s %s opened to other origins: %v", method, path, w.Header())
			}
		}
	}
}

func TestBaseURLWithoutV1ReachesTheAPI(t *testing.T) {
	var path string
	h := withBarePaths(withCORS(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { path = r.URL.Path })))
	r := httptest.NewRequest(http.MethodOptions, "/models", nil)
	r.Header.Set("Access-Control-Request-Method", "GET")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent || w.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("preflight /models: code %d, headers %v", w.Code, w.Header())
	}
	for sent, want := range map[string]string{"/chat/completions": "/v1/chat/completions", "/usage": "/usage", "/admin/state": "/admin/state"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, sent, nil))
		if path != want {
			t.Errorf("%s served as %s, want %s", sent, path, want)
		}
	}
}

func TestCORSExposesExplicitHeadersOnV1(t *testing.T) {
	h := withCORS(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	wantHeaders := []string{
		"Retry-After",
		"X-Request-Id",
		"X-Apx-Account",
		"X-Apx-Cache",
		"X-Apx-Decision-Model",
		"X-Apx-Decision-Reason",
		"X-Apx-Fallback-From",
		"X-Apx-Model",
		"X-Apx-Project",
		"X-Apx-Redacted",
		"X-Apx-Session-Id",
		"X-Apx-Tools-Ignored",
	}

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodOptions, "/v1/chat/completions"},
		{http.MethodGet, "/v1/models"},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Header.Set("Origin", "https://app.example")
		if tc.method == http.MethodOptions {
			r.Header.Set("Access-Control-Request-Method", "POST")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)

		raw := w.Header().Get("Access-Control-Expose-Headers")
		if raw == "" || raw == "*" {
			t.Fatalf("%s %s: Access-Control-Expose-Headers = %q, want explicit list", tc.method, tc.path, raw)
		}
		var exposed []string
		for part := range strings.SplitSeq(raw, ",") {
			tok := strings.TrimSpace(part)
			if tok == "*" {
				t.Fatalf("%s %s: Access-Control-Expose-Headers contains wildcard: %q", tc.method, tc.path, raw)
			}
			exposed = append(exposed, tok)
		}
		for _, want := range wantHeaders {
			if !slices.Contains(exposed, want) {
				t.Errorf("%s %s: Access-Control-Expose-Headers %q missing %q", tc.method, tc.path, raw, want)
			}
		}
	}

	for _, path := range []string{"/admin/state", "/healthz"} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if got := w.Header().Get("Access-Control-Expose-Headers"); got != "" {
			t.Errorf("GET %s: Access-Control-Expose-Headers = %q, want empty", path, got)
		}
	}
}
