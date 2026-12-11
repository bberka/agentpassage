package gateway

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
)

func authTestServer(clock *time.Time) *Server {
	cfg := config.Default()
	cfg.Server.LocalKey = "admin-key"
	cfg.Server.APIKeys = []config.ClientKey{
		{ID: "client", Name: "client", Key: "client-key"},
		{ID: "dash", Name: "dash", Key: "dashboard-key", Role: config.KeyRoleDashboard},
	}
	s := &Server{cfg: cfg}
	s.authLimiter = newAuthLimiter(func() time.Time { return *clock })
	return s
}

func authCall(s *Server, wrap func(http.HandlerFunc) http.HandlerFunc, remote, key string) *httptest.ResponseRecorder {
	h := wrap(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.RemoteAddr = remote
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func TestAuthLimiterBlocksRepeatedBadKeys(t *testing.T) {
	clock := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	s := authTestServer(&clock)
	for i := 0; i < authMaxFailures; i++ {
		if rec := authCall(s, s.withAuth, "203.0.113.9:5000", "wrong"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d, want 401", i+1, rec.Code)
		}
	}
	rec := authCall(s, s.withAuth, "203.0.113.9:5000", "wrong")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("blocked status = %d, want 429", rec.Code)
	}
	wait, err := strconv.Atoi(rec.Header().Get("Retry-After"))
	if err != nil || wait <= 0 || wait > int(authBlockFor.Seconds()) {
		t.Fatalf("Retry-After = %q", rec.Header().Get("Retry-After"))
	}
	if rec := authCall(s, s.withAuth, "198.51.100.7:5000", "client-key"); rec.Code != http.StatusOK {
		t.Fatalf("other IP = %d, want 200", rec.Code)
	}
}

func TestAuthLimiterReleasesAfterBlock(t *testing.T) {
	clock := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	s := authTestServer(&clock)
	for i := 0; i < authMaxFailures; i++ {
		authCall(s, s.withAuth, "203.0.113.9:5000", "wrong")
	}
	clock = clock.Add(authBlockFor + time.Second)
	if rec := authCall(s, s.withAuth, "203.0.113.9:5000", "client-key"); rec.Code != http.StatusOK {
		t.Fatalf("after block = %d, want 200", rec.Code)
	}
}

func TestAuthLimiterValidKeyClearsFailures(t *testing.T) {
	clock := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	s := authTestServer(&clock)
	for i := 0; i < authMaxFailures-1; i++ {
		authCall(s, s.withAuth, "203.0.113.9:5000", "wrong")
	}
	if rec := authCall(s, s.withAuth, "203.0.113.9:5000", "client-key"); rec.Code != http.StatusOK {
		t.Fatalf("valid key = %d, want 200", rec.Code)
	}
	for i := 0; i < authMaxFailures-1; i++ {
		if rec := authCall(s, s.withAuth, "203.0.113.9:5000", "wrong"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d after clear = %d, want 401", i+1, rec.Code)
		}
	}
}

func TestAdminAuthFailuresCount(t *testing.T) {
	clock := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	s := authTestServer(&clock)
	for i := 0; i < authMaxFailures; i++ {
		if rec := authCall(s, s.withAdminAuth, "203.0.113.9:5000", "client-key"); rec.Code != http.StatusForbidden {
			t.Fatalf("attempt %d = %d, want 403", i+1, rec.Code)
		}
	}
	if rec := authCall(s, s.withAdminAuth, "203.0.113.9:5000", "admin-key"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("blocked admin = %d, want 429", rec.Code)
	}
}

func TestClientIPTrustsProxyHeadersOnlyFromLoopback(t *testing.T) {
	cases := []struct {
		name   string
		remote string
		cf     string
		xff    string
		want   string
	}{
		{"loopback uses CF", "127.0.0.1:5000", "198.51.100.4", "203.0.113.1, 10.0.0.1", "198.51.100.4"},
		{"loopback falls back to XFF", "127.0.0.1:5000", "", "203.0.113.5, 10.0.0.1", "203.0.113.5"},
		{"ipv6 loopback uses CF", "[::1]:5000", "198.51.100.6", "", "198.51.100.6"},
		{"remote ignores spoofed headers", "192.0.2.50:5000", "198.51.100.7", "203.0.113.8", "192.0.2.50"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		req.RemoteAddr = tc.remote
		if tc.cf != "" {
			req.Header.Set("CF-Connecting-IP", tc.cf)
		}
		if tc.xff != "" {
			req.Header.Set("X-Forwarded-For", tc.xff)
		}
		if got := clientIP(req); got != tc.want {
			t.Errorf("%s: clientIP = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestAuthLimiterMapIsBounded(t *testing.T) {
	clock := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	l := newAuthLimiter(func() time.Time { return clock })
	l.maxEntries = 32
	for i := 0; i < 500; i++ {
		l.recordFailure("198.51.100." + strconv.Itoa(i))
	}
	l.mu.Lock()
	size := len(l.failures)
	l.mu.Unlock()
	if size > l.maxEntries {
		t.Fatalf("map size = %d, want <= %d", size, l.maxEntries)
	}
}

func TestDashboardReadAuthFailuresCount(t *testing.T) {
	clock := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	s := authTestServer(&clock)
	for i := 0; i < authMaxFailures; i++ {
		if rec := authCall(s, s.withDashboardReadAuth, "203.0.113.9:5000", "client-key"); rec.Code != http.StatusForbidden {
			t.Fatalf("attempt %d = %d, want 403", i+1, rec.Code)
		}
	}
	if rec := authCall(s, s.withDashboardReadAuth, "203.0.113.9:5000", "dashboard-key"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("blocked dashboard key = %d, want 429", rec.Code)
	}
	if rec := authCall(s, s.withDashboardReadAuth, "198.51.100.7:5000", "dashboard-key"); rec.Code != http.StatusOK {
		t.Fatalf("dashboard key from another IP = %d, want 200", rec.Code)
	}
}

func TestAuthLimiterExemptsDirectLoopbackButStillBlocksProxiedClients(t *testing.T) {
	clock := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	s := authTestServer(&clock)

	// Direct IPv4 and IPv6 loopback should never be locked out, even after
	// more than authMaxFailures bad attempts.
	for _, remote := range []string{"127.0.0.1:5000", "[::1]:5000"} {
		for i := 0; i < authMaxFailures+3; i++ {
			if rec := authCall(s, s.withDashboardReadAuth, remote, "wrong"); rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s attempt %d = %d, want 401", remote, i+1, rec.Code)
			}
		}
		if rec := authCall(s, s.withDashboardReadAuth, remote, "admin-key"); rec.Code != http.StatusOK {
			t.Fatalf("%s valid key after bad attempts = %d, want 200", remote, rec.Code)
		}
	}

	// Traffic arriving via a local proxy (cloudflared) with CF-Connecting-IP
	// resolves to the remote IP and must still be rate-limited.
	callProxied := func(key string) *httptest.ResponseRecorder {
		h := s.withDashboardReadAuth(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
		req := httptest.NewRequest(http.MethodGet, "/admin/usage", nil)
		req.RemoteAddr = "127.0.0.1:5000"
		req.Header.Set("CF-Connecting-IP", "203.0.113.42")
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		h(rec, req)
		return rec
	}
	for i := 0; i < authMaxFailures; i++ {
		if rec := callProxied("wrong"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("proxied attempt %d = %d, want 401", i+1, rec.Code)
		}
	}
	if rec := callProxied("admin-key"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("proxied blocked status = %d, want 429", rec.Code)
	}
}

func TestAuthRateLimitRejectsSpoofedForwardedHeaders(t *testing.T) {
	cases := []struct {
		name   string
		remote string
		cf     string
		xffs   []string
		want   string
	}{
		{"remote cannot downgrade via XFF", "192.0.2.50:5000", "", []string{"127.0.0.1"}, "192.0.2.50"},
		{"remote cannot downgrade via CF", "192.0.2.50:5000", "::1", nil, "192.0.2.50"},
		{"loopback proxy ignores spoofed leftmost loopback", "127.0.0.1:5000", "", []string{"127.0.0.1, 203.0.113.9"}, "203.0.113.9"},
		{"loopback proxy ignores rotated leftmost IP", "127.0.0.1:5000", "", []string{"198.51.100.1, 203.0.113.9"}, "203.0.113.9"},
		{"loopback proxy uses rightmost XFF header line", "127.0.0.1:5000", "", []string{"127.0.0.1", "203.0.113.9"}, "203.0.113.9"},
		{"loopback ignores loopback CF and falls back to XFF", "127.0.0.1:5000", "127.0.0.1", []string{"203.0.113.9"}, "203.0.113.9"},
		{"loopback ignores private CF", "127.0.0.1:5000", "10.0.0.5", nil, "127.0.0.1"},
		{"loopback ignores unparseable CF", "127.0.0.1:5000", "not-an-ip", nil, "127.0.0.1"},
		{"loopback ignores only-loopback XFF", "127.0.0.1:5000", "", []string{"127.0.0.1"}, "127.0.0.1"},
		{"loopback ignores only-private XFF", "127.0.0.1:5000", "", []string{"10.0.0.5, 192.168.1.10"}, "127.0.0.1"},
		{"loopback ignores unparseable XFF", "127.0.0.1:5000", "", []string{"garbage"}, "127.0.0.1"},
		{"loopback accepts Tailscale CGNAT XFF", "127.0.0.1:5000", "", []string{"100.64.0.12"}, "100.64.0.12"},
		{"ipv6 loopback ignores spoofed ipv6 loopback", "[::1]:5000", "", []string{"::1, 2001:db8::1"}, "2001:db8::1"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		req.RemoteAddr = tc.remote
		if tc.cf != "" {
			req.Header.Set("CF-Connecting-IP", tc.cf)
		}
		for _, xff := range tc.xffs {
			req.Header.Add("X-Forwarded-For", xff)
		}
		if got := clientIP(req); got != tc.want {
			t.Errorf("%s: clientIP = %q, want %q", tc.name, got, tc.want)
		}
	}

	// End-to-end: a non-loopback peer spoofing loopback headers is still blocked.
	clock := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	s := authTestServer(&clock)
	h := s.withAuth(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	for i := 0; i < authMaxFailures; i++ {
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		req.RemoteAddr = "198.51.100.20:5000"
		req.Header.Set("X-Forwarded-For", "127.0.0.1")
		req.Header.Set("CF-Connecting-IP", "::1")
		req.Header.Set("Authorization", "Bearer wrong")
		rec := httptest.NewRecorder()
		h(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("spoofed remote attempt %d = %d, want 401", i+1, rec.Code)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.RemoteAddr = "198.51.100.20:5000"
	req.Header.Set("X-Forwarded-For", "127.0.0.1")
	req.Header.Set("Authorization", "Bearer client-key")
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("spoofed remote blocked status = %d, want 429", rec.Code)
	}

	// End-to-end: a proxied client rotating leftmost XFF values is still blocked
	// under its rightmost real IP appended by the proxy.
	for i := 0; i < authMaxFailures; i++ {
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		req.RemoteAddr = "127.0.0.1:5000"
		req.Header.Set("X-Forwarded-For", "198.51.100."+strconv.Itoa(i+1)+", 203.0.113.77")
		req.Header.Set("Authorization", "Bearer wrong")
		rec := httptest.NewRecorder()
		h(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("rotated XFF attempt %d = %d, want 401", i+1, rec.Code)
		}
	}
	req = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.RemoteAddr = "127.0.0.1:5000"
	req.Header.Set("X-Forwarded-For", "127.0.0.1, 203.0.113.77")
	req.Header.Set("Authorization", "Bearer client-key")
	rec = httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("rotated XFF blocked status = %d, want 429", rec.Code)
	}
}
