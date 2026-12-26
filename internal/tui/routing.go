package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
)

var strategyOrder = []string{
	config.StrategyFailover,
	config.StrategySticky,
	config.StrategyManual,
	config.StrategyRoundRobin,
	config.StrategyLeastBusy,
	config.StrategyMostQuota,
	config.StrategyFastest,
}

func (a *App) ruleHasSubscriptionAccounts(rule config.RoutingRule) bool {
	cfg := a.srv.Config()
	isSub := descriptors.IsSubscription
	if len(rule.Accounts) > 0 {
		for _, id := range rule.Accounts {
			if acct := cfg.FindAccount(id); acct != nil && isSub(*acct) {
				return true
			}
		}
		return false
	}
	for _, acct := range cfg.Accounts {
		if !isSub(acct) {
			continue
		}
		if rule.Pattern == "*" || strings.HasPrefix(rule.Pattern, acct.Backend+"/") {
			return true
		}
		if slices.Contains(acct.Models, rule.Pattern) {
			return true
		}
	}
	return false
}

func (a *App) updateRouting(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	rules := a.srv.Config().Routing
	if a.routingCursor >= len(rules) && len(rules) > 0 {
		a.routingCursor = len(rules) - 1
	}
	idx := a.routingCursor

	switch msg.String() {
	case "up", "k":
		if a.routingCursor > 0 {
			a.routingCursor--
		}
		return a, nil
	case "down", "j":
		if a.routingCursor < len(rules)-1 {
			a.routingCursor++
		}
		return a, nil
	case "a":
		return a, a.addRule()
	}

	if len(rules) == 0 {
		if msg.String() == "enter" {
			a.openMenu("Routing", a.ruleMenu(-1))
		}
		return a, nil
	}

	switch msg.String() {
	case "enter":
		a.openMenu(rules[idx].Pattern, a.ruleMenu(idx))
	case "s":
		a.cycleRuleStrategy(idx)
	case "e":
		return a, a.editRuleAccounts(idx)
	case "p":
		return a, a.editRuleProject(idx)
	case "b":
		return a, a.editRuleFallbacks(idx)
	case "t":
		return a, a.editRuleQuotaThreshold(idx)
	case "o":
		a.cycleRuleEffort(idx)
	case "P":
		return a, a.editRulePrompt(idx)
	case "c":
		a.toggleRuleCache(idx)
	case "x", "delete":
		a.confirmDeleteRule(idx)
	}
	return a, nil
}

// ruleMenu lists the actions for the rule at idx, then the ones for the list.
// An index outside the rules leaves only the screen items.
func (a *App) ruleMenu(idx int) menuBuilder {
	return func() (row, screen []menuItem) {
		screen = []menuItem{
			{label: "Add rule", key: "a", run: a.addRule},
			{label: "Explain route", subTitle: "Explain Route", sub: a.explainRouteItems},
		}
		rules := a.srv.Config().Routing
		if idx < 0 || idx >= len(rules) {
			return nil, screen
		}
		r := rules[idx]
		accts := "all"
		if len(r.Accounts) > 0 {
			accts = strings.Join(r.Accounts, ",")
		}
		project := r.Project
		if project == "" {
			project = "all"
		}
		quota := "off"
		if r.QuotaThresholdPct > 0 {
			quota = fmt.Sprintf("%d%%", r.QuotaThresholdPct)
		}
		effort := r.DefaultEffort
		if effort == "" {
			effort = "inherit"
		}
		prompt := "none"
		if r.SystemPrompt != "" {
			prompt = r.SystemPrompt
		}
		fallbacks := "none"
		if len(r.FallbackModels) > 0 {
			fallbacks = strings.Join(r.FallbackModels, ",")
		}
		row = []menuItem{
			{label: "Strategy", key: "s", value: r.Strategy, run: func() tea.Cmd { a.cycleRuleStrategy(idx); return nil }},
			{label: "Accounts", key: "e", value: accts, run: func() tea.Cmd { return a.editRuleAccounts(idx) }},
			{label: "Project", key: "p", value: project, run: func() tea.Cmd { return a.editRuleProject(idx) }},
			{label: "Fallback models", key: "b", value: fallbacks, run: func() tea.Cmd { return a.editRuleFallbacks(idx) }},
			{label: "Retry on 429", value: onOff(r.AllowCrossAccountRetryOn429), run: func() tea.Cmd { a.toggleRule429Retry(idx); return nil }},
			{label: "Quota limit", key: "t", value: quota, run: func() tea.Cmd { return a.editRuleQuotaThreshold(idx) }},
			{label: "Thinking", key: "o", value: effort, run: func() tea.Cmd { a.cycleRuleEffort(idx); return nil }},
			{label: "System prompt", key: "P", value: prompt, run: func() tea.Cmd { return a.editRulePrompt(idx) }},
			{label: "Cache", key: "c", value: onOff(r.Cache), run: func() tea.Cmd { a.toggleRuleCache(idx); return nil }},
			{label: "Delete", key: "x", run: func() tea.Cmd { a.confirmDeleteRule(idx); return nil }},
		}
		return row, screen
	}
}

