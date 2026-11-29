package tui

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/bberka/agentpassage/internal/quota"
	"github.com/bberka/agentpassage/internal/usage"
)

func (a *App) updateUsage(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		if a.usageQuotaOffset > 0 {
			a.usageQuotaOffset--
		}
	case "down", "j":
		total := len(a.currentQuotaRows(a.srv.LiveQuota().Accounts))
		if a.usageQuotaOffset < max(total-1, 0) {
			a.usageQuotaOffset++
		}
	case "pgup":
		a.usageQuotaOffset = max(a.usageQuotaOffset-6, 0)
	case "pgdown":
		total := len(a.currentQuotaRows(a.srv.LiveQuota().Accounts))
		a.usageQuotaOffset = min(a.usageQuotaOffset+6, max(total-1, 0))
	case "enter":
		a.openMenu("Usage", a.usageMenu)
	case "v":
		a.toggleUsageView()
	case "u":
		a.copyUsageURL()
	case "o":
		a.openUsagePage()
	case "t":
		a.usageShow14d = !a.usageShow14d
	case "p":
		a.cycleUsagePeriod()
	case "r", "R":
		return a, a.refreshUsageLimits()
	}
	return a, nil
}

// usageMenu has no row to act on, so every item is for the whole screen.
func (a *App) usageMenu() (row, screen []menuItem) {
	view := "accounts"
	if a.usageTotalView {
		view = "total"
	}
	period := a.usagePeriod
	if period == "" {
		period = "all"
	}
	chart := "24h"
	if a.usageShow14d {
		chart = "14d"
	}
	return nil, []menuItem{
		{label: "View", key: "v", value: view, run: func() tea.Cmd { a.toggleUsageView(); return nil }},
		{label: "Period", key: "p", value: period, stay: true, run: func() tea.Cmd { a.cycleUsagePeriod(); return nil }},
		{label: "Chart range", key: "t", value: chart, run: func() tea.Cmd { a.usageShow14d = !a.usageShow14d; return nil }},
		{label: "Refresh limits", key: "r", run: a.refreshUsageLimits},
		{label: "Copy web page URL", key: "u", run: func() tea.Cmd { a.copyUsageURL(); return nil }},
		{label: "Open web page", key: "o", run: func() tea.Cmd { a.openUsagePage(); return nil }},
	}
}

func (a *App) toggleUsageView() {
	a.usageTotalView = !a.usageTotalView
	a.usageQuotaOffset = 0
	if a.usageTotalView {
		a.setStatus("Usage view -> total (pooled by provider)", false)
	} else {
		a.setStatus("Usage view -> accounts (per account)", false)
	}
}

func (a *App) copyUsageURL() {
	a.copyToClipboard("Usage Hub URL", a.srv.UsageHubURL(true))
}

func (a *App) openUsagePage() {
	url := a.srv.UsageHubURL(true)
	if err := openBrowser(url); err != nil {
		a.copyToClipboard("Usage Hub URL", url)
		a.setStatus("Browser open failed; copied URL: "+a.srv.UsageHubURL(false), false)
	} else {
		a.setStatus("Opened Usage Hub in browser: "+a.srv.UsageHubURL(false), false)
	}
}

func (a *App) cycleUsagePeriod() {
	periods := []string{"all", "1h", "24h", "7d", "30d"}
	cur := a.usagePeriod
	if cur == "" {
		cur = "all"
	}
	next := periods[0]
	for i, p := range periods {
		if p == cur {
			next = periods[(i+1)%len(periods)]
			break
		}
	}
	a.usagePeriod = next
	a.setStatus("Usage period -> "+next, false)
}

func (a *App) refreshUsageLimits() tea.Cmd {
	a.setStatus("Refreshing live subscription limits...", false)
	return a.refreshQuotaCmd()
}

// quotaRow is one line of the subscription limits table.
type quotaRow struct {
	quota.AccountQuota
	name      string
	showLocal bool // account-wide request counts appear on the first row only
}

func (a *App) currentQuotaRows(accounts []quota.AccountQuota) []quotaRow {
	if a.usageTotalView {
		return totalQuotaRows(accounts)
	}
	return accountQuotaRows(accounts)
}

