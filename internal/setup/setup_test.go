package setup

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/secrets"
)

func TestNormalizeAndValidateExportURL(t *testing.T) {
	cases := []struct {
		raw       string
		wantBase  string
		wantV1    string
		wantValid bool
	}{
		{"https://apx.example.com", "https://apx.example.com", "https://apx.example.com/v1", true},
		{"https://apx.example.com/", "https://apx.example.com", "https://apx.example.com/v1", true},
		{"https://apx.example.com/v1", "https://apx.example.com", "https://apx.example.com/v1", true},
		{"https://apx.example.com/v1/", "https://apx.example.com", "https://apx.example.com/v1", true},
		{"http://127.0.0.1:8787", "http://127.0.0.1:8787", "http://127.0.0.1:8787/v1", true},
		{"http://localhost:8787/v1", "http://localhost:8787", "http://localhost:8787/v1", true},
		{"http://[::1]:8787", "http://[::1]:8787", "http://[::1]:8787/v1", true},
		{"http://192.168.1.20:8787", "http://192.168.1.20:8787", "http://192.168.1.20:8787/v1", false},
		{"http://apx.example.com", "http://apx.example.com", "http://apx.example.com/v1", false},
	}

	for _, tc := range cases {
		base, v1, err := NormalizeGatewayURL(tc.raw)
		if err != nil {
			t.Fatalf("NormalizeGatewayURL(%q) unexpected error: %v", tc.raw, err)
		}
		if base != tc.wantBase || v1 != tc.wantV1 {
			t.Errorf("NormalizeGatewayURL(%q) = (%q, %q), want (%q, %q)", tc.raw, base, v1, tc.wantBase, tc.wantV1)
		}
		err = ValidateExportURL(tc.raw)
		if tc.wantValid && err != nil {
			t.Errorf("ValidateExportURL(%q) unexpected error: %v", tc.raw, err)
		}
		if !tc.wantValid && err == nil {
			t.Errorf("ValidateExportURL(%q) expected error for non-HTTPS remote URL", tc.raw)
		}
	}
}

func TestBuildExportSanitizesAndGatesAPIKeys(t *testing.T) {
	dir := t.TempDir()
	store := secrets.NewFileOnly(dir)
	if err := store.Set("openai-main", "sk-secret-openai-key"); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("claude-main", "should-never-export-acp"); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Server.LocalKey = "apx-local-secret"
	cfg.Server.APIKeys = []config.ClientKey{{ID: "k1", Name: "laptop", Key: "apx-client-secret", Role: config.KeyRoleClient}}
	cfg.UI.OnboardingComplete = true
	cfg.Accounts = []config.AccountConfig{
		{ID: "openai-main", Name: "main", Kind: config.KindAPIKey, Backend: "openai", Enabled: true, Models: []string{"gpt-4o"}},
		{ID: "claude-main", Name: "main", Kind: config.KindACP, Backend: "claude-acp", Enabled: true, UseHostProfile: true, Models: []string{"claude-sonnet-4-6"}},
	}

	withoutKeys := BuildExport(cfg, store, "test-ver", false)
	if withoutKeys.Config.Server.LocalKey != "" || len(withoutKeys.Config.Server.APIKeys) != 0 {
		t.Fatalf("expected server keys stripped from export")
	}
	if len(withoutKeys.APIKeyAccounts) != 1 || withoutKeys.APIKeyAccounts[0].ID != "openai-main" {
		t.Fatalf("unexpected api_key_accounts: %+v", withoutKeys.APIKeyAccounts)
	}
	if len(withoutKeys.APIKeys) != 0 {
		t.Fatalf("expected no API key values when includeAPIKeys=false, got %d", len(withoutKeys.APIKeys))
	}
	if withoutKeys.Config.Accounts[1].UseHostProfile {
		t.Fatalf("expected UseHostProfile reset in export")
	}

	withKeys := BuildExport(cfg, store, "test-ver", true)
	if withKeys.APIKeys["openai-main"] != "sk-secret-openai-key" {
		t.Fatalf("expected openai API key exported when includeAPIKeys=true")
	}
	if _, leaked := withKeys.APIKeys["claude-main"]; leaked {
		t.Fatalf("ACP account secret must never be exported")
	}
}