// editRule opens a text box for one field of the rule at idx and saves the
// result with set.
func (a *App) editRule(idx int, title, hint, initial string, set func(r *config.RoutingRule, val string) (string, error)) tea.Cmd {
	return a.openEditModal(title, hint, initial, func(val string) error {
		cfg := a.srv.Config()
		if idx < 0 || idx >= len(cfg.Routing) {
			return nil
		}
		status, err := set(&cfg.Routing[idx], val)
		if err != nil {
			return err
		}
		_ = a.srv.ReloadConfig(cfg)
		a.setStatus(status, false)
		return nil
	})
}

func splitList(val string) []string {
	var list []string
	for part := range strings.SplitSeq(val, ",") {
		if p := strings.TrimSpace(part); p != "" {
			list = append(list, p)
		}
	}
	return list
}

func (a *App) addRule() tea.Cmd {
	return a.openEditModal("Add Routing Rule", "Model pattern (e.g. agy/*, deepseek/*, gemini-4-neon, or *)", "deepseek/*", func(val string) error {
		if val == "" {
			return fmt.Errorf("pattern is required")
		}
		cfg := a.srv.Config()
		cfg.Routing = append(cfg.Routing, config.RoutingRule{
			Pattern:                     val,
			Strategy:                    config.StrategyFailover,
			AllowCrossAccountRetryOn429: true,
		})
		_ = a.srv.ReloadConfig(cfg)
		a.setStatus("Added primary-first failover rule for "+val, false)
		return nil
	})
}

// cycleRuleStrategy moves the rule to the next strategy. Round-robin and
// least-busy stop at the ban-risk warning first.
func (a *App) cycleRuleStrategy(idx int) {
	cfg := a.srv.Config()
	rule := cfg.Routing[idx]
	cur := 0
	for i, st := range strategyOrder {
		if st == rule.Strategy {
			cur = i
			break
		}
	}
	next := strategyOrder[(cur+1)%len(strategyOrder)]
	if next == config.StrategyRoundRobin || next == config.StrategyLeastBusy {
		hasSub := a.ruleHasSubscriptionAccounts(rule)
		if !hasSub || !rule.SubscriptionWarningAcked {
			a.warnRuleIdx = idx
			a.warnStrategy = next
			a.warnHasSub = hasSub
			a.modal = modalSubStrategyWarn
			return
		}
	}
	cfg.Routing[idx].Strategy = next
	_ = a.srv.ReloadConfig(cfg)
	a.setStatus(fmt.Sprintf("Rule %s strategy -> %s", rule.Pattern, next), false)
}