// accountQuotaRows expands accounts that report quota groups into one row per group.
func accountQuotaRows(accounts []quota.AccountQuota) []quotaRow {
	rows := make([]quotaRow, 0, len(accounts))
	for _, q := range accounts {
		if len(q.Groups) == 0 {
			rows = append(rows, quotaRow{AccountQuota: q, name: q.AccountName, showLocal: true})
			continue
		}
		for i, g := range q.Groups {
			r := quotaRow{AccountQuota: q, name: q.AccountName + " · " + g.Name, showLocal: i == 0}
			r.Primary, r.Secondary = g.Primary, g.Secondary
			// Credits summarizes all groups, so it does not belong on a group row.
			r.Credits = ""
			rows = append(rows, r)
		}
	}
	return rows
}

// totalQuotaRows builds one pooled row per backend (and per quota group) across
// all accounts. Each window shows the average left across accounts in that
// backend and the soonest reset, with local request/token counts summed.
func totalQuotaRows(accounts []quota.AccountQuota) []quotaRow {
	type groupKey struct{ backend, id string }
	type backendTotals struct {
		count   int
		local5h int
		local7d int
		tok5h   int
		tok7d   int
		credits string
		source  string
		plan    string
	}
	var order []groupKey
	names := map[groupKey]string{}
	prim := map[groupKey][]*quota.Window{}
	sec := map[groupKey][]*quota.Window{}
	byBackend := map[string]*backendTotals{}

	for _, q := range accounts {
		bt, ok := byBackend[q.Backend]
		if !ok {
			bt = &backendTotals{credits: q.Credits, source: q.Source, plan: q.PlanType}
			byBackend[q.Backend] = bt
		}
		bt.count++
		bt.local5h += q.Local5h
		bt.local7d += q.Local7d
		bt.tok5h += q.Tokens5h
		bt.tok7d += q.Tokens7d
		if bt.count > 1 {
			bt.credits = ""
		}

		groups := q.Groups
		if len(groups) == 0 {
			groups = []quota.QuotaGroup{{Primary: q.Primary, Secondary: q.Secondary}}
		}
		for _, g := range groups {
			k := groupKey{q.Backend, g.ID}
			if _, seen := names[k]; !seen {
				order = append(order, k)
				names[k] = g.Name
			}
			if g.Primary != nil {
				prim[k] = append(prim[k], g.Primary)
			}
			if g.Secondary != nil {
				sec[k] = append(sec[k], g.Secondary)
			}
		}
	}

	seenBackend := map[string]bool{}
	var rows []quotaRow
	for _, k := range order {
		bt := byBackend[k.backend]
		name := fmt.Sprintf("%s (%d)", k.backend, bt.count)
		if names[k] != "" {
			name += " · " + names[k]
		}
		firstForBackend := !seenBackend[k.backend]
		seenBackend[k.backend] = true

		r := quotaRow{name: name, showLocal: firstForBackend}
		r.Backend = k.backend
		r.Local5h = bt.local5h
		r.Local7d = bt.local7d
		r.Tokens5h = bt.tok5h
		r.Tokens7d = bt.tok7d
		if bt.count > 1 {
			r.PlanType = "pooled"
		} else {
			r.PlanType = bt.plan
			r.Source = bt.source
			if k.id == "" {
				r.Credits = bt.credits
			}
		}
		r.Primary = pooledWindow(prim[k])
		r.Secondary = pooledWindow(sec[k])
		rows = append(rows, r)
	}
	return rows
}

func pooledWindow(ws []*quota.Window) *quota.Window {
	if len(ws) == 0 {
		return nil
	}
	out := quota.Window{Label: ws[0].Label, WindowMins: ws[0].WindowMins}
	for _, w := range ws {
		out.UsedPercent += w.UsedPercent
		out.LeftPercent += w.LeftPercent
		if w.ResetsAt != nil && (out.ResetsAt == nil || w.ResetsAt.Before(*out.ResetsAt)) {
			t := *w.ResetsAt
			out.ResetsAt = &t
		}
	}
	out.UsedPercent /= float64(len(ws))
	out.LeftPercent /= float64(len(ws))
	return &out
}

func openBrowserOS(url string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", url).Start()
	case "windows":
		return exec.Command("cmd", "/c", "start", "", url).Start()
	default:
		return exec.Command("xdg-open", url).Start()
	}
}

