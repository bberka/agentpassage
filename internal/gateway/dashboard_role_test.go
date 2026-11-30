package gateway_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/secrets"
)

func dashboardGateway(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Server.LocalKey = "admin-key"
	cfg.Server.APIKeys = []config.ClientKey{
		{ID: "dash", Name: "dash", Key: "dashboard-key", Role: config.KeyRoleDashboard},
		{ID: "laptop", Name: "laptop", Key: "client-key", Role: config.KeyRoleClient},
	}
	reg, _ := descriptors.LoadRegistry(dir)
	srv := gateway.New(dir, cfg, secrets.NewFileOnly(dir), reg, nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts.URL
}

func TestDashboardKeyReadOnlyAccess(t *testing.T) {
	url := dashboardGateway(t)

	reads := []string{"/admin/usage", "/admin/state", "/admin/health", "/admin/quota"}
	for _, path := range reads {
		if status, out := call(t, "GET", url+path, "dashboard-key", ""); status != http.StatusOK {
			t.Errorf("dashboard key GET %s = %d, want 200: %s", path, status, out)
		}
		if status, out := call(t, "GET", url+path, "client-key", ""); status != http.StatusForbidden {
			t.Errorf("client key GET %s = %d, want 403: %s", path, status, out)
		}
	}

	writes := []struct{ method, path, body string }{
		{"POST", "/admin/reload", ""},
		{"POST", "/admin/quota/refresh", ""},
		{"GET", "/admin/logs", ""},
		{"POST", "/v1/chat/completions", `{"model":"deepseek/chat","messages":[{"role":"user","content":"hi"}]}`},
	}
	for _, tc := range writes {
		if status, out := call(t, tc.method, url+tc.path, "dashboard-key", tc.body); status != http.StatusForbidden {
			t.Errorf("dashboard key %s %s = %d, want 403: %s", tc.method, tc.path, status, out)
		}
	}
}

func TestAdminKeyKeepsDashboardAndAdminAccess(t *testing.T) {
	url := dashboardGateway(t)
	for _, path := range []string{"/admin/usage", "/admin/state", "/admin/health", "/admin/quota", "/admin/logs"} {
		if status, out := call(t, "GET", url+path, "admin-key", ""); status != http.StatusOK {
			t.Errorf("admin key GET %s = %d, want 200: %s", path, status, out)
		}
	}
	for _, path := range []string{"/admin/quota/refresh", "/admin/health/check", "/admin/reload"} {
		if status, out := call(t, "POST", url+path, "admin-key", ""); status != http.StatusOK {
			t.Errorf("admin key POST %s = %d, want 200: %s", path, status, out)
		}
	}
}
