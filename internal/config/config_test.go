package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadSaveAndProfileIsolation(t *testing.T) {
	dir := t.TempDir()
	cfg, created, err := Load(dir)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if !created {
		t.Fatalf("expected created=true on first load")
	}
	if cfg.Server.Bind != DefaultBind || cfg.Server.Port != DefaultPort {
		t.Fatalf("unexpected server defaults: %+v", cfg.Server)
	}
	if cfg.Server.LocalKey == "" {
		t.Fatalf("expected generated local key")
	}

	cfg.Accounts = append(cfg.Accounts, AccountConfig{
		ID:      "agy-work",
		Name:    "work",
		Kind:    KindACP,
		Backend: "agy",
		Enabled: true,
		Models:  []string{"gemini-3.1-pro"},
	})
	if err := Save(dir, cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	loaded, created2, err := Load(dir)
	if err != nil {
		t.Fatalf("second Load failed: %v", err)
	}
	if created2 {
		t.Fatalf("expected created=false on second load")
	}
	if len(loaded.Accounts) != 1 || loaded.Accounts[0].PermissionMode != PermAutoApprove || loaded.Accounts[0].MaxConcurrency != 8 {
		t.Fatalf("unexpected normalized account: %+v", loaded.Accounts)
	}

	// Path traversal rejected
	if _, err := ProfileDir(dir, "agy", "../escape"); err == nil {
		t.Fatalf("expected error for traversal account name")
	}

	pdir, err := EnsureProfileDir(dir, "agy", "work")
	if err != nil {
		t.Fatalf("EnsureProfileDir failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "cred.json"), []byte("{}"), 0o600); err != nil {
		t.Fatalf("write cred: %v", err)
	}
	if err := DeleteProfileDir(dir, "agy", "work"); err != nil {
		t.Fatalf("DeleteProfileDir failed: %v", err)
	}
	if _, err := os.Stat(pdir); !os.IsNotExist(err) {
		t.Fatalf("expected profile dir deleted")
	}
}

func TestEnsureProfileDirCallsOnProfileCreatedOnlyOnce(t *testing.T) {
	dir := t.TempDir()
	prev := OnProfileCreated
	t.Cleanup(func() { OnProfileCreated = prev })

	var calls []string
	OnProfileCreated = func(dataDir, backend, profileDir string) {
		calls = append(calls, backend+":"+profileDir)
	}

	pdir, err := EnsureProfileDir(dir, "claude", "work")
	if err != nil {
		t.Fatalf("first EnsureProfileDir failed: %v", err)
	}
	if _, err := EnsureProfileDir(dir, "claude", "work"); err != nil {
		t.Fatalf("second EnsureProfileDir failed: %v", err)
	}
	if len(calls) != 1 || calls[0] != "claude:"+pdir {
		t.Fatalf("expected 1 hook call for claude:%s, got %v", pdir, calls)
	}
}

func TestPaceModeRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfg := Default()
	cfg.Limits = LimitsConfig{Every: "pace", Weekly: 20}
	cfg.Accounts = []AccountConfig{{
		ID: "claude-a", Name: "a", Kind: KindACP, Backend: "claude", Enabled: true,
		Limits: &LimitsConfig{Every: "pace", Monthly: 5},
	}}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, _, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Limits.Every != "pace" || loaded.Limits.Weekly != 20 {
		t.Fatalf("default limits %+v", loaded.Limits)
	}
	got := loaded.Accounts[0].Limits
	if got == nil || got.Every != "pace" || got.Monthly != 5 || got.Weekly != 0 {
		t.Fatalf("account limits %+v", got)
	}
}

func TestAccountModelCatalogEnableDisableAndMerge(t *testing.T) {
	acct := AccountConfig{
		ID:      "deepseek-default",
		Name:    "default",
		Kind:    KindAPIKey,
		Backend: "deepseek",
		Models:  []string{"deepseek-chat"},
	}

	acct.MergeDiscoveredModels([]string{"deepseek-chat", "deepseek-reasoner", "deepseek-coder"})
	if len(acct.AvailableModels) != 3 || len(acct.Models) != 3 {
		t.Fatalf("expected 3 catalog & 3 enabled, got avail=%v enabled=%v", acct.AvailableModels, acct.Models)
	}

	// Disable one model and verify re-fetching does NOT re-enable it
	acct.SetModelEnabled("deepseek-coder", false)
	if len(acct.Models) != 2 || len(acct.DisabledModels) != 1 {
		t.Fatalf("expected 2 enabled / 1 disabled, got enabled=%v disabled=%v", acct.Models, acct.DisabledModels)
	}

	acct.MergeDiscoveredModels([]string{"deepseek-chat", "deepseek-reasoner", "deepseek-coder", "deepseek-v4"})
	if len(acct.AvailableModels) != 4 || len(acct.Models) != 3 {
		t.Fatalf("expected disabled model preserved and new model enabled, got avail=%v enabled=%v", acct.AvailableModels, acct.Models)
	}

	acct.SetAllModelsEnabled(false)
	if len(acct.Models) != 0 || len(acct.DisabledModels) != 4 {
		t.Fatalf("expected all disabled, got enabled=%v disabled=%v", acct.Models, acct.DisabledModels)
	}
	acct.SetAllModelsEnabled(true)
	if len(acct.Models) != 4 || len(acct.DisabledModels) != 0 {
		t.Fatalf("expected all enabled, got enabled=%v disabled=%v", acct.Models, acct.DisabledModels)
	}
}

func TestMergeModelMetaKeepsFreeAndTrainingFlags(t *testing.T) {
	acct := AccountConfig{ID: "go", Kind: KindAPIKey, Backend: "opencode-go"}
	if !acct.MergeModelMeta(map[string]ModelMeta{
		"beam-free":               {Free: true},
		"iceman-contributor-free": {Free: true, TrainsOnPrompts: true},
		"kimi-k3":                 {},
	}) {
		t.Fatal("first merge should report a change")
	}
	if acct.MergeModelMeta(map[string]ModelMeta{
		"beam-free":               {Free: true},
		"iceman-contributor-free": {Free: true, TrainsOnPrompts: true},
		"kimi-k3":                 {},
	}) {
		t.Fatal("an identical merge should report no change")
	}
	if !acct.ModelMeta["iceman-contributor-free"].Free || !acct.ModelMeta["iceman-contributor-free"].TrainsOnPrompts {
		t.Fatalf("iceman meta = %+v", acct.ModelMeta["iceman-contributor-free"])
	}
	if acct.ModelMeta["kimi-k3"].Free {
		t.Fatalf("paid model marked free: %+v", acct.ModelMeta["kimi-k3"])
	}
}

func TestModelMetaAndExtraUsageRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfg := Default()
	cfg.Accounts = []AccountConfig{{
		ID: "go", Name: "default", Kind: KindAPIKey, Backend: "opencode-go", Enabled: true,
		ExtraUsage: true,
		ModelMeta: map[string]ModelMeta{
			"beam-free":               {Free: true},
			"iceman-contributor-free": {Free: true, TrainsOnPrompts: true},
		},
	}}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, _, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := loaded.Accounts[0]
	if !got.ExtraUsage {
		t.Error("extra usage was not saved")
	}
	if !got.ModelMeta["beam-free"].Free || got.ModelMeta["beam-free"].TrainsOnPrompts {
		t.Errorf("beam-free meta = %+v", got.ModelMeta["beam-free"])
	}
	if m := got.ModelMeta["iceman-contributor-free"]; !m.Free || !m.TrainsOnPrompts {
		t.Errorf("iceman meta = %+v", m)
	}
}