func renderSparkline(buckets []usage.Bucket) string {
	blocks := []rune("▁▂▃▄▅▆▇█")
	maxV := 0
	for _, b := range buckets {
		if b.Requests > maxV {
			maxV = b.Requests
		}
	}
	var sb strings.Builder
	for _, b := range buckets {
		if b.Requests == 0 || maxV == 0 {
			sb.WriteRune('·')
		} else {
			idx := (b.Requests * (len(blocks) - 1)) / maxV
			if idx < 0 {
				idx = 0
			}
			if idx >= len(blocks) {
				idx = len(blocks) - 1
			}
			sb.WriteRune(blocks[idx])
		}
		sb.WriteRune(' ')
	}
	return strings.TrimRight(sb.String(), " ")
}

func renderShareBar(count, total, width int) string {
	if width <= 0 {
		return ""
	}
	filled := 0
	if total > 0 && count > 0 {
		filled = max((count*width)/total, 1)
	}
	if filled > width {
		filled = width
	}
	return strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
}

func (a *App) surfaceText(s string) string {
	if !a.styles.HasCanvasBg {
		return s
	}
	return lipgloss.NewStyle().Background(a.styles.SurfaceBg).Render(s)
}

func (a *App) renderQuotaWindowInline(w *quota.Window, now time.Time) string {
	if w == nil {
		return a.styles.Muted.Render("—")
	}
	left := int(w.LeftPercent + 0.5)
	if left < 0 {
		left = 0
	}
	if left > 100 {
		left = 100
	}
	bar := renderShareBar(left, 100, 8)
	st := a.styles.StateReady
	if w.UsedPercent >= 90 {
		st = a.styles.StateErr
	} else if w.UsedPercent >= 70 {
		st = a.styles.StateWarn
	}
	reset := quota.FormatResetIn(w.ResetsAt, now)
	meta := fmt.Sprintf("%s %d%% left", w.Label, left)
	if reset != "" {
		meta += " (" + reset + ")"
	}
	return st.Render(bar) + a.styles.ColGap(1) + a.surfaceText(meta)
}

