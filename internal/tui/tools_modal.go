package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/sharing"
)

// openToolsModal shows the MCP servers, plugins and skills with their states.
// agent limits servers and plugins to one agent's; title names whose list it is.
func (a *App) openToolsModal(agent, title string) {
	choices, items, err := a.srv.SharedTools("")
	if err != nil {
		a.setStatus(err.Error(), true)
	}
	if agent != "" {
		items = slices.DeleteFunc(items, func(i sharing.Item) bool {
			return (i.Kind == sharing.KindMCP || i.Kind == sharing.KindPlugin) && !slices.Contains(i.Agents, agent)
		})
	}
	if len(items) == 0 {
		a.setStatus("No MCP servers, plugins or skills found", false)
		return
	}
	a.toolChoices, a.toolItems, a.toolTitle, a.toolCursor = choices, items, title, 0
	a.toolOn = make([]bool, len(items))
	for i, item := range items {
		a.toolOn[i] = item.State == sharing.On
	}
	ti := textinput.New()
	ti.Placeholder = "filter by name, kind, or agent..."
	ti.CharLimit = 80
	a.styles.StyleTextInput(&ti)
	a.toolSearch = ti
	a.toolSearching = false
	a.modal = modalTools
}

// openAllToolsModal shows every shared MCP server, plugin and skill across all accounts.
func (a *App) openAllToolsModal() {
	a.openToolsModal("", "all accounts")
}

// openAccountTools shows what one account gets.
func (a *App) openAccountTools(acct config.AccountConfig) {
	switch {
	case acct.Kind != config.KindACP && acct.Kind != config.KindCLI:
		a.setStatus("API-key accounts get no MCP servers, plugins or skills", false)
	case acct.UseHostProfile:
		a.setStatus(acct.Name+" uses your own agent setup; apx adds nothing", false)
	default:
		a.openToolsModal(acct.Backend, acct.Backend+"/"+acct.Name)
	}
}

// reviewNewTools opens the list when a server or plugin waits for an answer and
// nothing else is open.
func (a *App) reviewNewTools() {
	if a.modal != modalNone {
		return
	}
	if _, items, _ := a.srv.SharedTools(""); sharing.Pending(items) > 0 {
		a.openToolsModal("", sharing.PendingText(sharing.Pending(items)))
	}
}

func (a *App) filteredToolIndices() []int {
	q := strings.ToLower(strings.TrimSpace(a.toolSearch.Value()))
	out := make([]int, 0, len(a.toolItems))
	for i, item := range a.toolItems {
		if q == "" {
			out = append(out, i)
			continue
		}
		hay := strings.ToLower(item.Kind + " " + item.Name + " " + strings.Join(item.Agents, " ") + " " + item.Detail + " " + item.State)
		if strings.Contains(hay, q) {
			out = append(out, i)
		}
	}
	return out
}

func (a *App) updateToolsModal(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if a.toolSearching {
		switch msg.String() {
		case "esc", "enter":
			a.toolSearching = false
			a.toolSearch.Blur()
			filtered := a.filteredToolIndices()
			if len(filtered) == 0 {
				a.toolCursor = 0
			} else if a.toolCursor >= len(filtered) {
				a.toolCursor = len(filtered) - 1
			}
			return a, nil
		default:
			var cmd tea.Cmd
			a.toolSearch, cmd = a.toolSearch.Update(msg)
			a.toolCursor = 0
			return a, cmd
		}
	}

	filtered := a.filteredToolIndices()
	if len(filtered) == 0 {
		a.toolCursor = 0
	} else if a.toolCursor >= len(filtered) {
		a.toolCursor = len(filtered) - 1
	}

	switch msg.String() {
	case "/":
		a.toolSearching = true
		a.toolSearch.Focus()
		return a, textinput.Blink
	case "up", "k":
		a.toolCursor = max(a.toolCursor-1, 0)
	case "down", "j":
		if len(filtered) > 0 {
			a.toolCursor = min(a.toolCursor+1, len(filtered)-1)
		}
	case "pgup":
		a.toolCursor = max(a.toolCursor-6, 0)
	case "pgdown":
		if len(filtered) > 0 {
			a.toolCursor = min(a.toolCursor+6, len(filtered)-1)
		}
	case " ":
		if len(filtered) == 0 {
			return a, nil
		}
		idx := filtered[a.toolCursor]
		if a.toolItems[idx].Project {
			a.setStatus("Project skills are always on", false)
		} else {
			a.toolOn[idx] = !a.toolOn[idx]
		}
	case "enter":
		for i, item := range a.toolItems {
			if !item.Project {
				a.toolChoices.Set(item, a.toolOn[i])
			}
		}
		if err := sharing.Save(a.srv.DataDir(), a.toolChoices); err != nil {
			a.setStatus("Couldn't save: "+err.Error(), true)
			return a, nil
		}
		a.modal = modalNone
		a.setStatus("Saved for all accounts. Applies to new sessions.", false)
	case "esc":
		if strings.TrimSpace(a.toolSearch.Value()) != "" {
			a.toolSearch.SetValue("")
			a.toolCursor = 0
			return a, nil
		}
		a.modal = modalNone
	case "q":
		a.modal = modalNone
	}
	return a, nil
}

