package descriptors

import "github.com/bberka/agentpassage/internal/config"

// FreeTierCheckedOn is the date the free-tier presets were checked against each provider's own pages.
const FreeTierCheckedOn = "2026-12-11"

// AccountIDPlaceholder marks a base URL the user must edit (Cloudflare puts the account ID in the path).
const AccountIDPlaceholder = "ACCOUNT_ID"

// FreeTier marks a preset that has an ongoing free tier and says what the catch is.
type FreeTier struct {
	Catch           string `json:"catch"`                       // one short line: the cap, or what the free tier costs
	TrainsOnPrompts bool   `json:"trains_on_prompts,omitempty"` // free-tier prompts may be used to improve the provider's products
}

// ProviderPreset defines an API-key provider with base URL, auth header style, and default models.
type ProviderPreset struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	BaseURL       string    `json:"base_url"`
	AuthStyle     string    `json:"auth_style"` // bearer, anthropic, none
	DefaultModels []string  `json:"default_models"`
	KeyOptional   bool      `json:"key_optional,omitempty"`
	Backend       string    `json:"backend,omitempty"`      // provider the accounts belong to; empty means ID
	ModelSuffix   string    `json:"model_suffix,omitempty"` // when set, only fetched models with this suffix start enabled
	FreeTier      *FreeTier `json:"free_tier,omitempty"`

	// ModelsURL is where the model list is when it is not <base URL>/models. It is
	// resolved against the base URL, so "../../v1/models" stays on the account's host.
	ModelsURL string `json:"models_url,omitempty"`
	// KeyCheckURL is an endpoint that answers 2xx only for a valid key, for a
	// provider whose model list is public. It is resolved like ModelsURL.
	KeyCheckURL string `json:"key_check_url,omitempty"`
	// KeyCheckAllow403 treats a non-restricted HTTP 403 on KeyCheckURL as valid
	// authentication (for keys scoped away from team billing/credits endpoints,
	// such as Vercel Token Pass-scoped keys on /v1/credits).
	KeyCheckAllow403 bool `json:"key_check_allow_403,omitempty"`
	// ModelType is set when the provider's list gives each model a "type". Only
	// models of this type are listed, with the list's names and reasoning levels.
	ModelType string `json:"model_type,omitempty"`
	// DefaultModelsOnly restricts discovered models to DefaultModels. Used for
	// plans whose provider catalog lists many models the plan does not cover.
	DefaultModelsOnly bool `json:"default_models_only,omitempty"`
	// ModelEfforts gives reasoning levels per model ID for a provider whose list
	// names none. A key may be an exact ID, a glob such as "gpt-5*", or "*" for
	// every other model, except those in NoEfforts.
	ModelEfforts map[string][]string `json:"model_efforts,omitempty"`
	// NoEfforts lists models that take no reasoning level even under "*".
	NoEfforts []string `json:"no_efforts,omitempty"`
	// SessionHeader is the request header in which the provider wants a stable ID
	// for each conversation. Chat requests carry it; no other provider gets it.
	SessionHeader string `json:"session_header,omitempty"`
	// OwnUserAgent sends "apx/<version>" as the user agent, for providers that
	// ask clients not to use an HTTP library's name.
	OwnUserAgent bool `json:"own_user_agent,omitempty"`
	// Subscription marks a flat-rate plan. Its accounts follow the routing rules
	// for subscriptions: round-robin and least-busy need the user's opt-in.
	Subscription bool `json:"subscription,omitempty"`
	// DefaultActiveHours pre-fills ActiveHours when an account is added from this
	// preset (e.g. "deepseek-off-peak" to avoid DeepSeek peak hours).
	DefaultActiveHours string `json:"default_active_hours,omitempty"`
	// Warning is one short line shown in the add-account picker.
	Warning string `json:"warning,omitempty"`
}

// BackendID is the provider that accounts from this preset are routed to.
func (p ProviderPreset) BackendID() string {
	if p.Backend != "" {
		return p.Backend
	}
	return p.ID
}

// PresetForBackend returns the built-in preset whose accounts use backend.
func PresetForBackend(backend string) (ProviderPreset, bool) {
	for _, p := range builtInPresets {
		if p.ID == backend {
			return p, true
		}
	}
	return ProviderPreset{}, false
}

// IsSubscription reports whether acct is billed as a subscription: an agent
// account, or an API-key account on a flat-rate plan.
func IsSubscription(acct config.AccountConfig) bool {
	if acct.Kind == config.KindACP || acct.Kind == config.KindCLI || acct.Kind == config.KindWebChat {
		return true
	}
	p, ok := PresetForBackend(acct.Backend)
	return ok && p.Subscription
}

// SessionHeaders lists the session headers the built-in presets name, so the
// gateway can keep the ones a client already sent.
func SessionHeaders() []string {
	var names []string
	for _, p := range builtInPresets {
		if p.SessionHeader != "" {
			names = append(names, p.SessionHeader)
		}
	}
	return names
}

func BuiltInPresets() []ProviderPreset {
	return append([]ProviderPreset(nil), builtInPresets...)
}

var builtInPresets = presetList()

