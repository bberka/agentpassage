package config

import "testing"

func TestAddAPIKeyDashboardRole(t *testing.T) {
	cfg := Default()
	ck, err := cfg.AddAPIKey("dash", KeyRoleDashboard, nil)
	if err != nil {
		t.Fatalf("AddAPIKey: %v", err)
	}
	if ck.EffectiveRole() != KeyRoleDashboard {
		t.Fatalf("role = %q, want %q", ck.EffectiveRole(), KeyRoleDashboard)
	}
	if ck.AllowsAgents() {
		t.Fatal("dashboard key must not allow agents")
	}
	cfg.Normalize()
	if got := cfg.FindAPIKey("dash"); got == nil || got.EffectiveRole() != KeyRoleDashboard {
		t.Fatalf("normalization changed dashboard role: %+v", got)
	}
}
