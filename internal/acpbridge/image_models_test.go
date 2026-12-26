package acpbridge

import (
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

func TestACPModelOptionsExcludeImageModels(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{
			ID:      "comfyui-local",
			Name:    "local",
			Kind:    config.KindAPIKey,
			Backend: "comfyui",
			Enabled: true,
			Models:  []string{"sdxl"},
		},
		{
			ID:      "openai-main",
			Name:    "main",
			Kind:    config.KindAPIKey,
			Backend: "openai",
			Enabled: true,
			Models:  []string{"gpt-4o", "dall-e-3", "text-embedding-3-small"},
		},
	}

	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(20, dir, sec.KnownSecrets)
	defer logs.Close()
	gw := gateway.New(dir, cfg, sec, reg, logs)
	t.Cleanup(func() { _ = gw.Usage().Close() })
	srv := New(gw)

	// Default selection should skip image models and pick openai/gpt-4o.
	_, avail, cur, _ := srv.buildModelOptions("", "", "")
	if cur != "openai/gpt-4o" {
		t.Fatalf("default model = %q, want openai/gpt-4o", cur)
	}
	for _, m := range avail {
		if m["modelId"] == "comfyui/sdxl" || m["modelId"] == "openai/dall-e-3" || m["modelId"] == "openai/text-embedding-3-small" {
			t.Errorf("non-chat model %q leaked into ACP availableModels", m["modelId"])
		}
	}

	// Explicitly requesting an image or embedding model falls back to the default chat model.
	for _, imgID := range []string{"comfyui/sdxl", "openai/dall-e-3", "openai/text-embedding-3-small"} {
		_, avail2, cur2, _ := srv.buildModelOptions(imgID, "", "")
		if cur2 != "openai/gpt-4o" {
			t.Errorf("selecting %q: cur = %q, want openai/gpt-4o", imgID, cur2)
		}
		for _, m := range avail2 {
			if m["modelId"] == imgID {
				t.Errorf("image model %q leaked into ACP options when selected", imgID)
			}
		}
	}
}
