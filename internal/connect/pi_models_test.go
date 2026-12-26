package connect

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/router"
)

func TestInferPiModelSpec(t *testing.T) {
	tests := []struct {
		name          string
		id            string
		entry         *router.ModelEntry
		wantContext   int
		wantMaxTokens int
		wantReasoning bool
	}{
		{
			name:          "opencode-go deepseek v4.1 flash",
			id:            "opencode-go/deepseek-v4.1-flash",
			wantContext:   1048576,
			wantMaxTokens: 32768,
			wantReasoning: true,
		},
		{
			name:          "vercel deepseek v4.1 flash 1214",
			id:            "vercel-token-pass/deepseek/deepseek-v4.1-flash-1214",
			wantContext:   1048576,
			wantMaxTokens: 262144,
			wantReasoning: true,
		},
		{
			name:          "deepseek chat non-reasoning",
			id:            "deepseek/deepseek-chat",
			wantContext:   128000,
			wantMaxTokens: 8192,
			wantReasoning: false,
		},
		{
			name:          "openrouter deepseek r1 free tag",
			id:            "openrouter/deepseek/deepseek-r1:free",
			wantContext:   128000,
			wantMaxTokens: 16384,
			wantReasoning: true,
		},
		{
			name:          "claude opus",
			id:            "agy/claude-opus-5-5",
			wantContext:   200000,
			wantMaxTokens: 16384,
			wantReasoning: true,
		},
		{
			name:          "gpt-5 series",
			id:            "codex/gpt-5.4-mini",
			wantContext:   272000,
			wantMaxTokens: 32768,
			wantReasoning: true,
		},
		{
			name:          "gemini 3.8 flash",
			id:            "google/gemini-3.8-flash",
			wantContext:   200000,
			wantMaxTokens: 16384,
			wantReasoning: true,
		},
		{
			name:          "nvidia kimi k3.1 pro",
			id:            "nvidia/moonshotai/kimi-k3.1-pro",
			wantContext:   128000,
			wantMaxTokens: 16384,
			wantReasoning: true,
		},
		{
			name:          "unknown custom model gets safe fallback",
			id:            "custom/my-local-model",
			wantContext:   128000,
			wantMaxTokens: 8192,
			wantReasoning: false,
		},
		{
			name:          "efforts on entry enables reasoning",
			id:            "custom/my-local-model",
			entry:         &router.ModelEntry{ID: "custom/my-local-model", Efforts: []string{"low", "high"}},
			wantContext:   128000,
			wantMaxTokens: 8192,
			wantReasoning: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := inferPiModelSpec(tc.id, nil, tc.entry)
			if got.ContextWindow != tc.wantContext || got.MaxTokens != tc.wantMaxTokens || got.Reasoning != tc.wantReasoning {
				t.Fatalf("inferPiModelSpec(%q) = %+v, want {ContextWindow:%d MaxTokens:%d Reasoning:%v}",
					tc.id, got, tc.wantContext, tc.wantMaxTokens, tc.wantReasoning)
			}
		})
	}
}

func TestInferPiModelSpecRespectsAccountContextWindowOverride(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{ID: "a1", Enabled: true, Kind: config.KindAPIKey, ContextWindow: 65536},
		{ID: "a2", Enabled: true, Kind: config.KindAPIKey, ContextWindow: 32768},
		{ID: "a3", Enabled: false, Kind: config.KindAPIKey, ContextWindow: 8192},
	}
	entry := &router.ModelEntry{
		ID:         "opencode-go/deepseek-v4.1-flash",
		AccountIDs: []string{"a1", "a2", "a3"},
	}

	// Minimum positive window across enabled backing accounts wins (32768, ignoring disabled a3).
	// deepseek-v4.1-flash defaults to 32768 max output tokens, which clamps to 32768/4 = 8192.
	got := inferPiModelSpec(entry.ID, cfg, entry)
	if got.ContextWindow != 32768 {
		t.Fatalf("ContextWindow = %d, want 32768", got.ContextWindow)
	}
	if got.MaxTokens != 8192 {
		t.Fatalf("MaxTokens = %d, want 8192", got.MaxTokens)
	}

	// If account ContextWindow is smaller than default MaxTokens, MaxTokens is clamped below ContextWindow.
	cfg.Accounts[1].ContextWindow = 8192
	got = inferPiModelSpec(entry.ID, cfg, entry)
	if got.ContextWindow != 8192 {
		t.Fatalf("ContextWindow = %d, want 8192", got.ContextWindow)
	}
	if got.MaxTokens >= got.ContextWindow || got.MaxTokens <= 0 {
		t.Fatalf("expected clamped MaxTokens < ContextWindow, got MaxTokens=%d ContextWindow=%d", got.MaxTokens, got.ContextWindow)
	}
}

