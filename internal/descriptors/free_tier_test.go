package descriptors

import (
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

func presetByID(t *testing.T, id string) ProviderPreset {
	t.Helper()
	for _, p := range BuiltInPresets() {
		if p.ID == id {
			return p
		}
	}
	t.Fatalf("preset %q missing", id)
	return ProviderPreset{}
}

// Only providers whose own pages confirmed a free tier are marked; Google alone trains on free-tier prompts.
func TestFreeTierMarksAndTrainingWarning(t *testing.T) {
	want := map[string]bool{ // id -> trains on prompts
		"openrouter-free": false,
		"google":          true,
		"groq":            false,
		"cloudflare":      false,
	}
	for _, p := range BuiltInPresets() {
		trains, isFree := want[p.ID]
		if (p.FreeTier != nil) != isFree {
			t.Errorf("%s: free-tier mark = %v, want %v", p.ID, p.FreeTier != nil, isFree)
			continue
		}
		if isFree && p.FreeTier.TrainsOnPrompts != trains {
			t.Errorf("%s: TrainsOnPrompts = %v, want %v", p.ID, p.FreeTier.TrainsOnPrompts, trains)
		}
		if isFree && strings.TrimSpace(p.FreeTier.Catch) == "" {
			t.Errorf("%s: free tier has no catch line", p.ID)
		}
	}
	if FreeTierCheckedOn == "" {
		t.Errorf("FreeTierCheckedOn is empty")
	}
}

func TestOpenRouterFreePresetRoutesToOpenRouterAndOnlyFreeModels(t *testing.T) {
	p := presetByID(t, "openrouter-free")
	if p.BackendID() != "openrouter" {
		t.Errorf("BackendID = %q, want openrouter (quota and routing key on it)", p.BackendID())
	}
	if p.ModelSuffix != ":free" {
		t.Errorf("ModelSuffix = %q, want :free", p.ModelSuffix)
	}
	if p.BaseURL != presetByID(t, "openrouter").BaseURL {
		t.Errorf("base URL differs from the OpenRouter preset")
	}
	if presetByID(t, "openrouter").ModelSuffix != "" {
		t.Errorf("paid OpenRouter preset must not restrict models")
	}
}

func TestCloudflarePresetNeedsAccountID(t *testing.T) {
	p := presetByID(t, "cloudflare")
	if want := "https://api.cloudflare.com/client/v4/accounts/" + AccountIDPlaceholder + "/ai/v1"; p.BaseURL != want {
		t.Errorf("BaseURL = %q, want %q", p.BaseURL, want)
	}
	if p.AuthStyle != config.AuthBearer || p.KeyOptional {
		t.Errorf("cloudflare must use a bearer key")
	}
	if p.BackendID() != "cloudflare" {
		t.Errorf("BackendID = %q", p.BackendID())
	}
}

// Pins the free defaults to the current stable text models on Google's models and pricing pages
// (checked 2026-11-29). Groq's llama-3.3-70b-versatile is on its deprecations page with a shutdown date, so it must not come back.
func TestFreeTierDefaultModels(t *testing.T) {
	wantGoogle := []string{"gemini-3.8-flash", "gemini-3.6-flash", "gemini-3.5-flash-lite", "gemini-3.1-flash-lite"}
	if got := presetByID(t, "google").DefaultModels; strings.Join(got, ",") != strings.Join(wantGoogle, ",") {
		t.Errorf("google DefaultModels = %v, want %v", got, wantGoogle)
	}
	for _, m := range presetByID(t, "groq").DefaultModels {
		if m == "llama-3.3-70b-versatile" || m == "qwen/qwen3.6-27b" {
			t.Errorf("groq DefaultModels includes deprecated model %q", m)
		}
	}
}
