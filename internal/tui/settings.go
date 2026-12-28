package tui

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/connect"
	"github.com/bberka/agentpassage/internal/doctor"
	"github.com/bberka/agentpassage/internal/gc"
	"github.com/bberka/agentpassage/internal/profilesync"
	"github.com/bberka/agentpassage/internal/secrets"
	"github.com/bberka/agentpassage/internal/service"
	"github.com/bberka/agentpassage/internal/sharing"
)

const settingsCount = 42

// Settings rows that open a menu instead of acting at once.
const (
	settingLocalKey          = 2
	settingService           = 6
	settingPrivacy           = 11
	settingAlerts            = 12
	settingCache             = 17
	settingDecision          = 18
	settingImagePromptWriter = 27
	settingMaintenance       = 41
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
		case settingPrivacy:
			a.openMenu("Privacy Filter", a.privacyMenu)
		case settingAlerts:
			a.openMenu("Alerts", a.alertsMenu)
		case settingCache:
			a.openMenu("Response Cache", a.cacheMenu)
		case settingDecision:
			a.openMenu("Decision Model", a.decisionMenu)
		case settingImagePromptWriter:
			a.openMenu("Image Prompt Writer", a.imagePromptWriterMenu)
		case settingMaintenance:
			a.openMenu("Maintenance", a.maintenanceMenu)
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

func boolOnOff(b bool) string {
	if b {
		return "ON"
	}
	return "off"
}

func (a *App) privacyMenu() (row, screen []menuItem) {
	cfg := a.srv.Config()
	return []menuItem{
		{label: "Privacy filter", value: boolOnOff(cfg.Privacy.Enabled), run: func() tea.Cmd {
			c := a.srv.Config()
			c.Privacy.Enabled = !c.Privacy.Enabled
			_ = a.srv.ReloadConfig(c)
			if c.Privacy.Enabled {
				a.setStatus("Privacy filter enabled", false)
			} else {
				a.setStatus("Privacy filter disabled", false)
			}
			return nil
		}},
		{label: "Redact API keys", value: boolOnOff(cfg.Privacy.RedactAPIKeys), run: func() tea.Cmd {
			c := a.srv.Config()
			c.Privacy.RedactAPIKeys = !c.Privacy.RedactAPIKeys
			_ = a.srv.ReloadConfig(c)
			a.setStatus("Redact API keys: "+boolOnOff(c.Privacy.RedactAPIKeys), false)
			return nil
		}},
		{label: "Redact emails", value: boolOnOff(cfg.Privacy.RedactEmails), run: func() tea.Cmd {
			c := a.srv.Config()
			c.Privacy.RedactEmails = !c.Privacy.RedactEmails
			_ = a.srv.ReloadConfig(c)
			a.setStatus("Redact emails: "+boolOnOff(c.Privacy.RedactEmails), false)
			return nil
		}},
		{label: "Redact phones", value: boolOnOff(cfg.Privacy.RedactPhones), run: func() tea.Cmd {
			c := a.srv.Config()
			c.Privacy.RedactPhones = !c.Privacy.RedactPhones
			_ = a.srv.ReloadConfig(c)
			a.setStatus("Redact phones: "+boolOnOff(c.Privacy.RedactPhones), false)
			return nil
		}},
		{label: "Custom patterns", value: fmt.Sprintf("%d", len(cfg.Privacy.CustomPatterns)), subTitle: "Privacy Patterns", sub: a.privacyPatternItems},
	}, nil
}

func (a *App) privacyPatternItems() []menuItem {
	cfg := a.srv.Config()
	items := []menuItem{
		{label: "Add pattern", run: func() tea.Cmd {
			return a.openEditModal("Add Privacy Pattern", "Format: name=regex (e.g. token=tok_[a-z0-9]+)", "", func(val string) error {
				name, pat, ok := strings.Cut(strings.TrimSpace(val), "=")
				name = strings.TrimSpace(name)
				pat = strings.TrimSpace(pat)
				if !ok || name == "" || pat == "" {
					return fmt.Errorf("use name=regex")
				}
				if _, err := regexp.Compile(pat); err != nil {
					return fmt.Errorf("invalid regex: %w", err)
				}
				c := a.srv.Config()
				c.Privacy.CustomPatterns = append(c.Privacy.CustomPatterns, config.PrivacyPattern{Name: name, Pattern: pat})
				_ = a.srv.ReloadConfig(c)
				a.setStatus("Added privacy pattern "+name, false)
				return nil
			})
		}},
	}
	for i, p := range cfg.Privacy.CustomPatterns {
		idx := i
		pat := p
		items = append(items, menuItem{
			label: "Remove " + pat.Name,
			value: pat.Pattern,
			run: func() tea.Cmd {
				c := a.srv.Config()
				if idx >= 0 && idx < len(c.Privacy.CustomPatterns) {
					c.Privacy.CustomPatterns = append(c.Privacy.CustomPatterns[:idx], c.Privacy.CustomPatterns[idx+1:]...)
					_ = a.srv.ReloadConfig(c)
					a.setStatus("Removed privacy pattern "+pat.Name, false)
				}
				return nil
			},
		})
	}
	return items
}

func (a *App) alertsMenu() (row, screen []menuItem) {
	cfg := a.srv.Config()
	return []menuItem{
		{label: "Alerts", value: boolOnOff(cfg.Alerts.Enabled), run: func() tea.Cmd {
			c := a.srv.Config()
			c.Alerts.Enabled = !c.Alerts.Enabled
			if c.Alerts.Enabled && !c.Alerts.Desktop && c.Alerts.WebhookURL == "" {
				c.Alerts.Desktop = true
			}
			_ = a.srv.ReloadConfig(c)
			a.setStatus(fmt.Sprintf("Alerts enabled=%v desktop=%v", c.Alerts.Enabled, c.Alerts.Desktop), false)
			return nil
		}},
		{label: "Desktop notifications", value: boolOnOff(cfg.Alerts.Desktop), run: func() tea.Cmd {
			c := a.srv.Config()
			c.Alerts.Desktop = !c.Alerts.Desktop
			_ = a.srv.ReloadConfig(c)
			a.setStatus("Desktop alerts: "+boolOnOff(c.Alerts.Desktop), false)
			return nil
		}},
	}, nil
}

func (a *App) cacheMenu() (row, screen []menuItem) {
	cfg := a.srv.Config()
	maxVal := "default"
	if cfg.Cache.MaxEntries > 0 {
		maxVal = strconv.Itoa(cfg.Cache.MaxEntries)
	}
	ttlVal := "default"
	if cfg.Cache.TTLSeconds > 0 {
		ttlVal = fmt.Sprintf("%ds", cfg.Cache.TTLSeconds)
	}
	return []menuItem{
		{label: "Response cache", value: boolOnOff(cfg.Cache.Enabled), run: func() tea.Cmd {
			c := a.srv.Config()
			c.Cache.Enabled = !c.Cache.Enabled
			_ = a.srv.ReloadConfig(c)
			a.setStatus(fmt.Sprintf("Local response/embedding cache = %v", c.Cache.Enabled), false)
			return nil
		}},
		{label: "Max entries", value: maxVal, run: func() tea.Cmd {
			return a.openEditModal("Cache Max Entries", "Maximum cached responses (blank or 0 = default)", strconv.Itoa(cfg.Cache.MaxEntries), func(val string) error {
				v, err := strconv.Atoi(orZero(val))
				if err != nil || v < 0 {
					return fmt.Errorf("enter 0 (default) or a positive count")
				}
				c := a.srv.Config()
				c.Cache.MaxEntries = v
				_ = a.srv.ReloadConfig(c)
				a.setStatus("Saved cache max entries", false)
				return nil
			})
		}},
		{label: "TTL (seconds)", value: ttlVal, run: func() tea.Cmd {
			return a.openEditModal("Cache TTL (seconds)", "How long cached responses stay valid (blank or 0 = default)", strconv.Itoa(cfg.Cache.TTLSeconds), func(val string) error {
				v, err := strconv.Atoi(orZero(val))
				if err != nil || v < 0 {
					return fmt.Errorf("enter 0 (default) or a positive number of seconds")
				}
				c := a.srv.Config()
				c.Cache.TTLSeconds = v
				_ = a.srv.ReloadConfig(c)
				a.setStatus("Saved cache TTL", false)
				return nil
			})
		}},
	}, nil
}

func (a *App) modelPickerItems(current string, noneLabel string, onPick func(modelID string)) []menuItem {
	items := []menuItem{
		{label: noneLabel, value: func() string {
			if current == "" {
				return "current"
			}
			return ""
		}(), run: func() tea.Cmd {
			onPick("")
			return nil
		}},
	}
	for _, m := range a.srv.Router().ListModels(false) {
		id := m.ID
		val := ""
		if id == current {
			val = "current"
		}
		items = append(items, menuItem{
			label: id,
			value: val,
			run: func() tea.Cmd {
				onPick(id)
				return nil
			},
		})
	}
	return items
}

func modelDisplayOrNone(id string) string {
	if id == "" {
		return "none"
	}
	return id
}

func (a *App) decisionMenu() (row, screen []menuItem) {
	cfg := a.srv.Config()
	decID := cfg.Decision.ModelID
	if decID == "" {
		decID = "apx/auto"
	}
	setTarget := func(label string, assign func(*config.DecisionConfig, string)) func(string) {
		return func(id string) {
			c := a.srv.Config()
			assign(&c.Decision, id)
			_ = a.srv.ReloadConfig(c)
			a.setStatus("Decision "+label+": "+modelDisplayOrNone(id), false)
		}
	}
	return []menuItem{
		{label: "Decision router", value: boolOnOff(cfg.Decision.Enabled), run: func() tea.Cmd {
			c := a.srv.Config()
			c.Decision.Enabled = !c.Decision.Enabled
			if c.Decision.Enabled && c.Decision.ModelID == "" {
				c.Decision.ModelID = "apx/auto"
			}
			_ = a.srv.ReloadConfig(c)
			a.setStatus(fmt.Sprintf("Decision model (%s) = %v", c.Decision.ModelID, c.Decision.Enabled), false)
			return nil
		}},
		{label: "Virtual model ID", value: decID, run: func() tea.Cmd {
			return a.openEditModal("Decision Model ID", "Virtual model name exposed by /v1/models (blank = apx/auto)", cfg.Decision.ModelID, func(val string) error {
				v := strings.TrimSpace(val)
				if v == "" {
					v = "apx/auto"
				}
				c := a.srv.Config()
				c.Decision.ModelID = v
				_ = a.srv.ReloadConfig(c)
				a.setStatus("Decision model ID set to "+v, false)
				return nil
			})
		}},
		{label: "Default model", value: modelDisplayOrNone(cfg.Decision.DefaultModel), subTitle: "Default Model", sub: func() []menuItem {
			return a.modelPickerItems(cfg.Decision.DefaultModel, "None (clear)", setTarget("default model", func(d *config.DecisionConfig, id string) { d.DefaultModel = id }))
		}},
		{label: "Fast model", value: modelDisplayOrNone(cfg.Decision.FastModel), subTitle: "Fast Model", sub: func() []menuItem {
			return a.modelPickerItems(cfg.Decision.FastModel, "None (clear)", setTarget("fast model", func(d *config.DecisionConfig, id string) { d.FastModel = id }))
		}},
		{label: "Coding model", value: modelDisplayOrNone(cfg.Decision.CodingModel), subTitle: "Coding Model", sub: func() []menuItem {
			return a.modelPickerItems(cfg.Decision.CodingModel, "None (clear)", setTarget("coding model", func(d *config.DecisionConfig, id string) { d.CodingModel = id }))
		}},
		{label: "Reasoning model", value: modelDisplayOrNone(cfg.Decision.ReasoningModel), subTitle: "Reasoning Model", sub: func() []menuItem {
			return a.modelPickerItems(cfg.Decision.ReasoningModel, "None (clear)", setTarget("reasoning model", func(d *config.DecisionConfig, id string) { d.ReasoningModel = id }))
		}},
		{label: "Vision model", value: modelDisplayOrNone(cfg.Decision.VisionModel), subTitle: "Vision Model", sub: func() []menuItem {
			return a.modelPickerItems(cfg.Decision.VisionModel, "None (clear)", setTarget("vision model", func(d *config.DecisionConfig, id string) { d.VisionModel = id }))
		}},
	}, nil
}

func (a *App) imagePromptWriterMenu() (row, screen []menuItem) {
	cfg := a.srv.Config()
	return a.modelPickerItems(cfg.Images.PromptWriter, "None (use user message as-is)", func(id string) {
		c := a.srv.Config()
		c.Images.PromptWriter = id
		_ = a.srv.ReloadConfig(c)
		if id == "" {
			a.setStatus("Image prompt writer cleared", false)
		} else {
			a.setStatus("Image prompt writer set to "+id, false)
		}
	}), nil
}

func (a *App) maintenanceMenu() (row, screen []menuItem) {
	return []menuItem{
		{label: "Run GC now (safe + orphans)", run: func() tea.Cmd { a.confirmRunGC(false); return nil }},
		{label: "Compress old sessions (.json -> .json.gz)", run: func() tea.Cmd { a.confirmRunGC(true); return nil }},
		{label: "Run doctor checks", run: func() tea.Cmd { a.runDoctorChecks(); return nil }},
		{label: "Sync profiles", run: func() tea.Cmd { a.runProfileSync(); return nil }},
		{label: "Sync agent registry", run: func() tea.Cmd {
			a.setStatus("Syncing official ACP registry...", false)
			return a.syncRegistryCmd()
		}},
		{label: "Benchmark a model", subTitle: "Benchmark Model", sub: a.benchmarkModelItems},
		{label: "Backup & transfer", subTitle: "Backup & Transfer", sub: a.backupTransferItems},
		{label: "Uninstall (service + disconnect IDEs)", run: func() tea.Cmd { a.confirmUninstallAll(); return nil }},
	}, nil
}

func (a *App) confirmRunGC(compressOnly bool) {
	cfg := a.srv.Config()
	opt := gc.Options{
		KeepBackups:      cfg.GC.EffectiveKeepBackups(),
		PruneAgyOrphans:  !compressOnly,
		AgyOrphanHours:   cfg.GC.EffectiveOrphanAgeHours(),
		CompressSessions: compressOnly,
	}
	preview := gc.Run(a.srv.DataDir(), opt, time.Now())
	if compressOnly {
		var cs gc.CategorySummary
		for _, c := range preview.Categories {
			if c.Category == "sessions-compress" {
				cs = c
				break
			}
		}
		if cs.Files == 0 {
			a.setStatus("No uncompressed .json sessions found", false)
			return
		}
		text := fmt.Sprintf("Gzip-compress %d session(s) (%s)?\nLossless and keeps resume working.", cs.Files, gc.FormatBytes(cs.Bytes))
		if preview.TotalFiles > 0 {
			text += fmt.Sprintf("\nAlso removes %d safe leftover file(s) (%s).", preview.TotalFiles, gc.FormatBytes(preview.TotalBytes))
		}
		a.askConfirm("Compress Sessions", text, "compress", func() {
			apply := opt
			apply.Apply = true
			rep := gc.Run(a.srv.DataDir(), apply, time.Now())
			a.setStatus(fmt.Sprintf("Compressed %d session(s), saved %s", rep.CompressedSessions, gc.FormatBytes(rep.CompressedSaved)), false)
		})
		return
	}
	if preview.TotalFiles == 0 {
		a.setStatus("GC preview: nothing to clean", false)
		return
	}
	a.askConfirm(
		"Run Garbage Collection",
		fmt.Sprintf("Remove %d safe leftover/orphaned file(s) (%s)?\nNever prunes apx sessions or active/recent agy DBs.", preview.TotalFiles, gc.FormatBytes(preview.TotalBytes)),
		"clean",
		func() {
			apply := opt
			apply.Apply = true
			rep := gc.Run(a.srv.DataDir(), apply, time.Now())
			a.setStatus(fmt.Sprintf("GC removed %d/%d file(s), reclaimed %s", rep.Removed, rep.TotalFiles, gc.FormatBytes(rep.Reclaimed)), rep.Failed > 0)
		},
	)
}

func (a *App) runDoctorChecks() {
	checks := doctor.Run(a.srv.DataDir(), a.srv.Config(), a.srv.Secrets(), a.srv.Registry())
	body, hasFail := formatDoctorReport(checks)
	a.openInfoModal("Doctor Checks", body, "", "")
	firstLine := strings.SplitN(body, "\n", 2)[0]
	a.setStatus("Doctor — "+firstLine, hasFail)
}

func (a *App) runProfileSync() {
	home, err := os.UserHomeDir()
	if err != nil {
		a.setStatus("Sync failed: "+err.Error(), true)
		return
	}
	var off []string
	if choices, err := sharing.Load(a.srv.DataDir()); err == nil {
		off = choices.SkillsOff
	}
	res, err := profilesync.SyncAll(profilesync.Options{
		DataDir:   a.srv.DataDir(),
		Home:      home,
		SkillsOff: off,
	})
	if err != nil {
		a.setStatus("Sync failed: "+err.Error(), true)
		return
	}
	a.setStatus(fmt.Sprintf("Synced profiles (%d action(s), %d drift)", len(res.Actions), res.Drift), false)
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
	case 21: // Edit Auto-Compact Percent
		return a.openEditModal("Auto-Compact %", "Compact at this % of context window (50-95; blank or 0 = off)", strconv.Itoa(cfg.Sessions.AutoCompactPercent), func(val string) error {
			v, err := strconv.Atoi(orZero(val))
			if err != nil || (v != 0 && (v < 50 || v > 95)) {
				return fmt.Errorf("enter 0 (off) or a percent from 50 to 95")
			}
			c := a.srv.Config()
			c.Sessions.AutoCompactPercent = v
			_ = a.srv.ReloadConfig(c)
			if v == 0 {
				a.setStatus("Auto-compact percent disabled", false)
			} else {
				a.setStatus(fmt.Sprintf("Auto-compact percent set to %d%%", v), false)
			}
			return nil
		})
	case 22: // Edit Auto-Compact Tokens
		return a.openEditModal("Auto-Compact Tokens", "Compact at this many context tokens (blank or 0 = off)", strconv.Itoa(cfg.Sessions.AutoCompactTokens), func(val string) error {
			v, err := strconv.Atoi(orZero(val))
			if err != nil || v < 0 {
				return fmt.Errorf("enter 0 (off) or a positive token count")
			}
			c := a.srv.Config()
			c.Sessions.AutoCompactTokens = v
			_ = a.srv.ReloadConfig(c)
			if v == 0 {
				a.setStatus("Auto-compact tokens disabled", false)
			} else {
				a.setStatus(fmt.Sprintf("Auto-compact tokens set to %d", v), false)
			}
			return nil
		})
	case 23: // Toggle Allow Remote
		cfg.Server.AllowRemote = !cfg.Server.AllowRemote
		_ = a.srv.ReloadConfig(cfg)
		if cfg.Server.AllowRemote {
			a.setStatus("Allow remote binding enabled (restart apx to apply)", false)
		} else {
			a.setStatus("Allow remote binding disabled (loopback only; restart apx to apply)", false)
		}
	case 24: // Edit Agent Silence Timeout
		return a.openEditModal("Agent Timeout", "Seconds without output before cancelling an agent turn (0 = 10m default, -1 = never)", strconv.Itoa(cfg.Server.AgentSilenceTimeoutSeconds), func(val string) error {
			v, err := strconv.Atoi(orZero(val))
			if err != nil {
				return fmt.Errorf("enter seconds (0 = default, -1 = never)")
			}
			c := a.srv.Config()
			c.Server.AgentSilenceTimeoutSeconds = v
			_ = a.srv.ReloadConfig(c)
			a.setStatus("Agent silence timeout: "+formatSilenceTimeout(v), false)
			return nil
		})
	case 25: // Toggle ACP Mode Menu
		cfg.ACP.ExposeModes = !cfg.ACP.ExposeModes
		_ = a.srv.ReloadConfig(cfg)
		a.setStatus("ACP mode menu: "+boolOnOff(cfg.ACP.ExposeModes), false)
	case 26: // Toggle ACP Host MCP
		cfg.ACP.DisableHostMCP = !cfg.ACP.DisableHostMCP
		_ = a.srv.ReloadConfig(cfg)
		if cfg.ACP.DisableHostMCP {
			a.setStatus("ACP host MCP forwarding disabled", false)
		} else {
			a.setStatus("ACP host MCP forwarding enabled", false)
		}
	case 28: // Cycle API-Key Harness
		switch cfg.ACP.APIKeyHarness {
		case config.APIKeyHarnessPi:
			cfg.ACP.APIKeyHarness = config.APIKeyHarnessOpenCode
		case config.APIKeyHarnessOpenCode:
			cfg.ACP.APIKeyHarness = config.APIKeyHarnessBuiltin
		default:
			cfg.ACP.APIKeyHarness = config.APIKeyHarnessPi
		}
		_ = a.srv.ReloadConfig(cfg)
		a.setStatus("API-key ACP harness: "+cfg.ACP.APIKeyHarness, false)
	case 29: // Cycle API-Key Harness Mode
		switch cfg.ACP.APIKeyHarnessMode {
		case config.APIKeyHarnessModeManaged:
			cfg.ACP.APIKeyHarnessMode = config.APIKeyHarnessModeSystem
		case config.APIKeyHarnessModeSystem:
			cfg.ACP.APIKeyHarnessMode = config.APIKeyHarnessModeCustom
		default:
			cfg.ACP.APIKeyHarnessMode = config.APIKeyHarnessModeManaged
		}
		_ = a.srv.ReloadConfig(cfg)
		a.setStatus("API-key harness mode: "+cfg.ACP.APIKeyHarnessMode, false)
		if cfg.ACP.APIKeyHarnessMode == config.APIKeyHarnessModeSystem &&
			(cfg.ACP.APIKeyHarness == config.APIKeyHarnessPi || cfg.ACP.APIKeyHarness == config.APIKeyHarnessOpenCode) {
			a.promptInstallHarnessConfig(cfg.ACP.APIKeyHarness, connect.HarnessSystemConfigPath(cfg.ACP.APIKeyHarness))
		} else if cfg.ACP.APIKeyHarnessMode == config.APIKeyHarnessModeCustom && cfg.ACP.APIKeyHarnessDir != "" &&
			(cfg.ACP.APIKeyHarness == config.APIKeyHarnessPi || cfg.ACP.APIKeyHarness == config.APIKeyHarnessOpenCode) {
			a.promptInstallHarnessConfig(cfg.ACP.APIKeyHarness, connect.HarnessCustomConfigPath(cfg.ACP.APIKeyHarness, cfg.ACP.APIKeyHarnessDir))
		}
	case 30: // Cycle API-Key Harness Account
		opts := []string{""}
		for _, acct := range cfg.Accounts {
			if acct.Enabled && acct.Kind == config.KindACP {
				opts = append(opts, acct.Backend+"/"+acct.Name)
			}
		}
		next := opts[0]
		for i, v := range opts {
			if strings.EqualFold(v, cfg.ACP.APIKeyHarnessAccount) {
				next = opts[(i+1)%len(opts)]
				break
			}
		}
		cfg.ACP.APIKeyHarnessAccount = next
		_ = a.srv.ReloadConfig(cfg)
		if next == "" {
			a.setStatus("API-key harness account: shared default", false)
		} else {
			a.setStatus("API-key harness account: "+next, false)
		}
	case 31: // Edit API-Key Harness Dir (custom mode)
		return a.openEditModal("Custom Harness Directory", "Path to custom Pi or OpenCode config dir (blank to clear)", cfg.ACP.APIKeyHarnessDir, func(val string) error {
			c := a.srv.Config()
			c.ACP.APIKeyHarnessDir = strings.TrimSpace(val)
			_ = a.srv.ReloadConfig(c)
			if c.ACP.APIKeyHarnessDir == "" {
				a.setStatus("Custom harness directory cleared", false)
			} else {
				a.setStatus("Custom harness directory: "+c.ACP.APIKeyHarnessDir, false)
				if c.ACP.APIKeyHarnessMode == config.APIKeyHarnessModeCustom &&
					(c.ACP.APIKeyHarness == config.APIKeyHarnessPi || c.ACP.APIKeyHarness == config.APIKeyHarnessOpenCode) {
					a.promptInstallHarnessConfig(c.ACP.APIKeyHarness, connect.HarnessCustomConfigPath(c.ACP.APIKeyHarness, c.ACP.APIKeyHarnessDir))
				}
			}
			return nil
		})
	case 32: // Edit API-Key Harness Command (custom mode)
		return a.openEditModal("Custom Harness Command", "Binary path or command args (blank to use default)", cfg.ACP.APIKeyHarnessCommand, func(val string) error {
			c := a.srv.Config()
			c.ACP.APIKeyHarnessCommand = strings.TrimSpace(val)
			_ = a.srv.ReloadConfig(c)
			if c.ACP.APIKeyHarnessCommand == "" {
				a.setStatus("Custom harness command cleared", false)
			} else {
				a.setStatus("Custom harness command: "+c.ACP.APIKeyHarnessCommand, false)
			}
			return nil
		})
	case 33: // Toggle Cascade Exhausted Quota
		next := !cfg.UI.EffectiveCascadeExhaustedQuota()
		cfg.UI.CascadeExhaustedQuota = &next
		_ = a.srv.ReloadConfig(cfg)
		if next {
			a.setStatus("Cascade exhausted quota: ON (shorter windows show 0% when longer window is exhausted)", false)
		} else {
			a.setStatus("Cascade exhausted quota: off (raw provider numbers)", false)
		}
	case 34: // Edit WebChat System Prompt
		return a.openEditModal("WebChat System Prompt", "Extra system instructions for webchat threads (blank = built-in default)", cfg.WebChat.SystemPrompt, func(val string) error {
			c := a.srv.Config()
			c.WebChat.SystemPrompt = strings.TrimSpace(val)
			_ = a.srv.ReloadConfig(c)
			if c.WebChat.SystemPrompt == "" {
				a.setStatus("WebChat custom system prompt cleared", false)
			} else {
				a.setStatus("WebChat system prompt updated", false)
			}
			return nil
		})
	case 35: // Edit WebChat Max Tool Output
		cur := ""
		if cfg.WebChat.MaxToolOutputChars > 0 {
			cur = strconv.Itoa(cfg.WebChat.MaxToolOutputChars)
		}
		return a.openEditModal("WebChat Max Tool Output", "Max characters per tool result pasted to web chat (blank = 24000)", cur, func(val string) error {
			v, err := strconv.Atoi(orZero(val))
			if err != nil || v < 0 {
				return fmt.Errorf("must be a non-negative integer")
			}
			c := a.srv.Config()
			c.WebChat.MaxToolOutputChars = v
			_ = a.srv.ReloadConfig(c)
			if v == 0 {
				a.setStatus("WebChat max tool output: 24000 (default)", false)
			} else {
				a.setStatus(fmt.Sprintf("WebChat max tool output: %d chars", v), false)
			}
			return nil
		})
	case 36: // Edit Auto-Compact Idle Seconds
		return a.openEditModal("Auto-Compact Idle", "Compact after idle time before cache expires (e.g. 55m, 23h, or seconds; 0 = off)", strconv.Itoa(cfg.Sessions.AutoCompactIdleSeconds), func(val string) error {
			v, err := parseAutoCompactIdle(val)
			if err != nil {
				return err
			}
			c := a.srv.Config()
			c.Sessions.AutoCompactIdleSeconds = v
			_ = a.srv.ReloadConfig(c)
			if v == 0 {
				a.setStatus("Auto-compact on idle disabled", false)
			} else {
				a.setStatus("Auto-compact on idle set to "+formatAutoCompactIdle(v), false)
			}
			return nil
		})
	case 37: // Toggle Auto GC
		c := a.srv.Config()
		c.GC.Enabled = !c.GC.Enabled
		_ = a.srv.ReloadConfig(c)
		if c.GC.Enabled {
			a.setStatus("Auto GC enabled (zero-risk leftovers & orphaned agy DBs)", false)
		} else {
			a.setStatus("Auto GC disabled", false)
		}
		return nil
	case 38: // Edit Auto GC Interval Hours
		return a.openEditModal("Auto GC Interval", "Hours between automatic cleanup checks (0 = default 24h)", strconv.Itoa(cfg.GC.IntervalHours), func(val string) error {
			v, err := strconv.Atoi(orZero(val))
			if err != nil || v < 0 {
				return fmt.Errorf("enter 0 or a positive number of hours")
			}
			c := a.srv.Config()
			c.GC.IntervalHours = v
			_ = a.srv.ReloadConfig(c)
			a.setStatus(fmt.Sprintf("Auto GC interval: %dh", c.GC.EffectiveIntervalHours()), false)
			return nil
		})
	case 39: // Edit Auto GC Orphan Age Hours
		return a.openEditModal("Auto GC Orphan Age", "Minimum age in hours before an unreferenced agy DB is removed (0 = default 24h)", strconv.Itoa(cfg.GC.OrphanAgeHours), func(val string) error {
			v, err := strconv.Atoi(orZero(val))
			if err != nil || v < 0 {
				return fmt.Errorf("enter 0 or a positive number of hours")
			}
			c := a.srv.Config()
			c.GC.OrphanAgeHours = v
			_ = a.srv.ReloadConfig(c)
			a.setStatus(fmt.Sprintf("Auto GC orphan age: %dh", c.GC.EffectiveOrphanAgeHours()), false)
			return nil
		})
	case 40: // Edit Auto GC Keep Backups
		return a.openEditModal("Auto GC Keep Backups", "Newest dated config backups kept per prefix (0 = default 5)", strconv.Itoa(cfg.GC.KeepBackups), func(val string) error {
			v, err := strconv.Atoi(orZero(val))
			if err != nil || v < 0 {
				return fmt.Errorf("enter 0 or a positive count")
			}
			c := a.srv.Config()
			c.GC.KeepBackups = v
			_ = a.srv.ReloadConfig(c)
			a.setStatus(fmt.Sprintf("Auto GC keep backups: %d", c.GC.EffectiveKeepBackups()), false)
			return nil
		})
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

	svc := a.svcStatus
	svcVal := "checking..."
	if svc.Manager != "" || svc.Detail != "" {
		svcVal = fmt.Sprintf("%s: %s", svc.Manager, svc.Detail)
	}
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
	autoCompactPctVal := "off"
	if cfg.Sessions.AutoCompactPercent > 0 {
		autoCompactPctVal = fmt.Sprintf("%d%% of context window", cfg.Sessions.AutoCompactPercent)
	}
	autoCompactTokVal := "off"
	if cfg.Sessions.AutoCompactTokens > 0 {
		autoCompactTokVal = fmt.Sprintf("%d tokens", cfg.Sessions.AutoCompactTokens)
	}
	allowRemoteVal := "off (loopback only)"
	if cfg.Server.AllowRemote {
		allowRemoteVal = "ON (non-loopback allowed)"
	}
	acpModesVal := "off (use account permission mode)"
	if cfg.ACP.ExposeModes {
		acpModesVal = "ON (expose apx Mode menu)"
	}
	acpHostMCPVal := "enabled"
	if cfg.ACP.DisableHostMCP {
		acpHostMCPVal = "disabled"
	}
	imgWriterVal := "off (use user message)"
	if cfg.Images.PromptWriter != "" {
		imgWriterVal = cfg.Images.PromptWriter
	}
	harnessAcctVal := "none (use shared harness)"
	if cfg.ACP.APIKeyHarnessAccount != "" {
		harnessAcctVal = cfg.ACP.APIKeyHarnessAccount
	}
	harnessDirVal := "default"
	if cfg.ACP.APIKeyHarnessDir != "" {
		harnessDirVal = cfg.ACP.APIKeyHarnessDir
	}
	harnessCmdVal := "default"
	if cfg.ACP.APIKeyHarnessCommand != "" {
		harnessCmdVal = cfg.ACP.APIKeyHarnessCommand
	}
	cascadeQuotaVal := "ON (zero shorter windows when exhausted)"
	if !cfg.UI.EffectiveCascadeExhaustedQuota() {
		cascadeQuotaVal = "off (show raw provider numbers)"
	}
	webchatPromptVal := "default"
	if strings.TrimSpace(cfg.WebChat.SystemPrompt) != "" {
		webchatPromptVal = cfg.WebChat.SystemPrompt
	}
	webchatMaxOutVal := "24000 chars (default)"
	if cfg.WebChat.MaxToolOutputChars > 0 {
		webchatMaxOutVal = fmt.Sprintf("%d chars", cfg.WebChat.MaxToolOutputChars)
	}
	autoGCVal := "off"
	if cfg.GC.Enabled {
		autoGCVal = fmt.Sprintf("ON (every %dh)", cfg.GC.EffectiveIntervalHours())
	}
	autoGCIntervalVal := fmt.Sprintf("%dh (default)", cfg.GC.EffectiveIntervalHours())
	if cfg.GC.IntervalHours > 0 {
		autoGCIntervalVal = fmt.Sprintf("%dh", cfg.GC.IntervalHours)
	}
	autoGCOrphanVal := fmt.Sprintf("%dh (default)", cfg.GC.EffectiveOrphanAgeHours())
	if cfg.GC.OrphanAgeHours > 0 {
		autoGCOrphanVal = fmt.Sprintf("%dh", cfg.GC.OrphanAgeHours)
	}
	autoGCBackupsVal := fmt.Sprintf("%d (default)", cfg.GC.EffectiveKeepBackups())
	if cfg.GC.KeepBackups > 0 {
		autoGCBackupsVal = strconv.Itoa(cfg.GC.KeepBackups)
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
		{"Auto-Compact %", autoCompactPctVal, 21},
		{"Auto-Compact Tokens", autoCompactTokVal, 22},
		{"Auto-Compact Idle", formatAutoCompactIdle(cfg.Sessions.AutoCompactIdleSeconds), 36},
		{"Allow Remote", allowRemoteVal, 23},
		{"Agent Timeout", formatSilenceTimeout(cfg.Server.AgentSilenceTimeoutSeconds), 24},
		{"ACP Mode Menu", acpModesVal, 25},
		{"ACP Host MCP", acpHostMCPVal, 26},
		{"Image Prompt Writer", imgWriterVal, 27},
		{"API-Key Harness", cfg.ACP.APIKeyHarness, 28},
		{"API-Key Harness Mode", cfg.ACP.APIKeyHarnessMode, 29},
		{"API-Key Harness Account", harnessAcctVal, 30},
		{"API-Key Harness Dir", harnessDirVal, 31},
		{"API-Key Harness Command", harnessCmdVal, 32},
		{"Cascade Exhausted Quota", cascadeQuotaVal, 33},
		{"WebChat System Prompt", webchatPromptVal, 34},
		{"WebChat Max Tool Output", webchatMaxOutVal, 35},
		{"Auto GC", autoGCVal, 37},
		{"Auto GC Interval", autoGCIntervalVal, 38},
		{"Auto GC Orphan Age", autoGCOrphanVal, 39},
		{"Auto GC Keep Backups", autoGCBackupsVal, 40},
		{"Maintenance", "Run GC, compress sessions, doctor, sync", settingMaintenance},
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

func formatSilenceTimeout(sec int) string {
	if sec < 0 {
		return "off (never)"
	}
	if sec == 0 {
		return "10m (default)"
	}
	if sec%60 == 0 {
		return fmt.Sprintf("%dm", sec/60)
	}
	return fmt.Sprintf("%ds", sec)
}

func parseAutoCompactIdle(val string) (int, error) {
	s := strings.TrimSpace(val)
	if s == "" || s == "0" {
		return 0, nil
	}
	if v, err := strconv.Atoi(s); err == nil {
		if v < 0 {
			return 0, fmt.Errorf("enter 0 (off), seconds, or a duration like 55m or 23h")
		}
		return v, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("enter 0 (off), seconds, or a duration like 55m or 23h")
	}
	sec := int(d / time.Second)
	if d > 0 && sec == 0 {
		return 0, fmt.Errorf("duration must be at least 1s")
	}
	return sec, nil
}

func formatAutoCompactIdle(sec int) string {
	if sec <= 0 {
		return "off"
	}
	if sec >= 3600 && sec%3600 == 0 {
		return fmt.Sprintf("%dh idle", sec/3600)
	}
	if sec >= 3600 && sec%60 == 0 {
		return fmt.Sprintf("%dh %dm idle", sec/3600, (sec%3600)/60)
	}
	if sec%60 == 0 {
		return fmt.Sprintf("%dm idle", sec/60)
	}
	return fmt.Sprintf("%ds idle", sec)
}
