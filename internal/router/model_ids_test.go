package router

import (
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

// openCodeConfig is an OpenCode agent whose own model IDs start with "opencode/",
// plus a direct Ollama account and a model that starts with another provider segment.
func openCodeConfig() *config.Config {
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{ID: "opencode-main", Name: "main", Kind: config.KindACP, Backend: "opencode", Enabled: true, ExposeMode: config.ExposePool,
			Models:      []string{"opencode/beam-free", "opencode/big-pickle", "ollama/dolphin-llama3:8b"},
			ModelLabels: map[string]string{"opencode/beam-free": "Beam Free"}},
		{ID: "ollama-local", Name: "local", Kind: config.KindAPIKey, Backend: "ollama", Enabled: true, ExposeMode: config.ExposePool,
			Models: []string{"dolphin-llama3:8b"}},
	}
	return cfg
}

func listedIDs(r *Router, includeHidden bool) map[string]ModelEntry {
	out := make(map[string]ModelEntry)
	for _, m := range r.ListModels(includeHidden) {
		out[m.ID] = m
	}
	return out
}

func TestSelfPrefixedModelListsShortIDAndRoutesOldID(t *testing.T) {
	r := New(openCodeConfig())
	ids := listedIDs(r, true)

	if _, ok := ids["opencode/beam-free"]; !ok {
		t.Fatalf("expected opencode/beam-free listed, got %v", ids)
	}
	if got := ids["opencode/beam-free"].Upstream; got != "opencode/beam-free" {
		t.Fatalf("expected upstream to stay opencode/beam-free, got %q", got)
	}
	if _, ok := ids["opencode/opencode/beam-free"]; ok {
		t.Fatalf("doubled ID must not be listed, even with hidden models")
	}
	// Non-matching provider segment is untouched.
	if _, ok := ids["opencode/ollama/dolphin-llama3:8b"]; !ok {
		t.Fatalf("expected opencode/ollama/dolphin-llama3:8b listed unchanged")
	}

	for _, req := range []string{"opencode/beam-free", "opencode/opencode/beam-free"} {
		plan, err := r.Resolve(req)
		if err != nil {
			t.Fatalf("Resolve(%q): %v", req, err)
		}
		if plan.UpstreamModel != "opencode/beam-free" {
			t.Fatalf("Resolve(%q) upstream = %q, want opencode/beam-free", req, plan.UpstreamModel)
		}
		if len(plan.CandidateIDs) != 1 || plan.CandidateIDs[0] != "opencode-main" {
			t.Fatalf("Resolve(%q) candidates = %v, want [opencode-main]", req, plan.CandidateIDs)
		}
	}

	plan, err := r.Resolve("opencode/ollama/dolphin-llama3:8b")
	if err != nil {
		t.Fatalf("Resolve nested: %v", err)
	}
	if plan.UpstreamModel != "ollama/dolphin-llama3:8b" {
		t.Fatalf("nested upstream = %q, want ollama/dolphin-llama3:8b", plan.UpstreamModel)
	}
}

func TestOldDoubledIDSettingsStillApply(t *testing.T) {
	cfg := openCodeConfig()
	cfg.Models = []config.ModelOverride{
		{ID: "opencode/opencode/beam-free", DisplayName: "My Beam", Alias: "beam"},
		{ID: "opencode/opencode/big-pickle", Hidden: true},
	}
	cfg.Routing = []config.RoutingRule{
		{Pattern: "opencode/opencode/beam-free", Accounts: []string{"opencode-main"}, Strategy: config.StrategyManual},
	}
	r := New(cfg)

	ids := listedIDs(r, false)
	beam, ok := ids["opencode/beam-free"]
	if !ok || beam.DisplayName != "My Beam" || !beam.CustomName {
		t.Fatalf("expected override under the old ID to name opencode/beam-free, got %+v", beam)
	}
	if _, ok := ids["beam"]; !ok {
		t.Fatalf("expected alias 'beam' from the old-ID override")
	}
	if _, ok := ids["opencode/big-pickle"]; ok {
		t.Fatalf("expected old-ID hidden override to hide opencode/big-pickle")
	}
	if _, err := r.Resolve("opencode/big-pickle"); err != nil {
		t.Fatalf("hidden model must still route: %v", err)
	}

	plan, err := r.Resolve("opencode/beam-free")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Rule.Pattern != "opencode/opencode/beam-free" {
		t.Fatalf("expected routing rule saved under the old ID to apply, got pattern %q", plan.Rule.Pattern)
	}
	if plan.UpstreamModel != "opencode/beam-free" {
		t.Fatalf("upstream = %q", plan.UpstreamModel)
	}
}

