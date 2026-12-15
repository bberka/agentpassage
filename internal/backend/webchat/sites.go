package webchat

import "strings"

// SiteDef describes a supported consumer web chat interface driven by the
// browser extension.
type SiteDef struct {
	BackendID     string   // apx account backend id, e.g. "chatgpt-web"
	Site          string   // extension adapter id, e.g. "chatgpt"
	DisplayName   string   // provider label shown in model names, e.g. "ChatGPT Web"
	URL           string   // home URL of the web chat
	DefaultModels []string // fallback model IDs before live selector discovery
}

// BuiltInSites lists the web chat interfaces apx knows how to label and route.
// Phase 1 ships full browser adapters for chatgpt and gemini; additional sites
// use the same adapter contract.
var BuiltInSites = []SiteDef{
	{
		BackendID:     "chatgpt-web",
		Site:          "chatgpt",
		DisplayName:   "ChatGPT Web",
		URL:           "https://chatgpt.com/",
		DefaultModels: []string{"auto", "gpt-5", "gpt-4o", "o3"},
	},
	{
		BackendID:     "gemini-web",
		Site:          "gemini",
		DisplayName:   "Gemini Web",
		URL:           "https://gemini.google.com/app",
		DefaultModels: []string{"gemini-2.5-pro", "gemini-2.5-flash"},
	},
	{
		BackendID:     "claude-web",
		Site:          "claude",
		DisplayName:   "Claude Web",
		URL:           "https://claude.ai/",
		DefaultModels: []string{"claude-sonnet", "claude-opus"},
	},
	{
		BackendID:     "deepseek-web",
		Site:          "deepseek",
		DisplayName:   "DeepSeek Web",
		URL:           "https://chat.deepseek.com/",
		DefaultModels: []string{"deepseek-chat", "deepseek-reasoner"},
	},
	{
		BackendID:     "grok-web",
		Site:          "grok",
		DisplayName:   "Grok Web",
		URL:           "https://grok.com/",
		DefaultModels: []string{"grok-4", "grok-3"},
	},
	{
		BackendID:     "perplexity-web",
		Site:          "perplexity",
		DisplayName:   "Perplexity Web",
		URL:           "https://www.perplexity.ai/",
		DefaultModels: []string{"sonar-pro", "sonar-reasoning"},
	},
	{
		BackendID:     "minimax-web",
		Site:          "minimax",
		DisplayName:   "MiniMax Web",
		URL:           "https://chat.minimax.io/",
		DefaultModels: []string{"minimax-m1"},
	},
}

// SiteForBackend resolves an apx account backend ID (or raw site name) to its
// SiteDef. Unknown custom sites return a synthetic SiteDef so users can add
// custom extension adapters without recompiling apx.
func SiteForBackend(backendID string) (SiteDef, bool) {
	low := strings.ToLower(strings.TrimSpace(backendID))
	for _, s := range BuiltInSites {
		if s.BackendID == low || s.Site == low {
			return s, true
		}
	}
	if low == "" {
		return SiteDef{}, false
	}
	site := strings.TrimSuffix(low, "-web")
	return SiteDef{
		BackendID:   low,
		Site:        site,
		DisplayName: strings.ToUpper(site[:1]) + site[1:] + " Web",
	}, false
}

// ProviderLabel returns the human-readable provider name for a webchat backend
// ID, or empty string if backendID is not a built-in webchat site.
func ProviderLabel(backendID string) string {
	if s, ok := SiteForBackend(backendID); ok {
		return s.DisplayName
	}
	return ""
}
