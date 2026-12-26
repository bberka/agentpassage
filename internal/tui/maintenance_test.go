package tui

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/connect"
	"github.com/bberka/agentpassage/internal/doctor"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/pool"
	"github.com/bberka/agentpassage/internal/service"
)

func TestMaintenanceBackupTransferAndEnvMasking(t *testing.T) {
	app := newMenuApp(t, "7", 0)
	t.Cleanup(func() { _ = app.srv.Stop(context.Background()) })

	cfg := app.srv.Config()
	origKey := cfg.Server.LocalKey
	if got := formatExportEnv(cfg, "sh", "MASKED"); !strings.Contains(got, `export OPENAI_API_KEY="MASKED"`) {
		t.Fatalf("unexpected sh export env: %q", got)
	}
	if got := formatExportEnv(cfg, "powershell", "MASKED"); !strings.Contains(got, `$env:OPENAI_API_KEY = "MASKED"`) {
		t.Fatalf("unexpected powershell export env: %q", got)
	}
	if got := formatExportEnv(cfg, "fish", "MASKED"); !strings.Contains(got, `set -gx OPENAI_API_KEY "MASKED"`) {
		t.Fatalf("unexpected fish export env: %q", got)
	}

	envItems := app.exportEnvItems()
	if len(envItems) != 3 {
		t.Fatalf("exportEnvItems len = %d, want 3", len(envItems))
	}
	envItems[0].run()
	if app.modal != modalInfo {
		t.Fatalf("modal = %v, want modalInfo", app.modal)
	}
	if strings.Contains(app.infoBody, origKey) {
		t.Fatal("export env preview leaked local key while revealKey is false")
	}
	if !strings.Contains(app.infoCopyValue, origKey) {
		t.Fatal("export env copy value missing local key")
	}
	_, _ = app.updateInfoModal(tea.KeyMsg{Type: tea.KeyEsc})
	if app.modal != modalNone {
		t.Fatalf("modal after esc = %v, want modalNone", app.modal)
	}

	// Secret-free export-config and import-config merge/replace preserving local key.
	tmp := t.TempDir()
	tomlPath := filepath.Join(tmp, "cfg.toml")
	app.promptExportConfig(tomlPath)
	if err := app.editOnSubmit(tomlPath); err != nil {
		t.Fatalf("export config: %v", err)
	}
	app.promptImportConfig(tomlPath, true)
	if err := app.editOnSubmit(tomlPath); err != nil {
		t.Fatalf("import config merge: %v", err)
	}
	if app.srv.Config().Server.LocalKey != origKey {
		t.Fatal("import config merge changed local key")
	}
	app.promptImportConfig(tomlPath, false)
	if err := app.editOnSubmit(tomlPath); err != nil {
		t.Fatalf("import config replace prompt: %v", err)
	}
	if app.modal != modalConfirm {
		t.Fatalf("import config replace should open confirm modal, got %v", app.modal)
	}
	_, _ = app.updateConfirm(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if app.srv.Config().Server.LocalKey != origKey {
		t.Fatal("import config replace changed local key")
	}

	// Backup and export/import sessions round-trip.
	tarPath := filepath.Join(tmp, "backup.tar.gz")
	app.promptBackupData(tarPath, false)
	if err := app.editOnSubmit(tarPath); err != nil {
		t.Fatalf("backup data: %v", err)
	}
	sessPath := filepath.Join(tmp, "sessions.json")
	app.promptExportSessions(sessPath)
	if err := app.editOnSubmit(sessPath); err != nil {
		t.Fatalf("export sessions: %v", err)
	}
	app.promptImportSessions(sessPath, false)
	if err := app.editOnSubmit(sessPath); err != nil {
		t.Fatalf("import sessions: %v", err)
	}
}

func TestMaintenanceDoctorExplainBenchAndLocalImport(t *testing.T) {
	app := newMenuApp(t, "7", 0)
	t.Cleanup(func() { _ = app.srv.Stop(context.Background()) })

	body, hasFail := formatDoctorReport([]doctor.Check{
		{Name: "config", Status: doctor.StatusOK, Detail: "valid"},
		{Name: "quota", Status: doctor.StatusWarn, Detail: "stale"},
	})
	if hasFail || !strings.Contains(body, "1 ok, 1 warn, 0 fail") {
		t.Fatalf("unexpected doctor report: hasFail=%v body=%q", hasFail, body)
	}

	app.runDoctorChecks()
	if app.modal != modalInfo || !strings.Contains(app.infoTitle, "Doctor") {
		t.Fatalf("doctor checks did not open info modal: modal=%v title=%q", app.modal, app.infoTitle)
	}

	pct := 42.0
	exText := formatRouteExplanation(gateway.RouteExplanation{
		RequestedModel: "deepseek/deepseek-v4.1-flash",
		UpstreamModel:  "deepseek-v4.1-flash",
		Backend:        "vercel",
		Rule:           "deepseek/*",
		Pool: pool.Explanation{
			Strategy: "failover",
			Chosen:   "vercel/default",
			Why:      "only eligible account",
			Candidates: []pool.CandidateExplanation{
				{Account: "vercel/default", Status: "eligible", QuotaUsedPct: &pct},
			},
		},
	})
	if !strings.Contains(exText, "vercel/default") || !strings.Contains(exText, "42% used") {
		t.Fatalf("unexpected route explanation: %q", exText)
	}

	_, _ = app.Update(explainRouteDoneMsg{ex: gateway.RouteExplanation{RequestedModel: "m1", Error: "no route"}})
	if app.modal != modalInfo || !strings.Contains(app.infoBody, "no route") {
		t.Fatalf("explainRouteDoneMsg did not open info modal: %q", app.infoBody)
	}

	_, _ = app.Update(benchDoneMsg{model: "m1", ttft: 120 * time.Millisecond, total: 500 * time.Millisecond, estTPS: 42.5})
	if app.modal != modalInfo || !strings.Contains(app.infoBody, "120ms") {
		t.Fatalf("benchDoneMsg did not open info modal: %q", app.infoBody)
	}

	_, _ = app.Update(localImportDoneMsg{hits: []localImportHit{
		{backend: "ollama", name: "local", baseURL: "http://127.0.0.1:11434/v1", models: []string{"llama3"}},
	}})
	if app.srv.Config().FindAccount("ollama-local") == nil {
		t.Fatal("localImportDoneMsg did not save ollama-local account")
	}
}

func TestMaintenanceUninstallAndDuplicatesConfirm(t *testing.T) {
	app := newMenuApp(t, "7", 0)
	t.Cleanup(func() { _ = app.srv.Stop(context.Background()) })

	// Add an agent account and a direct account serving the same model.
	cfg := app.srv.Config()
	cfg.Accounts = append(cfg.Accounts,
		config.AccountConfig{
			ID: "agy-main", Name: "main", Kind: config.KindACP, Backend: "agy",
			Enabled: true, Models: []string{"anthropic/claude-sonnet-5.5"}, AvailableModels: []string{"anthropic/claude-sonnet-5.5"},
		},
		config.AccountConfig{
			ID: "anthropic-main", Name: "main", Kind: config.KindAPIKey, Backend: "anthropic",
			Enabled: true, Models: []string{"claude-sonnet-5.5"}, AvailableModels: []string{"claude-sonnet-5.5"},
		},
	)
	_ = app.srv.ReloadConfig(cfg)

	app.confirmDisableDuplicateModels()
	if app.modal != modalConfirm || !strings.Contains(app.confirmText, "claude-sonnet-5.5") {
		t.Fatalf("expected duplicate confirm modal, got modal=%v text=%q", app.modal, app.confirmText)
	}
	_, _ = app.updateConfirm(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	acct := app.srv.Config().FindAccount("agy-main")
	if acct == nil || slices.Contains(acct.Models, "anthropic/claude-sonnet-5.5") || !slices.Contains(acct.DisabledModels, "anthropic/claude-sonnet-5.5") {
		t.Fatalf("expected duplicate model disabled on agy-main, got %+v", acct)
	}

	origList := connectListTargets
	origDisc := connectDisconnectAll
	origSvcSt := serviceStatus
	origSvcUn := serviceUninstall
	t.Cleanup(func() {
		connectListTargets = origList
		connectDisconnectAll = origDisc
		serviceStatus = origSvcSt
		serviceUninstall = origSvcUn
	})
	disconnected := false
	uninstalled := false
	connectListTargets = func() []connect.Target {
		return []connect.Target{{Name: "Cursor", AutoApply: true, ConfigPath: "/tmp/cursor.json", Connected: true}}
	}
	connectDisconnectAll = func() ([]connect.Result, []error) {
		disconnected = true
		return []connect.Result{{Target: connect.Target{Name: "Cursor"}}}, nil
	}
	serviceStatus = func() service.StatusInfo { return service.StatusInfo{Installed: true, Running: true, Manager: "mock"} }
	serviceUninstall = func() error { uninstalled = true; return nil }

	app.confirmUninstallAll()
	if app.modal != modalConfirm || !strings.Contains(app.confirmText, "/tmp/cursor.json") {
		t.Fatalf("expected uninstall preview modal, got modal=%v text=%q", app.modal, app.confirmText)
	}
	_, _ = app.updateConfirm(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if !disconnected || !uninstalled {
		t.Fatalf("expected disconnect+uninstall called, got disconnected=%v uninstalled=%v", disconnected, uninstalled)
	}
}
