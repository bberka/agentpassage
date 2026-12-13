package tui

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/bberka/agentpassage/internal/procutil"
	"github.com/bberka/agentpassage/internal/quota"
	"github.com/bberka/agentpassage/internal/usage"
)

// usageViewKind selects what the Usage screen's limits table shows.
type usageViewKind int

const (
	usageViewAccounts usageViewKind = iota
	usageViewTotal
	usageViewKeys
)

func (v usageViewKind) String() string {
	switch v {
	case usageViewTotal:
		return "total"
	case usageViewKeys:
		return "keys"
	default:
		return "accounts"
	}
}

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
	view := a.usageView.String()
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
		{label: "Period", key: "p", value: period, run: func() tea.Cmd { a.cycleUsagePeriod(); return nil }},
		{label: "Chart range", key: "t", value: chart, run: func() tea.Cmd { a.usageShow14d = !a.usageShow14d; return nil }},
		{label: "Refresh provider limits", key: "r", run: a.refreshUsageLimits},
		{label: "Copy web page URL", key: "u", run: func() tea.Cmd { a.copyUsageURL(); return nil }},
		{label: "Open web page", key: "o", run: func() tea.Cmd { a.openUsagePage(); return nil }},
	}
}

func (a *App) toggleUsageView() {
	a.usageView = (a.usageView + 1) % 3
	a.usageQuotaOffset = 0
	switch a.usageView {
	case usageViewTotal:
		a.setStatus("Usage view -> total (pooled by provider)", false)
	case usageViewKeys:
		a.setStatus("Usage view -> keys (per API key)", false)
	default:
		a.setStatus("Usage view -> accounts (per account)", false)
	}
}

func (a *App) copyUsageURL() {
	a.copyToClipboard("Dashboard URL", a.srv.UsageHubURL(true))
}

func (a *App) openUsagePage() {
	url := a.srv.UsageHubURL(true)
	if err := openBrowser(url); err != nil {
		a.copyToClipboard("Dashboard URL", url)
		a.setStatus("Browser open failed; copied URL: "+a.srv.UsageHubURL(false), false)
	} else {
		a.setStatus("Opened AgentPassage Dashboard in browser: "+a.srv.UsageHubURL(false), false)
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
	if a.srv != nil && a.srv.Config().UI.EffectiveCascadeExhaustedQuota() {
		accounts = quota.CascadeExhausted(quota.Report{Accounts: accounts}).Accounts
	}
	var rows []quotaRow
	if a.usageView == usageViewTotal {
		rows = totalQuotaRows(accounts)
	} else {
		rows = accountQuotaRows(accounts)
	}
	if a.filterText == "" {
		return rows
	}
	q := strings.ToLower(a.filterText)
	out := make([]quotaRow, 0, len(rows))
	for _, r := range rows {
		if strings.Contains(strings.ToLower(r.name), q) ||
			strings.Contains(strings.ToLower(r.Backend), q) ||
			strings.Contains(strings.ToLower(r.PlanType), q) {
			out = append(out, r)
		}
	}
	return out
}

// filteredKeyRows keeps the API keys whose name matches the filter.
func (a *App) filteredKeyRows(keys []usage.KeyUsage) []usage.KeyUsage {
	if a.filterText == "" {
		return keys
	}
	q := strings.ToLower(a.filterText)
	out := make([]usage.KeyUsage, 0, len(keys))
	for _, k := range keys {
		if strings.Contains(strings.ToLower(k.Key), q) {
			out = append(out, k)
		}
	}
	return out
}

// Token column widths. FormatCount keeps a count within 6 cells ("999.9M")
// and a cache hit rate within 4 ("100%"), so these fit an 80-col terminal.
const (
	usageInW    = 6
	usageOutW   = 6
	usageCacheW = 6
	usageHitW   = 4
	usageTpsW   = 6
)

// usageTokenCells renders the Input, Output, Cache Hits and hit-rate cells of
// one usage row. Cache hits are the prompt tokens served from the cache.
func usageTokenCells(in, out, cacheRead int, hitRate float64) []string {
	return []string{
		fmt.Sprintf("%-*s", usageInW, usage.FormatCount(in)),
		fmt.Sprintf("%-*s", usageOutW, usage.FormatCount(out)),
		fmt.Sprintf("%-*s", usageCacheW, usage.FormatCount(cacheRead)),
		fmt.Sprintf("%-*s", usageHitW, fmt.Sprintf("%.0f%%", hitRate)),
	}
}

// formatCostUSD renders an estimated cost compactly for a table cell.
func formatCostUSD(usd float64) string {
	switch {
	case usd <= 0:
		return "$0.00"
	case usd < 0.01:
		return fmt.Sprintf("~$%.4f", usd)
	default:
		return fmt.Sprintf("~$%.2f", usd)
	}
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
		return procutil.HideWindow(exec.Command("open", url)).Start()
	case "windows":
		return procutil.HideWindow(exec.Command("rundll32", "url.dll,FileProtocolHandler", url)).Start()
	default:
		return procutil.HideWindow(exec.Command("xdg-open", url)).Start()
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
			idx := max((b.Requests*(len(blocks)-1))/maxV, 0)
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
		filled = clamp((count*width)/total, 1, width)
	}
	return strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
}

