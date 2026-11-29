package gateway_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

// TestOpenCodeDuplicateModelsDiscoveryAndListing runs a fake OpenCode-style ACP agent
// next to a direct Ollama account. It checks the short listed ID, that the agent's
// copy of the direct model starts switched off, that the user's choice survives a
// refresh, and what /v1/models lists.
func TestOpenCodeDuplicateModelsDiscoveryAndListing(t *testing.T) {
	dataDir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Server.LocalKey = "apx-test-key"
	cfg.Accounts = []config.AccountConfig{
		{
			ID:            "opencode-main",
			Name:          "main",
			Kind:          config.KindACP,
			Backend:       "opencode",
			Enabled:       true,
			ExposeMode:    config.ExposePool,
			CustomCommand: []string{exe, "-test.run=TestHelperGatewayACPProcess"},
			CustomEnv:     map[string]string{"APX_TEST_GW_ACP_MODE": "opencode_catalog"},
		},
		{
			ID:         "ollama-local",
			Name:       "local",
			Kind:       config.KindAPIKey,
			Backend:    "ollama",
			Enabled:    true,
			ExposeMode: config.ExposePool,
			BaseURL:    "http://127.0.0.1:1/v1",
			AuthStyle:  config.AuthNone,
			Models:     []string{"dolphin-llama3:8b"},
		},
	}

	reg, _ := descriptors.LoadRegistry(dataDir)
	sec := secrets.NewFileOnly(dataDir)
	logs := logbuf.New(50, dataDir, sec.KnownSecrets)
	t.Cleanup(func() { _ = logs.Close() })
	srv := gateway.New(dataDir, cfg, sec, reg, logs)
	t.Cleanup(srv.ACP().Close)

	refresh := func() {
		t.Helper()
		if _, err := srv.CheckHealthNow(context.Background(), "opencode-main"); err != nil {
			t.Fatalf("CheckHealthNow: %v", err)
		}
	}
	savedAgent := func() config.AccountConfig {
		t.Helper()
		saved, _, err := config.Load(dataDir)
		if err != nil {
			t.Fatalf("config.Load: %v", err)
		}
		acct := saved.FindAccount("opencode-main")
		if acct == nil {
			t.Fatal("opencode-main missing from saved config")
		}
		return *acct
	}
	listed := func() []string {
		t.Helper()
		ts := httptest.NewServer(srv.Handler())
		defer ts.Close()
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/models", nil)
		req.Header.Set("Authorization", "Bearer apx-test-key")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET /v1/models: %v", err)
		}
		defer res.Body.Close()
		var body struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
			t.Fatalf("decode /v1/models: %v", err)
		}
		ids := make([]string, 0, len(body.Data))
		for _, m := range body.Data {
			ids = append(ids, m.ID)
		}
		return ids
	}

	refresh()
	acct := savedAgent()
	if !slices.Contains(acct.Models, "opencode/beam-free") {
		t.Fatalf("agent model opencode/beam-free not enabled: Models=%v", acct.Models)
	}
	if !slices.Contains(acct.DisabledModels, "ollama/dolphin-llama3:8b") || slices.Contains(acct.Models, "ollama/dolphin-llama3:8b") {
		t.Fatalf("duplicate should start off: Models=%v Disabled=%v", acct.Models, acct.DisabledModels)
	}

	ids := listed()
	if !slices.Contains(ids, "opencode/beam-free") {
		t.Fatalf("/v1/models missing short ID opencode/beam-free: %v", ids)
	}
	if slices.Contains(ids, "opencode/opencode/beam-free") {
		t.Fatalf("/v1/models still lists the doubled ID: %v", ids)
	}
	if slices.Contains(ids, "opencode/ollama/dolphin-llama3:8b") {
		t.Fatalf("switched-off duplicate listed in /v1/models: %v", ids)
	}
	if !slices.Contains(ids, "ollama/dolphin-llama3:8b") {
		t.Fatalf("direct Ollama model missing from /v1/models: %v", ids)
	}

	// A fresh load from disk, as after an apx restart, must still have the
	// duplicate switched off. Memory and file must agree.
	fromDisk, _, err := config.Load(dataDir)
	if err != nil {
		t.Fatalf("config.Load after refresh: %v", err)
	}
	if err := srv.ReloadConfig(fromDisk); err != nil {
		t.Fatalf("ReloadConfig from disk: %v", err)
	}
	reloaded := srv.Config().FindAccount("opencode-main")
	if reloaded == nil || slices.Contains(reloaded.Models, "ollama/dolphin-llama3:8b") {
		t.Fatalf("duplicate came back on after reloading from disk: %+v", reloaded)
	}

	// Switched-off duplicates are refused, not rerouted to the direct account.
	if _, err := srv.Router().Resolve("opencode/ollama/dolphin-llama3:8b"); err == nil {
		t.Fatal("request to switched-off duplicate should fail")
	}

	// The user switches it on; a refresh must not switch it back off.
	cfg2 := srv.Config()
	for i := range cfg2.Accounts {
		if cfg2.Accounts[i].ID == "opencode-main" {
			cfg2.Accounts[i].SetModelEnabled("ollama/dolphin-llama3:8b", true)
		}
	}
	if err := srv.ReloadConfig(cfg2); err != nil {
		t.Fatalf("ReloadConfig: %v", err)
	}
	refresh()
	acct = savedAgent()
	if !slices.Contains(acct.Models, "ollama/dolphin-llama3:8b") || slices.Contains(acct.DisabledModels, "ollama/dolphin-llama3:8b") {
		t.Fatalf("user's explicit on was overridden by refresh: Models=%v Disabled=%v", acct.Models, acct.DisabledModels)
	}
	if !slices.Contains(listed(), "opencode/ollama/dolphin-llama3:8b") {
		t.Fatal("switched-on duplicate should be listed")
	}
}
