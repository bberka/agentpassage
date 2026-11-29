package connect

import (
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/router"
)

func TestConnectExcludesImageModels(t *testing.T) {
	cfg := config.Default()
	cfg.Server.LocalKey = "apx-test-key"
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

	models := router.New(cfg).ListModels(false)

	for _, targetID := range []string{"opencode", "t3code", "continue"} {
		res, err := Apply(targetID, cfg, models, false)
		if err != nil {
			t.Fatalf("Apply(%q): %v", targetID, err)
		}
		if strings.Contains(res.Snippet, "comfyui/sdxl") || strings.Contains(res.Snippet, "dall-e-3") || strings.Contains(res.Snippet, "text-embedding") {
			t.Errorf("target %q snippet included a non-chat model:\n%s", targetID, res.Snippet)
		}
		if targetID == "t3code" && !strings.Contains(res.Snippet, "1 enabled") {
			t.Errorf("t3code snippet counted image models as enabled chat models:\n%s", res.Snippet)
		}
	}
}
