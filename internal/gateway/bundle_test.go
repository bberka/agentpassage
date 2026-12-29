package gateway_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/bundle"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/setup"
)

func TestAdminBundleEndpointAuthTransportAndSecrets(t *testing.T) {
	srv, dir := exportTestServer(t)
	t.Cleanup(func() { _ = srv.Usage().Close() })
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "AGENTS.md"), []byte("# home\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".agents", "AGENTS.md"), []byte("# shared\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "profiles", "claude", "main"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "profiles", "claude", "main", ".credentials.json"), []byte(`{"token":"claude-login-secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[server]\nport = 8787\n\n[[accounts]]\nid = \"openai-main\"\nname = \"main\"\nkind = \"api_key\"\nbackend = \"openai\"\nenabled = true\nmodels = [\"gpt-4o\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	origHome := gateway.BundleExportHomeDir
	gateway.BundleExportHomeDir = func() (string, error) { return home, nil }
	t.Cleanup(func() { gateway.BundleExportHomeDir = origHome })

	h := srv.Handler()
	pass := "bundle-endpoint-passphrase"
	body, _ := json.Marshal(setup.BundleExportRequest{Passphrase: pass})
	doReq := func(key, remoteAddr string, headers map[string]string, raw []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/admin/bundle", bytes.NewReader(raw))
		req.RemoteAddr = remoteAddr
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	if rr := doReq("", "127.0.0.1:1234", nil, body); rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated bundle = %d, want 401", rr.Code)
	}
	if rr := doReq("client-key", "127.0.0.1:1234", nil, body); rr.Code != http.StatusForbidden {
		t.Fatalf("client bundle = %d, want 403", rr.Code)
	}
	if rr := doReq("dashboard-key", "127.0.0.1:1234", nil, body); rr.Code != http.StatusForbidden {
		t.Fatalf("dashboard bundle = %d, want 403", rr.Code)
	}
	if rr := doReq("admin-role-key", "192.168.1.50:4321", nil, body); rr.Code != http.StatusForbidden {
		t.Fatalf("non-loopback plain HTTP bundle = %d, want 403", rr.Code)
	}
	if rr := doReq("admin-role-key", "127.0.0.1:1234", map[string]string{"X-Forwarded-For": "203.0.113.10", "X-Forwarded-Proto": "http"}, body); rr.Code != http.StatusForbidden {
		t.Fatalf("proxied HTTP bundle = %d, want 403", rr.Code)
	}
	if rr := doReq("admin-role-key", "127.0.0.1:1234", nil, []byte(`{"sections":["docs"]}`)); rr.Code != http.StatusBadRequest {
		t.Fatalf("missing passphrase bundle = %d, want 400", rr.Code)
	}
	if rr := doReq("admin-role-key", "127.0.0.1:1234", nil, []byte(`{"passphrase":"x","sections":["nope"]}`)); rr.Code != http.StatusBadRequest {
		t.Fatalf("unknown section bundle = %d, want 400", rr.Code)
	}
	queryReq := httptest.NewRequest(http.MethodPost, "/admin/bundle?passphrase=query-secret", bytes.NewReader(body))
	queryReq.RemoteAddr = "127.0.0.1:1234"
	queryReq.Header.Set("Authorization", "Bearer admin-role-key")
	queryRR := httptest.NewRecorder()
	h.ServeHTTP(queryRR, queryReq)
	if queryRR.Code != http.StatusBadRequest || strings.Contains(queryRR.Body.String(), "query-secret") {
		t.Fatalf("query passphrase = %d %s, want 400 without echo", queryRR.Code, queryRR.Body.String())
	}

	// Default export excludes logins, uses the requested passphrase, and is encrypted.
	rr := doReq("admin-role-key", "127.0.0.1:1234", nil, body)
	if rr.Code != http.StatusOK {
		t.Fatalf("bundle export = %d: %s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	raw := rr.Body.Bytes()
	if bytes.Contains(raw, []byte(pass)) || bytes.Contains(raw, []byte("openai-main")) || bytes.Contains(raw, []byte("sk-openai-test-secret")) {
		t.Fatal("encrypted bundle leaked plaintext")
	}
	b, err := bundle.Decode(raw, pass)
	if err != nil {
		t.Fatalf("decode bundle: %v", err)
	}
	for _, s := range b.Manifest.Sections {
		if s == "logins" {
			t.Fatalf("default remote bundle included logins: %v", b.Manifest.Sections)
		}
	}

	// Opt-in logins includes the profile credential file.
	optBody, _ := json.Marshal(setup.BundleExportRequest{Passphrase: pass, IncludeLogins: true})
	rr = doReq("admin-role-key", "127.0.0.1:1234", nil, optBody)
	if rr.Code != http.StatusOK {
		t.Fatalf("logins bundle export = %d: %s", rr.Code, rr.Body.String())
	}
	b, err = bundle.Decode(rr.Body.Bytes(), pass)
	if err != nil {
		t.Fatalf("decode logins bundle: %v", err)
	}
	foundLogin := false
	for _, f := range b.Manifest.Files {
		if f.Section == "logins" {
			foundLogin = true
		}
	}
	if !foundLogin {
		t.Fatalf("logins opt-in bundle has no login files: %v", b.Manifest.Sections)
	}

	// Proxied HTTPS is accepted.
	if rr := doReq("admin-role-key", "127.0.0.1:1234", map[string]string{"X-Forwarded-For": "203.0.113.10", "X-Forwarded-Proto": "https"}, body); rr.Code != http.StatusOK {
		t.Fatalf("proxied HTTPS bundle = %d, want 200: %s", rr.Code, rr.Body.String())
	}

	// The handler must never write the passphrase or secrets to logs.
	if logs := srv.Logs(); logs != nil {
		for _, e := range logs.Entries() {
			text := e.Message + " " + e.Error + " " + e.Path
			for _, secret := range []string{pass, "query-secret", "admin-role-key", "sk-openai-test-secret"} {
				if strings.Contains(text, secret) {
					t.Fatalf("secret %q leaked into log entry: %+v", secret, e)
				}
			}
		}
	}
	logPath := filepath.Join(dir, "logs", "apx.log")
	if rawLog, err := os.ReadFile(logPath); err == nil {
		for _, secret := range []string{pass, "query-secret", "admin-role-key", "sk-openai-test-secret"} {
			if strings.Contains(string(rawLog), secret) {
				t.Fatalf("secret %q leaked into %s", secret, logPath)
			}
		}
	}

	// Direct TLS server + FetchEncryptedBundle client round-trip.
	ts := httptest.NewTLSServer(h)
	t.Cleanup(ts.Close)
	pulled, err := setup.FetchEncryptedBundle(t.Context(), ts.Client(), ts.URL, "admin-role-key", setup.BundleExportRequest{Passphrase: pass})
	if err != nil {
		t.Fatalf("FetchEncryptedBundle: %v", err)
	}
	if _, err := bundle.Decode(pulled, pass); err != nil {
		t.Fatalf("decode pulled bundle: %v", err)
	}
	if _, err := setup.FetchEncryptedBundle(t.Context(), ts.Client(), ts.URL, "client-key", setup.BundleExportRequest{Passphrase: pass}); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("client key pull error = %v, want refused", err)
	}
}
