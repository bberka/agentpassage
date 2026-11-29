package config

import (
	"reflect"
	"slices"
	"testing"
)

func duplicateSiblings() []AccountConfig {
	return []AccountConfig{
		{ID: "opencode-main", Name: "main", Kind: KindACP, Backend: "opencode", Enabled: true},
		{ID: "ollama-local", Name: "local", Kind: KindAPIKey, Backend: "ollama", Enabled: true, Models: []string{"dolphin-llama3:8b"}},
	}
}

func TestDuplicatesDirectModel(t *testing.T) {
	agent := AccountConfig{ID: "opencode-main", Kind: KindACP, Backend: "opencode", Enabled: true}
	sibs := duplicateSiblings()
	cases := []struct {
		name  string
		agent AccountConfig
		model string
		sibs  []AccountConfig
		want  bool
	}{
		{"direct serves it", agent, "ollama/dolphin-llama3:8b", sibs, true},
		{"direct does not serve it", agent, "ollama/llama3", sibs, false},
		{"no direct account of backend", agent, "anthropic/dolphin-llama3:8b", sibs, false},
		{"disabled direct account", agent, "ollama/dolphin-llama3:8b", []AccountConfig{{ID: "x", Kind: KindAPIKey, Backend: "ollama", Enabled: false, Models: []string{"dolphin-llama3:8b"}}}, false},
		{"direct account that is an agent", agent, "ollama/dolphin-llama3:8b", []AccountConfig{{ID: "x", Kind: KindACP, Backend: "ollama", Enabled: true, Models: []string{"dolphin-llama3:8b"}}}, false},
		{"model without provider segment", agent, "dolphin-llama3:8b", sibs, false},
		{"api-key account is never the agent", AccountConfig{ID: "ollama-local", Kind: KindAPIKey, Backend: "ollama"}, "ollama/dolphin-llama3:8b", sibs, false},
	}
	for _, tc := range cases {
		if got := DuplicatesDirectModel(tc.agent, tc.model, tc.sibs); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestDiscoveredDuplicateStartsOffAndStaysOffUntilUserTurnsItOn(t *testing.T) {
	agent := AccountConfig{ID: "opencode-main", Name: "main", Kind: KindACP, Backend: "opencode", Enabled: true}
	fetched := []string{"opencode/beam-free", "ollama/dolphin-llama3:8b", "ollama/llama3:8b"}
	sibs := duplicateSiblings()

	agent.MergeDiscoveredModels(fetched, sibs...)
	wantModels := []string{"ollama/llama3:8b", "opencode/beam-free"}
	if !reflect.DeepEqual(sortedCopy(agent.Models), wantModels) {
		t.Fatalf("first discovery Models = %v, want %v", agent.Models, wantModels)
	}
	if !reflect.DeepEqual(agent.DisabledModels, []string{"ollama/dolphin-llama3:8b"}) {
		t.Fatalf("duplicate should start off, DisabledModels = %v", agent.DisabledModels)
	}

	// A refresh does not re-enable it, and does not touch what the user already decided.
	agent.MergeDiscoveredModels(fetched, sibs...)
	if !reflect.DeepEqual(agent.DisabledModels, []string{"ollama/dolphin-llama3:8b"}) {
		t.Fatalf("refresh changed DisabledModels: %v", agent.DisabledModels)
	}

	// The user switches it on; later refreshes keep that choice.
	agent.SetModelEnabled("ollama/dolphin-llama3:8b", true)
	agent.MergeDiscoveredModels(fetched, sibs...)
	if len(agent.DisabledModels) != 0 {
		t.Fatalf("user's explicit on was overridden: DisabledModels = %v", agent.DisabledModels)
	}
	if !contains(agent.Models, "ollama/dolphin-llama3:8b") {
		t.Fatalf("user's explicit on was lost: Models = %v", agent.Models)
	}
}

func TestDiscoveredModelWithoutDirectAccountStaysOn(t *testing.T) {
	agent := AccountConfig{ID: "opencode-main", Name: "main", Kind: KindACP, Backend: "opencode", Enabled: true}
	agent.MergeDiscoveredModels([]string{"ollama/dolphin-llama3:8b"}, duplicateSiblings()[:1]...)
	if !contains(agent.Models, "ollama/dolphin-llama3:8b") || len(agent.DisabledModels) != 0 {
		t.Fatalf("no direct account: want on, got Models=%v Disabled=%v", agent.Models, agent.DisabledModels)
	}
}

func TestExistingCatalogEntriesAreNotChangedByDuplicateRule(t *testing.T) {
	// Models already in the catalog cannot be told apart as explicit or default,
	// so the rule only applies to models new to the catalog.
	agent := AccountConfig{
		ID: "opencode-main", Name: "main", Kind: KindACP, Backend: "opencode", Enabled: true,
		Models:          []string{"ollama/dolphin-llama3:8b"},
		AvailableModels: []string{"ollama/dolphin-llama3:8b"},
	}
	agent.MergeDiscoveredModels([]string{"ollama/dolphin-llama3:8b"}, duplicateSiblings()...)
	if !contains(agent.Models, "ollama/dolphin-llama3:8b") || len(agent.DisabledModels) != 0 {
		t.Fatalf("existing entry changed: Models=%v Disabled=%v", agent.Models, agent.DisabledModels)
	}
}

func sortedCopy(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}

func contains(list []string, v string) bool {
	for _, m := range list {
		if m == v {
			return true
		}
	}
	return false
}
