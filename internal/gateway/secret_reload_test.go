package gateway_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

// A key replaced by another process (the CLI) must reach a running gateway
// when it reloads its config, as an `apx acp` bridge does on a config change.
func TestReloadConfigPicksUpAKeyReplacedByAnotherProcess(t *testing.T) {
	testReplacedKeyReachesGateway(t, func(gw *gateway.Server, cfg *config.Config) error {
		return gw.ReloadConfig(cfg)
	})
}

func TestApplyLoadedConfigPicksUpAKeyReplacedByAnotherProcess(t *testing.T) {
	testReplacedKeyReachesGateway(t, func(gw *gateway.Server, cfg *config.Config) error {
		gw.ApplyLoadedConfig(cfg)
		return nil
	})
}

func testReplacedKeyReachesGateway(t *testing.T, reload func(*gateway.Server, *config.Config) error) {
	t.Helper()
	var seen atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer upstream.Close()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Server.LocalKey = "apx_local_test_key"
	cfg.Alerts.Enabled = false
	cfg.Alerts.Desktop = false
	cfg.Accounts = []config.AccountConfig{
		{ID: "p1", Name: "main", Kind: config.KindAPIKey, Backend: "prov", Enabled: true, BaseURL: upstream.URL + "/v1", AuthStyle: config.AuthBearer, Models: []string{"m"}, MaxConcurrency: 4},
	}
	if err := config.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	sec := secrets.NewFileOnly(dir)
	if err := sec.Set("p1", "old-key"); err != nil {
		t.Fatal(err)
	}
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	defer logs.Close()
	gw := gateway.New(dir, cfg, sec, reg, logs)
	ts := httptest.NewServer(gw.Handler())
	defer ts.Close()

	ask := func() string {
		t.Helper()
		req, _ := http.NewRequest("POST", ts.URL+"/v1/chat/completions", bytes.NewBufferString(`{"model":"prov/m","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer "+cfg.Server.LocalKey)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("status %d", res.StatusCode)
		}
		got, _ := seen.Load().(string)
		return got
	}
	if got := ask(); got != "Bearer old-key" {
		t.Fatalf("first request sent %q", got)
	}

	// A second process writes the new key, then the gateway reloads its config.
	if err := secrets.NewFileOnly(dir).Set("p1", "new-key"); err != nil {
		t.Fatal(err)
	}
	if err := reload(gw, cfg); err != nil {
		t.Fatal(err)
	}
	if got := ask(); got != "Bearer new-key" {
		t.Fatalf("after reload the gateway sent %q, want the replaced key", got)
	}
}
