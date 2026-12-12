package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
)

// openFreeSources lists the free model sources with their state for the accounts
// apx has now.
func (a *App) openFreeSources() {
	a.refreshFreeSources()
	a.freeCursor = 0
	a.freeConfirm = false
	a.modal = modalFreeSources
}

func (a *App) refreshFreeSources() {
	a.freeRows = descriptors.FreeSources(a.srv.Registry(), a.srv.Config().Accounts)
	if a.freeCursor >= len(a.freeRows) {
		a.freeCursor = max(len(a.freeRows)-1, 0)
	}
}

func (a *App) updateFreeSourcesModal(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	a.refreshFreeSources()
	switch msg.String() {
	case "up", "k":
		a.freeCursor = max(a.freeCursor-1, 0)
		a.freeConfirm = false
	case "down", "j":
		a.freeCursor = min(a.freeCursor+1, len(a.freeRows)-1)
		a.freeConfirm = false
	case "enter":
		if len(a.freeRows) == 0 {
			return a, nil
		}
		return a.chooseFreeSource(a.freeRows[a.freeCursor])
	case "esc", "q":
		a.modal = modalNone
	}
	return a, nil
}

// chooseFreeSource opens the add-account flow for a source with a key or sign-in
// step. An agent that is not installed previews its install and waits for a
// second enter before anything runs.
func (a *App) chooseFreeSource(row descriptors.FreeSourceStatus) (tea.Model, tea.Cmd) {
	switch {
	case row.State == descriptors.FreeStateNeedsInstall && row.Install != nil:
		if !a.freeConfirm {
			a.freeConfirm = true
			return a, nil
		}
		a.freeConfirm = false
		return a, a.startInstall([]descriptors.ACPDescriptor{*row.Install}, modalFreeSources)
	case row.State == descriptors.FreeStateByHand:
		a.setStatus(row.Source.Name+" has no automatic installer; install it yourself, then reopen this list.", true)
		return a, nil
	case row.Preset != nil:
		a.openAddAccount()
		a.addKind = config.KindAPIKey
		a.addBackend = row.Preset.ID
		a.initAddInputs()
		a.addStep = 2
		return a, textinput.Blink
	default:
		a.openAddAccount()
		a.addKind = config.KindACP
		a.addBackend = row.Source.Ref
		a.initAddInputs()
		a.addStep = 2
		return a, textinput.Blink
	}
}

// installPreview says what the install will do, before it runs.
func installPreview(d descriptors.ACPDescriptor) string {
	if d.ManagedCodex() {
		return "Installs the Codex adapter for apx only with npm."
	}
	if cmd, err := d.ResolveInstallCommand(); err == nil && len(cmd) > 0 {
		return "runs: " + strings.Join(cmd, " ")
	}
	if d.BinaryArchive != "" {
		return "downloads: " + d.BinaryArchive
	}
	return "installs " + d.Name
}

func (a *App) viewFreeSourcesModal() string {
	cardW := clamp(a.width-8, 64, 96)
	innerW := cardW - 6
	lines := []string{
		a.styles.Title.Render("◆ Free model sources"),
		a.styles.Muted.Render("Checked " + descriptors.FreeSourcesCheckedOn + " on each provider's own page. Free tiers change."),
		a.styles.Divider.Render(strings.Repeat("─", innerW)),
	}
	for i, r := range a.freeRows {
		row := truncate(fmt.Sprintf("%-32s %-14s %s", truncate(r.Source.Name, 32), r.State, r.Source.Catch), innerW-2)
		if i == a.freeCursor {
			lines = append(lines, a.styles.Selected.Width(innerW).Render("> "+row))
		} else {
			lines = append(lines, "  "+row)
		}
		for _, m := range r.Models {
			note := m.State
			if m.Note != "" {
				note += ": " + m.Note
			}
			lines = append(lines, a.styles.Muted.Render(truncate("    "+m.ID+"  "+note, innerW)))
		}
	}
	if a.freeConfirm && a.freeCursor < len(a.freeRows) {
		if d := a.freeRows[a.freeCursor].Install; d != nil {
			lines = append(lines, "", a.styles.StateWarn.Render(truncate("Install "+d.Name+": "+installPreview(*d)+". Enter again to install.", innerW)))
		}
	}
	return a.styles.Modal.Width(cardW).Render(strings.Join(lines, "\n"))
}