func (a *App) editRuleAccounts(idx int) tea.Cmd {
	rule := a.srv.Config().Routing[idx]
	return a.editRule(idx, "Rule Accounts", "Comma-separated account IDs/names (blank = all matching)", strings.Join(rule.Accounts, ","), func(r *config.RoutingRule, val string) (string, error) {
		r.Accounts = splitList(val)
		return "Updated accounts for rule " + r.Pattern, nil
	})
}

func (a *App) editRuleProject(idx int) tea.Cmd {
	rule := a.srv.Config().Routing[idx]
	return a.editRule(idx, "Rule Project Scope", "Project identifier or glob (e.g. work, client-*, or blank for all projects)", rule.Project, func(r *config.RoutingRule, val string) (string, error) {
		r.Project = strings.TrimSpace(val)
		return "Updated project scope for rule " + r.Pattern, nil
	})
}

func (a *App) editRuleFallbacks(idx int) tea.Cmd {
	rule := a.srv.Config().Routing[idx]
	return a.editRule(idx, "Model Fallback Chain", "Comma-separated fallback models (e.g. codex/gpt-5,deepseek/deepseek-chat)", strings.Join(rule.FallbackModels, ","), func(r *config.RoutingRule, val string) (string, error) {
		r.FallbackModels = splitList(val)
		return "Updated fallback models for rule " + r.Pattern, nil
	})
}

func (a *App) toggleRule429Retry(idx int) {
	cfg := a.srv.Config()
	r := &cfg.Routing[idx]
	r.AllowCrossAccountRetryOn429 = !r.AllowCrossAccountRetryOn429
	_ = a.srv.ReloadConfig(cfg)
	a.setStatus(fmt.Sprintf("Rule %s cross-account 429 retry = %v", r.Pattern, r.AllowCrossAccountRetryOn429), false)
}

func (a *App) editRuleQuotaThreshold(idx int) tea.Cmd {
	rule := a.srv.Config().Routing[idx]
	return a.editRule(idx, "Quota Threshold %", "Avoid accounts above this used % (0 = off, e.g. 90)", strconv.Itoa(rule.QuotaThresholdPct), func(r *config.RoutingRule, val string) (string, error) {
		n, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil || n < 0 || n > 100 {
			return "", fmt.Errorf("enter a number between 0 and 100")
		}
		r.QuotaThresholdPct = n
		return fmt.Sprintf("Rule %s quota threshold -> %d%%", r.Pattern, n), nil
	})
}

// cycleRuleEffort steps the default thinking effort: inherit -> off -> low ->
// medium -> high -> xhigh -> max.
func (a *App) cycleRuleEffort(idx int) {
	effs := []string{"", "off", "low", "medium", "high", "xhigh", "max"}
	cfg := a.srv.Config()
	r := &cfg.Routing[idx]
	next := effs[1]
	for i, v := range effs {
		if v == r.DefaultEffort {
			next = effs[(i+1)%len(effs)]
			break
		}
	}
	r.DefaultEffort = next
	_ = a.srv.ReloadConfig(cfg)
	disp := next
	if disp == "" {
		disp = "inherit"
	}
	a.setStatus(fmt.Sprintf("Rule %s default thinking -> %s", r.Pattern, disp), false)
}

func (a *App) editRulePrompt(idx int) tea.Cmd {
	rule := a.srv.Config().Routing[idx]
	return a.editRule(idx, "Route System Prompt", "Prepended system prompt for matching requests (blank = none)", rule.SystemPrompt, func(r *config.RoutingRule, val string) (string, error) {
		r.SystemPrompt = strings.TrimSpace(val)
		return "Updated system prompt for rule " + r.Pattern, nil
	})
}

func (a *App) toggleRuleCache(idx int) {
	cfg := a.srv.Config()
	r := &cfg.Routing[idx]
	r.Cache = !r.Cache
	_ = a.srv.ReloadConfig(cfg)
	a.setStatus(fmt.Sprintf("Rule %s response cache = %v", r.Pattern, r.Cache), false)
}

