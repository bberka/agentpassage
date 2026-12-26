package tui

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

func TestOrZeroAndAlertDestination(t *testing.T) {
	if orZero("  ") != "0" || orZero(" 5 ") != "5" {
		t.Fatal("blank input must mean 0")
	}
	c := &config.Config{}
	enableAlertDestination(c)
	if !c.Alerts.Enabled || !c.Alerts.Desktop {
		t.Fatalf("want enabled desktop alerts, got %+v", c.Alerts)
	}
	c = &config.Config{Alerts: config.AlertsConfig{WebhookURL: "http://example.invalid"}}
	enableAlertDestination(c)
	if c.Alerts.Desktop {
		t.Fatal("a webhook is already a destination")
	}
}

func TestAutoCompactSettings(t *testing.T) {
	app := newMenuApp(t, "7", 0)
	t.Cleanup(func() { _ = app.srv.Stop(context.Background()) })
	rows := app.settingsRows()
	if len(rows) != settingsCount {
		t.Fatalf("settingsRows len = %d, want %d", len(rows), settingsCount)
	}

	findRow := func(label string) settingRow {
		t.Helper()
		for _, r := range app.settingsRows() {
			if r.label == label {
				return r
			}
		}
		t.Fatalf("missing settings row %q", label)
		return settingRow{}
	}

	pctRow := findRow("Auto-Compact %")
	tokRow := findRow("Auto-Compact Tokens")
	idleRow := findRow("Auto-Compact Idle")
	if pctRow.value != "off" || tokRow.value != "off" || idleRow.value != "off" {
		t.Fatalf("initial values = (%q, %q, %q), want (off, off, off)", pctRow.value, tokRow.value, idleRow.value)
	}

	// Auto-Compact %: validation, set, and disable.
	app.runSetting(pctRow.idx)
	if app.modal != modalEditText || app.editTitle != "Auto-Compact %" {
		t.Fatalf("opened modal %v %q", app.modal, app.editTitle)
	}
	for _, bad := range []string{"49", "96", "-5", "abc"} {
		if err := app.editOnSubmit(bad); err == nil {
			t.Errorf("Auto-Compact %% accepted invalid input %q", bad)
		}
	}
	if err := app.editOnSubmit("80"); err != nil {
		t.Fatalf("Auto-Compact %% save 80: %v", err)
	}
	if got := app.srv.Config().Sessions.AutoCompactPercent; got != 80 {
		t.Fatalf("AutoCompactPercent = %d, want 80", got)
	}
	if got := findRow("Auto-Compact %").value; got != "80% of context window" {
		t.Fatalf("Auto-Compact %% display = %q", got)
	}
	if err := app.editOnSubmit(""); err != nil {
		t.Fatalf("Auto-Compact %% save blank: %v", err)
	}
	if got := app.srv.Config().Sessions.AutoCompactPercent; got != 0 {
		t.Fatalf("AutoCompactPercent after blank = %d, want 0", got)
	}

	// Auto-Compact Tokens: validation, set, and disable.
	app.runSetting(tokRow.idx)
	if app.modal != modalEditText || app.editTitle != "Auto-Compact Tokens" {
		t.Fatalf("opened modal %v %q", app.modal, app.editTitle)
	}
	for _, bad := range []string{"-1", "abc"} {
		if err := app.editOnSubmit(bad); err == nil {
			t.Errorf("Auto-Compact Tokens accepted invalid input %q", bad)
		}
	}
	if err := app.editOnSubmit("256000"); err != nil {
		t.Fatalf("Auto-Compact Tokens save 256000: %v", err)
	}
	if got := app.srv.Config().Sessions.AutoCompactTokens; got != 256000 {
		t.Fatalf("AutoCompactTokens = %d, want 256000", got)
	}
	if got := findRow("Auto-Compact Tokens").value; got != "256000 tokens" {
		t.Fatalf("Auto-Compact Tokens display = %q", got)
	}
	if err := app.editOnSubmit("0"); err != nil {
		t.Fatalf("Auto-Compact Tokens save 0: %v", err)
	}
	if got := app.srv.Config().Sessions.AutoCompactTokens; got != 0 {
		t.Fatalf("AutoCompactTokens after 0 = %d, want 0", got)
	}

	// Auto-Compact Idle: validation, set, and disable.
	app.runSetting(idleRow.idx)
	if app.modal != modalEditText || app.editTitle != "Auto-Compact Idle" {
		t.Fatalf("opened modal %v %q", app.modal, app.editTitle)
	}
	for _, bad := range []string{"-1", "abc"} {
		if err := app.editOnSubmit(bad); err == nil {
			t.Errorf("Auto-Compact Idle accepted invalid input %q", bad)
		}
	}
	if err := app.editOnSubmit("240"); err != nil {
		t.Fatalf("Auto-Compact Idle save 240: %v", err)
	}
	if got := app.srv.Config().Sessions.AutoCompactIdleSeconds; got != 240 {
		t.Fatalf("AutoCompactIdleSeconds = %d, want 240", got)
	}
	if got := findRow("Auto-Compact Idle").value; got != "4m idle" {
		t.Fatalf("Auto-Compact Idle display = %q, want 4m idle", got)
	}
	if err := app.editOnSubmit("90"); err != nil {
		t.Fatalf("Auto-Compact Idle save 90: %v", err)
	}
	if got := findRow("Auto-Compact Idle").value; got != "90s idle" {
		t.Fatalf("Auto-Compact Idle display = %q, want 90s idle", got)
	}
	for _, tc := range []struct {
		in      string
		wantSec int
		wantRow string
	}{
		{"55m", 3300, "55m idle"},
		{"1h", 3600, "1h idle"},
		{"1h30m", 5400, "1h 30m idle"},
		{"23h", 82800, "23h idle"},
		{"82800", 82800, "23h idle"},
	} {
		if err := app.editOnSubmit(tc.in); err != nil {
			t.Fatalf("Auto-Compact Idle save %q: %v", tc.in, err)
		}
		if got := app.srv.Config().Sessions.AutoCompactIdleSeconds; got != tc.wantSec {
			t.Fatalf("AutoCompactIdleSeconds(%q) = %d, want %d", tc.in, got, tc.wantSec)
		}
		if got := findRow("Auto-Compact Idle").value; got != tc.wantRow {
			t.Fatalf("Auto-Compact Idle display(%q) = %q, want %q", tc.in, got, tc.wantRow)
		}
	}
	if err := app.editOnSubmit("0"); err != nil {
		t.Fatalf("Auto-Compact Idle save 0: %v", err)
	}
	if got := app.srv.Config().Sessions.AutoCompactIdleSeconds; got != 0 {
		t.Fatalf("AutoCompactIdleSeconds after 0 = %d, want 0", got)
	}
}

