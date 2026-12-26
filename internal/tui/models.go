package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/router"
)

func (a *App) filteredModels() []router.ModelEntry {
	return a.filterModelList(a.srv.Router().ListModels(a.showHidden))
}

func (a *App) filterModelList(all []router.ModelEntry) []router.ModelEntry {
	if a.filterText == "" {
		return all
	}
	q := strings.ToLower(a.filterText)
	var out []router.ModelEntry
	for _, m := range all {
		if strings.Contains(strings.ToLower(m.ID), q) ||
			strings.Contains(strings.ToLower(router.Label(m)), q) ||
			strings.Contains(strings.ToLower(m.Alias), q) ||
			strings.Contains(strings.ToLower(m.Backend), q) {
			out = append(out, m)
		}
	}
	return out
}

func (a *App) cycleModelNamingMode() {
	cfg := a.srv.Config()
	switch cfg.Catalog.EffectiveMode() {
	case config.CatalogModeProvider:
		// Provider -> Provider + Account
		cfg.Catalog.Mode = config.CatalogModeProviderAccount
		cfg.Catalog.HideBackendQualified = false
		cfg.Catalog.ExposeDirectModels = true
		_ = a.srv.ReloadConfig(cfg)
		a.setStatus("Model listing: Provider + Account (provider/model and provider/account/model; no bare duplicates)", false)
	case config.CatalogModeProviderAccount:
		// Provider + Account -> Per-Account only
		cfg.Catalog.Mode = config.CatalogModeAccount
		cfg.Catalog.HideBackendQualified = false
		cfg.Catalog.ExposeDirectModels = true
		_ = a.srv.ReloadConfig(cfg)
		a.setStatus("Model listing: Per-Account only (provider/account/model for each provider & account)", false)
	default:
		// Per-Account / Bare -> Provider only
		cfg.Catalog.Mode = config.CatalogModeProvider
		cfg.Catalog.HideBackendQualified = false
		cfg.Catalog.ExposeDirectModels = false
		_ = a.srv.ReloadConfig(cfg)
		a.setStatus("Model listing: Provider (provider/model — separate per provider, no bare duplicates)", false)
	}
}

func modelNamingLabel(cfg *config.Config) string {
	switch cfg.Catalog.EffectiveMode() {
	case config.CatalogModeProviderAccount:
		return "List: Provider + Account"
	case config.CatalogModeAccount:
		return "List: Per-Account"
	case config.CatalogModeBare:
		return "List: Bare (legacy)"
	default:
		return "List: Provider"
	}
}

func (a *App) upsertModelOverride(id string, mutate func(*config.ModelOverride)) {
	cfg := a.srv.Config()
	for i := range cfg.Models {
		if cfg.Models[i].ID == id {
			mutate(&cfg.Models[i])
			_ = a.srv.ReloadConfig(cfg)
			return
		}
	}
	ov := config.ModelOverride{ID: id}
	mutate(&ov)
	cfg.Models = append(cfg.Models, ov)
	_ = a.srv.ReloadConfig(cfg)
}

func (a *App) updateModels(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	models := a.filteredModels()
	if a.modelCursor >= len(models) && len(models) > 0 {
		a.modelCursor = len(models) - 1
	}

	switch msg.String() {
	case "up", "k":
		if a.modelCursor > 0 {
			a.modelCursor--
		}
	case "down", "j":
		if a.modelCursor < len(models)-1 {
			a.modelCursor++
		}
	case "H":
		a.toggleShowHidden()
		return a, nil
	case "v", "D", "Q":
		a.cycleModelNamingMode()
		return a, nil
	case "t":
		a.toggleEffortVariants()
		return a, nil
	case "X":
		a.confirmDisableAllModels()
		return a, nil
	case "E":
		a.enableAllModels()
		return a, nil
	case "f", "F":
		return a, a.fetchAllModels()
	}

	if len(models) == 0 {
		if msg.String() == "enter" {
			a.openMenu("Models", a.modelMenu(""))
		}
		return a, nil
	}
	sel := models[a.modelCursor]

	switch msg.String() {
	case "enter":
		a.openMenu(sel.ID, a.modelMenu(sel.ID))
	case " ", "h":
		a.toggleModel(sel)
	case "r":
		return a, a.editModelName(sel)
	case "a":
		return a, a.editModelAlias(sel)
	}
	return a, nil
}