func (a *App) viewUsage(bodyHeight int) string {
	period := a.usagePeriod
	if period == "" {
		period = "all"
	}
	u := a.srv.LiveUsagePeriod(period)
	qRep := a.srv.LiveQuota()
	now := time.Now()
	fullW := max(a.width-2, 40)
	innerW := fullW - 4

	rate := 100.0
	if u.TotalRequests > 0 {
		rate = u.SuccessRate
	}
	rateStyle := a.styles.StateReady
	if rate < 90 {
		rateStyle = a.styles.StateWarn
	}
	if rate < 70 {
		rateStyle = a.styles.StateErr
	}

	buckets := u.Hourly24h
	chartTitle := "Last 24 Hours"
	if a.usageShow14d {
		buckets = u.Daily14d
		chartTitle = "Last 14 Days"
	}

	costStr := "$0.00"
	if u.EstimatedCostUSD > 0 {
		if u.EstimatedCostUSD < 0.01 {
			costStr = fmt.Sprintf("~$%.4f est", u.EstimatedCostUSD)
		} else {
			costStr = fmt.Sprintf("~$%.2f est", u.EstimatedCostUSD)
		}
	}
	if u.UnpricedRequests > 0 {
		costStr += fmt.Sprintf(" (%d unpriced)", u.UnpricedRequests)
	}

	hubURL := a.srv.UsageHubURL(false)
	topLines := []string{
		a.styles.Title.Render("◆ Usage Report Hub") + a.styles.ColGap(2) +
			a.styles.Muted.Render("["+period+" · p:period]") + a.styles.ColGap(3) +
			a.styles.Highlight.Render(hubURL),
		a.styles.Divider.Render(strings.Repeat("─", innerW)),
		a.surfaceText("  Requests: ") + a.styles.Highlight.Render(usage.FormatCount(u.TotalRequests)) +
			a.surfaceText(fmt.Sprintf(" (24h:%s · 7d:%s)   Success: ", usage.FormatCount(u.Requests24h), usage.FormatCount(u.Requests7d))) +
			rateStyle.Render(fmt.Sprintf("%.1f%%", rate)) +
			a.surfaceText(fmt.Sprintf(" (%s err)   Tokens: ", usage.FormatCount(u.ErrorRequests))) +
			a.styles.Highlight.Render(usage.FormatCount(u.TotalTokens)) +
			a.surfaceText("   Cost: ") + a.styles.Highlight.Render(costStr) +
			a.surfaceText("   Avg: "+usage.FormatLatency(u.AvgLatencyMs)),
		a.surfaceText("  ") + a.styles.Muted.Render(chartTitle) + a.surfaceText(":  ") + a.styles.Highlight.Render(renderSparkline(buckets)),
	}
	topCard := a.styles.Card.Width(fullW).Render(strings.Join(topLines, "\n"))

	// Subscription Limits card (Hourly / Weekly remaining quota)
	minBottomH := 7
	if a.width < 104 {
		minBottomH = 10
	}
	availForQuota := max(bodyHeight-lipgloss.Height(topCard)-minBottomH-4, 4)

	var qLines []string
	qMeta := "press R to refresh live limits"
	if !qRep.UpdatedAt.IsZero() {
		qMeta = "updated " + qRep.UpdatedAt.Format("15:04:05")
	}
	rows := a.currentQuotaRows(qRep.Accounts)
	totalQ := len(rows)
	nameW := 16
	for _, r := range rows {
		if len(r.Groups) > 0 || a.usageTotalView {
			nameW = clamp(lipgloss.Width(r.name), nameW, 30)
		}
	}
	maxQ := availForQuota
	startQ := 0
	if totalQ > maxQ {
		// Reserve 1 line for scroll indicator
		maxQ = max(availForQuota-1, 3)
		maxStart := max(totalQ-maxQ, 0)
		startQ = clamp(a.usageQuotaOffset, 0, maxStart)
		a.usageQuotaOffset = startQ
	} else {
		a.usageQuotaOffset = 0
	}
	endQ := min(startQ+maxQ, totalQ)

	viewLabel := "accounts"
	col1Title := "ACCOUNT"
	if a.usageTotalView {
		viewLabel = "total"
		col1Title = "PROVIDER"
	}
	qHeader := a.styles.Subtitle.Render(fmt.Sprintf("Subscription Limits (Hourly / Weekly) (%d)", len(qRep.Accounts))) +
		a.styles.ColGap(2) + a.styles.Highlight.Render("["+viewLabel+"]") +
		a.styles.ColGap(2) + a.styles.Muted.Render(qMeta)
	if totalQ > maxQ {
		qHeader += a.styles.ColGap(2) + a.styles.Highlight.Render(fmt.Sprintf("[%d–%d of %d]", startQ+1, endQ, totalQ))
	}
	qLines = append(qLines, qHeader)
	qLines = append(qLines, a.styles.JoinRow(2,
		a.styles.TableHeader.Render(fmt.Sprintf("%-*s", nameW, col1Title)),
		a.styles.TableHeader.Render(fmt.Sprintf("%-8s", "PLAN")),
		a.styles.TableHeader.Render(fmt.Sprintf("%-34s", "PRIMARY / HOURLY")),
		a.styles.TableHeader.Render(fmt.Sprintf("%-26s", "WEEKLY / SECONDARY")),
		a.styles.TableHeader.Render("APX 5h/7d"),
	))
	if totalQ == 0 {
		qLines = append(qLines, a.styles.Muted.Render("No accounts configured yet."))
	} else {
		for _, q := range rows[startQ:endQ] {
			plan := q.PlanType
			if plan == "" {
				switch q.Source {
				case "agy-live":
					plan = "agy"
				case "claude-live", "claude-logs":
					plan = "claude"
				case "deepseek-live", "openrouter-live", "headers-live":
					plan = "api"
				case "local-budget":
					plan = "budget"
				case "unavailable":
					plan = "n/a"
				default:
					plan = "local"
				}
			}
			prim := a.renderQuotaWindowInline(q.Primary, now)
			if q.Primary == nil && q.Credits != "" {
				st := a.styles.StateReady
				if q.Source == "unavailable" {
					st = a.styles.StateWarn
				}
				prim = st.Render(truncate(q.Credits, 34))
			}
			sec := a.renderQuotaWindowInline(q.Secondary, now)
			localCol := fmt.Sprintf("%s / %s reqs", usage.FormatCount(q.Local5h), usage.FormatCount(q.Local7d))
			if q.Tokens5h > 0 || q.Tokens7d > 0 {
				localCol = fmt.Sprintf("%s/%s req · %s/%s", usage.FormatCount(q.Local5h), usage.FormatCount(q.Local7d), usage.FormatCount(q.Tokens5h), usage.FormatCount(q.Tokens7d))
			}
			if !q.showLocal {
				localCol = ""
			}
			qLines = append(qLines, a.styles.JoinRow(2,
				a.styles.PadCell(a.surfaceText(truncate(q.name, nameW)), nameW),
				a.styles.PadCell(a.styles.Muted.Render(truncate(plan, 8)), 8),
				a.styles.PadCell(prim, 34),
				a.styles.PadCell(sec, 26),
				a.styles.Muted.Render(truncate(localCol, max(innerW-78-nameW, 8))),
			))
		}
		if totalQ > maxQ {
			var navParts []string
			if startQ > 0 {
				navParts = append(navParts, fmt.Sprintf("↑ %d above", startQ))
			}
			if endQ < totalQ {
				navParts = append(navParts, fmt.Sprintf("↓ %d more", totalQ-endQ))
			}
			qLines = append(qLines, a.styles.Muted.Render("  "+strings.Join(navParts, " · ")))
		}
	}
	quotaCard := a.styles.Card.Width(fullW).Render(strings.Join(qLines, "\n"))

	remH := max(bodyHeight-lipgloss.Height(topCard)-lipgloss.Height(quotaCard), 6)
	totalReq := max(u.TotalRequests, 1)

	renderAccountCard := func(w, h int) string {
		inW := w - 4
		maxRows := max(h-4, 2)
		var lines []string
		lines = append(lines, a.styles.Subtitle.Render(fmt.Sprintf("By Account (%d)", len(u.ByAccount))))
		lines = append(lines, a.styles.TableHeader.Render(fmt.Sprintf("%-18s %-6s %-5s %-8s %-7s %s", "ACCOUNT", "REQS", "ERR", "TOKENS", "AVG", "SHARE")))
		if len(u.ByAccount) == 0 {
			lines = append(lines, a.styles.Muted.Render("No traffic recorded yet."))
		} else {
			for i, ac := range u.ByAccount {
				if i >= maxRows {
					break
				}
				barW := clamp(inW-49, 6, 14)
				lines = append(lines, fmt.Sprintf("%-18s %-6s %-5s %-8s %-7s %s",
					truncate(ac.Account, 18),
					usage.FormatCount(ac.Requests),
					usage.FormatCount(ac.Errors),
					usage.FormatCount(ac.TotalTokens),
					usage.FormatLatency(ac.AvgLatencyMs),
					a.styles.Highlight.Render(renderShareBar(ac.Requests, totalReq, barW)),
				))
			}
		}
		return a.styles.Card.Width(w).Height(h - 2).Render(strings.Join(lines, "\n"))
	}

	renderModelCard := func(w, h int) string {
		inW := w - 4
		maxRows := max(h-4, 2)
		var lines []string
		lines = append(lines, a.styles.Subtitle.Render(fmt.Sprintf("By Model (%d)", len(u.ByModel))))
		lines = append(lines, a.styles.TableHeader.Render(fmt.Sprintf("%-24s %-6s %-8s %-7s %s", "MODEL", "REQS", "TOKENS", "AVG", "SHARE")))
		if len(u.ByModel) == 0 {
			lines = append(lines, a.styles.Muted.Render("No model traffic recorded yet."))
		} else {
			for i, m := range u.ByModel {
				if i >= maxRows {
					break
				}
				barW := clamp(inW-49, 6, 14)
				lines = append(lines, fmt.Sprintf("%-24s %-6s %-8s %-7s %s",
					truncate(m.Model, 24),
					usage.FormatCount(m.Requests),
					usage.FormatCount(m.TotalTokens),
					usage.FormatLatency(m.AvgLatencyMs),
					a.styles.Highlight.Render(renderShareBar(m.Requests, totalReq, barW)),
				))
			}
		}
		return a.styles.Card.Width(w).Height(h - 2).Render(strings.Join(lines, "\n"))
	}

	if a.width >= 104 {
		avail := max(a.width-5, 60)
		leftW := avail / 2
		rightW := avail - leftW
		bottom := lipgloss.JoinHorizontal(lipgloss.Top, renderAccountCard(leftW, remH), " ", renderModelCard(rightW, remH))
		return lipgloss.JoinVertical(lipgloss.Left, topCard, quotaCard, bottom)
	}

	h1 := max(remH/2, 4)
	h2 := max(remH-h1, 4)
	return lipgloss.JoinVertical(lipgloss.Left, topCard, quotaCard, renderAccountCard(fullW, h1), renderModelCard(fullW, h2))
}
