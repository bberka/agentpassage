package tui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/bberka/agentpassage/internal/health"
	"github.com/bberka/agentpassage/internal/pool"
	"github.com/bberka/agentpassage/internal/quota"
	"github.com/bberka/agentpassage/internal/secrets"
	"github.com/bberka/agentpassage/internal/usage"
)

func (a *App) updateDashboard(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "enter":
		a.openMenu("Gateway", a.dashboardMenu)
	case "c":
		a.copyEndpointURL()
	case "k":
		a.copyLocalKey()
	case "v":
		a.revealKey = !a.revealKey
	case "a":
		a.openAddAccount()
	}
	return a, nil
}

// dashboardMenu has no row to act on, so every item is for the whole screen.
func (a *App) dashboardMenu() (row, screen []menuItem) {
	return nil, []menuItem{
		{label: "Install tools", key: "i", run: func() tea.Cmd { a.openWelcome(); return nil }},
		{label: "Update all CLIs", key: "U", run: func() tea.Cmd { a.openUpdateModal(); return nil }},
		{label: "Free model sources", key: "f", run: func() tea.Cmd { a.openFreeSources(); return nil }},
		{label: "Connect apps", key: "C", run: func() tea.Cmd { a.openConnectModal(); return nil }},
		{label: "Shared tools", run: func() tea.Cmd { a.openAllToolsModal(); return nil }},
		{label: "Background service", key: "S", run: a.openServiceModal},
		{label: "Check health of all", key: "T", run: a.healthCheckAll},
		{label: "Copy URL", key: "c", run: func() tea.Cmd { a.copyEndpointURL(); return nil }},
		{label: "Copy key", key: "k", run: func() tea.Cmd { a.copyLocalKey(); return nil }},
		a.revealKeyItem(),
		{label: "Add account", key: "a", run: func() tea.Cmd { a.openAddAccount(); return nil }},
	}
}

func (a *App) revealKeyItem() menuItem {
	label := "Show key"
	if a.revealKey {
		label = "Hide key"
	}
	return menuItem{label: label, key: "v", run: func() tea.Cmd { a.revealKey = !a.revealKey; return nil }}
}

func (a *App) copyEndpointURL() {
	a.copyToClipboard("endpoint URL", a.srv.Config().BaseURL())
}

func (a *App) copyLocalKey() {
	a.copyToClipboard("local API key", a.srv.Config().Server.LocalKey)
}