// modelMenu lists the actions for one model, then the ones for the list.
func (a *App) modelMenu(id string) menuBuilder {
	return func() (row, screen []menuItem) {
		cfg := a.srv.Config()
		showOff := "Show disabled"
		if a.showHidden {
			showOff = "Hide disabled"
		}
		thinking := "grouped"
		if cfg.Catalog.ShowEffortVariants {
			thinking = "expanded"
		}
		screen = []menuItem{
			{label: "Enable all", key: "E", run: func() tea.Cmd { a.enableAllModels(); return nil }},
			{label: "Disable all", key: "X", run: func() tea.Cmd { a.confirmDisableAllModels(); return nil }},
			{label: showOff, key: "H", run: func() tea.Cmd { a.toggleShowHidden(); return nil }},
			{label: "Names", key: "v", value: strings.TrimPrefix(modelNamingLabel(cfg), "List: "), run: func() tea.Cmd { a.cycleModelNamingMode(); return nil }},
			{label: "Thinking levels", key: "t", value: thinking, run: func() tea.Cmd { a.toggleEffortVariants(); return nil }},
			{label: "Fetch models", key: "f", run: a.fetchAllModels},
			{label: "Disable duplicates", run: func() tea.Cmd { a.confirmDisableDuplicateModels(); return nil }},
			{label: "Import local servers", run: a.importLocalServersCmd},
		}
		for _, m := range a.srv.Router().ListModels(true) {
			if m.ID != id {
				continue
			}
			toggle := "Disable"
			if m.Hidden {
				toggle = "Enable"
			}
			alias := m.Alias
			if alias == "" {
				alias = "none"
			}
			row = []menuItem{
				{label: toggle, key: "space", run: func() tea.Cmd { a.toggleModel(m); return nil }},
				{label: "Rename", key: "r", value: router.Label(m), run: func() tea.Cmd { return a.editModelName(m) }},
				{label: "Alias", key: "a", value: alias, run: func() tea.Cmd { return a.editModelAlias(m) }},
			}
			break
		}
		return row, screen
	}
}

func (a *App) toggleShowHidden() {
	a.showHidden = !a.showHidden
	if a.showHidden {
		a.setStatus("Showing disabled models", false)
	} else {
		a.setStatus("Hiding disabled models", false)
	}
}

// toggleEffortVariants switches between one entry per model with effort levels
// and separate -low/-high entries.
func (a *App) toggleEffortVariants() {
	cfg := a.srv.Config()
	cfg.Catalog.ShowEffortVariants = !cfg.Catalog.ShowEffortVariants
	_ = a.srv.ReloadConfig(cfg)
	if cfg.Catalog.ShowEffortVariants {
		a.setStatus("Thinking variants: expanded (showing separate -low/-high entries)", false)
	} else {
		a.setStatus("Thinking variants: grouped into effort levels (low/medium/high/xhigh)", false)
	}
}

// confirmDisableAllModels asks before disabling every enabled model in the
// filtered list.
func (a *App) confirmDisableAllModels() {
	n := 0
	for _, m := range a.filteredModels() {
		if !m.Hidden {
			n++
		}
	}
	if n == 0 {
		a.setStatus("No enabled models to disable", false)
		return
	}
	a.askConfirm("Disable Models", fmt.Sprintf("Disable %d model(s)? Clients stop seeing them.", n), "disable", a.disableAllModels)
}

func (a *App) disableAllModels() {
	cfg := a.srv.Config()
	ovMap := make(map[string]int, len(cfg.Models))
	for i, ov := range cfg.Models {
		ovMap[ov.ID] = i
	}
	count := 0
	for _, m := range a.filteredModels() {
		if m.Hidden {
			continue
		}
		if idx, ok := ovMap[m.ID]; ok {
			cfg.Models[idx].Hidden = true
		} else {
			cfg.Models = append(cfg.Models, config.ModelOverride{ID: m.ID, Hidden: true})
			ovMap[m.ID] = len(cfg.Models) - 1
		}
		count++
	}
	_ = a.srv.ReloadConfig(cfg)
	a.setStatus(fmt.Sprintf("Disabled %d model(s)", count), false)
}