func presetList() []ProviderPreset {
	return []ProviderPreset{
		{
			ID:        "deepseek",
			Name:      "DeepSeek",
			BaseURL:   "https://api.deepseek.com/v1",
			AuthStyle: config.AuthBearer,
			DefaultModels: []string{
				"deepseek-chat",
				"deepseek-reasoner",
			},
			// DeepSeek's list has no capability data. Its thinking mode takes
			// low, high and max; the older chat and reasoner names take no level.
			ModelEfforts: map[string][]string{"*": {"low", "high", "max"}},
			NoEfforts:    []string{"deepseek-chat", "deepseek-reasoner"},
		},
		{
			ID:        "openrouter",
			Name:      "OpenRouter",
			BaseURL:   "https://openrouter.ai/api/v1",
			AuthStyle: config.AuthBearer,
			DefaultModels: []string{
				"openai/gpt-4.1",
				"anthropic/claude-sonnet-4",
				"google/gemini-2.5-pro",
			},
		},
		{
			ID:          "openrouter-free",
			Name:        "OpenRouter (free only)",
			BaseURL:     "https://openrouter.ai/api/v1",
			AuthStyle:   config.AuthBearer,
			Backend:     "openrouter",
			ModelSuffix: ":free",
			FreeTier:    &FreeTier{Catch: "50/day; 1000/day after 10 credits"},
		},
		{
			ID:        "kilo",
			Name:      "Kilo Gateway",
			BaseURL:   "https://api.kilo.ai/api/gateway",
			AuthStyle: config.AuthBearer,
			DefaultModels: []string{
				"kilo-auto/free",
				"kilo-auto/efficient",
			},
		},
		{
			ID:          "kilo-free",
			Name:        "Kilo (free only)",
			BaseURL:     "https://api.kilo.ai/api/gateway",
			AuthStyle:   config.AuthBearer,
			Backend:     "kilo",
			ModelSuffix: ":free",
			DefaultModels: []string{
				"kilo-auto/free",
				"meta/muse-ember-1.1:free",
				"nvidia/nemotron-3.5-super-vl:free",
			},
			FreeTier: &FreeTier{Catch: "rate-limited; may train", TrainsOnPrompts: true},
		},
		{
			// Checked against opencode.ai/docs/go and the public model list on 2026-11-29.
			// Every text model also answers on the OpenAI-compatible API, whatever its native one.
			ID:            "opencode-go",
			Name:          "OpenCode Go",
			BaseURL:       "https://opencode.ai/inference/go/openai/v1",
			AuthStyle:     config.AuthBearer,
			DefaultModels: []string{"kimi-k3", "glm-5.3", "qwen4-max"},
			ModelsURL:     "../../v1/models",
			KeyCheckURL:   "../../v1/usage",
			ModelType:     "chat",
			SessionHeader: "x-opencode-session",
			OwnUserAgent:  true,
			Subscription:  true,
			Warning:       "monitored; keep failover",
		},
		{
			// Checked against vercel.com/docs/ai-gateway/token-pass and
			// https://ai-gateway.vercel.sh/v1/models on 2026-12-25.
			ID:        "vercel-token-pass",
			Name:      "Vercel Token Pass",
			BaseURL:   "https://ai-gateway.vercel.sh/v1",
			AuthStyle: config.AuthBearer,
			DefaultModels: []string{
				"amazon/ergo-1.0",
				"deepseek/deepseek-v4.1-flash",
				"deepseek/deepseek-v4.1-flash-1017",
				"deepseek/deepseek-v4.1-flash-1214",
				"moonshotai/kimi-k3",
				"moonshotai/kimi-k3.1-pro",
				"zai/glm-5.3",
				"zai/glm-5.3-flash",
			},
			KeyCheckURL:        "credits",
			KeyCheckAllow403:   true,
			ModelType:          "language",
			DefaultModelsOnly:  true,
			Subscription:       true,
			DefaultActiveHours: config.DeepSeekOffPeakHours,
		},
		{
			ID:        "openai",
			Name:      "OpenAI",
			BaseURL:   "https://api.openai.com/v1",
			AuthStyle: config.AuthBearer,
			DefaultModels: []string{
				"gpt-4.1",
				"gpt-4.1-mini",
				"o4-mini",
			},
			ModelEfforts: map[string][]string{
				"o1*": {"low", "medium", "high"}, "o3*": {"low", "medium", "high"}, "o4*": {"low", "medium", "high"},
				"gpt-5*": {"minimal", "low", "medium", "high"},
			},
			NoEfforts: []string{"gpt-5-chat*"},
		},
		{
			ID:        "anthropic",
			Name:      "Anthropic",
			BaseURL:   "https://api.anthropic.com/v1",
			AuthStyle: config.AuthAnthropic,
			DefaultModels: []string{
				"claude-sonnet-4-20250514",
				"claude-opus-4-20250514",
				"claude-3-5-haiku-20241022",
			},
		},
		{
			ID:        "google",
			Name:      "Google AI Studio",
			BaseURL:   "https://generativelanguage.googleapis.com/v1beta/openai",
			AuthStyle: config.AuthBearer,
			DefaultModels: []string{
				"gemini-3.8-flash",
				"gemini-3.6-flash",
				"gemini-3.5-flash-lite",
				"gemini-3.1-flash-lite",
			},
			FreeTier:     &FreeTier{Catch: "trains on prompts; humans may read", TrainsOnPrompts: true},
			ModelEfforts: map[string][]string{"gemini-2.5*": {"low", "medium", "high"}, "gemini-3*": {"low", "medium", "high"}},
		},
		{
			ID:        "groq",
			Name:      "Groq",
			BaseURL:   "https://api.groq.com/openai/v1",
			AuthStyle: config.AuthBearer,
			DefaultModels: []string{
				"openai/gpt-oss-120b",
				"openai/gpt-oss-20b",
				"qwen/qwen3.8-27b",
			},
			FreeTier:     &FreeTier{Catch: "30 RPM, 1K req/day, 200K tok/day/model"},
			ModelEfforts: map[string][]string{"openai/gpt-oss-*": {"low", "medium", "high"}},
		},
		{
			ID:        "cloudflare",
			Name:      "Cloudflare Workers AI",
			BaseURL:   "https://api.cloudflare.com/client/v4/accounts/" + AccountIDPlaceholder + "/ai/v1",
			AuthStyle: config.AuthBearer,
			DefaultModels: []string{
				"@cf/meta/llama-3.1-8b-instruct",
			},
			FreeTier: &FreeTier{Catch: "10k Neurons/day free, resets daily"},
		},
		{
			ID:        "nvidia",
			Name:      "NVIDIA NIM",
			BaseURL:   "https://integrate.api.nvidia.com/v1",
			AuthStyle: config.AuthBearer,
			DefaultModels: []string{
				"moonshotai/kimi-k3.1-pro",
				"nvidia/nemotron-3.5-super-vl-120b-a12b",
				"minimaxai/minimax-m3.1-flash",
			},
			FreeTier: &FreeTier{Catch: "dev/eval only; ~40 RPM"},
		},
		{
			ID:        "sambanova",
			Name:      "SambaNova Cloud",
			BaseURL:   "https://api.sambanova.ai/v1",
			AuthStyle: config.AuthBearer,
			DefaultModels: []string{
				"gpt-oss-120b",
				"GLM-5.3",
				"MiniMax-M3.1-Flash",
				"gemma-4-31B-it",
			},
			FreeTier: &FreeTier{Catch: "eval tier; RPM/RPD/TPD caps"},
		},
		{
			ID:        "together",
			Name:      "Together AI",
			BaseURL:   "https://api.together.xyz/v1",
			AuthStyle: config.AuthBearer,
			DefaultModels: []string{
				"meta-llama/Llama-3.3-70B-Instruct-Turbo",
				"deepseek-ai/DeepSeek-R1",
			},
		},
		{
			ID:        "mistral",
			Name:      "Mistral AI",
			BaseURL:   "https://api.mistral.ai/v1",
			AuthStyle: config.AuthBearer,
			DefaultModels: []string{
				"mistral-large-latest",
				"codestral-latest",
			},
		},
		{
			ID:        "xai",
			Name:      "xAI",
			BaseURL:   "https://api.x.ai/v1",
			AuthStyle: config.AuthBearer,
			DefaultModels: []string{
				"grok-3",
				"grok-3-mini",
			},
			ModelEfforts: map[string][]string{"grok-3-mini*": {"low", "high"}},
		},
		{
			ID:            "comfyui",
			Name:          "ComfyUI (local, needs an OpenAI images add-on)",
			BaseURL:       "http://127.0.0.1:8188/v1",
			AuthStyle:     config.AuthNone,
			KeyOptional:   true,
			DefaultModels: []string{},
		},
		{
			ID:          "ollama",
			Name:        "Ollama (local)",
			BaseURL:     "http://127.0.0.1:11434/v1",
			AuthStyle:   config.AuthNone,
			KeyOptional: true,
			DefaultModels: []string{
				"llama3.2",
				"qwen2.5-coder",
			},
		},
		{
			ID:            "lmstudio",
			Name:          "LM Studio (local)",
			BaseURL:       "http://127.0.0.1:1234/v1",
			AuthStyle:     config.AuthNone,
			KeyOptional:   true,
			DefaultModels: []string{},
		},
		{
			ID:            "llamacpp",
			Name:          "llama.cpp server (local)",
			BaseURL:       "http://127.0.0.1:8080/v1",
			AuthStyle:     config.AuthNone,
			KeyOptional:   true,
			DefaultModels: []string{},
		},
		{
			ID:            "vllm",
			Name:          "vLLM (local)",
			BaseURL:       "http://127.0.0.1:8000/v1",
			AuthStyle:     config.AuthNone,
			KeyOptional:   true,
			DefaultModels: []string{},
		},
		{
			ID:            "custom",
			Name:          "Custom OpenAI-compatible URL",
			BaseURL:       "http://127.0.0.1:8080/v1",
			AuthStyle:     config.AuthBearer,
			DefaultModels: []string{},
		},
	}
}
