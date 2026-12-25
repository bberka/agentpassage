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

// Only providers whose own pages confirmed a free tier are marked.
func TestFreeTierMarksAndTrainingWarning(t *testing.T) {
	want := map[string]bool{ // id -> trains on prompts
		"openrouter-free": false,
		"kilo-free":       true,
		"google":          true,
		"groq":            false,
		"cloudflare":      false,
		"nvidia":          false,
		"sambanova":       false,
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

func TestKiloFreePresetRoutesToKiloAndOnlyFreeModels(t *testing.T) {
	p := presetByID(t, "kilo-free")
	if p.BackendID() != "kilo" {
		t.Errorf("BackendID = %q, want kilo", p.BackendID())
	}
	if p.ModelSuffix != ":free" {
		t.Errorf("ModelSuffix = %q, want :free", p.ModelSuffix)
	}
	if p.BaseURL != presetByID(t, "kilo").BaseURL {
		t.Errorf("base URL differs from the Kilo Gateway preset")
	}
	if presetByID(t, "kilo").ModelSuffix != "" {
		t.Errorf("paid Kilo Gateway preset must not restrict models")
	}
}

func TestNvidiaAndSambaNovaPresets(t *testing.T) {
	nv := presetByID(t, "nvidia")
	if nv.BaseURL != "https://integrate.api.nvidia.com/v1" || nv.AuthStyle != config.AuthBearer || nv.KeyOptional {
		t.Errorf("nvidia preset = %+v", nv)
	}
	if len(nv.DefaultModels) == 0 {
		t.Errorf("nvidia DefaultModels is empty")
	}
	sb := presetByID(t, "sambanova")
	if sb.BaseURL != "https://api.sambanova.ai/v1" || sb.AuthStyle != config.AuthBearer || sb.KeyOptional {
		t.Errorf("sambanova preset = %+v", sb)
	}
	if len(sb.DefaultModels) == 0 {
		t.Errorf("sambanova DefaultModels is empty")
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

// OpenCode Go is one OpenAI-compatible base URL with the model list beside it,
// not under it. Its backend ID must stay apart from the OpenCode agent's.
func TestOpenCodeGoPreset(t *testing.T) {
	p := presetByID(t, "opencode-go")
	if p.Name != "OpenCode Go" || p.AuthStyle != config.AuthBearer || p.KeyOptional {
		t.Errorf("preset = %+v, want OpenCode Go with a required bearer key", p)
	}
	if p.BaseURL != "https://opencode.ai/inference/go/openai/v1" {
		t.Errorf("BaseURL = %q", p.BaseURL)
	}
	if p.ModelsURL != "../../v1/models" || p.ModelType != "chat" {
		t.Errorf("model list = %q type %q, want ../../v1/models and chat", p.ModelsURL, p.ModelType)
	}
	if p.KeyCheckURL != "../../v1/usage" {
		t.Errorf("KeyCheckURL = %q, want ../../v1/usage", p.KeyCheckURL)
	}
	if p.SessionHeader != "x-opencode-session" || !p.OwnUserAgent {
		t.Errorf("SessionHeader = %q, OwnUserAgent = %v", p.SessionHeader, p.OwnUserAgent)
	}
	if !p.Subscription || strings.TrimSpace(p.Warning) == "" {
		t.Errorf("a monitored subscription needs the mark and a warning line: %+v", p)
	}
	if n := len(p.DefaultModels); n < 2 || n > 3 {
		t.Errorf("DefaultModels = %v, want two or three", p.DefaultModels)
	}
	if p.BackendID() != "opencode-go" {
		t.Errorf("BackendID = %q", p.BackendID())
	}
	reg, err := LoadRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.GetACP("opencode-go"); ok {
		t.Errorf("an ACP agent is also called opencode-go")
	}
	if _, ok := reg.GetCLI("opencode-go"); ok {
		t.Errorf("a CLI agent is also called opencode-go")
	}
}

// Vercel Token Pass is a flat-rate subscription on Vercel AI Gateway whose
// public /v1/models catalog holds hundreds of non-Token-Pass models.
func TestVercelTokenPassPreset(t *testing.T) {
	p := presetByID(t, "vercel-token-pass")
	if p.Name != "Vercel Token Pass" || p.AuthStyle != config.AuthBearer || p.KeyOptional {
		t.Errorf("preset = %+v, want Vercel Token Pass with a required bearer key", p)
	}
	if p.BaseURL != "https://ai-gateway.vercel.sh/v1" {
		t.Errorf("BaseURL = %q", p.BaseURL)
	}
	if p.KeyCheckURL != "credits" || !p.KeyCheckAllow403 {
		t.Errorf("KeyCheckURL = %q KeyCheckAllow403 = %v, want credits and true", p.KeyCheckURL, p.KeyCheckAllow403)
	}
	if p.ModelType != "language" || !p.DefaultModelsOnly {
		t.Errorf("ModelType = %q DefaultModelsOnly = %v, want language and true", p.ModelType, p.DefaultModelsOnly)
	}
	if !p.Subscription {
		t.Errorf("vercel-token-pass should be marked Subscription")
	}
	if p.DefaultActiveHours != config.DeepSeekOffPeakHours {
		t.Errorf("DefaultActiveHours = %q, want %q", p.DefaultActiveHours, config.DeepSeekOffPeakHours)
	}
	if len(p.DefaultModels) == 0 {
		t.Errorf("vercel-token-pass should list featured DefaultModels")
	}
	if p.BackendID() != "vercel-token-pass" {
		t.Errorf("BackendID = %q", p.BackendID())
	}
}

// Only OpenCode Go asks for a session header, its own user agent, or another model list.
func TestOnlyOpenCodeGoChangesWhatIsSent(t *testing.T) {
	for _, p := range BuiltInPresets() {
		if p.ID == "opencode-go" {
			continue
		}
		if p.ID == "vercel-token-pass" {
			if p.SessionHeader != "" || p.OwnUserAgent || p.ModelsURL != "" {
				t.Errorf("%s: unexpected request customization: %+v", p.ID, p)
			}
			continue
		}
		if p.SessionHeader != "" || p.OwnUserAgent || p.ModelsURL != "" || p.KeyCheckURL != "" || p.KeyCheckAllow403 || p.ModelType != "" || p.DefaultModelsOnly || p.Subscription || p.DefaultActiveHours != "" {
			t.Errorf("%s: requests to it would change: %+v", p.ID, p)
		}
	}
	if got := SessionHeaders(); len(got) != 1 || got[0] != "x-opencode-session" {
		t.Errorf("SessionHeaders = %v", got)
	}
}

func TestIsSubscription(t *testing.T) {
	for _, tc := range []struct {
		acct config.AccountConfig
		want bool
	}{
		{config.AccountConfig{Kind: config.KindACP, Backend: "opencode"}, true},
		{config.AccountConfig{Kind: config.KindCLI, Backend: "claude"}, true},
		{config.AccountConfig{Kind: config.KindAPIKey, Backend: "opencode-go"}, true},
		{config.AccountConfig{Kind: config.KindAPIKey, Backend: "vercel-token-pass"}, true},
		{config.AccountConfig{Kind: config.KindAPIKey, Backend: "openrouter"}, false},
		{config.AccountConfig{Kind: config.KindAPIKey, Backend: "my-own-proxy"}, false},
	} {
		if got := IsSubscription(tc.acct); got != tc.want {
			t.Errorf("IsSubscription(%s %s) = %v, want %v", tc.acct.Kind, tc.acct.Backend, got, tc.want)
		}
	}
}

// OpenRouter publishes a daily request cap for :free models (limits page, read 2026-12-01).
// The catch must state both numbers, not a vague cap.
func TestOpenRouterFreeCatchStatesPublishedCaps(t *testing.T) {
	p := presetByID(t, "openrouter-free")
	if p.FreeTier == nil || !strings.Contains(p.FreeTier.Catch, "50/day") || !strings.Contains(p.FreeTier.Catch, "1000/day") {
		t.Errorf("openrouter-free catch = %+v, want the 50/day and 1000/day caps", p.FreeTier)
	}
}

// Groq publishes its free tier per model (rate-limits page, read 2026-12-11):
// 30 requests a minute, 1,000 a day, 200,000 tokens a day. The catch must state
// them, not a vague cap.
func TestGroqFreeCatchStatesPublishedLimits(t *testing.T) {
	p := presetByID(t, "groq")
	if p.FreeTier == nil {
		t.Fatalf("groq has no free tier")
	}
	for _, want := range []string{"30 RPM", "1K req/day", "200K tok/day"} {
		if !strings.Contains(p.FreeTier.Catch, want) {
			t.Errorf("groq catch = %q, want %q", p.FreeTier.Catch, want)
		}
	}
}

// Catch lines show whole on one row at a 110-column terminal: the free-source
// list leaves 40 columns for the catch, and the account picker leaves 43, less
// "Warning: " when prompts train.
func TestFreeCatchesFitTheirRows(t *testing.T) {
	const sourceW, pickerW, warnW = 40, 43, len("Warning: ")
	for _, src := range freeSources {
		if n := len(src.Catch); n > sourceW {
			t.Errorf("free source %s: catch %q is %d chars, want at most %d", src.ID, src.Catch, n, sourceW)
		}
	}
	for _, p := range BuiltInPresets() {
		if p.FreeTier == nil {
			continue
		}
		w := pickerW
		if p.FreeTier.TrainsOnPrompts {
			w -= warnW
		}
		if n := len(p.FreeTier.Catch); n > w {
			t.Errorf("preset %s: catch %q is %d chars, want at most %d", p.ID, p.FreeTier.Catch, n, w)
		}
	}
}

// The free-source list and the account picker describe the same free tier, so
// their catch lines must not drift apart.
func TestFreeSourceAndPresetCatchesAgree(t *testing.T) {
	for _, src := range freeSources {
		if src.Kind != FreeKindAPI {
			continue
		}
		for _, p := range BuiltInPresets() {
			if p.ID != src.Ref || p.FreeTier == nil {
				continue
			}
			if p.FreeTier.Catch != src.Catch {
				t.Errorf("%s: preset catch %q, free source catch %q", src.ID, p.FreeTier.Catch, src.Catch)
			}
		}
	}
}