// enableAllModels enables every model the filter matches, hidden ones included.
func (a *App) enableAllModels() {
	matching := a.filterModelList(a.srv.Router().ListModels(true))
	if len(matching) == 0 {
		return
	}
	matchIDs := make(map[string]bool, len(matching))
	for _, m := range matching {
		matchIDs[m.ID] = true
	}
	cfg := a.srv.Config()
	enabled := 0
	for i := range cfg.Models {
		if matchIDs[cfg.Models[i].ID] && cfg.Models[i].Hidden {
			cfg.Models[i].Hidden = false
			enabled++
		}
	}
	_ = a.srv.ReloadConfig(cfg)
	if enabled > 0 {
		a.setStatus(fmt.Sprintf("Enabled %d model(s)", enabled), false)
	} else {
		a.setStatus(fmt.Sprintf("All %d matching model(s) already enabled", len(matching)), false)
	}
}

func (a *App) fetchAllModels() tea.Cmd {
	a.setStatus("Fetching all models across enabled accounts...", false)
	return a.fetchAllAccountsModelsCmd()
}

func (a *App) toggleModel(sel router.ModelEntry) {
	a.upsertModelOverride(sel.ID, func(ov *config.ModelOverride) {
		ov.Hidden = !sel.Hidden
	})
	if sel.Hidden {
		a.setStatus("Enabled "+sel.ID, false)
	} else {
		a.setStatus("Disabled (hidden) "+sel.ID, false)
	}
}

func (a *App) editModelName(sel router.ModelEntry) tea.Cmd {
	current := router.Label(sel)
	return a.openEditModal("Rename Model", "Name clients show for "+sel.ID+" (blank for the automatic name)", current, func(val string) error {
		val = strings.TrimSpace(val)
		if val == current && !sel.CustomName {
			return nil // unchanged: keep following the automatic name
		}
		a.upsertModelOverride(sel.ID, func(ov *config.ModelOverride) {
			ov.DisplayName = val
		})
		a.setStatus("Updated name for "+sel.ID, false)
		return nil
	})
}

func (a *App) editModelAlias(sel router.ModelEntry) tea.Cmd {
	return a.openEditModal("Set Model Alias", "Short alias for "+sel.ID+" (e.g. fast, pro; blank to clear)", sel.Alias, func(val string) error {
		a.upsertModelOverride(sel.ID, func(ov *config.ModelOverride) {
			ov.Alias = val
		})
		a.setStatus("Updated alias for "+sel.ID, false)
		return nil
	})
}

