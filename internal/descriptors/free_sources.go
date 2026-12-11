package descriptors

import (
	"sort"

	"github.com/bberka/agentpassage/internal/config"
)

// FreeSourcesCheckedOn is the date the free sources below, and the exclusions
// under freeSources, were checked against each provider's own pages.
const FreeSourcesCheckedOn = "2026-12-11"

// Source kinds: an API preset that takes a key, or an ACP agent that signs in.
const (
	FreeKindAPI   = "api"
	FreeKindAgent = "agent"
)

// Source states, as the list shows them.
const (
	FreeStateReady        = "ready"
	FreeStateNeedsKey     = "needs key"
	FreeStateNeedsSignIn  = "needs sign-in"
	FreeStateNeedsInstall = "needs install"
	FreeStateByHand       = "install by hand"
	FreeStateNeedsSetting = "needs setting"
)

// FreeGoTrainingSetting is the OpenCode Go workspace switch a free model that
// trains on requests needs before it answers.
const FreeGoTrainingSetting = "Allow paid endpoints that train on request data"

// FreeSource is a place to get model use without paying. Ref is the preset ID
// (api) or the ACP descriptor ID (agent). Catch is the cost in a few words.
type FreeSource struct {
	ID    string
	Name  string
	Kind  string
	Ref   string
	Catch string
	URL   string
}

// freeSources lists only sources whose endpoint or command, and free-tier terms,
// were read on the provider's own pages or confirmed live.
//
// Three providers were read on 2026-12-11 and left out (issue #108):
//
//   - Z.AI bars the service's use "through unauthorized third-party software,
//     plugins, add-ons, or systems" (Terms of Use, use restrictions x), which
//     is what apx is; docs.z.ai/legal-agreement/terms-of-use.
//   - Cohere gives a trial key 1,000 calls a month and 20 requests a minute on
//     chat models, bars sharing "an account designated for you" with another
//     person, bars an account registered on behalf of a group, and limits the
//     service to business use, while it may use API data to improve its own
//     products; docs.cohere.com/docs/rate-limits, cohere.com/terms-of-use.
//   - Qwen Code has no free quota left: Qwen OAuth needs a paid Qwen Plus or
//     Pro subscription, and the QwenCloud and ModelStudio routes are paid too;
//     qwenlm.github.io/qwen-code-docs/en/users/configuration/auth/.
var freeSources = []FreeSource{
	{
		ID:    "opencode-zen",
		Name:  "OpenCode free models (Zen)",
		Kind:  FreeKindAgent,
		Ref:   "opencode",
		Catch: "limited-time free; some models cap daily",
		URL:   "https://opencode.ai/docs/zen",
	},
	{
		ID:    "opencode-go",
		Name:  "OpenCode Go free models",
		Kind:  FreeKindAPI,
		Ref:   "opencode-go",
		Catch: "usage cap; one model trains on requests unless opted in",
		URL:   "https://opencode.ai/docs/console/go/",
	},
	{
		ID:    "openrouter-free",
		Name:  "OpenRouter free models",
		Kind:  FreeKindAPI,
		Ref:   "openrouter-free",
		Catch: "50/day; 1000/day after 10 credits",
		URL:   "https://openrouter.ai/docs/api/reference/limits",
	},
	{
		ID:    "kilo-free",
		Name:  "Kilo Gateway free models",
		Kind:  FreeKindAPI,
		Ref:   "kilo-free",
		Catch: "rate-limited; may train",
		URL:   "https://kilo.ai/docs/gateway",
	},
	{
		ID:    "nvidia",
		Name:  "NVIDIA NIM (free tier)",
		Kind:  FreeKindAPI,
		Ref:   "nvidia",
		Catch: "dev/eval only; ~40 RPM",
		URL:   "https://build.nvidia.com",
	},
	{
		ID:    "sambanova",
		Name:  "SambaNova Cloud (free tier)",
		Kind:  FreeKindAPI,
		Ref:   "sambanova",
		Catch: "eval tier; RPM/RPD/TPD caps",
		URL:   "https://docs.sambanova.ai/docs/en/get-started/rate-limits",
	},
	{
		ID:    "agy-free",
		Name:  "Antigravity CLI (free Google account)",
		Kind:  FreeKindAgent,
		Ref:   "agy",
		Catch: "weekly quota; prompts may train unless opted out",
		URL:   "https://antigravity.google/docs/plans",
	},
	{
		ID:    "google",
		Name:  "Google AI Studio (free tier)",
		Kind:  FreeKindAPI,
		Ref:   "google",
		Catch: "free tier trains on prompts; reviewers may read",
		URL:   "https://ai.google.dev/gemini-api/docs/pricing",
	},
	{
		ID:    "groq",
		Name:  "Groq (free tier)",
		Kind:  FreeKindAPI,
		Ref:   "groq",
		Catch: "free: 30 RPM, 1K req/day, 200K tok/day per model",
		URL:   "https://console.groq.com/docs/rate-limits",
	},
	{
		ID:    "cloudflare",
		Name:  "Cloudflare Workers AI (free tier)",
		Kind:  FreeKindAPI,
		Ref:   "cloudflare",
		Catch: "10k Neurons/day free; resets 00:00 UTC",
		URL:   "https://developers.cloudflare.com/workers-ai/platform/pricing/",
	},
}

