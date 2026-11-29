package router

import (
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

func TestImageModelsMarkedAndFiltered(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{
			ID:      "comfyui-local",
			Name:    "local",
			Kind:    config.KindAPIKey,
			Backend: "comfyui",
			Enabled: true,
			Models:  []string{"sdxl", "flux-dev"},
		},
		{
			ID:      "openai-main",
			Name:    "main",
			Kind:    config.KindAPIKey,
			Backend: "openai",
			Enabled: true,
			Models:  []string{"gpt-4o", "dall-e-3"},
		},
	}

	r := New(cfg)
	all := r.ListModels(false)
	byID := make(map[string]ModelEntry, len(all))
	for _, m := range all {
		byID[m.ID] = m
	}

	for _, imgID := range []string{"comfyui/sdxl", "comfyui/flux-dev", "openai/dall-e-3"} {
		m, ok := byID[imgID]
		if !ok {
			t.Fatalf("missing %q in ListModels", imgID)
		}
		if !m.IsImage() || m.ModelType != config.ModelTypeImage {
			t.Errorf("%q: ModelType=%q IsImage=%v, want image", imgID, m.ModelType, m.IsImage())
		}
	}
	if m := byID["openai/gpt-4o"]; m.IsImage() || m.ModelType != "" {
		t.Errorf("openai/gpt-4o: ModelType=%q IsImage=%v, want chat (empty)", m.ModelType, m.IsImage())
	}

	chat := r.ListChatModels(false)
	if len(chat) != 1 || chat[0].ID != "openai/gpt-4o" {
		t.Fatalf("ListChatModels = %+v, want only openai/gpt-4o", chat)
	}

	imgs := r.ListImageModels(false)
	if len(imgs) != 3 {
		t.Fatalf("ListImageModels count = %d, want 3", len(imgs))
	}
}

func TestRoutingCatchAllDoesNotMatchImageModels(t *testing.T) {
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
			Models:  []string{"gpt-4o"},
		},
	}
	cfg.Routing = []config.RoutingRule{
		{Pattern: "*", Strategy: config.StrategyRoundRobin, FallbackModels: []string{"openai/gpt-4o"}},
	}

	r := New(cfg)
	imgPlan, err := r.Resolve("comfyui/sdxl")
	if err != nil {
		t.Fatalf("Resolve(comfyui/sdxl): %v", err)
	}
	if !imgPlan.IsImage() {
		t.Fatal("expected imgPlan.IsImage() == true")
	}
	if imgPlan.Rule.Pattern == "*" || len(imgPlan.Rule.FallbackModels) > 0 {
		t.Fatalf("catch-all chat rule matched image model: %+v", imgPlan.Rule)
	}

	chatPlan, err := r.Resolve("openai/gpt-4o")
	if err != nil {
		t.Fatalf("Resolve(openai/gpt-4o): %v", err)
	}
	if chatPlan.Rule.Pattern != "*" {
		t.Fatalf("expected catch-all rule for chat model, got %+v", chatPlan.Rule)
	}

	// Explicit image routing rule still matches.
	cfg.Routing = append(cfg.Routing, config.RoutingRule{
		Pattern:  "comfyui/*",
		Strategy: config.StrategyManual,
	})
	r.UpdateConfig(cfg)
	imgPlan, err = r.Resolve("comfyui/sdxl")
	if err != nil {
		t.Fatalf("Resolve(comfyui/sdxl) with explicit rule: %v", err)
	}
	if imgPlan.Rule.Pattern != "comfyui/*" {
		t.Fatalf("expected explicit comfyui/* rule to match, got %+v", imgPlan.Rule)
	}
}
