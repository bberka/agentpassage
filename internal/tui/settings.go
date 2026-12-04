package tui

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/secrets"
	"github.com/bberka/agentpassage/internal/service"
)

const settingsCount = 21

// Settings rows that open a menu instead of acting at once.
const (
	settingLocalKey = 2
	settingService  = 6
)

// Tests replace these so they don't touch the real service manager.
var (
	serviceStatus    = service.Status
	serviceUninstall = service.Uninstall
)

func (a *App) updateSettings(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	rows := a.filteredSettings()
	if a.settingCursor >= len(rows) {
		a.settingCursor = max(len(rows)-1, 0)
	}

	switch msg.String() {
	case "up", "k":
		if a.settingCursor > 0 {
			a.settingCursor--
		}
	case "down", "j":
		if a.settingCursor < len(rows)-1 {
			a.settingCursor++
		}
	case "v":
		a.revealKey = !a.revealKey
	case "c":
		a.copyLocalKey()
	case "g":
		a.confirmRotateLocalKey()
	case "enter", " ":
		if len(rows) == 0 {
			return a, nil
		}
		idx := rows[a.settingCursor].idx
		switch idx {
		case settingLocalKey:
			a.openMenu("Local Key", a.localKeyMenu)
		case settingService:
			a.openMenu("Background Service", a.serviceMenu)
		default:
			return a, a.runSetting(idx)
		}
	case "S":
		if len(rows) == 0 {
			return a, nil
		}
		idx := rows[a.settingCursor].idx
		if idx == settingService || idx == settingService+1 {
			a.confirmUninstallService()
		}
	}
	return a, nil
}

// settingRow is one settings line and the index runSetting uses for it.
type settingRow struct {
	label string
	value string
	idx   int
}

// filteredSettings returns the settings rows that match the current filter,
// keeping their real indices so actions reach the same setting.
func (a *App) filteredSettings() []settingRow {
	rows := a.settingsRows()
	if a.filterText == "" {
		return rows
	}
	q := strings.ToLower(a.filterText)
	var out []settingRow
	for _, r := range rows {
		if strings.Contains(strings.ToLower(r.label), q) || strings.Contains(strings.ToLower(r.value), q) {
			out = append(out, r)
		}
	}
	return out
}

func (a *App) localKeyMenu() (row, screen []menuItem) {
	return []menuItem{
		{label: "Copy key", key: "c", run: func() tea.Cmd { a.copyLocalKey(); return nil }},
		a.revealKeyItem(),
		{label: "New key", key: "g", run: func() tea.Cmd { a.confirmRotateLocalKey(); return nil }},
	}, nil
}

func (a *App) serviceMenu() (row, screen []menuItem) {
	st := serviceStatus()
	label := "Restart"
	switch {
	case !st.Installed:
		label = "Install and start"
	case !st.Running:
		label = "Start"
	}
	row = []menuItem{{label: label, run: func() tea.Cmd { a.runService(); return nil }}}
	if st.Installed {
		row = append(row, menuItem{label: "Uninstall", key: "S", run: func() tea.Cmd { a.confirmUninstallService(); return nil }})
	}
	return row, nil
}

func (a *App) confirmRotateLocalKey() {
	a.askConfirm(
		"Rotate Primary API Key",
		"Generate a new primary local API key?\nThe current key will stop working immediately and connected clients must be updated.",
		"rotate key",
		a.rotateLocalKey,
	)
}

func (a *App) rotateLocalKey() {
	cfg := a.srv.Config()
	cfg.Server.LocalKey = config.GenerateLocalKey()
	_ = a.srv.ReloadConfig(cfg)
	a.setStatus("Rotated local API key (clients must use the new key)", false)
}

func (a *App) confirmUninstallService() {
	a.askConfirm(
		"Uninstall Background Service",
		"Stop and uninstall the apx background service?\nThe service unit file will be removed.",
		"uninstall",
		a.uninstallService,
	)
}

