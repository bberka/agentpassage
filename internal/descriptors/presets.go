package descriptors

import "github.com/bberka/agentpassage/internal/config"

// FreeTierCheckedOn is the date the free-tier presets were checked against each provider's own pages.
const FreeTierCheckedOn = "2026-11-29"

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
}

// BackendID is the provider that accounts from this preset are routed to.
func (p ProviderPreset) BackendID() string {
	if p.Backend != "" {
		return p.Backend
	}
	return p.ID
}

func BuiltInPresets() []ProviderPreset {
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
			FreeTier:    &FreeTier{Catch: "daily cap; lower if unpaid"},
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
			FreeTier: &FreeTier{Catch: "trains on prompts", TrainsOnPrompts: true},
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
			FreeTier: &FreeTier{Catch: "per-model daily caps"},
		},
		{
			ID:        "cloudflare",
			Name:      "Cloudflare Workers AI",
			BaseURL:   "https://api.cloudflare.com/client/v4/accounts/" + AccountIDPlaceholder + "/ai/v1",
			AuthStyle: config.AuthBearer,
			DefaultModels: []string{
				"@cf/meta/llama-3.1-8b-instruct",
			},
			FreeTier: &FreeTier{Catch: "10k Neurons/day, then paid"},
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