func (a *App) viewDashboard(bodyHeight int) string {
	cfg := a.srv.Config()
	snaps := a.srv.LiveSnapshots()
	models := a.srv.Router().ListChatModels(false)

	status := a.styles.StateErr.Render("○ STOPPED")
	if a.srv.Running() {
		if a.srv.Attached() {
			status = a.styles.StateReady.Render("● ATTACHED TO SERVICE")
		} else {
			status = a.styles.StateReady.Render("● RUNNING")
		}
	}
	keyDisp := secrets.Mask(cfg.Server.LocalKey)
	if a.revealKey {
		keyDisp = cfg.Server.LocalKey
	}

	// Empty state: centered welcome screen.
	if len(snaps) == 0 {
		heroW := clamp(a.width-12, 58, 78)
		innerW := heroW - 6
		hero := a.styles.CardAccent.Width(heroW).Render(strings.Join([]string{
			a.styles.Title.Render("◆ apx — Local ACP & API-Key Gateway"),
			a.styles.Muted.Render("One local endpoint for 45+ ACP coding agents and OpenAI/Anthropic API keys."),
			a.styles.Divider.Render(strings.Repeat("─", innerW)),
			"",
			fmt.Sprintf("  Status    %s", status),
			fmt.Sprintf("  Service   %s", a.renderServiceSummaryInline()),
			fmt.Sprintf("  Endpoint  %s", a.styles.Highlight.Render(cfg.BaseURL())),
			fmt.Sprintf("  API Key   %s", keyDisp),
			fmt.Sprintf("  ACP Mode  %s", a.styles.Muted.Render("apx acp  (connect directly in T3 Code / Zed)")),
			"",
			a.styles.Divider.Render(strings.Repeat("─", innerW)),
			"  Open the actions menu to:",
			"  • Browse and install 45+ ACP tools (agy, codex, claude, cursor...)",
			"  • Add an API-key, ACP, or Direct CLI account",
			"  • Connect T3 Code, OpenCode, Codex, Claude, Pi, Grok, Cursor, Cline",
			"  • Install the background service and start it on login",
		}, "\n"))
		return a.styles.Place(a.width, bodyHeight, lipgloss.Center, lipgloss.Center, hero)
	}

	healthRep := a.srv.LiveHealth()
	healthByID := make(map[string]health.Result, len(healthRep.Accounts))
	for _, hr := range healthRep.Accounts {
		healthByID[hr.AccountID] = hr
	}
	renderHealthSummaryInline := func() string {
		if healthRep.TotalCount == 0 {
			return a.styles.Muted.Render("none")
		}
		if healthRep.HealthyCount == 0 && healthRep.UnhealthyCount == 0 {
			return a.styles.Muted.Render("pending")
		}
		lbl := fmt.Sprintf("%d/%d ok", healthRep.HealthyCount, healthRep.TotalCount)
		if healthRep.UnhealthyCount > 0 {
			lbl += fmt.Sprintf(" %d err", healthRep.UnhealthyCount)
			return a.styles.StateWarn.Render("▲ " + lbl)
		}
		return a.styles.StateReady.Render("● " + lbl)
	}

	renderEndpointCard := func(w int) string {
		inner := w - 4
		g := a.styles.ColGap(3)
		lines := []string{
			a.styles.Subtitle.Render("Gateway Endpoint") + g + status + g + a.styles.Muted.Render(fmt.Sprintf("%d models", len(models))),
			a.styles.PadCell("URL", 8) + a.styles.Highlight.Render(truncate(cfg.BaseURL(), max(inner-10, 20))),
			a.styles.PadCell("Key", 8) + truncate(keyDisp, max(inner-10, 16)),
			a.styles.PadCell("Service", 8) + a.renderServiceSummaryInline() + g + a.styles.PadCell("Health", 7) + renderHealthSummaryInline(),
		}
		return a.styles.Card.Width(w).Render(strings.Join(lines, "\n"))
	}

	renderAccountsCard := func(w, h int) string {
		inner := max(w-4, 30)
		contentH := max(h-2, 1)
		acctW, kindW, stateW, probeW := 16, 8, 10, 10
		if inner >= 72 {
			acctW = 19
		}
		gapW := 8 // four 2-cell column gaps
		usageW := inner - (acctW + kindW + stateW + probeW) - gapW
		if usageW < 10 {
			// The card is narrower than the table: drop PROBE (three gaps)
			// so the request and error counts stay on the row line.
			probeW = 0
			gapW = 6
			if inner < 60 {
				acctW = 14
			}
			usageW = max(inner-(acctW+kindW+stateW)-gapW, 10)
		}

		var lines []string
		lines = append(lines, a.styles.Subtitle.Render(fmt.Sprintf("Accounts (%d)", len(snaps))))
		hdrCells := []string{
			a.styles.TableHeader.Render(fmt.Sprintf("%-*s", acctW, "ACCOUNT")),
			a.styles.TableHeader.Render(fmt.Sprintf("%-*s", kindW, "KIND")),
			a.styles.TableHeader.Render(fmt.Sprintf("%-*s", stateW, "STATE")),
		}
		if probeW > 0 {
			hdrCells = append(hdrCells, a.styles.TableHeader.Render(fmt.Sprintf("%-*s", probeW, "PROBE")))
		}
		hdrCells = append(hdrCells, a.styles.TableHeader.Render("USAGE"))
		lines = append(lines, a.styles.JoinRow(2, hdrCells...))
		lines = append(lines, a.styles.Divider.Render(strings.Repeat("─", inner)))

		// The title, header and divider take three lines; a card shorter than
		// that shows no rows. An overflowing list gives one line to a
		// "... +N more" note so every row stays inside the card.
		maxRows := max(contentH-3, 0)
		more := 0
		if len(snaps) > maxRows {
			maxRows = max(maxRows-1, 0) // keep the note its line
			more = len(snaps) - maxRows
		}
		for i, s := range snaps {
			if i >= maxRows {
				break
			}
			usage := fmt.Sprintf("req:%s err:%s (%d/%d)", usage.FormatCount(int(s.TotalRequests)), usage.FormatCount(int(s.TotalErrors)), s.InFlight, s.MaxConcurrency)
			rowCells := []string{
				a.styles.PadCell(truncate(s.Backend+"/"+s.Name, acctW), acctW),
				a.styles.PadCell(a.styles.Muted.Render(truncate(s.Kind, kindW)), kindW),
				a.styles.PadCell(a.renderState(s), stateW),
			}
			if probeW > 0 {
				rowCells = append(rowCells, a.styles.PadCell(a.renderProbeShort(healthByID[s.ID]), probeW))
			}
			rowCells = append(rowCells, truncate(usage, usageW))
			lines = append(lines, a.styles.JoinRow(2, rowCells...))
		}
		if more > 0 {
			lines = append(lines, a.styles.Muted.Render(fmt.Sprintf("... +%d more (press 2)", more)))
		}
		return a.styles.Card.Width(w).Height(contentH).Render(fitLines(lines, contentH))
	}

	renderLogsCard := func(w, h int) string {
		inner := max(w-4, 24)
		contentH := max(h-2, 2)
		maxRows := max(contentH-2, 0)
		entries := a.srv.LiveLogEntries()
		var lines []string
		lines = append(lines, a.styles.Subtitle.Render("Live Activity"))
		lines = append(lines, a.styles.Divider.Render(strings.Repeat("─", inner)))
		if len(entries) == 0 {
			lines = append(lines, a.styles.Muted.Render(truncate("Waiting for requests on "+cfg.BaseURL()+" ...", inner)))
			lines = append(lines, a.styles.Muted.Render(truncate("Tip: connect T3 Code, Zed, VS Code, JetBrains, OpenCode, or Pi from the actions menu.", inner)))
		} else {
			start := max(len(entries)-maxRows, 0)
			for _, e := range entries[start:] {
				ts := e.Time.Format("15:04:05")
				var detail string
				if e.Kind == "request" {
					detail = fmt.Sprintf("%s %s %s → %s (%d, %s)", e.Method, e.Path, e.Model, e.Account, e.Status, usage.FormatLatency(e.DurationMs))
				} else {
					detail = fmt.Sprintf("[%s] %s", e.Kind, e.Message)
				}
				if e.Error != "" {
					detail += " err=" + e.Error
				}
				line := fmt.Sprintf("%s %s", a.styles.Muted.Render(ts), truncate(detail, max(inner-10, 16)))
				if e.Level == "ERROR" {
					line = a.styles.StateErr.Render(truncate(ts+" "+detail, inner))
				} else if e.Level == "WARN" {
					line = a.styles.StateWarn.Render(truncate(ts+" "+detail, inner))
				}
				lines = append(lines, line)
			}
		}
		return a.styles.Card.Width(w).Height(contentH).Render(fitLines(lines, contentH))
	}

	// Wide terminal (>=104 cols): 2-column split (each bordered card adds 2 cols + 1 col gap = 5 total).
	if a.width >= 104 {
		avail := max(a.width-5, 60)
		leftW := avail * 54 / 100
		rightW := avail - leftW
		epCard := renderEndpointCard(leftW)
		epH := lipgloss.Height(epCard)
		acctH := max(bodyHeight-epH, 7)
		leftCol := lipgloss.JoinVertical(lipgloss.Left, epCard, renderAccountsCard(leftW, acctH))
		rightCol := renderLogsCard(rightW, bodyHeight)
		return lipgloss.JoinHorizontal(lipgloss.Top, leftCol, " ", rightCol)
	}

	// Compact terminal (80x24): clean vertical stack filling exact height.
	fullW := max(a.width-2, 40)
	epCard := renderEndpointCard(fullW)
	epH := lipgloss.Height(epCard)
	// The accounts card shows every account while it fits, else 8 rows and a
	// "+N more" note; the log card takes the rows that are left.
	acctRows := min(len(snaps), 8)
	acctH := 5 + acctRows // title, header, divider + rows + border
	if len(snaps) > acctRows {
		acctH++ // "... +N more" note line
	}
	acctH = min(acctH, max(bodyHeight-epH-4, 5))
	logH := max(bodyHeight-epH-acctH, 4)
	acctH = max(bodyHeight-epH-logH, 3)
	return lipgloss.JoinVertical(lipgloss.Left, epCard, renderAccountsCard(fullW, acctH), renderLogsCard(fullW, logH))
}