func TestInferPiModelSpecUsesModelMetaLimits(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{
			ID:      "v1",
			Enabled: true,
			Kind:    config.KindAPIKey,
			ModelMeta: map[string]config.ModelMeta{
				"vendor/model-x": {ContextWindow: 500000, MaxTokens: 64000},
			},
		},
		{
			ID:      "v2",
			Enabled: true,
			Kind:    config.KindAPIKey,
			ModelMeta: map[string]config.ModelMeta{
				"vendor/model-x": {ContextWindow: 1000000, MaxTokens: 128000},
			},
		},
	}
	entry := &router.ModelEntry{
		ID:         "pool/vendor/model-x",
		Upstream:   "vendor/model-x",
		AccountIDs: []string{"v1", "v2"},
	}
	got := inferPiModelSpec(entry.ID, cfg, entry)
	if got.ContextWindow != 500000 || got.MaxTokens != 64000 {
		t.Fatalf("got %+v, want {ContextWindow:500000 MaxTokens:64000}", got)
	}

	// Explicit per-account ContextWindow overrides ModelMeta.
	cfg.Accounts[0].ContextWindow = 250000
	got = inferPiModelSpec(entry.ID, cfg, entry)
	if got.ContextWindow != 250000 {
		t.Fatalf("ContextWindow = %d, want 250000", got.ContextWindow)
	}
}

func TestPiModelsJSONPopulatesLimitsInConnectAndHarness(t *testing.T) {
	cfg := config.Default()
	cfg.Server.LocalKey = "apx_test_local"
	cfg.Accounts = []config.AccountConfig{
		{
			ID:      "go1",
			Name:    "bb",
			Kind:    config.KindAPIKey,
			Backend: "opencode-go",
			Enabled: true,
			Models:  []string{"deepseek-v4.1-flash"},
		},
	}
	catalog := []router.ModelEntry{
		{
			ID:          "opencode-go/deepseek-v4.1-flash",
			DisplayName: "OpenCode Go DeepSeek V4.1 Flash",
			Backend:     "opencode-go",
			Kind:        config.KindAPIKey,
			AccountIDs:  []string{"go1"},
		},
	}

	assertPiModelsFile := func(t *testing.T, path string) {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		var doc struct {
			Providers map[string]struct {
				Models []struct {
					ID            string `json:"id"`
					Name          string `json:"name"`
					ContextWindow int    `json:"contextWindow"`
					MaxTokens     int    `json:"maxTokens"`
					Reasoning     *bool  `json:"reasoning"`
				} `json:"models"`
			} `json:"providers"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal %s: %v", path, err)
		}
		apxProv, ok := doc.Providers["apx"]
		if !ok || len(apxProv.Models) != 1 {
			t.Fatalf("expected 1 model in providers.apx, got %+v", doc.Providers["apx"])
		}
		m := apxProv.Models[0]
		if m.ID != "opencode-go/deepseek-v4.1-flash" {
			t.Fatalf("id = %q", m.ID)
		}
		if m.ContextWindow != 1048576 {
			t.Fatalf("contextWindow = %d, want 1048576", m.ContextWindow)
		}
		if m.MaxTokens != 32768 {
			t.Fatalf("maxTokens = %d, want 32768", m.MaxTokens)
		}
		if m.Reasoning == nil || !*m.Reasoning {
			t.Fatalf("reasoning = %v, want true", m.Reasoning)
		}
	}

	t.Run("ApplyAtPath pi", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "models.json")
		if _, err := ApplyAtPath(Target{ID: "pi"}, path, cfg, catalog, true); err != nil {
			t.Fatalf("ApplyAtPath: %v", err)
		}
		assertPiModelsFile(t, path)
	})

	t.Run("SyncHarnessConfig pi", func(t *testing.T) {
		path := HarnessManagedConfigPath(config.APIKeyHarnessPi, t.TempDir())
		if _, err := SyncHarnessConfig(HarnessSyncOptions{
			Harness:    config.APIKeyHarnessPi,
			ConfigPath: path,
			BaseURL:    "http://127.0.0.1:8787/v1",
			Config:     cfg,
			Models:     catalog,
			Apply:      true,
		}); err != nil {
			t.Fatalf("SyncHarnessConfig: %v", err)
		}
		assertPiModelsFile(t, path)
	})
}