func (a *App) uninstallService() {
	if err := serviceUninstall(); err != nil {
		a.setStatus("Service uninstall failed: "+err.Error(), true)
	} else {
		a.setStatus("Stopped & uninstalled background service", false)
	}
}

// runService installs the background service, starts it, or restarts it,
// whichever it needs next.
func (a *App) runService() {
	st := serviceStatus()
	if !st.Installed {
		wasLocal := a.detachLocalGateway()
		if unit, err := service.Install(a.srv.DataDir(), true); err != nil {
			if wasLocal {
				_ = a.srv.Start()
			}
			a.setStatus("Service install failed: "+err.Error(), true)
		} else {
			a.attachToService()
			a.setStatus("Installed, enabled auto-start & attached to service: "+unit, false)
		}
	} else if !st.Running {
		a.detachLocalGateway()
		if err := service.Start(); err != nil {
			a.setStatus("Service start failed: "+err.Error(), true)
		} else {
			a.attachToService()
			a.setStatus("Started & attached to background service", false)
		}
	} else {
		if err := service.Restart(); err != nil {
			a.setStatus("Service restart failed: "+err.Error(), true)
		} else {
			a.attachToService()
			a.setStatus("Restarted background service", false)
		}
	}
}

// runSetting edits or toggles the settings row at idx.
func (a *App) runSetting(idx int) tea.Cmd {
	cfg := a.srv.Config()
	switch idx {
	case 0:
		return a.openEditModal("Server Port", "TCP port (1-65535); restart required to rebind", strconv.Itoa(cfg.Server.Port), func(val string) error {
			p, err := strconv.Atoi(val)
			if err != nil || p < 1 || p > 65535 {
				return fmt.Errorf("invalid port %q", val)
			}
			cfg := a.srv.Config()
			cfg.Server.Port = p
			_ = a.srv.ReloadConfig(cfg)
			a.setStatus(fmt.Sprintf("Saved port %d (restart apx to apply)", p), false)
			return nil
		})
	case 1:
		return a.openEditModal("Bind Address", "Default 127.0.0.1 (non-loopback requires --allow-remote)", cfg.Server.Bind, func(val string) error {
			if val == "" {
				val = config.DefaultBind
			}
			cfg := a.srv.Config()
			cfg.Server.Bind = val
			_ = a.srv.ReloadConfig(cfg)
			a.setStatus("Saved bind address "+val+" (restart apx to apply)", false)
			return nil
		})
	case 3:
		themes := []string{"auto", "dark", "light", "transparent", "ansi16"}
		next := themes[0]
		for i, t := range themes {
			if t == cfg.UI.Theme {
				next = themes[(i+1)%len(themes)]
				break
			}
		}
		cfg.UI.Theme = next
		a.applyTheme(next)
		_ = a.srv.ReloadConfig(cfg)
		a.setStatus("Theme set to "+next, false)
	case 4:
		if cfg.ACP.ToolActivity == config.ToolActivityDrop {
			cfg.ACP.ToolActivity = config.ToolActivityText
		} else {
			cfg.ACP.ToolActivity = config.ToolActivityDrop
		}
		_ = a.srv.ReloadConfig(cfg)
		a.setStatus("ACP tool activity streaming: "+cfg.ACP.ToolActivity, false)
	case 5:
		a.copyToClipboard("data directory", a.srv.DataDir())
	case 7: // Toggle Auto-Start on Login
		st := service.Status()
		next := !st.Enabled
		a.setAutoStart(next)
	case 8: // Cycle Health Check Interval: off -> 1m -> 5m -> 15m -> 30m -> off
		intervals := []int{0, 60, 300, 900, 1800}
		cur := 0
		if cfg.Health.Enabled {
			cur = cfg.Health.IntervalSeconds
		}
		next := intervals[1]
		for i, v := range intervals {
			if v == cur {
				next = intervals[(i+1)%len(intervals)]
				break
			}
		}
		cfg.Health.Enabled = next > 0
		cfg.Health.IntervalSeconds = next
		_ = a.srv.ReloadConfig(cfg)
		if next == 0 {
			a.setStatus("Background health checks disabled", false)
		} else {
			a.setStatus(fmt.Sprintf("Background health check interval set to %s", formatHealthInterval(next)), false)
		}
	case 9: // Manage Multiple API Keys
		a.openKeysModal()
	case 10: // Remote Access Guide (Tailscale & Cloudflare Tunnel)
		a.openRemoteModal()
	case 11: // Toggle Reversible Privacy Filter
		cfg.Privacy.Enabled = !cfg.Privacy.Enabled
		_ = a.srv.ReloadConfig(cfg)
		if cfg.Privacy.Enabled {
			a.setStatus("Privacy filter enabled (reversible redaction for API keys, emails, phones)", false)
		} else {
			a.setStatus("Privacy filter disabled", false)
		}
	case 12: // Toggle Desktop Alerts
		cfg.Alerts.Enabled = !cfg.Alerts.Enabled
		if cfg.Alerts.Enabled && !cfg.Alerts.Desktop && cfg.Alerts.WebhookURL == "" {
			cfg.Alerts.Desktop = true
		}
		_ = a.srv.ReloadConfig(cfg)
		a.setStatus(fmt.Sprintf("Alerts enabled=%v desktop=%v", cfg.Alerts.Enabled, cfg.Alerts.Desktop), false)
	case 13: // Edit Alerts Webhook URL
		return a.openEditModal("Alerts Webhook URL", "POST JSON alert events to this URL (blank = off)", cfg.Alerts.WebhookURL, func(val string) error {
			cfg := a.srv.Config()
			cfg.Alerts.WebhookURL = strings.TrimSpace(val)
			if cfg.Alerts.WebhookURL != "" {
				cfg.Alerts.Enabled = true
			}
			_ = a.srv.ReloadConfig(cfg)
			a.setStatus("Saved alerts webhook URL", false)
			return nil
		})
	case 14:
		return a.openEditModal("Quota Alert %", "Alert when a limit reaches this percent used (blank or 0 = off)", strconv.Itoa(cfg.Alerts.QuotaThresholdPct), func(val string) error {
			v, err := strconv.Atoi(orZero(val))
			if err != nil || v < 0 || v > 100 {
				return fmt.Errorf("enter a whole percent from 0 to 100")
			}
			c := a.srv.Config()
			c.Alerts.QuotaThresholdPct = v
			if v > 0 {
				enableAlertDestination(c)
			}
			_ = a.srv.ReloadConfig(c)
			a.setStatus("Saved quota alert threshold", false)
			return nil
		})
	case 15:
		return a.openEditModal("Low Balance Alert", "Alert below this amount, in the balance's own currency (blank or 0 = off)", strconv.FormatFloat(cfg.Alerts.BalanceThreshold, 'f', -1, 64), func(val string) error {
			v, err := strconv.ParseFloat(orZero(val), 64)
			if err != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
				return fmt.Errorf("enter an amount of 0 or more")
			}
			c := a.srv.Config()
			c.Alerts.BalanceThreshold = v
			if v > 0 {
				enableAlertDestination(c)
			}
			_ = a.srv.ReloadConfig(c)
			a.setStatus("Saved low balance threshold", false)
			return nil
		})
	case 16:
		return a.openEditModal("Balance Reminder", "Repeat the low balance alert every N hours (blank or 0 = once)", strconv.Itoa(cfg.Alerts.ReminderHours), func(val string) error {
			v, err := strconv.Atoi(orZero(val))
			if err != nil || v < 0 {
				return fmt.Errorf("enter a whole number of hours, 0 or more")
			}
			c := a.srv.Config()
			c.Alerts.ReminderHours = v
			_ = a.srv.ReloadConfig(c)
			a.setStatus("Saved balance reminder interval", false)
			return nil
		})
	case 17: // Toggle Local Response Cache
		cfg.Cache.Enabled = !cfg.Cache.Enabled
		_ = a.srv.ReloadConfig(cfg)
		a.setStatus(fmt.Sprintf("Local response/embedding cache = %v", cfg.Cache.Enabled), false)
	case 18: // Toggle Decision Auto-Router Model (apx/auto)
		cfg.Decision.Enabled = !cfg.Decision.Enabled
		if cfg.Decision.Enabled && cfg.Decision.ModelID == "" {
			cfg.Decision.ModelID = "apx/auto"
		}
		_ = a.srv.ReloadConfig(cfg)
		a.setStatus(fmt.Sprintf("Decision model (%s) = %v", cfg.Decision.ModelID, cfg.Decision.Enabled), false)
	case 20:
		return a.openLimitsModal(nil)
	case 19: // Toggle Session Wait-for-Reset on Quota Exhaustion
		cfg.Sessions.WaitForResetWhenExhausted = !cfg.Sessions.WaitForResetWhenExhausted
		_ = a.srv.ReloadConfig(cfg)
		if cfg.Sessions.WaitForResetWhenExhausted {
			a.setStatus("Wait on quota enabled (conversations wait for reset instead of switching accounts)", false)
		} else {
			a.setStatus("Wait on quota disabled (conversations switch accounts when exhausted)", false)
		}
	}
	return nil
}