func (a *App) renderState(s pool.AccountSnapshot) string {
	switch s.State {
	case pool.StateReady:
		return a.styles.StateReady.Render("● ready")
	case pool.StateBusy:
		return a.styles.StateBusy.Render("◐ busy")
	case pool.StateCoolingDown:
		// Time left replaces the word so the label fits the state column.
		label := "cool"
		if now := time.Now(); s.CooldownUntil != nil && s.CooldownUntil.After(now) {
			label = quota.FormatResetIn(s.CooldownUntil, now)
		}
		return a.styles.StateCool.Render("◷ " + label)
	case pool.StateOffHours:
		label := "hours"
		if now := time.Now(); s.NextActiveAt != nil && s.NextActiveAt.After(now) {
			label = quota.FormatResetIn(s.NextActiveAt, now)
		}
		return a.styles.StateCool.Render("◷ " + label)
	case pool.StateLoginNeeded:
		return a.styles.StateWarn.Render("▲ login")
	default:
		return a.styles.StateErr.Render("○ off")
	}
}

func (a *App) renderProbeShort(r health.Result) string {
	switch r.Status {
	case health.StatusHealthy:
		return a.styles.StateReady.Render(usage.FormatLatency(r.LatencyMs))
	case health.StatusDegraded:
		return a.styles.StateWarn.Render("degraded")
	case health.StatusUnhealthy:
		return a.styles.StateErr.Render("down")
	case health.StatusStopped:
		return a.styles.Muted.Render("stopped")
	default:
		return a.styles.Muted.Render("—")
	}
}
