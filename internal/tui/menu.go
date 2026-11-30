package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// menuItem is one line of an action menu.
type menuItem struct {
	label string
	value string            // current setting, shown after the label
	key   string            // old shortcut, shown dimmed at the right edge; "" for none
	run   func() tea.Cmd    // nil when sub is set
	sub   func() []menuItem // opens a second list instead of running
}

// menuBuilder lists the actions for the selected row, then the ones for the
// whole screen.
type menuBuilder func() (row, screen []menuItem)

type menuState struct {
	title  string
	build  menuBuilder
	screen Screen // screen the menu was opened on
	items  []menuItem
	split  int // items[split:] act on the whole screen
	cursor int
	parent *menuState
	// dropped is true when the last reload lost the row items it had, as a
	// delete does. The menu closes then, rather than naming a gone row.
	dropped bool
}

func (m *menuState) reload() {
	hadRow := m.split > 0
	row, screen := m.build()
	m.items = append(append([]menuItem{}, row...), screen...)
	m.split = len(row)
	m.dropped = hadRow && len(row) == 0
	m.cursor = clamp(m.cursor, 0, max(len(m.items)-1, 0))
}

func (a *App) openMenu(title string, build menuBuilder) {
	m := &menuState{title: title, build: build, screen: a.screen}
	m.reload()
	if len(m.items) == 0 {
		return
	}
	a.menu = m
	a.modal = modalMenu
}

func (a *App) updateMenu(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	m := a.menu
	if m == nil {
		a.modal = modalNone
		return a, nil
	}
	switch msg.String() {
	case "up", "k":
		if m.cursor > 0 {
			m.cursor--
		}
	case "down", "j":
		if m.cursor < len(m.items)-1 {
			m.cursor++
		}
	case "esc", "q":
		a.menu = m.parent
		if a.menu == nil {
			a.modal = modalNone
			break
		}
		a.menu.reload()
	case "enter":
		it := m.items[m.cursor]
		if it.sub != nil {
			sub := &menuState{
				title:  m.title + " · " + strings.TrimSuffix(it.label, "…"),
				build:  func() ([]menuItem, []menuItem) { return it.sub(), nil },
				screen: m.screen,
				parent: m,
			}
			sub.reload()
			a.menu = sub
			break
		}
		// An action keeps the menu open and refreshes it, except one that
		// switches screens. One that needs more input opens its own window and
		// comes back here afterwards.
		before := a.screen
		cmd := it.run()
		// A window was opened; it returns to this menu when it closes.
		if a.modal != modalMenu {
			return a, cmd
		}
		if a.screen != before {
			a.menu = nil
			a.modal = modalNone
			return a, cmd
		}
		a.reloadMenuOrClose()
		return a, cmd
	}
	return a, nil
}

// reloadMenuOrClose redraws the open menu after an action. It closes the menu
// when the row is gone or nothing is left to show.
func (a *App) reloadMenuOrClose() {
	if a.menu == nil {
		return
	}
	if a.screen != a.menu.screen {
		a.menu = nil
		a.modal = modalNone
		return
	}
	a.menu.reload()
	if a.menu.dropped || len(a.menu.items) == 0 {
		a.menu = nil
		a.modal = modalNone
		return
	}
	a.modal = modalMenu
}

// returnToMenu brings back the menu a child window was opened from, unless the
// action deleted its row.
func (a *App) returnToMenu() {
	a.reloadMenuOrClose()
}

func (a *App) viewMenu() string {
	m := a.menu
	if m == nil {
		return ""
	}
	cardW := clamp(a.width-16, 36, 52)
	innerW := cardW - 4
	labelW, keyW := 0, 0
	for _, it := range m.items {
		labelW = max(labelW, len([]rune(it.label)))
		keyW = max(keyW, lipgloss.Width(it.key))
	}

	var rows []string
	cursorRow := 0
	for i, it := range m.items {
		if i == m.split && i > 0 {
			rows = append(rows, "")
		}
		if i == m.cursor {
			cursorRow = len(rows)
		}
		rows = append(rows, a.menuRow(it, i == m.cursor, labelW, keyW, innerW))
	}

	// Short terminals show a window of the list around the cursor.
	title := a.styles.Title.Render(truncate(m.title, innerW-8))
	if visible := max(a.height-10, 5); len(rows) > visible {
		start := clamp(cursorRow-visible/2, 0, len(rows)-visible)
		rows = rows[start : start+visible]
		title += " " + a.styles.Muted.Render(fmt.Sprintf("%d/%d", m.cursor+1, len(m.items)))
	}

	lines := append([]string{title, a.styles.Divider.Render(strings.Repeat("─", innerW))}, rows...)
	return a.styles.Modal.Width(cardW).Render(strings.Join(lines, "\n"))
}