func orZero(val string) string {
	if v := strings.TrimSpace(val); v != "" {
		return v
	}
	return "0"
}

// enableAlertDestination turns alerts on, using desktop notifications when no
// other destination is configured.
func enableAlertDestination(cfg *config.Config) {
	cfg.Alerts.Enabled = true
	if !cfg.Alerts.Desktop && cfg.Alerts.WebhookURL == "" {
		cfg.Alerts.Desktop = true
	}
}

// settingsRows builds every settings row with its action index.
func (a *App) settingsRows() []settingRow {
	cfg := a.srv.Config()

	keyDisp := secrets.Mask(cfg.Server.LocalKey)
	if a.revealKey {
		keyDisp = cfg.Server.LocalKey
	}

	svc := service.Status()
	svcVal := fmt.Sprintf("%s: %s", svc.Manager, svc.Detail)
	autoStartVal := "disabled"
	if svc.Enabled {
		autoStartVal = "enabled"
	}

	healthVal := "off"
	if cfg.Health.Enabled && cfg.Health.IntervalSeconds > 0 {
		healthVal = fmt.Sprintf("every %s", formatHealthInterval(cfg.Health.IntervalSeconds))
	}

	privVal := "off"
	if cfg.Privacy.Enabled {
		privVal = fmt.Sprintf("ON (keys=%v emails=%v phones=%v custom=%d)",
			cfg.Privacy.RedactAPIKeys, cfg.Privacy.RedactEmails, cfg.Privacy.RedactPhones, len(cfg.Privacy.CustomPatterns))
	}

	alertsVal := "off"
	if cfg.Alerts.Enabled {
		alertsVal = fmt.Sprintf("ON (desktop=%v webhook=%v)", cfg.Alerts.Desktop, cfg.Alerts.WebhookURL != "")
	}
	quotaVal := "off"
	if cfg.Alerts.QuotaThresholdPct > 0 {
		quotaVal = fmt.Sprintf("%d%% used", cfg.Alerts.QuotaThresholdPct)
	}
	balanceVal := "off"
	if cfg.Alerts.BalanceThreshold > 0 {
		balanceVal = strconv.FormatFloat(cfg.Alerts.BalanceThreshold, 'f', -1, 64)
	}
	reminderVal := "once"
	if cfg.Alerts.ReminderHours > 0 {
		reminderVal = fmt.Sprintf("every %dh", cfg.Alerts.ReminderHours)
	}
	webhookVal := "none"
	if cfg.Alerts.WebhookURL != "" {
		webhookVal = cfg.Alerts.WebhookURL
	}
	cacheVal := "off"
	if cfg.Cache.Enabled {
		cacheVal = "ON (embeddings, rerank & temperature=0 / X-Apx-Cache: true)"
	}
	decID := cfg.Decision.ModelID
	if decID == "" {
		decID = "apx/auto"
	}
	decVal := fmt.Sprintf("off (%s)", decID)
	if cfg.Decision.Enabled {
		decVal = fmt.Sprintf("ON (%s -> fast=%s coding=%s reasoning=%s)", decID, cfg.Decision.FastModel, cfg.Decision.CodingModel, cfg.Decision.ReasoningModel)
	}
	waitVal := "off (switch accounts when exhausted)"
	if cfg.Sessions.WaitForResetWhenExhausted {
		waitVal = "ON (wait for quota reset on same account)"
	}

	rows := []settingRow{
		{"Port", strconv.Itoa(cfg.Server.Port), 0},
		{"Bind Address", cfg.Server.Bind, 1},
		{"Local Key", keyDisp, 2},
		{"Theme", cfg.UI.Theme, 3},
		{"ACP Tool Activity", cfg.ACP.ToolActivity, 4},
		{"Data Directory", a.srv.DataDir() + "  (" + a.srv.Secrets().Backend() + ")", 5},
		{"Background Service", svcVal, 6},
		{"Auto-Start on Login", autoStartVal, 7},
		{"Health Check", healthVal, 8},
		{"API Keys", fmt.Sprintf("1 primary + %d client key(s)", len(cfg.Server.APIKeys)), 9},
		{"Remote Access", "Tailscale Serve & Cloudflare Tunnel", 10},
		{"Privacy Filter", privVal, 11},
		{"Alerts", alertsVal, 12},
		{"Alerts Webhook", webhookVal, 13},
		{"Quota Alert %", quotaVal, 14},
		{"Low Balance Alert", balanceVal, 15},
		{"Balance Reminder", reminderVal, 16},
		{"Response Cache", cacheVal, 17},
		{"Decision Model", decVal, 18},
		{"Wait on Quota", waitVal, 19},
		{"Custom Usage Limits", limitsSummary(cfg.Limits), 20},
	}
	return rows
}