func TestNewGlobalSettingsInTUI(t *testing.T) {
	app := newMenuApp(t, "7", 0)
	t.Cleanup(func() { _ = app.srv.Stop(context.Background()) })

	// Allow Remote toggle
	app.runSetting(23)
	if !app.srv.Config().Server.AllowRemote {
		t.Fatal("AllowRemote not toggled on")
	}

	// Agent Timeout edit
	app.runSetting(24)
	if err := app.editOnSubmit("180"); err != nil {
		t.Fatalf("Agent Timeout save 180: %v", err)
	}
	if got := app.srv.Config().Server.AgentSilenceTimeoutSeconds; got != 180 {
		t.Fatalf("AgentSilenceTimeoutSeconds = %d, want 180", got)
	}
	if err := app.editOnSubmit("-1"); err != nil {
		t.Fatalf("Agent Timeout save -1: %v", err)
	}
	if got := app.srv.Config().Server.AgentSilenceTimeoutSeconds; got != -1 {
		t.Fatalf("AgentSilenceTimeoutSeconds = %d, want -1", got)
	}

	// ACP Mode Menu & Host MCP toggles
	app.runSetting(25)
	if !app.srv.Config().ACP.ExposeModes {
		t.Fatal("ACP.ExposeModes not toggled on")
	}
	app.runSetting(26)
	if !app.srv.Config().ACP.DisableHostMCP {
		t.Fatal("ACP.DisableHostMCP not toggled on")
	}

	// Privacy submenu: toggle RedactEmails & add/remove custom pattern
	privItems, _ := app.privacyMenu()
	privItems[2].run() // Redact emails
	if app.srv.Config().Privacy.RedactEmails {
		t.Fatal("Privacy.RedactEmails not toggled off")
	}
	patItems := app.privacyPatternItems()
	patItems[0].run() // Add pattern
	if err := app.editOnSubmit("badformat"); err == nil {
		t.Fatal("expected error for invalid privacy pattern format")
	}
	if err := app.editOnSubmit("tok=tok_[a-z]+"); err != nil {
		t.Fatalf("add privacy pattern: %v", err)
	}
	if got := len(app.srv.Config().Privacy.CustomPatterns); got != 1 {
		t.Fatalf("CustomPatterns len = %d, want 1", got)
	}
	patItems = app.privacyPatternItems()
	patItems[1].run() // Remove tok
	if got := len(app.srv.Config().Privacy.CustomPatterns); got != 0 {
		t.Fatalf("CustomPatterns len after remove = %d, want 0", got)
	}

	// Alerts submenu: toggle Desktop
	alertItems, _ := app.alertsMenu()
	beforeDesktop := app.srv.Config().Alerts.Desktop
	alertItems[1].run()
	if app.srv.Config().Alerts.Desktop == beforeDesktop {
		t.Fatal("Alerts.Desktop did not toggle")
	}

	// Cache submenu: MaxEntries & TTLSeconds
	cacheItems, _ := app.cacheMenu()
	cacheItems[1].run()
	if err := app.editOnSubmit("500"); err != nil {
		t.Fatalf("Cache MaxEntries: %v", err)
	}
	cacheItems[2].run()
	if err := app.editOnSubmit("120"); err != nil {
		t.Fatalf("Cache TTLSeconds: %v", err)
	}
	if c := app.srv.Config().Cache; c.MaxEntries != 500 || c.TTLSeconds != 120 {
		t.Fatalf("Cache = %+v, want MaxEntries=500 TTLSeconds=120", c)
	}

	// Decision submenu: pick VisionModel from model picker
	decItems, _ := app.decisionMenu()
	visionChoices := decItems[6].sub()
	if len(visionChoices) < 2 {
		t.Fatalf("expected catalog models in vision picker, got %d", len(visionChoices))
	}
	visionChoices[1].run()
	if app.srv.Config().Decision.VisionModel == "" {
		t.Fatal("Decision.VisionModel was not set by picker")
	}

	// Image Prompt Writer menu: pick a model then clear
	imgChoices, _ := app.imagePromptWriterMenu()
	if len(imgChoices) < 2 {
		t.Fatalf("expected catalog models in image prompt writer picker, got %d", len(imgChoices))
	}
	imgChoices[1].run()
	if app.srv.Config().Images.PromptWriter == "" {
		t.Fatal("Images.PromptWriter was not set")
	}
	imgChoices[0].run()
	if app.srv.Config().Images.PromptWriter != "" {
		t.Fatal("Images.PromptWriter was not cleared")
	}

	// Cascade Exhausted Quota toggle (defaults to ON, toggles off and back on)
	if !app.srv.Config().UI.EffectiveCascadeExhaustedQuota() {
		t.Fatal("CascadeExhaustedQuota should default to true")
	}
	app.runSetting(33)
	if app.srv.Config().UI.EffectiveCascadeExhaustedQuota() {
		t.Fatal("CascadeExhaustedQuota did not toggle off")
	}
	app.runSetting(33)
	if !app.srv.Config().UI.EffectiveCascadeExhaustedQuota() {
		t.Fatal("CascadeExhaustedQuota did not toggle back on")
	}
}