func (a *App) surfaceText(s string) string {
	if !a.styles.HasCanvasBg {
		return s
	}
	return lipgloss.NewStyle().Background(a.styles.SurfaceBg).Render(s)
}

// renderQuotaWindowInline draws a bar and the percent left, plus the reset as
// time left. width is the table cell: narrow cells drop the bar to 6 and the
// label (the column header names the window) so the reset still fits.
func (a *App) renderQuotaWindowInline(w *quota.Window, now time.Time, width int) string {
	if w == nil {
		return a.styles.Muted.Render("—")
	}
	left := clamp(int(w.LeftPercent+0.5), 0, 100)
	barW := clamp(width-15, 6, 8)
	metaW := max(width-barW-1, 4)
	bar := renderShareBar(left, 100, barW)
	st := a.styles.StateReady
	if w.UsedPercent >= 90 {
		st = a.styles.StateErr
	} else if w.UsedPercent >= 70 {
		st = a.styles.StateWarn
	}
	meta := fmt.Sprintf("%d%%", left)
	if metaW >= 16 {
		meta = fmt.Sprintf("%s %d%% left", w.Label, left)
	}
	if reset := quota.FormatResetIn(w.ResetsAt, now); reset != "" {
		meta += " (" + reset + ")"
	}
	return st.Render(bar) + a.styles.ColGap(1) + a.surfaceText(truncate(meta, metaW))
}