func toolRowMeta(item sharing.Item) (kind, note string) {
	kind, note = "MCP", strings.Join(item.Agents, ",")+"  "+item.Detail
	switch item.Kind {
	case sharing.KindPlugin:
		kind = "plugin"
	case sharing.KindSkill:
		kind, note = "skill", ""
	}
	if item.Project {
		note = "this project"
	}
	if item.State == sharing.New {
		note = "new  " + note
	}
	return kind, note
}

func (a *App) viewToolsModal() string {
	cardW := clamp(a.width-4, 60, 156)
	innerW := cardW - 6
	lines := []string{
		a.styles.Title.Render("◆ Shared tools: " + a.toolTitle),
		a.styles.Muted.Render("One choice covers all accounts. New MCP servers and plugins stay off."),
		a.styles.Divider.Render(strings.Repeat("─", innerW)),
	}

	filtered := a.filteredToolIndices()
	hasSearch := a.toolSearching || strings.TrimSpace(a.toolSearch.Value()) != ""
	if hasSearch {
		if a.toolSearching {
			lines = append(lines, "  / "+a.toolSearch.View())
		} else {
			lines = append(lines, a.styles.Muted.Render(fmt.Sprintf("  Filter: %s (%d/%d)", strings.TrimSpace(a.toolSearch.Value()), len(filtered), len(a.toolItems))))
		}
	}

	// Size the name column from the longest item name so long plugin names stay
	// readable on wide terminals while leaving room for kind, status, and notes.
	maxName, maxNote := 24, 0
	for _, item := range a.toolItems {
		if n := len([]rune(item.Name)); n > maxName {
			maxName = n
		}
		_, note := toolRowMeta(item)
		if n := len([]rune(note)); n > maxNote {
			maxNote = n
		}
	}
	// Fixed row overhead: "> " (2) + "[x] " (4) + "%-6s " (7) + " " (1) = 14.
	avail := max(innerW-14, 24)
	nameW := maxName
	if nameW+maxNote > avail {
		reserveNote := min(maxNote, 28)
		nameW = clamp(avail-reserveNote, 24, maxName)
	}

	rows := clamp(a.height-12, 4, 30)
	if hasSearch {
		rows = max(rows-1, 3)
	}
	if len(filtered) == 0 {
		lines = append(lines, a.styles.Muted.Render("  No matching tools"))
		return a.styles.Modal.Width(cardW).Render(strings.Join(lines, "\n"))
	}

	cursor := clamp(a.toolCursor, 0, len(filtered)-1)
	first := clamp(cursor-rows/2, 0, max(len(filtered)-rows, 0))
	for pos := first; pos < min(first+rows, len(filtered)); pos++ {
		i := filtered[pos]
		item := a.toolItems[i]
		box := "[ ]"
		if a.toolOn[i] {
			box = "[x]"
		}
		kind, note := toolRowMeta(item)
		row := truncate(fmt.Sprintf("%s %-6s %-*s %s", box, kind, nameW, truncate(item.Name, nameW), note), innerW-2)
		if pos == cursor {
			lines = append(lines, a.styles.Selected.Width(innerW).Render("> "+row))
		} else {
			lines = append(lines, "  "+row)
		}
	}
	return a.styles.Modal.Width(cardW).Render(strings.Join(lines, "\n"))
}
