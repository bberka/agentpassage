package connect

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/router"
)

func TestSyncHarnessConfigPiPreservesUserConfigAndFiltersACPModels(t *testing.T) {
	dir := t.TempDir()
	path := HarnessManagedConfigPath(config.APIKeyHarnessPi, dir)
	if err := os.WriteFile(path, []byte(`{"providers":{"custom":{"baseUrl":"https://example.test/v1"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Server.LocalKey = "apx_test_local"
	cfg.Accounts = []config.AccountConfig{
		{ID: "ds", Name: "main", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, Models: []string{"deepseek-chat"}},
		{ID: "oc", Name: "default", Kind: config.KindACP, Backend: "opencode", Enabled: true, Models: []string{"opencode-go/kimi-k3"}},
	}
	catalog := []router.ModelEntry{
		{ID: "deepseek/deepseek-chat", DisplayName: "DeepSeek Chat", Backend: "deepseek", Kind: config.KindAPIKey, AccountIDs: []string{"ds"}},
		{ID: "opencode/opencode-go/kimi-k3", DisplayName: "OpenCode Kimi", Backend: "opencode", Kind: config.KindACP, AccountIDs: []string{"oc"}},
	}

	// Preview must not modify disk.
	preview, err := SyncHarnessConfig(HarnessSyncOptions{
		Harness:    config.APIKeyHarnessPi,
		ConfigPath: path,
		BaseURL:    "http://127.0.0.1:9999/v1",
		Config:     cfg,
		Models:     catalog,
		Apply:      false,
	})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if preview.Applied {
		t.Fatalf("expected Applied=false on preview")
	}

	// Apply must merge providers.apx, preserve providers.custom, create backup, and exclude ACP models.
	res, err := SyncHarnessConfig(HarnessSyncOptions{
		Harness:    config.APIKeyHarnessPi,
		ConfigPath: path,
		BaseURL:    "http://127.0.0.1:9999/v1",
		Config:     cfg,
		Models:     catalog,
		Apply:      true,
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !res.Applied || res.Backup == "" {
		t.Fatalf("expected Applied=true and backup path, got %+v", res)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	provs := doc["providers"].(map[string]any)
	if _, ok := provs["custom"]; !ok {
		t.Fatalf("expected unrelated provider 'custom' to be preserved")
	}
	apxProv := provs["apx"].(map[string]any)
	if apxProv["baseUrl"] != "http://127.0.0.1:9999/v1" {
		t.Fatalf("unexpected baseUrl: %v", apxProv["baseUrl"])
	}
	models := apxProv["models"].([]any)
	if len(models) != 1 {
		t.Fatalf("expected 1 api_key model, got %d: %v", len(models), models)
	}
	if models[0].(map[string]any)["id"] != "deepseek/deepseek-chat" {
		t.Fatalf("unexpected model entry: %v", models[0])
	}
}

func TestSyncHarnessConfigOpenCodePreservesUserConfig(t *testing.T) {
	dir := t.TempDir()
	path := HarnessManagedConfigPath(config.APIKeyHarnessOpenCode, dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"theme":"dark","provider":{"anthropic":{"name":"Anthropic"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Server.LocalKey = "apx_test_local"
	cfg.Accounts = []config.AccountConfig{
		{ID: "ds", Name: "main", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, Models: []string{"deepseek-chat"}},
	}

	res, err := SyncHarnessConfig(HarnessSyncOptions{
		Harness:    config.APIKeyHarnessOpenCode,
		ConfigPath: path,
		BaseURL:    "http://127.0.0.1:9999/v1",
		Config:     cfg,
		Apply:      true,
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !res.Applied {
		t.Fatalf("expected Applied=true")
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["theme"] != "dark" {
		t.Fatalf("expected unrelated top-level setting to be preserved")
	}
	provs := doc["provider"].(map[string]any)
	if _, ok := provs["anthropic"]; !ok {
		t.Fatalf("expected unrelated provider 'anthropic' to be preserved")
	}
	apxProv := provs["apx"].(map[string]any)
	models := apxProv["models"].(map[string]any)
	if _, ok := models["deepseek/deepseek-chat"]; !ok {
		t.Fatalf("expected deepseek/deepseek-chat in opencode models, got %v", models)
	}
}
