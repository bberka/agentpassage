package gateway

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

// adminTransportServer returns a server with allow_remote set and one admin
// key, so withAdminAuth reaches the bearer check for requests it allows.
func adminTransportServer(allowRemote bool) *Server {
	cfg := config.Default()
	cfg.Server.AllowRemote = allowRemote
	cfg.Server.LocalKey = "admin-key"
	cfg.Server.APIKeys = []config.ClientKey{
		{ID: "dash", Name: "dash", Key: "dashboard-key", Role: config.KeyRoleDashboard},
	}
	return &Server{cfg: cfg}
}

func adminTransportCall(s *Server, wrap func(http.HandlerFunc) http.HandlerFunc, remote string, tlsOn bool, headers map[string]string) *httptest.ResponseRecorder {
	h := wrap(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	req := httptest.NewRequest(http.MethodGet, "/admin/state", nil)
	req.RemoteAddr = remote
	req.Header.Set("Authorization", "Bearer admin-key")
	if tlsOn {
		req.TLS = &tls.ConnectionState{}
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func TestIsEncryptedAdminRequest(t *testing.T) {
	cases := []struct {
		name    string
		remote  string
		tlsOn   bool
		headers map[string]string
		want    bool
	}{
		{"direct loopback plaintext", "127.0.0.1:5000", false, nil, true},
		{"remote plaintext", "203.0.113.9:5000", false, nil, false},
		{"remote TLS", "203.0.113.9:5000", true, nil, true},
		{"loopback proxy https", "127.0.0.1:5000", false, map[string]string{"X-Forwarded-Proto": "https"}, true},
		{"loopback proxy http", "127.0.0.1:5000", false, map[string]string{"X-Forwarded-Proto": "http", "X-Forwarded-For": "203.0.113.9"}, false},
		{"remote spoofed https", "203.0.113.9:5000", false, map[string]string{"X-Forwarded-Proto": "https"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/admin/state", nil)
			req.RemoteAddr = tc.remote
			if tc.tlsOn {
				req.TLS = &tls.ConnectionState{}
			}
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			if got := isEncryptedAdminRequest(req); got != tc.want {
				t.Fatalf("isEncryptedAdminRequest = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAdminAuthRemotePlaintextRejectedWhenAllowRemote(t *testing.T) {
	s := adminTransportServer(true)
	for name, wrap := range map[string]func(http.HandlerFunc) http.HandlerFunc{
		"admin":     s.withAdminAuth,
		"dashboard": s.withDashboardReadAuth,
	} {
		rec := adminTransportCall(s, wrap, "203.0.113.9:5000", false, nil)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: remote plaintext = %d, want 403", name, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "" && ct != "application/json" {
			t.Errorf("%s: content type = %q, want JSON", name, ct)
		}
		if body := rec.Body.String(); !containsAll(body, "insecure_transport", "HTTPS") {
			t.Errorf("%s: error body does not explain HTTPS requirement: %s", name, body)
		}
	}
}

func TestAdminAuthRemoteTLSAllowed(t *testing.T) {
	s := adminTransportServer(true)
	rec := adminTransportCall(s, s.withAdminAuth, "203.0.113.9:5000", true, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("remote TLS = %d, want 200", rec.Code)
	}
}

func TestAdminAuthLoopbackProxyHTTPSAllowed(t *testing.T) {
	s := adminTransportServer(true)
	rec := adminTransportCall(s, s.withAdminAuth, "127.0.0.1:5000", false,
		map[string]string{"X-Forwarded-Proto": "https"})
	if rec.Code != http.StatusOK {
		t.Fatalf("loopback proxy https = %d, want 200", rec.Code)
	}
}

func TestAdminAuthLoopbackAlwaysAllowed(t *testing.T) {
	s := adminTransportServer(true)
	rec := adminTransportCall(s, s.withAdminAuth, "127.0.0.1:5000", false, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("direct loopback = %d, want 200", rec.Code)
	}
}

func TestAdminAuthPlaintextAllowedWhenRemoteDisabled(t *testing.T) {
	// Without allow_remote the existing behavior is unchanged: the transport
	// check does not apply, and bearer auth decides.
	s := adminTransportServer(false)
	rec := adminTransportCall(s, s.withAdminAuth, "203.0.113.9:5000", false, nil)
	if rec.Code == http.StatusForbidden && containsAll(rec.Body.String(), "insecure_transport") {
		t.Fatalf("transport gate should not apply when allow_remote is off: %s", rec.Body.String())
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}