// renderKeyCard shows one line per API key: requests, errors, input, output
// and cache-hit tokens with the hit rate, the estimated cost and the average
// latency. It takes the limits card's slot, so j/k scroll it with the same
// offset.
func (a *App) renderKeyCard(keys []usage.KeyUsage, totalReq, width, avail int) string {
	innerW := width - 4
	reqW, errW, costW, avgW := 6, 5, 9, 7
	// Nine fixed cells after KEY plus the nine spaces between the ten cells.
	fixed := reqW + errW + usageInW + usageOutW + usageCacheW + usageHitW + usageTpsW + costW + avgW
	keyW := clamp(innerW-(fixed+9), 12, 40)
	barW := 0
	if innerW >= 96 {
		barW = clamp(innerW-keyW-fixed-10, 0, 14)
	}

	total := len(keys)
	maxRows := max(avail-2, 1)
	start := 0
	if total > maxRows {
		// Reserve one line for the scroll indicator.
		maxRows = max(avail-3, 1)
		start = clamp(a.usageQuotaOffset, 0, max(total-maxRows, 0))
		a.usageQuotaOffset = start
	} else {
		a.usageQuotaOffset = 0
	}
	end := min(start+maxRows, total)

	var lines []string
	head := a.styles.Subtitle.Render(fmt.Sprintf("By API Key (%d)", total)) +
		a.styles.ColGap(2) + a.styles.Highlight.Render("[keys]") +
		a.styles.ColGap(2) + a.styles.Muted.Render("enter for accounts/total")
	if total > maxRows {
		head += a.styles.ColGap(2) + a.styles.Highlight.Render(fmt.Sprintf("[%d–%d of %d]", start+1, end, total))
	}
	lines = append(lines, head)

	hdr := []string{
		fmt.Sprintf("%-*s", keyW, "KEY"),
		fmt.Sprintf("%-*s", reqW, "REQS"),
		fmt.Sprintf("%-*s", errW, "ERR"),
		fmt.Sprintf("%-*s", usageInW, "IN"),
		fmt.Sprintf("%-*s", usageOutW, "OUT"),
		fmt.Sprintf("%-*s", usageCacheW, "CACHE"),
		fmt.Sprintf("%-*s", usageHitW, "HIT"),
		fmt.Sprintf("%-*s", usageTpsW, "TOK/S"),
		fmt.Sprintf("%-*s", costW, "COST"),
		fmt.Sprintf("%-*s", avgW, "AVG"),
	}
	if barW > 0 {
		hdr = append(hdr, "SHARE")
	}
	lines = append(lines, a.styles.TableHeader.Render(strings.Join(hdr, " ")))

	if total == 0 {
		if a.filterText != "" {
			lines = append(lines, a.styles.Muted.Render(fmt.Sprintf("No API keys match %q.", a.filterText)))
		} else {
			lines = append(lines, a.styles.Muted.Render("No API key traffic recorded yet."))
		}
	} else {
		for _, k := range keys[start:end] {
			cells := []string{
				fmt.Sprintf("%-*s", keyW, truncate(k.Key, keyW)),
				fmt.Sprintf("%-*s", reqW, usage.FormatCount(k.Requests)),
				fmt.Sprintf("%-*s", errW, usage.FormatCount(k.Errors)),
			}
			cells = append(cells, usageTokenCells(k.PromptTokens, k.CompletionTokens, k.CacheReadTokens, k.CacheHitRate)...)
			cells = append(cells,
				fmt.Sprintf("%-*s", usageTpsW, usage.FormatTokPerSec(k.AvgTokPerSec)),
				fmt.Sprintf("%-*s", costW, formatCostUSD(k.EstimatedCostUSD)),
				fmt.Sprintf("%-*s", avgW, usage.FormatLatency(k.AvgLatencyMs)),
			)
			if barW > 0 {
				cells = append(cells, a.styles.Highlight.Render(renderShareBar(k.Requests, totalReq, barW)))
			}
			lines = append(lines, strings.Join(cells, " "))
		}
		if total > maxRows {
			var navParts []string
			if start > 0 {
				navParts = append(navParts, fmt.Sprintf("↑ %d above", start))
			}
			if end < total {
				navParts = append(navParts, fmt.Sprintf("↓ %d more", total-end))
			}
			lines = append(lines, a.styles.Muted.Render("  "+strings.Join(navParts, " · ")))
		}
	}
	return a.styles.Card.Width(width).Render(strings.Join(lines, "\n"))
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
	head := a.styles.Title.Render("◆ Usage Report Hub") + a.styles.ColGap(2) +
		a.styles.Muted.Render("["+period+"]") + a.styles.ColGap(3)
	hubLine := head + a.styles.Highlight.Render(truncate(hubURL, max(innerW-lipgloss.Width(head), 10)))
	divider := a.styles.Divider.Render(strings.Repeat("─", innerW))
	spark := a.surfaceText("  ") + a.styles.Muted.Render(chartTitle) + a.surfaceText(":  ") + a.styles.Highlight.Render(renderSparkline(buckets))

	// The request summary fits one line on a wide terminal; on an 80-col one
	// it splits so neither half wraps inside the card. Token counts stay
	// separate (input, output, cache hits) on every width.
	reqLine := a.surfaceText("  Requests: ") + a.styles.Highlight.Render(usage.FormatCount(u.TotalRequests)) +
		a.surfaceText(fmt.Sprintf(" (24h:%s · 7d:%s)   Success: ", usage.FormatCount(u.Requests24h), usage.FormatCount(u.Requests7d))) +
		rateStyle.Render(fmt.Sprintf("%.1f%%", rate)) +
		a.surfaceText(fmt.Sprintf(" (%s err)", usage.FormatCount(u.ErrorRequests)))
	tokensLine := a.surfaceText("  In: ") + a.styles.Highlight.Render(usage.FormatCount(u.PromptTokens)) +
		a.surfaceText(" · Out: ") + a.styles.Highlight.Render(usage.FormatCount(u.CompletionTokens)) +
		a.surfaceText(" · Cache: ") + a.styles.Highlight.Render(usage.FormatCount(u.CacheReadTokens)) +
		a.surfaceText(fmt.Sprintf(" (%.0f%% hit)", u.CacheHitRate))
	if u.CacheWriteTokens > 0 {
		tokensLine += a.surfaceText(" · Write: ") + a.styles.Highlight.Render(usage.FormatCount(u.CacheWriteTokens))
	}
	costSpan := a.surfaceText("   Cost: ") + a.styles.Highlight.Render(costStr)
	avgText := "   Avg: " + usage.FormatLatency(u.AvgLatencyMs)
	if u.AvgTokPerSec > 0 {
		avgText += " · " + usage.FormatTokPerSec(u.AvgTokPerSec)
	}
	avgSpan := a.surfaceText(avgText)
	switchSpan := ""
	if u.AccountSwitches > 0 {
		swText := fmt.Sprintf("Switches: %s", usage.FormatCount(u.AccountSwitches))
		if u.SwitchCacheDrops > 0 {
			dropLbl := "cache drop"
			if a.width < 104 {
				dropLbl = "drop"
			} else if u.SwitchCacheDrops != 1 {
				dropLbl = "cache drops"
			}
			swText += fmt.Sprintf(" (%s %s)", usage.FormatCount(u.SwitchCacheDrops), dropLbl)
			switchSpan = a.surfaceText("   ") + a.styles.StateWarn.Render(swText)
		} else {
			switchSpan = a.surfaceText("   " + swText)
		}
	}

	var topLines []string
	if a.width >= 120 {
		topLines = []string{hubLine, divider, reqLine + switchSpan, tokensLine + costSpan + avgSpan, spark}
	} else {
		topLines = []string{hubLine, reqLine, tokensLine, a.surfaceText("  Cost: ") + a.styles.Highlight.Render(costStr) + avgSpan + switchSpan, spark}
	}
	topCard := a.styles.Card.Width(fullW).Render(strings.Join(topLines, "\n"))

	// Subscription Limits card (Hourly / Weekly remaining quota). The two
	// bottom tables keep title and header (4 rows with the border); the quota
	// table gets the rows in between. Narrow terminals show one bottom table.
	topH := lipgloss.Height(topCard)
	availForQuota := max(bodyHeight-topH-7-4, 4)
	if a.width < 104 {
		availForQuota = max(bodyHeight-topH-8, 1)
	}

	var qLines []string
	quotaCard := ""
	if a.usageView == usageViewKeys {
		quotaCard = a.renderKeyCard(a.filteredKeyRows(u.ByKey), max(u.TotalRequests, 1), fullW, availForQuota)
	} else {
		qMeta := "enter to refresh live limits"
		qTitle := "Subscription Limits (Hourly / Weekly)"
		if a.width < 104 {
			qMeta = "enter to refresh"
			qTitle = "Subscription Limits"
		}
		if !qRep.UpdatedAt.IsZero() {
			qMeta = "updated " + qRep.UpdatedAt.Format("15:04:05")
		}
		rows := a.currentQuotaRows(qRep.Accounts)
		totalQ := len(rows)
		nameW, planW, primW, secW, apxW := 16, 8, 34, 26, 8
		if a.width < 104 {
			// ACCOUNT keeps one name line, the window cells keep bar and reset;
			// PLAN is a wide-screen column.
			nameW, planW, primW, secW = 15, 0, 21, 21
			apxW = max(innerW-(nameW+primW+secW)-2*3, 8)
		} else {
			for _, r := range rows {
				if len(r.Groups) > 0 || a.usageView == usageViewTotal {
					nameW = clamp(lipgloss.Width(r.name), nameW, 30)
				}
			}
			// Window cells share what is left after the fixed columns; "0 / 0
			// reqs" needs 10 for the APX column and a window cell keeps its bar
			// and reset time down to 21.
			primW = clamp((innerW-nameW-planW-10-8)/2, 21, 34)
			secW = primW
			apxW = max(innerW-nameW-planW-primW-secW-8, 8)
		}
		maxQ := availForQuota
		startQ := 0
		if totalQ > maxQ {
			// Reserve 1 line for scroll indicator
			maxQ = max(availForQuota-1, 1)
			maxStart := max(totalQ-maxQ, 0)
			startQ = clamp(a.usageQuotaOffset, 0, maxStart)
			a.usageQuotaOffset = startQ
		} else {
			a.usageQuotaOffset = 0
		}
		endQ := min(startQ+maxQ, totalQ)

		viewLabel := "accounts"
		col1Title := "ACCOUNT"
		if a.usageView == usageViewTotal {
			viewLabel = "total"
			col1Title = "PROVIDER"
		}
		qHeader := a.styles.Subtitle.Render(fmt.Sprintf("%s (%d)", qTitle, totalQ)) +
			a.styles.ColGap(2) + a.styles.Highlight.Render("["+viewLabel+"]") +
			a.styles.ColGap(2) + a.styles.Muted.Render(qMeta)
		if totalQ > maxQ {
			qHeader += a.styles.ColGap(2) + a.styles.Highlight.Render(fmt.Sprintf("[%d–%d of %d]", startQ+1, endQ, totalQ))
		}
		qLines = append(qLines, qHeader)
		headerCells := []string{
			a.styles.TableHeader.Render(fmt.Sprintf("%-*s", nameW, col1Title)),
		}
		if planW > 0 {
			headerCells = append(headerCells, a.styles.TableHeader.Render(fmt.Sprintf("%-8s", "PLAN")))
		}
		headerCells = append(headerCells,
			a.styles.TableHeader.Render(fmt.Sprintf("%-*s", primW, "PRIMARY / HOURLY")),
			a.styles.TableHeader.Render(fmt.Sprintf("%-*s", secW, "WEEKLY / SECONDARY")),
			a.styles.TableHeader.Render("APX 5h/7d"),
		)
		qLines = append(qLines, a.styles.JoinRow(2, headerCells...))
		if totalQ == 0 {
			if a.filterText != "" {
				qLines = append(qLines, a.styles.Muted.Render(fmt.Sprintf("No usage rows match %q.", a.filterText)))
			} else {
				qLines = append(qLines, a.styles.Muted.Render("No accounts configured yet."))
			}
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
				prim := a.renderQuotaWindowInline(q.Primary, now, primW)
				if q.Primary == nil && q.Credits != "" {
					st := a.styles.StateReady
					if q.Source == "unavailable" {
						st = a.styles.StateWarn
					}
					prim = st.Render(truncate(q.Credits, primW))
				}
				sec := a.renderQuotaWindowInline(q.Secondary, now, secW)
				localCol := fmt.Sprintf("%s / %s reqs", usage.FormatCount(q.Local5h), usage.FormatCount(q.Local7d))
				if q.Tokens5h > 0 || q.Tokens7d > 0 {
					localCol = fmt.Sprintf("%s/%s req · %s/%s", usage.FormatCount(q.Local5h), usage.FormatCount(q.Local7d), usage.FormatCount(q.Tokens5h), usage.FormatCount(q.Tokens7d))
				}
				if !q.showLocal {
					localCol = ""
				}
				cells := []string{
					a.styles.PadCell(a.surfaceText(truncate(q.name, nameW)), nameW),
				}
				if planW > 0 {
					cells = append(cells, a.styles.PadCell(a.styles.Muted.Render(truncate(plan, 8)), 8))
				}
				cells = append(cells,
					a.styles.PadCell(prim, primW),
					a.styles.PadCell(sec, secW),
					a.styles.Muted.Render(truncate(localCol, apxW)),
				)
				qLines = append(qLines, a.styles.JoinRow(2, cells...))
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
		quotaCard = a.styles.Card.Width(fullW).Render(strings.Join(qLines, "\n"))
	}

	remH := max(bodyHeight-lipgloss.Height(topCard)-lipgloss.Height(quotaCard), 6)
	totalReq := max(u.TotalRequests, 1)

	// The bottom tables follow the same filter as the quota rows, and omit disabled accounts.
	disabledAccts := make(map[string]bool)
	for _, ac := range a.srv.Config().Accounts {
		if !ac.Enabled {
			disabledAccts[ac.Backend+"/"+ac.Name] = true
		}
	}
	var acctRows []usage.AccountUsage
	for _, ac := range u.ByAccount {
		if !disabledAccts[ac.Account] {
			acctRows = append(acctRows, ac)
		}
	}
	modelRows := u.ByModel
	if a.filterText != "" {
		q := strings.ToLower(a.filterText)
		var filteredAccts []usage.AccountUsage
		for _, ac := range acctRows {
			if strings.Contains(strings.ToLower(ac.Account), q) {
				filteredAccts = append(filteredAccts, ac)
			}
		}
		acctRows = filteredAccts
		modelRows = nil
		for _, m := range u.ByModel {
			if strings.Contains(strings.ToLower(m.Model), q) {
				modelRows = append(modelRows, m)
			}
		}
	}

	renderAccountCard := func(w, h int) string {
		inW := w - 4
		contentH := max(h-2, 2)
		maxRows := max(contentH-2, 0)
		// Fixed cells after ACCOUNT (46) plus the eight spaces between the
		// nine cells without a share bar. A bar only stays when it has room
		// for its header; otherwise ACCOUNT takes the space.
		const fixed = 6 + 5 + usageInW + usageOutW + usageCacheW + usageHitW + usageTpsW + 7
		acctW, barW := 18, clamp(inW-fixed-9-18, 0, 14)
		if barW < 6 {
			barW, acctW = 0, max(inW-fixed-8, 8)
		}
		var lines []string
		lines = append(lines, a.styles.Subtitle.Render(fmt.Sprintf("By Account (%d)", len(acctRows))))
		hdr := []string{
			fmt.Sprintf("%-*s", acctW, "ACCOUNT"),
			fmt.Sprintf("%-6s", "REQS"),
			fmt.Sprintf("%-5s", "ERR"),
			fmt.Sprintf("%-*s", usageInW, "IN"),
			fmt.Sprintf("%-*s", usageOutW, "OUT"),
			fmt.Sprintf("%-*s", usageCacheW, "CACHE"),
			fmt.Sprintf("%-*s", usageHitW, "HIT"),
			fmt.Sprintf("%-*s", usageTpsW, "TOK/S"),
			fmt.Sprintf("%-7s", "AVG"),
		}
		if barW > 0 {
			hdr = append(hdr, "SHARE")
		}
		lines = append(lines, a.styles.TableHeader.Render(strings.Join(hdr, " ")))
		if len(acctRows) == 0 {
			lines = append(lines, a.styles.Muted.Render("No traffic recorded yet."))
		} else {
			for i, ac := range acctRows {
				if i >= maxRows {
					break
				}
				cells := []string{
					fmt.Sprintf("%-*s", acctW, truncate(ac.Account, acctW)),
					fmt.Sprintf("%-6s", usage.FormatCount(ac.Requests)),
					fmt.Sprintf("%-5s", usage.FormatCount(ac.Errors)),
				}
				cells = append(cells, usageTokenCells(ac.PromptTokens, ac.CompletionTokens, ac.CacheReadTokens, ac.CacheHitRate)...)
				cells = append(cells,
					fmt.Sprintf("%-*s", usageTpsW, usage.FormatTokPerSec(ac.AvgTokPerSec)),
					fmt.Sprintf("%-7s", usage.FormatLatency(ac.AvgLatencyMs)),
				)
				if barW > 0 {
					cells = append(cells, a.styles.Highlight.Render(renderShareBar(ac.Requests, totalReq, barW)))
				}
				lines = append(lines, strings.Join(cells, " "))
			}
		}
		return a.styles.Card.Width(w).Height(contentH).Render(fitLines(lines, contentH))
	}

	renderModelCard := func(w, h int) string {
		inW := w - 4
		contentH := max(h-2, 2)
		maxRows := max(contentH-2, 0)
		const fixed = 6 + usageInW + usageOutW + usageCacheW + usageHitW + usageTpsW + 7
		modelW, barW := 24, clamp(inW-fixed-8-24, 0, 14)
		if barW < 6 {
			barW, modelW = 0, max(inW-fixed-7, 8)
		}
		var lines []string
		lines = append(lines, a.styles.Subtitle.Render(fmt.Sprintf("By Model (%d)", len(modelRows))))
		hdr := []string{
			fmt.Sprintf("%-*s", modelW, "MODEL"),
			fmt.Sprintf("%-6s", "REQS"),
			fmt.Sprintf("%-*s", usageInW, "IN"),
			fmt.Sprintf("%-*s", usageOutW, "OUT"),
			fmt.Sprintf("%-*s", usageCacheW, "CACHE"),
			fmt.Sprintf("%-*s", usageHitW, "HIT"),
			fmt.Sprintf("%-*s", usageTpsW, "TOK/S"),
			fmt.Sprintf("%-7s", "AVG"),
		}
		if barW > 0 {
			hdr = append(hdr, "SHARE")
		}
		lines = append(lines, a.styles.TableHeader.Render(strings.Join(hdr, " ")))
		if len(modelRows) == 0 {
			lines = append(lines, a.styles.Muted.Render("No model traffic recorded yet."))
		} else {
			for i, m := range modelRows {
				if i >= maxRows {
					break
				}
				cells := []string{
					fmt.Sprintf("%-*s", modelW, truncate(m.Model, modelW)),
					fmt.Sprintf("%-6s", usage.FormatCount(m.Requests)),
				}
				cells = append(cells, usageTokenCells(m.PromptTokens, m.CompletionTokens, m.CacheReadTokens, m.CacheHitRate)...)
				cells = append(cells,
					fmt.Sprintf("%-*s", usageTpsW, usage.FormatTokPerSec(m.AvgTokPerSec)),
					fmt.Sprintf("%-7s", usage.FormatLatency(m.AvgLatencyMs)),
				)
				if barW > 0 {
					cells = append(cells, a.styles.Highlight.Render(renderShareBar(m.Requests, totalReq, barW)))
				}
				lines = append(lines, strings.Join(cells, " "))
			}
		}
		return a.styles.Card.Width(w).Height(contentH).Render(fitLines(lines, contentH))
	}

	// Each bottom table now carries input, output, cache and hit-rate columns,
	// so the two side-by-side cards need a genuinely wide terminal. Below
	// that By Account takes the full width under the quota card.
	if a.width >= 140 {
		avail := max(a.width-5, 60)
		leftW := avail / 2
		rightW := avail - leftW
		bottom := lipgloss.JoinHorizontal(lipgloss.Top, renderAccountCard(leftW, remH), " ", renderModelCard(rightW, remH))
		return lipgloss.JoinVertical(lipgloss.Left, topCard, quotaCard, bottom)
	}

	// Narrow: By Account takes the rows left under the quota card; By Model
	// needs the two side-by-side cards of a wide screen. A body too short for
	// a bottom card skips it.
	h := bodyHeight - topH - lipgloss.Height(quotaCard)
	if h >= 4 {
		return lipgloss.JoinVertical(lipgloss.Left, topCard, quotaCard, renderAccountCard(fullW, h))
	}
	return lipgloss.JoinVertical(lipgloss.Left, topCard, quotaCard)
}