func TestPerModelLabelsKeyedByAgentIDApply(t *testing.T) {
	r := New(openCodeConfig())
	if got := listedIDs(r, false)["opencode/beam-free"].DisplayName; got != "Beam Free" {
		t.Fatalf("expected ModelLabels keyed by the agent's model ID to apply, got %q", got)
	}
}

func TestSwitchedOffModelIsNotServedByBackendRoute(t *testing.T) {
	cfg := openCodeConfig()
	// The OpenCode copy of the Ollama model is switched off; the direct Ollama account keeps it on.
	cfg.Accounts[0].Models = []string{"opencode/beam-free", "opencode/big-pickle"}
	cfg.Accounts[0].AvailableModels = []string{"opencode/beam-free", "opencode/big-pickle", "ollama/dolphin-llama3:8b"}
	cfg.Accounts[0].DisabledModels = []string{"ollama/dolphin-llama3:8b"}
	r := New(cfg)

	if _, err := r.Resolve("opencode/ollama/dolphin-llama3:8b"); err == nil || !strings.Contains(err.Error(), "switched off") {
		t.Fatalf("expected switched-off error for the duplicate, got %v", err)
	}
	if _, ok := listedIDs(r, false)["opencode/ollama/dolphin-llama3:8b"]; ok {
		t.Fatalf("switched-off duplicate must not be listed")
	}
	plan, err := r.Resolve("ollama/dolphin-llama3:8b")
	if err != nil {
		t.Fatalf("direct model must still route: %v", err)
	}
	if len(plan.CandidateIDs) != 1 || plan.CandidateIDs[0] != "ollama-local" {
		t.Fatalf("direct request routed to %v, want [ollama-local]", plan.CandidateIDs)
	}
}

// An OpenCode Go key lists its models as "opencode-go/<id>", the name the
// OpenCode CLI uses. The OpenCode agent can offer the same model under its own
// "opencode-go/" segment; that one keeps the agent's prefix, so the two stay apart.
func TestOpenCodeGoKeyAndOpenCodeAgentModelsStayApart(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{ID: "opencode-go-main", Name: "main", Kind: config.KindAPIKey, Backend: "opencode-go", Enabled: true, ExposeMode: config.ExposePool,
			Models: []string{"kimi-k3"}},
		{ID: "opencode-main", Name: "main", Kind: config.KindACP, Backend: "opencode", Enabled: true, ExposeMode: config.ExposePool,
			Models: []string{"opencode-go/kimi-k3"}},
	}
	r := New(cfg)
	ids := listedIDs(r, true)
	for id, account := range map[string]string{
		"opencode-go/kimi-k3":          "opencode-go-main",
		"opencode/opencode-go/kimi-k3": "opencode-main",
	} {
		if _, ok := ids[id]; !ok {
			t.Fatalf("%s not listed, got %v", id, ids)
		}
		plan, err := r.Resolve(id)
		if err != nil {
			t.Fatalf("Resolve(%q): %v", id, err)
		}
		if len(plan.CandidateIDs) != 1 || plan.CandidateIDs[0] != account {
			t.Errorf("Resolve(%q) candidates = %v, want [%s]", id, plan.CandidateIDs, account)
		}
	}
	if plan, _ := r.Resolve("opencode-go/kimi-k3"); plan.UpstreamModel != "kimi-k3" {
		t.Errorf("upstream = %q, want kimi-k3", plan.UpstreamModel)
	}
	if _, ok := ids["opencode-go/opencode-go/kimi-k3"]; ok {
		t.Errorf("doubled ID listed")
	}
}