func TestReplaceModelEffortsClearsStaleEntries(t *testing.T) {
	acct := AccountConfig{
		ID:      "claude-main",
		Kind:    KindACP,
		Backend: "claude",
		ModelEfforts: map[string][]string{
			"*":     {"low", "high"},
			"haiku": {"low"},
		},
	}

	if !acct.ReplaceModelEfforts(map[string][]string{
		"opus": {"default", "Low", "HIGH", "max", "none"},
	}) {
		t.Fatal("expected ReplaceModelEfforts to report change when replacing wildcard with per-model efforts")
	}
	if _, ok := acct.ModelEfforts["*"]; ok {
		t.Fatalf("expected stale wildcard removed, got %#v", acct.ModelEfforts)
	}
	if _, ok := acct.ModelEfforts["haiku"]; ok {
		t.Fatalf("expected stale model entry removed, got %#v", acct.ModelEfforts)
	}
	got := acct.ModelEfforts["opus"]
	if len(got) != 3 || got[0] != "low" || got[1] != "high" || got[2] != "max" {
		t.Fatalf("unexpected normalized opus efforts: %#v", got)
	}
	if acct.ReplaceModelEfforts(map[string][]string{"opus": {"low", "high", "max"}}) {
		t.Fatal("expected identical ReplaceModelEfforts to report no change")
	}
	if !acct.ReplaceModelEfforts(nil) {
		t.Fatal("expected clearing efforts to report change")
	}
	if acct.ModelEfforts != nil {
		t.Fatalf("expected nil ModelEfforts after clearing, got %#v", acct.ModelEfforts)
	}
	if acct.ReplaceModelEfforts(nil) {
		t.Fatal("expected clearing already-empty ModelEfforts to report no change")
	}
}

func TestImagePromptWriterRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfg := Default()
	if cfg.Images.PromptWriter != "" {
		t.Fatalf("image prompt writer must default to empty, got %q", cfg.Images.PromptWriter)
	}
	cfg.Images.PromptWriter = "openai/gpt-4o"
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, _, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Images.PromptWriter != "openai/gpt-4o" {
		t.Fatalf("image prompt writer = %q, want openai/gpt-4o", loaded.Images.PromptWriter)
	}
}

func TestCustomEffortsSetAndFallBackToWildcard(t *testing.T) {
	a := AccountConfig{}
	if !a.SetCustomEfforts("*", []string{"Low", "high", "low"}) {
		t.Fatal("set reported no change")
	}
	if got := a.CustomEffortsFor("any"); !sameStringSlice(got, []string{"low", "high"}) {
		t.Fatalf("wildcard = %v", got)
	}
	a.SetCustomEfforts("m", []string{"max"})
	if got := a.CustomEffortsFor("m"); !sameStringSlice(got, []string{"max"}) {
		t.Fatalf("model = %v", got)
	}
	a.SetCustomEfforts("m", nil)
	a.SetCustomEfforts("*", nil)
	if a.CustomEfforts != nil {
		t.Fatalf("not cleared: %v", a.CustomEfforts)
	}
}

func TestCascadeExhaustedQuotaDefaultAndRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfg := Default()
	if !cfg.UI.EffectiveCascadeExhaustedQuota() {
		t.Fatal("CascadeExhaustedQuota must default to true when unset")
	}

	off := false
	cfg.UI.CascadeExhaustedQuota = &off
	if cfg.UI.EffectiveCascadeExhaustedQuota() {
		t.Fatal("EffectiveCascadeExhaustedQuota should be false when explicitly disabled")
	}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, _, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.UI.CascadeExhaustedQuota == nil || *loaded.UI.CascadeExhaustedQuota {
		t.Fatalf("loaded CascadeExhaustedQuota = %v, want false", loaded.UI.CascadeExhaustedQuota)
	}
	if loaded.UI.EffectiveCascadeExhaustedQuota() {
		t.Fatal("loaded EffectiveCascadeExhaustedQuota should be false")
	}

	on := true
	loaded.UI.CascadeExhaustedQuota = &on
	if err := Save(dir, loaded); err != nil {
		t.Fatal(err)
	}
	reloaded, _, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.UI.EffectiveCascadeExhaustedQuota() {
		t.Fatal("reloaded EffectiveCascadeExhaustedQuota should be true")
	}
}

func TestSaveLoadPreservesPermissionModeExplicit(t *testing.T) {
	dir := t.TempDir()
	cfg := Default()
	cfg.Accounts = []AccountConfig{
		{
			ID:      "codex-default",
			Name:    "default",
			Kind:    KindACP,
			Backend: "codex",
			Enabled: true,
		},
		{
			ID:                     "codex-explicit",
			Name:                   "explicit",
			Kind:                   KindACP,
			Backend:                "codex",
			Enabled:                true,
			PermissionMode:         PermAutoApprove,
			PermissionModeExplicit: true,
		},
	}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, _, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	def := loaded.FindAccount("codex-default")
	if def == nil || def.PermissionModeExplicit {
		t.Fatalf("codex-default PermissionModeExplicit = %v, want false", def != nil && def.PermissionModeExplicit)
	}
	exp := loaded.FindAccount("codex-explicit")
	if exp == nil || !exp.PermissionModeExplicit || exp.PermissionMode != PermAutoApprove {
		t.Fatalf("codex-explicit = %+v, want explicit auto-approve", exp)
	}
}
