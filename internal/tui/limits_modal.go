package tui

import (
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/limits"
)

type limitsEditorState struct {
	accountID string // "" edits the default for every account
	title     string
	every     string
	apxOnly   string // "", "on", or "off"
	focus     int    // 0 = period, 1..len(inputs) = numeric fields, len(inputs)+1 = count mode
	inputs    []textinput.Model
	used      []string
}

var limitPeriods = []string{"1d", "2d", "3d", "4d", "5d", "6d", "7d", "14d", "30d", "pace"}

// openLimitsModal edits the usage limits of one account, or the default ones
// when acct is nil.
func (a *App) openLimitsModal(acct *config.AccountConfig) tea.Cmd {
	cfg := a.srv.Config()
	ed := &limitsEditorState{title: "all accounts"}
	own := cfg.Limits
	if acct != nil {
		ed.accountID, ed.title = acct.ID, acct.Backend+"/"+acct.Name
		own = config.LimitsConfig{}
		if acct.Limits != nil {
			own = *acct.Limits
		}
		list, err := a.srv.UsageLimits()
		if err != nil {
			a.setStatus(err.Error(), true)
		}
		ed.used = limits.Describe(cfg, *acct, list)
	}
	ed.every = own.Every
	ed.apxOnly = limits.Value(own, "apx-only")
	for _, field := range limits.Fields[1:] {
		in := textinput.New()
		in.Prompt = ""
		in.CharLimit = 12
		in.Placeholder = "no limit"
		a.styles.StyleTextInput(&in)
		if acct != nil {
			in.Placeholder = "default"
			if v := limits.Value(cfg.Limits, field); v != "" {
				in.Placeholder = "default (" + v + ")"
			}
		}
		in.SetValue(limits.Value(own, field))
		ed.inputs = append(ed.inputs, in)
	}
	a.limitsEditor = ed
	a.modal = modalLimits
	return textinput.Blink
}

// periods lists the choices of the period field; "" is unset.
func (ed *limitsEditorState) periods() []string {
	out := append([]string{""}, limitPeriods...)
	if !slices.Contains(out, ed.every) {
		out = append(out, ed.every)
	}
	return out
}

func (a *App) updateLimitsModal(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	ed := a.limitsEditor
	apxFocus := len(ed.inputs) + 1
	move := func(delta int) {
		if ed.focus >= 1 && ed.focus <= len(ed.inputs) {
			ed.inputs[ed.focus-1].Blur()
		}
		total := len(ed.inputs) + 2
		ed.focus = (ed.focus + delta + total) % total
		if ed.focus >= 1 && ed.focus <= len(ed.inputs) {
			ed.inputs[ed.focus-1].Focus()
		}
	}
	choose := func(delta int) {
		choices := ed.periods()
		i := slices.Index(choices, ed.every)
		ed.every = choices[(i+delta+len(choices))%len(choices)]
	}
	chooseAPXOnly := func(delta int) {
		choices := []string{"", "on"}
		if ed.accountID != "" {
			choices = []string{"", "on", "off"}
		}
		i := slices.Index(choices, ed.apxOnly)
		if i < 0 {
			i = 0
		}
		ed.apxOnly = choices[(i+delta+len(choices))%len(choices)]
	}
	switch msg.String() {
	case "esc":
		a.modal, a.limitsEditor = modalNone, nil
		return a, nil
	case "tab":
		move(1)
		return a, nil
	case "shift+tab":
		move(-1)
		return a, nil
	case "down", "up":
		if ed.focus == 0 {
			if msg.String() == "down" {
				choose(1)
			} else {
				choose(-1)
			}
			return a, nil
		}
		if msg.String() == "down" {
			move(1)
		} else {
			move(-1)
		}
		return a, nil
	case "ctrl+a":
		if ed.accountID == "" {
			return a, nil
		}
		n, err := a.srv.AllowMore(ed.accountID)
		switch {
		case err != nil:
			a.setStatus(err.Error(), true)
		case n == 0:
			a.setStatus("No limit is reached", false)
		default:
			cfg := a.srv.Config()
			if acct := cfg.FindAccount(ed.accountID); acct != nil {
				list, _ := a.srv.UsageLimits()
				ed.used = limits.Describe(cfg, *acct, list)
			}
			a.setStatus("Allowed more for this period", false)
		}
		return a, nil
	case "enter":
		a.saveLimits()
		return a, nil
	}
	if ed.focus == 0 {
		switch msg.String() {
		case "right", " ":
			choose(1)
		case "left":
			choose(-1)
		}
		return a, nil
	}
	if ed.focus == apxFocus {
		switch msg.String() {
		case "right", " ":
			chooseAPXOnly(1)
		case "left":
			chooseAPXOnly(-1)
		}
		return a, nil
	}
	var cmd tea.Cmd
	ed.inputs[ed.focus-1], cmd = ed.inputs[ed.focus-1].Update(msg)
	return a, cmd
}

