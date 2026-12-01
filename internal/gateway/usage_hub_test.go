package gateway

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFaviconEndpointsAndUsageHubLink(t *testing.T) {
	now := time.Now()
	srv := mediaGatewayServer(t, t.TempDir(), &now)
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/favicon.svg", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /favicon.svg status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "image/svg+xml") {
		t.Fatalf("GET /favicon.svg Content-Type = %q, want image/svg+xml", ct)
	}
	if !strings.Contains(rec.Body.String(), "<svg") {
		t.Fatalf("GET /favicon.svg body missing <svg: %q", rec.Body.String())
	}

	// Keep the embedded favicon in sync with the repository logo.
	repoLogo, err := os.ReadFile(filepath.Join("..", "..", "assets", "logo.svg"))
	if err != nil {
		t.Fatalf("read assets/logo.svg: %v", err)
	}
	if rec.Body.String() != string(repoLogo) {
		t.Errorf("GET /favicon.svg differs from assets/logo.svg")
	}

	ico := httptest.NewRecorder()
	h.ServeHTTP(ico, httptest.NewRequest(http.MethodGet, "/favicon.ico", nil))
	if ico.Code != http.StatusFound || ico.Header().Get("Location") != "/favicon.svg" {
		t.Fatalf("GET /favicon.ico = %d (%q), want 302 to /favicon.svg", ico.Code, ico.Header().Get("Location"))
	}

	hub := httptest.NewRecorder()
	h.ServeHTTP(hub, httptest.NewRequest(http.MethodGet, "/usage", nil))
	if hub.Code != http.StatusOK {
		t.Fatalf("GET /usage status = %d, want 200", hub.Code)
	}
	if !strings.Contains(hub.Body.String(), `<link rel="icon" type="image/svg+xml" href="/favicon.svg">`) {
		t.Errorf("GET /usage missing favicon link tag")
	}
}