func (a *App) viewModels(bodyHeight int) string {
	models := a.filteredModels()
	allFiltered := a.filterModelList(a.srv.Router().ListModels(true))
	enabledFiltered := a.filterModelList(a.srv.Router().ListModels(false))
	chatTotal, chatEnabled, imgTotal, imgEnabled := 0, 0, 0, 0
	embTotal, embEnabled := 0, 0
	for _, m := range allFiltered {
		switch {
		case m.IsImage():
			imgTotal++
		case m.IsEmbedding():
			embTotal++
		default:
			chatTotal++
		}
	}
	for _, m := range enabledFiltered {
		switch {
		case m.IsImage():
			imgEnabled++
		case m.IsEmbedding():
			embEnabled++
		default:
			chatEnabled++
		}
	}
	allTotal := len(allFiltered)
	fullW := max(a.width-2, 40)
	innerW := fullW - 4

	cfg := a.srv.Config()
	thinkLabel := "Thinking: grouped"
	if cfg.Catalog.ShowEffortVariants {
		thinkLabel = "Thinking: expanded"
	}
	titleText := fmt.Sprintf("Models (%d enabled / %d total", chatEnabled, chatTotal)
	var extra []string
	if imgTotal > 0 {
		extra = append(extra, fmt.Sprintf("%d image", imgEnabled))
	}
	if embTotal > 0 {
		extra = append(extra, fmt.Sprintf("%d embedding", embEnabled))
	}
	if len(extra) > 0 {
		titleText += ", " + strings.Join(extra, ", ")
	}
	titleText += ")"
	header := a.styles.Title.Render(titleText) +
		"   " + a.styles.Highlight.Render("["+modelNamingLabel(cfg)+" · "+thinkLabel+"]")
	if a.showHidden {
		header += "   " + a.styles.Muted.Render("(showing disabled)")
	}

	var lines []string
	lines = append(lines, header)
	lines = append(lines, a.styles.Divider.Render(strings.Repeat("─", innerW)))

	if len(models) == 0 {
		lines = append(lines, "")
		if allTotal > 0 {
			lines = append(lines, a.styles.Muted.Render(fmt.Sprintf("  All %d models are disabled. Enable all or show disabled models from the actions menu.", allTotal)))
		} else {
			lines = append(lines, a.styles.Muted.Render("  No models yet. Add an account on the Accounts screen, or fetch models from the actions menu."))
		}
		return a.styles.Card.Width(fullW).Height(bodyHeight - 2).Render(strings.Join(lines, "\n"))
	}

	lines = append(lines, "  "+a.styles.JoinRow(2,
		a.styles.TableHeader.Render(fmt.Sprintf("%-10s", "STATUS")),
		a.styles.TableHeader.Render(fmt.Sprintf("%-34s", "MODEL")),
		a.styles.TableHeader.Render(fmt.Sprintf("%-30s", "NAME")),
		a.styles.TableHeader.Render(fmt.Sprintf("%-11s", "ROUTING")),
		a.styles.TableHeader.Render("NOTES"),
	))

	maxRows := max(bodyHeight-6, 4)
	start := 0
	if a.modelCursor >= maxRows {
		start = a.modelCursor - maxRows + 1
	}

	notesW := max(innerW-95, 10)
	for i := start; i < len(models) && i < start+maxRows; i++ {
		m := models[i]
		status := a.styles.StateReady.Render("● enabled")
		plainSt := "● enabled"
		if m.Hidden {
			status = a.styles.Muted.Render("○ disabled")
			plainSt = "○ disabled"
		}
		routing := fmt.Sprintf("shared (%d)", len(m.AccountIDs))
		if m.Prefixed {
			routing = "prefixed"
		} else if m.AccountID != "" {
			routing = "1 account"
		}
		dispName := router.Label(m)
		var flags []string
		if m.IsImage() {
			flags = append(flags, "image model")
		}
		if m.IsEmbedding() {
			flags = append(flags, "embedding model")
		}
		if m.CustomName {
			flags = append(flags, "renamed")
		}
		if len(m.Efforts) > 0 {
			flags = append(flags, "thinking:"+strings.Join(m.Efforts, "/"))
		}
		if m.Alias != "" {
			flags = append(flags, "alias:"+m.Alias)
		}
		if m.AccountName != "" {
			flags = append(flags, "acct:"+m.AccountName)
		}
		notes := truncate(strings.Join(flags, " "), notesW)
		if i == a.modelCursor {
			row := fmt.Sprintf("> %-10s  %-34s  %-30s  %-11s  %s",
				plainSt,
				truncate(m.ID, 34),
				truncate(dispName, 30),
				routing,
				notes,
			)
			lines = append(lines, a.styles.Selected.Width(innerW).MaxWidth(innerW).Render(truncate(row, innerW)))
		} else {
			row := a.styles.JoinRow(2,
				a.styles.PadCell(status, 10),
				a.styles.PadCell(a.surfaceText(truncate(m.ID, 34)), 34),
				a.styles.PadCell(a.styles.Highlight.Render(truncate(dispName, 30)), 30),
				a.styles.PadCell(a.surfaceText(routing), 11),
				a.styles.Muted.Render(notes),
			)
			lines = append(lines, "  "+row)
		}
	}
	return a.styles.Card.Width(fullW).Height(bodyHeight - 2).Render(strings.Join(lines, "\n"))
}