func (a *App) saveLimits() {
	ed := a.limitsEditor
	forAccount := ed.accountID != ""
	next := config.LimitsConfig{Every: ed.every}
	for i, field := range limits.Fields[1:] {
		if err := limits.SetValue(&next, field, ed.inputs[i].Value(), forAccount); err != nil {
			a.setStatus(err.Error(), true)
			return
		}
	}
	if err := limits.SetValue(&next, "apx-only", ed.apxOnly, forAccount); err != nil {
		a.setStatus(err.Error(), true)
		return
	}
	cfg := a.srv.Config()
	if !forAccount {
		cfg.Limits = next
	} else if acct := cfg.FindAccount(ed.accountID); acct != nil {
		acct.Limits = nil
		if next != (config.LimitsConfig{}) {
			acct.Limits = &next
		}
	}
	if err := a.srv.ReloadConfig(cfg); err != nil {
		a.setStatus("Couldn't save: "+err.Error(), true)
		return
	}
	a.modal, a.limitsEditor = modalNone, nil
	a.setStatus("Saved custom usage limits of "+ed.title, false)
}

// limitsSummary is the Settings row for the default limits.
func limitsSummary(c config.LimitsConfig) string {
	var parts []string
	for _, field := range limits.Fields[1:] {
		if v := limits.Value(c, field); v != "" && v != "off" {
			if field != "balance" {
				v += "%"
			}
			parts = append(parts, field+" "+v)
		}
	}
	suffix := ""
	if c.APXOnly != nil && *c.APXOnly {
		suffix = ", apx only"
	}
	if c.Every == "pace" {
		if len(parts) == 0 {
			return "pace" + suffix
		}
		return strings.Join(parts, ", ") + ", pace" + suffix
	}
	if len(parts) == 0 {
		return "off"
	}
	every := c.Every
	if every == "" {
		every = "1d"
	}
	return strings.Join(parts, ", ") + " per " + every + suffix
}

func (a *App) viewLimitsModal() string {
	ed := a.limitsEditor
	cardW := clamp(a.width-8, 60, 92)
	innerW := cardW - 6
	lines := []string{
		a.styles.Title.Render("◆ Custom usage limits: " + ed.title),
		a.styles.Muted.Render("How much of a long limit may be used per period. pace shares what's left until the reset."),
		a.styles.Divider.Render(strings.Repeat("─", innerW)),
	}
	def := a.srv.Config().Limits.Every
	label := func(every string) string {
		if every != "" {
			return every
		}
		shown := def
		if shown == "" {
			shown = "1d"
		}
		if ed.accountID == "" && def == "" {
			return "default (1d)"
		}
		if ed.accountID != "" {
			return "default (" + shown + ")"
		}
		return shown
	}
	if ed.focus == 0 {
		choices := ed.periods()
		lines = append(lines, a.styles.Muted.Render("Period"))
		rows := clamp(a.height-16, 4, len(choices))
		cur := slices.Index(choices, ed.every)
		first := clamp(cur-rows/2, 0, max(len(choices)-rows, 0))
		for i := first; i < min(first+rows, len(choices)); i++ {
			row := "  " + label(choices[i])
			if i == cur {
				row = "> " + label(choices[i])
			}
			lines = append(lines, truncate(row, innerW))
		}
	}
	defAPXOnly := a.srv.Config().Limits.APXOnly != nil && *a.srv.Config().Limits.APXOnly
	apxLabel := func(v string) string {
		switch v {
		case "on":
			return "apx only"
		case "off":
			return "all usage"
		default:
			if ed.accountID == "" {
				return "all usage"
			}
			if defAPXOnly {
				return "default (apx only)"
			}
			return "default (all usage)"
		}
	}
	type field struct{ label, value string }
	rows := []field{
		{"Weekly %", ed.inputs[0].View()},
		{"Monthly %", ed.inputs[1].View()},
		{"Balance amount", ed.inputs[2].View()},
		{"Count", apxLabel(ed.apxOnly)},
	}
	if ed.focus != 0 {
		rows = append([]field{{"Period", label(ed.every)}}, rows...)
	}
	for i, r := range rows {
		mark := "  "
		if ed.focus != 0 && i == ed.focus {
			mark = "> "
		}
		lines = append(lines, mark+a.styles.PadCell(r.label, 18)+r.value)
	}
	if len(ed.used) > 0 {
		lines = append(lines, a.styles.Divider.Render(strings.Repeat("─", innerW)))
		for _, u := range ed.used[:min(len(ed.used), max(a.height-16, 2))] {
			lines = append(lines, a.styles.Muted.Render(truncate(u, innerW)))
		}
	}
	return a.styles.Modal.Width(cardW).Render(strings.Join(lines, "\n"))
}