func TestNewAccountSettingsInTUI(t *testing.T) {
	app := newMenuApp(t, "2", 0)
	t.Cleanup(func() { _ = app.srv.Stop(context.Background()) })

	// Subscription account: CustomEnv set & remove
	subAcct := app.srv.Config().Accounts[0]
	envItems := app.accountEnvItems(subAcct.ID)
	envItems[0].run()
	if err := app.editOnSubmit("FOO=bar"); err != nil {
		t.Fatalf("set env FOO=bar: %v", err)
	}
	if got := app.srv.Config().FindAccount(subAcct.ID).CustomEnv["FOO"]; got != "bar" {
		t.Fatalf("CustomEnv[FOO] = %q, want bar", got)
	}
	envItems = app.accountEnvItems(subAcct.ID)
	envItems[1].run()
	if _, ok := app.srv.Config().FindAccount(subAcct.ID).CustomEnv["FOO"]; ok {
		t.Fatal("CustomEnv[FOO] was not removed")
	}

	// API-key account: ContextWindow, StartTimeoutSeconds, StopCommand, StopAfterIdleSeconds
	apiAcct := app.srv.Config().Accounts[1]
	app.editAccountContextWindow(apiAcct)
	if err := app.editOnSubmit("128000"); err != nil {
		t.Fatalf("ContextWindow: %v", err)
	}
	if got := app.srv.Config().FindAccount(apiAcct.ID).ContextWindow; got != 128000 {
		t.Fatalf("ContextWindow = %d, want 128000", got)
	}

	// Point API-key account at localhost so local-server commands validate.
	cfg := app.srv.Config()
	cfg.FindAccount(apiAcct.ID).BaseURL = "http://127.0.0.1:8080/v1"
	_ = app.srv.ReloadConfig(cfg)
	apiAcct = *app.srv.Config().FindAccount(apiAcct.ID)

	app.editAccountStartTimeout(apiAcct)
	if err := app.editOnSubmit("90"); err != nil {
		t.Fatalf("StartTimeoutSeconds: %v", err)
	}
	app.editAccountStopAfterIdle(apiAcct)
	if err := app.editOnSubmit("300"); err != nil {
		t.Fatalf("StopAfterIdleSeconds: %v", err)
	}
	if got := app.srv.Config().FindAccount(apiAcct.ID); got.StartTimeoutSeconds != 90 || got.StopAfterIdleSeconds != 300 {
		t.Fatalf("local server timings = (%d, %d), want (90, 300)", got.StartTimeoutSeconds, got.StopAfterIdleSeconds)
	}
}