func (a *App) viewSettings(bodyHeight int) string {
	fullW := max(a.width-2, 40)
	innerW := fullW - 4
	rows := a.filteredSettings()
	if a.settingCursor >= len(rows) {
		a.settingCursor = max(len(rows)-1, 0)
	}

	var lines []string
	lines = append(lines, a.styles.Title.Render("Settings"))
	lines = append(lines, a.styles.Divider.Render(strings.Repeat("─", innerW)))
	lines = append(lines, "")
	if len(rows) == 0 {
		lines = append(lines, "  "+a.styles.Muted.Render(fmt.Sprintf("No settings match %q", a.filterText)))
		return a.styles.Card.Width(fullW).Height(bodyHeight - 2).Render(strings.Join(lines, "\n"))
	}
	// Scroll so the selected row stays visible on short terminals (the card
	// border and the three header lines take the rest of the height).
	visible := min(max(bodyHeight-7, 1), len(rows))
	first := max(a.settingCursor-visible+1, 0)
	for i := first; i < first+visible; i++ {
		r := rows[i]
		line := fmt.Sprintf("%-20s %s", r.label, truncate(r.value, max(innerW-24, 16)))
		if i == a.settingCursor {
			lines = append(lines, a.styles.Selected.Width(innerW).Render("> "+line))
		} else {
			lines = append(lines, "  "+line)
		}
	}
	return a.styles.Card.Width(fullW).Height(bodyHeight - 2).Render(strings.Join(lines, "\n"))
}

func formatHealthInterval(sec int) string {
	if sec <= 0 {
		return "off"
	}
	if sec%60 == 0 {
		return fmt.Sprintf("%dm", sec/60)
	}
	return fmt.Sprintf("%ds", sec)
}