// FreeModelStatus is one free model discovered from an API source's account.
// Note is the setting a model needs before it answers.
type FreeModelStatus struct {
	ID    string
	State string
	Note  string
}

// FreeSourceStatus is one row of the free sources list.
type FreeSourceStatus struct {
	Source FreeSource
	State  string
	// Install is set when State is FreeStateNeedsInstall: the ACP agent apx can install.
	Install *ACPDescriptor
	// Preset is set for API sources: the preset the add-account flow opens.
	Preset *ProviderPreset
	// Models lists the free models the source's account reported, when the
	// provider's model list told apx which ones cost nothing.
	Models []FreeModelStatus
}

// FreeSources lists every source with its state for the given accounts. A source
// whose preset or agent this build does not know is left out.
func FreeSources(reg *Registry, accounts []config.AccountConfig) []FreeSourceStatus {
	var out []FreeSourceStatus
	for _, src := range freeSources {
		switch src.Kind {
		case FreeKindAPI:
			p, ok := reg.GetPreset(src.Ref)
			if !ok {
				continue
			}
			st := FreeSourceStatus{Source: src, State: FreeStateNeedsKey, Preset: &p}
			if hasAccount(accounts, config.KindAPIKey, p.BackendID()) {
				st.State = FreeStateReady
			}
			st.Models = freeModels(accounts, p.BackendID(), src.ID == "opencode-go")
			out = append(out, st)
		case FreeKindAgent:
			d, ok := reg.GetACP(src.Ref)
			if !ok {
				continue
			}
			st := FreeSourceStatus{Source: src}
			if _, found := reg.FindLocalBinary(d); !found {
				if d.CanInstall() {
					st.State = FreeStateNeedsInstall
					st.Install = &d
				} else {
					st.State = FreeStateByHand
				}
			} else if hasAccount(accounts, config.KindACP, d.ID) {
				st.State = FreeStateReady
			} else {
				st.State = FreeStateNeedsSignIn
			}
			out = append(out, st)
		}
	}
	return out
}

// freeModels collects the free models the accounts of one backend reported. A
// Go model whose list says it trains on requests needs the workspace setting
// before it answers, so it is not listed as ready.
func freeModels(accounts []config.AccountConfig, backend string, goSource bool) []FreeModelStatus {
	seen := make(map[string]FreeModelStatus)
	for _, a := range accounts {
		if a.Kind != config.KindAPIKey || a.Backend != backend {
			continue
		}
		for id, meta := range a.ModelMeta {
			if !meta.Free {
				continue
			}
			m := FreeModelStatus{ID: id, State: FreeStateReady}
			if goSource && meta.TrainsOnPrompts {
				m.State = FreeStateNeedsSetting
				m.Note = FreeGoTrainingSetting
			}
			seen[id] = m
		}
	}
	out := make([]FreeModelStatus, 0, len(seen))
	for _, m := range seen {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func hasAccount(accounts []config.AccountConfig, kind, backend string) bool {
	for _, a := range accounts {
		if a.Backend == backend && a.Kind == kind {
			return true
		}
	}
	return false
}