// tuiExemptConfigFields lists config struct fields that are intentionally not
// exposed as editable TUI settings (internal state, derived caches, or legacy
// request-count fields). Adding a user-facing setting to internal/config/config.go
// without wiring it into internal/tui/ fails TestAllConfigSettingsCoveredByTUI.
var tuiExemptConfigFields = map[string]string{
	"UIConfig.OnboardingComplete":          "internal wizard completion flag",
	"UIConfig.HostAuthPromptDismissed":     "internal prompt dismissal flag",
	"AccountConfig.ID":                     "derived from backend + name",
	"AccountConfig.Kind":                   "fixed by backend preset at creation",
	"AccountConfig.Backend":                "fixed by backend preset at creation",
	"AccountConfig.DisabledReason":         "runtime status set by health/pool",
	"AccountConfig.AvailableModels":        "discovered upstream catalog cache",
	"AccountConfig.DisabledModels":         "managed via Models picker",
	"AccountConfig.ModelMeta":              "discovered upstream model metadata",
	"AccountConfig.ModelLabels":            "discovered upstream display names",
	"AccountConfig.ModelEfforts":           "discovered upstream effort levels",
	"AccountConfig.PermissionModeExplicit": "in-memory flag (toml:\"-\")",
	"AccountConfig.HourlyLimit":            "legacy request-count cap (superseded by Limits)",
	"AccountConfig.DailyLimit":             "legacy request-count cap (superseded by Limits)",
	"AccountConfig.WeeklyLimit":            "legacy request-count cap (superseded by Limits)",
	"LimitsConfig.Weekly":                  "edited generically via limits.Fields in limits_modal.go",
	"LimitsConfig.Monthly":                 "edited generically via limits.Fields in limits_modal.go",
	"LimitsConfig.Balance":                 "edited generically via limits.Fields in limits_modal.go",
}