func TestInspectAndApplyCopy(t *testing.T) {
	existingDir := t.TempDir()
	missingDir := filepath.Join(existingDir, "does-not-exist")

	bundle := &ExportBundle{
		Version: "1.0",
		Config: config.Config{
			UI:      config.UIConfig{Theme: "nord"},
			Privacy: config.PrivacyConfig{Enabled: true, RedactEmails: true},
			Models:  []config.ModelOverride{{ID: "gpt-4o", Alias: "fast"}},
			Routing: []config.RoutingRule{{Pattern: "gpt-*", Strategy: config.StrategyFailover}},
			Accounts: []config.AccountConfig{
				{
					ID:                   "openai-main",
					Name:                 "main",
					Kind:                 config.KindAPIKey,
					Backend:              "openai",
					Enabled:              true,
					Models:               []string{"gpt-4o"},
					StartCommand:         []string{"llama-server", "--port", "8080"},
					StopCommand:          []string{"pkill", "llama-server"},
					StopAfterIdleSeconds: 300,
				},
				{
					ID:             "claude-main",
					Name:           "main",
					Kind:           config.KindACP,
					Backend:        "claude-acp",
					Enabled:        true,
					UseHostProfile: true,
					DefaultCwd:     missingDir,
					SandboxFolders: []string{existingDir, missingDir},
					Models:         []string{"claude-sonnet-4-6"},
				},
				{
					ID:            "custom-acp-tool",
					Name:          "tool",
					Kind:          config.KindACP,
					Backend:       "custom-acp",
					Enabled:       true,
					CustomCommand: []string{"/opt/my-agent", "--acp"},
				},
			},
		},
		APIKeyAccounts: []APIKeyAccountInfo{{ID: "openai-main", Name: "main", Backend: "openai"}},
		APIKeys:        map[string]string{"openai-main": "sk-copied-key"},
	}

	sum := InspectImport(bundle)
	if sum.TotalAccounts != 3 || sum.APIKeyAccountCount != 1 || len(sum.SubscriptionAccounts) != 2 {
		t.Fatalf("unexpected account summary: %+v", sum)
	}
	if len(sum.Commands) != 3 {
		t.Fatalf("expected 3 commands (start, stop, custom), got %d: %+v", len(sum.Commands), sum.Commands)
	}
	missing := sum.MissingPaths()
	if len(missing) != 2 {
		t.Fatalf("expected 2 missing paths, got %d: %+v", len(missing), missing)
	}

	// Apply with EnableSubscriptions=false, AllowCommands=false, CopyAPIKeys=false.
	dstDir := t.TempDir()
	dstStore := secrets.NewFileOnly(dstDir)
	cur := config.Default()
	cur.Server.LocalKey = "keep-local-key"
	cur.Server.Port = 9999

	res, err := ApplyCopy(cur, bundle, dstStore, ApplyCopyOptions{
		DataDir:             dstDir,
		EnableSubscriptions: false,
		AllowCommands:       false,
		CopyAPIKeys:         false,
	})
	if err != nil {
		t.Fatalf("ApplyCopy error: %v", err)
	}
	if cur.Server.LocalKey != "keep-local-key" || cur.Server.Port != 9999 {
		t.Fatalf("local server settings were overwritten: %+v", cur.Server)
	}
	if !cur.UI.OnboardingComplete || cur.UI.Theme != "nord" || !cur.Privacy.Enabled {
		t.Fatalf("settings not applied: ui=%+v privacy=%+v", cur.UI, cur.Privacy)
	}
	if res.CommandsStripped != 3 || res.APIKeysCopied != 0 || res.SubscriptionsDisabled != 2 {
		t.Fatalf("unexpected apply result: %+v", res)
	}
	openai := cur.FindAccount("openai-main")
	if len(openai.StartCommand) != 0 || len(openai.StopCommand) != 0 {
		t.Fatalf("expected commands stripped when AllowCommands=false")
	}
	claude := cur.FindAccount("claude-main")
	if claude.Enabled || claude.UseHostProfile {
		t.Fatalf("expected subscription account disabled and UseHostProfile=false: %+v", claude)
	}
	if _, err := dstStore.Get("openai-main"); !os.IsNotExist(err) {
		t.Fatalf("expected no API key written when CopyAPIKeys=false")
	}

	// Apply again with EnableSubscriptions=true, AllowCommands=true, CopyAPIKeys=true.
	res2, err := ApplyCopy(cur, bundle, dstStore, ApplyCopyOptions{
		DataDir:             dstDir,
		EnableSubscriptions: true,
		AllowCommands:       true,
		CopyAPIKeys:         true,
	})
	if err != nil {
		t.Fatalf("ApplyCopy(all) error: %v", err)
	}
	if res2.APIKeysCopied != 1 || res2.CommandsStripped != 0 || res2.SubscriptionsDisabled != 0 {
		t.Fatalf("unexpected apply2 result: %+v", res2)
	}
	if got, err := dstStore.Get("openai-main"); err != nil || got != "sk-copied-key" {
		t.Fatalf("expected API key copied to store, got %q err=%v", got, err)
	}
	if !cur.FindAccount("claude-main").Enabled {
		t.Fatalf("expected subscription account enabled when EnableSubscriptions=true")
	}
	if len(cur.FindAccount("openai-main").StartCommand) == 0 {
		t.Fatalf("expected start command preserved when AllowCommands=true")
	}
}

func TestApplyRemoteAPI(t *testing.T) {
	dir := t.TempDir()
	store := secrets.NewFileOnly(dir)
	cur := config.Default()

	acct, err := ApplyRemoteAPI(cur, store, RemoteAPIOptions{
		URL:    "https://host.tailnet.ts.net",
		APIKey: "apx-client-key",
		Name:   "home-apx",
		Models: []string{"openai/gpt-4o", "claude-acp/claude-sonnet-4-6"},
	})
	if err != nil {
		t.Fatalf("ApplyRemoteAPI error: %v", err)
	}
	if acct.Kind != config.KindAPIKey || acct.Backend != "custom" || acct.BaseURL != "https://host.tailnet.ts.net/v1" {
		t.Fatalf("unexpected remote account: %+v", acct)
	}
	if got, err := store.Get(acct.ID); err != nil || got != "apx-client-key" {
		t.Fatalf("expected remote API key stored, got %q err=%v", got, err)
	}
	if !cur.UI.OnboardingComplete {
		t.Fatalf("expected OnboardingComplete=true")
	}

	// Second remote with same name gets unique suffix.
	acct2, err := ApplyRemoteAPI(cur, store, RemoteAPIOptions{
		URL:    "https://host2.tailnet.ts.net/v1/",
		APIKey: "apx-client-key-2",
		Name:   "home-apx",
	})
	if err != nil {
		t.Fatalf("ApplyRemoteAPI(2) error: %v", err)
	}
	if acct2.ID == acct.ID || acct2.BaseURL != "https://host2.tailnet.ts.net/v1" {
		t.Fatalf("unexpected second remote account: %+v", acct2)
	}
}