func (a *App) confirmDeleteRule(idx int) {
	pat := a.srv.Config().Routing[idx].Pattern
	a.askConfirm("Confirm Rule Deletion", fmt.Sprintf("Delete routing rule %q?", pat), "delete", func() {
		cfg := a.srv.Config()
		if idx >= len(cfg.Routing) || cfg.Routing[idx].Pattern != pat {
			return
		}
		cfg.Routing = append(cfg.Routing[:idx], cfg.Routing[idx+1:]...)
		_ = a.srv.ReloadConfig(cfg)
		a.setStatus("Deleted routing rule "+pat, false)
	})
}

func (a *App) viewRouting(bodyHeight int) string {
	cfg := a.srv.Config()
	fullW := max(a.width-2, 40)
	innerW := fullW - 4

	var lines []string
	lines = append(lines, a.styles.Title.Render(fmt.Sprintf("Routing Rules (%d)", len(cfg.Routing))))
	lines = append(lines, a.styles.Muted.Render("Default: primary-first failover (safe for subscriptions). round-robin/least-busy are for API keys (subscriptions require opt-in)."))
	lines = append(lines, a.styles.Divider.Render(strings.Repeat("─", innerW)))

	if len(cfg.Routing) == 0 {
		lines = append(lines, "")
		lines = append(lines, a.styles.Muted.Render("  No custom rules yet. Add one for a pattern such as 'deepseek/*' or '*', then pick its strategy from the actions menu."))
		return a.styles.Card.Width(fullW).Height(bodyHeight - 2).Render(strings.Join(lines, "\n"))
	}

	lines = append(lines, a.styles.TableHeader.Render(fmt.Sprintf("  %-18s %-10s %-12s %-5s %-18s %s", "PATTERN", "PROJECT", "STRATEGY", "429", "ACCOUNTS", "FALLBACKS")))

	for i, r := range cfg.Routing {
		if a.filterText != "" && !strings.Contains(strings.ToLower(r.Pattern), strings.ToLower(a.filterText)) {
			continue
		}
		proj := r.Project
		if proj == "" {
			proj = "*"
		}
		accts := "(all)"
		if len(r.Accounts) > 0 {
			accts = strings.Join(r.Accounts, ",")
		}
		fbs := "—"
		if len(r.FallbackModels) > 0 {
			fbs = strings.Join(r.FallbackModels, " -> ")
		}
		retry429 := "off"
		if r.AllowCrossAccountRetryOn429 {
			retry429 = "on"
		}
		row := fmt.Sprintf("%-18s %-10s %-12s %-5s %-18s %s",
			truncate(r.Pattern, 18), truncate(proj, 10), r.Strategy, retry429, truncate(accts, 18), truncate(fbs, max(innerW-70, 10)))
		if i == a.routingCursor {
			lines = append(lines, a.styles.Selected.Width(innerW).Render("> "+row))
		} else {
			lines = append(lines, "  "+row)
		}
	}
	if a.routingCursor >= 0 && a.routingCursor < len(cfg.Routing) {
		sel := cfg.Routing[a.routingCursor]
		eff := sel.DefaultEffort
		if eff == "" {
			eff = "inherit"
		}
		sp := "—"
		if sel.SystemPrompt != "" {
			sp = truncate(sel.SystemPrompt, max(innerW-50, 16))
		}
		lines = append(lines, "")
		lines = append(lines, a.styles.Divider.Render(strings.Repeat("─", innerW)))
		lines = append(lines, a.styles.Muted.Render(fmt.Sprintf("Selected: quota_thresh=%d%% · thinking=%s · cache=%v · system_prompt=%s", sel.QuotaThresholdPct, eff, sel.Cache, sp)))
	}
	return a.styles.Card.Width(fullW).Height(bodyHeight - 2).Render(strings.Join(lines, "\n"))
}