// TestAllConfigSettingsCoveredByTUI enforces the AGENTS.md rule that every
// user-facing config field in internal/config/config.go is wired into the TUI.
func TestAllConfigSettingsCoveredByTUI(t *testing.T) {
	selectors := map[string]bool{}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read internal/tui: %v", err)
	}
	fset := token.NewFileSet()
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.SelectorExpr:
				selectors[x.Sel.Name] = true
			case *ast.KeyValueExpr:
				if id, ok := x.Key.(*ast.Ident); ok {
					selectors[id.Name] = true
				}
			}
			return true
		})
	}

	typesToCheck := []reflect.Type{
		reflect.TypeFor[config.ServerConfig](),
		reflect.TypeFor[config.UIConfig](),
		reflect.TypeFor[config.ACPConfig](),
		reflect.TypeFor[config.CatalogConfig](),
		reflect.TypeFor[config.HealthConfig](),
		reflect.TypeFor[config.PrivacyConfig](),
		reflect.TypeFor[config.AlertsConfig](),
		reflect.TypeFor[config.CacheConfig](),
		reflect.TypeFor[config.DecisionConfig](),
		reflect.TypeFor[config.SessionsConfig](),
		reflect.TypeFor[config.LimitsConfig](),
		reflect.TypeFor[config.ImagesConfig](),
		reflect.TypeFor[config.GCConfig](),
		reflect.TypeFor[config.AccountConfig](),
	}

	for _, typ := range typesToCheck {
		for i := range typ.NumField() {
			field := typ.Field(i)
			if !field.IsExported() {
				continue
			}
			key := typ.Name() + "." + field.Name
			if reason, exempt := tuiExemptConfigFields[key]; exempt {
				if strings.TrimSpace(reason) == "" {
					t.Errorf("tuiExemptConfigFields[%q] must state a reason", key)
				}
				continue
			}
			if !selectors[field.Name] {
				t.Errorf("config field %s is not referenced in internal/tui/*.go — expose it in the TUI (see AGENTS.md) or add it to tuiExemptConfigFields if internal-only", key)
			}
		}
	}
}

func TestAutoGCSettings(t *testing.T) {
	app := newMenuApp(t, "7", 0)
	t.Cleanup(func() { _ = app.srv.Stop(context.Background()) })

	findRow := func(label string) settingRow {
		t.Helper()
		for _, r := range app.settingsRows() {
			if r.label == label {
				return r
			}
		}
		t.Fatalf("missing settings row %q", label)
		return settingRow{}
	}

	if got := findRow("Auto GC").value; got != "off" {
		t.Fatalf("initial Auto GC = %q, want off", got)
	}
	app.runSetting(findRow("Auto GC").idx)
	if !app.srv.Config().GC.Enabled {
		t.Fatal("Auto GC toggle did not enable GC")
	}
	if got := findRow("Auto GC").value; got != "ON (every 24h)" {
		t.Fatalf("enabled Auto GC = %q, want ON (every 24h)", got)
	}

	app.runSetting(findRow("Auto GC Interval").idx)
	if err := app.editOnSubmit("-1"); err == nil {
		t.Fatal("Auto GC Interval accepted negative value")
	}
	if err := app.editOnSubmit("12"); err != nil {
		t.Fatalf("Auto GC Interval save 12: %v", err)
	}
	if got := app.srv.Config().GC.IntervalHours; got != 12 {
		t.Fatalf("IntervalHours = %d, want 12", got)
	}

	app.runSetting(findRow("Auto GC Orphan Age").idx)
	if err := app.editOnSubmit("48"); err != nil {
		t.Fatalf("Auto GC Orphan Age save 48: %v", err)
	}
	if got := app.srv.Config().GC.OrphanAgeHours; got != 48 {
		t.Fatalf("OrphanAgeHours = %d, want 48", got)
	}

	app.runSetting(findRow("Auto GC Keep Backups").idx)
	if err := app.editOnSubmit("3"); err != nil {
		t.Fatalf("Auto GC Keep Backups save 3: %v", err)
	}
	if got := app.srv.Config().GC.KeepBackups; got != 3 {
		t.Fatalf("KeepBackups = %d, want 3", got)
	}

	maintRow := findRow("Maintenance")
	if maintRow.idx != settingMaintenance {
		t.Fatalf("Maintenance idx = %d, want %d", maintRow.idx, settingMaintenance)
	}
	items, _ := app.maintenanceMenu()
	if len(items) != 8 {
		t.Fatalf("maintenanceMenu len = %d, want 8", len(items))
	}
}