// menuRow lays out one item on one line: the label and value on the left, cut
// with an ellipsis before the key, and the key right-aligned to innerW. labelW
// and keyW are the widest label and key in the menu, so the values and keys
// line up.
func (a *App) menuRow(it menuItem, selected bool, labelW, keyW, innerW int) string {
	textW := innerW
	if keyW > 0 {
		textW = innerW - keyW - 2
	}
	prefix := "  "
	base, value, key := lipgloss.NewStyle(), a.styles.Muted, a.styles.KeyDesc
	if selected {
		prefix = "> "
		base, value = a.styles.Selected, a.styles.Selected
		key = a.styles.Selected.Bold(false).Faint(true)
	}

	var b strings.Builder
	head := truncate(prefix+fmt.Sprintf("%-*s", labelW, it.label), textW)
	b.WriteString(base.Render(head))
	used := lipgloss.Width(head)
	if rest := textW - used - 2; it.value != "" && rest > 0 {
		v := truncate(it.value, rest)
		b.WriteString(base.Render("  ") + value.Render(v))
		used += 2 + lipgloss.Width(v)
	}
	b.WriteString(base.Render(strings.Repeat(" ", textW-used)))
	if keyW > 0 {
		b.WriteString(base.Render("  ") + key.Render(fmt.Sprintf("%*s", keyW, it.key)))
	}
	return b.String()
}

// askConfirm shows a yes/no window and runs fn on yes.
func (a *App) askConfirm(title, text, yes string, fn func()) {
	a.confirmTitle = title
	a.confirmText = text
	a.confirmYes = yes
	a.confirmRun = fn
	a.modal = modalConfirm
}

func (a *App) updateConfirm(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "y", "Y", "enter":
		fn := a.confirmRun
		a.confirmRun = nil
		a.modal = modalNone
		if fn != nil {
			fn()
		}
	case "n", "N", "q", "esc":
		a.confirmRun = nil
		a.modal = modalNone
	}
	return a, nil
}

func (a *App) viewConfirm() string {
	cardW := clamp(a.width-16, 48, 68)
	return a.styles.ModalDanger.Width(cardW).Render(strings.Join([]string{
		a.styles.StateErr.Render(a.confirmTitle),
		"",
		a.confirmText,
		"",
		a.styles.KeyHint("y", a.confirmYes) + "   " + a.styles.KeyHint("n", "cancel"),
	}, "\n"))
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// keyHelp is one hidden shortcut listed by the help window.
type keyHelp struct{ key, does string }

var commonKeys = []keyHelp{
	{"1-7", "screens"}, {"tab", "next screen"}, {"enter", "actions"},
	{"j/k", "move"}, {"?", "help"}, {"q", "back"},
}

// screenKeys lists every shortcut a screen answers to. The footer shows only a
// few of them; the rest are reachable from the action menu.
var screenKeys = map[Screen][]keyHelp{
	ScreenDashboard: {
		{"a", "add account"}, {"i", "install tools"}, {"f", "free sources"}, {"C", "connect apps"}, {"S", "service"},
		{"T", "health check"}, {"c", "copy URL"}, {"k", "copy key"}, {"v", "show key"},
	},
	ScreenAccounts: {
		{"a", "add"}, {"i", "install tools"}, {"f", "free sources"}, {"c", "host logins"}, {"C", "connect apps"},
		{"T", "health check"}, {"M", "models"}, {"e", "edit"}, {"t", "test"}, {"l", "sign in"},
		{"s", "tools"}, {"L", "limits"}, {"d", "on/off"}, {"m", "model names"}, {"P", "prefix"},
		{"p", "permissions"}, {"H", "host profile"}, {"S", "sandbox"}, {"r", "rename"}, {"x", "delete"}, {"/", "filter"},
	},
	ScreenModels: {
		{"space", "on/off"}, {"r", "rename"}, {"a", "alias"}, {"E", "enable all"},
		{"X", "disable all"}, {"H", "show off"}, {"v", "names"}, {"t", "thinking"},
		{"f", "fetch"}, {"/", "filter"},
	},
	ScreenRouting: {
		{"a", "add"}, {"s", "strategy"}, {"e", "accounts"}, {"p", "project"}, {"b", "fallbacks"},
		{"t", "quota %"}, {"o", "thinking"}, {"P", "prompt"}, {"c", "cache"}, {"x", "delete"},
		{"/", "filter"},
	},
	ScreenLogs: {
		{"enter", "inspect"}, {"l", "level"}, {"/", "filter"},
	},
	ScreenUsage: {
		{"v", "accounts/total/keys"}, {"p", "period"}, {"t", "24h/14d"}, {"r", "refresh"},
		{"u", "copy URL"}, {"o", "web page"}, {"/", "filter"},
	},
	ScreenSettings: {
		{"enter", "edit"}, {"v", "show key"}, {"c", "copy key"}, {"g", "new key"},
		{"S", "remove service"}, {"/", "filter"},
	},
}

func (a *App) viewHelp() string {
	cardW := clamp(a.width-12, 56, 80)
	innerW := cardW - 4
	wrap := func(keys []keyHelp) []string {
		var out []string
		cur := ""
		for _, k := range keys {
			hint := a.styles.KeyHint(k.key, k.does)
			if cur != "" && lipgloss.Width(cur)+2+lipgloss.Width(hint) > innerW-2 {
				out = append(out, "  "+cur)
				cur = ""
			}
			if cur != "" {
				cur += "  "
			}
			cur += hint
		}
		return append(out, "  "+cur)
	}
	name := strings.SplitN(screenNames[a.screen], " ", 2)[1]
	lines := []string{
		a.styles.Title.Render("Keys"),
		a.styles.Divider.Render(strings.Repeat("─", innerW)),
		a.styles.Subtitle.Render("Everywhere"),
	}
	lines = append(lines, wrap(commonKeys)...)
	lines = append(lines, "", a.styles.Subtitle.Render(name))
	lines = append(lines, wrap(screenKeys[a.screen])...)
	return a.styles.Modal.Width(cardW).Render(strings.Join(lines, "\n"))
}
