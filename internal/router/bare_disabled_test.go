package router

import (
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

func TestResolveBareModelSkipsDisabledAccounts(t *testing.T) {
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{
			ID:         "openai-disabled",
			Name:       "disabled",
			Backend:    "openai",
			Kind:       config.KindAPIKey,
			Enabled:    false,
			ExposeMode: config.ExposePool,
			Models:     []string{"shared-bare-model", "only-disabled-model"},
		},
		{
			ID:         "openai-enabled",
			Name:       "enabled",
			Backend:    "openai",
			Kind:       config.KindAPIKey,
			Enabled:    true,
			ExposeMode: config.ExposePool,
			Models:     []string{"shared-bare-model"},
		},
	}
	r := New(cfg)

	plan, err := r.Resolve("shared-bare-model")
	if err != nil {
		t.Fatalf("Resolve(shared-bare-model) unexpected error: %v", err)
	}
	if len(plan.CandidateIDs) != 1 || plan.CandidateIDs[0] != "openai-enabled" {
		t.Fatalf("CandidateIDs = %v, want [openai-enabled]", plan.CandidateIDs)
	}

	if _, err := r.Resolve("only-disabled-model"); err == nil {
		t.Fatal("Resolve(only-disabled-model) succeeded, want error because only disabled account has it")
	}
}
