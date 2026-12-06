package tui

import (
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/lipgloss"
)

type Styles struct {
	// Background tokens
	HasCanvasBg bool
	CanvasBg    lipgloss.TerminalColor
	SurfaceBg   lipgloss.TerminalColor
	ModalBg     lipgloss.TerminalColor

	// Chrome
	TopBar      lipgloss.Style
	Brand       lipgloss.Style
	TabActive   lipgloss.Style
	TabInactive lipgloss.Style
	PillRunning lipgloss.Style
	PillStopped lipgloss.Style
	FooterBar   lipgloss.Style
	KeyCap      lipgloss.Style
	KeyDesc     lipgloss.Style
	Divider     lipgloss.Style

	// Surfaces & Cards
	Card        lipgloss.Style
	CardAccent  lipgloss.Style
	Modal       lipgloss.Style
	ModalWarn   lipgloss.Style
	ModalDanger lipgloss.Style

	// Typography & Lists
	Text        lipgloss.Style
	Title       lipgloss.Style
	Subtitle    lipgloss.Style
	TableHeader lipgloss.Style
	Muted       lipgloss.Style
	Selected    lipgloss.Style
	Highlight   lipgloss.Style

	// States & Banners
	StateReady lipgloss.Style
	StateBusy  lipgloss.Style
	StateCool  lipgloss.Style
	StateWarn  lipgloss.Style
	StateErr   lipgloss.Style
	BannerCrit lipgloss.Style
	BannerWarn lipgloss.Style
}

// PrimeTerminalTheme detects the terminal's dark/light background before Bubble
// Tea starts reading stdin. Without this, AdaptiveColor triggers termenv's
// OSC 11 query lazily during the first View() render, where Bubble Tea's input
// reader steals the reply and causes a 5-second startup freeze.
func PrimeTerminalTheme() {
	_ = lipgloss.HasDarkBackground()
}

func NewStyles(theme string) Styles {
	var (
		hasBg                            = true
		canvasBg  lipgloss.TerminalColor = lipgloss.Color("#0d1117")
		surfaceBg lipgloss.TerminalColor = lipgloss.Color("#161b22")
		modalBg   lipgloss.TerminalColor = lipgloss.Color("#1c2128")
		barBg     lipgloss.TerminalColor = lipgloss.Color("#161b22")
		fg        lipgloss.TerminalColor = lipgloss.Color("#e6edf3")
		accent    lipgloss.TerminalColor = lipgloss.Color("#58a6ff")
		accentFg  lipgloss.TerminalColor = lipgloss.Color("#0d1117")
		ok        lipgloss.TerminalColor = lipgloss.Color("#3fb950")
		warn      lipgloss.TerminalColor = lipgloss.Color("#d29922")
		errCol    lipgloss.TerminalColor = lipgloss.Color("#f85149")
		muted     lipgloss.TerminalColor = lipgloss.Color("#8b949e")
		border    lipgloss.TerminalColor = lipgloss.Color("#30363d")
		selBg     lipgloss.TerminalColor = lipgloss.Color("#21262d")
		selFg     lipgloss.TerminalColor = lipgloss.Color("#f0f6fc")
		keyCapFg  lipgloss.TerminalColor = lipgloss.Color("#79c0ff")
	)

	switch theme {
	case "ansi16":
		hasBg = false
		canvasBg = lipgloss.NoColor{}
		surfaceBg = lipgloss.NoColor{}
		modalBg = lipgloss.NoColor{}
		barBg = lipgloss.Color("0")
		fg = lipgloss.Color("15")
		accent = lipgloss.Color("6")
		accentFg = lipgloss.Color("0")
		ok = lipgloss.Color("2")
		warn = lipgloss.Color("3")
		errCol = lipgloss.Color("1")
		muted = lipgloss.Color("8")
		border = lipgloss.Color("8")
		selBg = lipgloss.Color("4")
		selFg = lipgloss.Color("15")
		keyCapFg = lipgloss.Color("14")

	case "transparent":
		hasBg = false
		canvasBg = lipgloss.NoColor{}
		surfaceBg = lipgloss.NoColor{}
		modalBg = lipgloss.NoColor{}
		barBg = lipgloss.AdaptiveColor{Light: "#eaeef2", Dark: "#161b22"}
		fg = lipgloss.AdaptiveColor{Light: "#1f2328", Dark: "#e6edf3"}
		accent = lipgloss.AdaptiveColor{Light: "#0969da", Dark: "#58a6ff"}
		accentFg = lipgloss.AdaptiveColor{Light: "#ffffff", Dark: "#0d1117"}
		ok = lipgloss.AdaptiveColor{Light: "#1a7f37", Dark: "#3fb950"}
		warn = lipgloss.AdaptiveColor{Light: "#9a6700", Dark: "#d29922"}
		errCol = lipgloss.AdaptiveColor{Light: "#cf222e", Dark: "#f85149"}
		muted = lipgloss.AdaptiveColor{Light: "#656d76", Dark: "#8b949e"}
		border = lipgloss.AdaptiveColor{Light: "#d0d7de", Dark: "#30363d"}
		selBg = lipgloss.AdaptiveColor{Light: "#ddf4ff", Dark: "#21262d"}
		selFg = lipgloss.AdaptiveColor{Light: "#1f2328", Dark: "#f0f6fc"}
		keyCapFg = lipgloss.AdaptiveColor{Light: "#0969da", Dark: "#79c0ff"}

	case "light":
		hasBg = true
		canvasBg = lipgloss.Color("#f6f8fa")
		surfaceBg = lipgloss.Color("#ffffff")
		modalBg = lipgloss.Color("#ffffff")
		barBg = lipgloss.Color("#eaeef2")
		fg = lipgloss.Color("#1f2328")
		accent = lipgloss.Color("#0969da")
		accentFg = lipgloss.Color("#ffffff")
		ok = lipgloss.Color("#1a7f37")
		warn = lipgloss.Color("#9a6700")
		errCol = lipgloss.Color("#cf222e")
		muted = lipgloss.Color("#656d76")
		border = lipgloss.Color("#d0d7de")
		selBg = lipgloss.Color("#ddf4ff")
		selFg = lipgloss.Color("#1f2328")
		keyCapFg = lipgloss.Color("#0969da")

	case "dark":
		// The defaults above are the dark palette.

	default: // "auto" — adaptive dark/light canvas & surfaces
		hasBg = true
		canvasBg = lipgloss.AdaptiveColor{Light: "#f6f8fa", Dark: "#0d1117"}
		surfaceBg = lipgloss.AdaptiveColor{Light: "#ffffff", Dark: "#161b22"}
		modalBg = lipgloss.AdaptiveColor{Light: "#ffffff", Dark: "#1c2128"}
		barBg = lipgloss.AdaptiveColor{Light: "#eaeef2", Dark: "#161b22"}
		fg = lipgloss.AdaptiveColor{Light: "#1f2328", Dark: "#e6edf3"}
		accent = lipgloss.AdaptiveColor{Light: "#0969da", Dark: "#58a6ff"}
		accentFg = lipgloss.AdaptiveColor{Light: "#ffffff", Dark: "#0d1117"}
		ok = lipgloss.AdaptiveColor{Light: "#1a7f37", Dark: "#3fb950"}
		warn = lipgloss.AdaptiveColor{Light: "#9a6700", Dark: "#d29922"}
		errCol = lipgloss.AdaptiveColor{Light: "#cf222e", Dark: "#f85149"}
		muted = lipgloss.AdaptiveColor{Light: "#656d76", Dark: "#8b949e"}
		border = lipgloss.AdaptiveColor{Light: "#d0d7de", Dark: "#30363d"}
		selBg = lipgloss.AdaptiveColor{Light: "#ddf4ff", Dark: "#21262d"}
		selFg = lipgloss.AdaptiveColor{Light: "#1f2328", Dark: "#f0f6fc"}
		keyCapFg = lipgloss.AdaptiveColor{Light: "#0969da", Dark: "#79c0ff"}
	}

	card := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(border).
		Foreground(fg).
		Padding(0, 1)
	cardAccent := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(accent).
		Foreground(fg).
		Padding(1, 2)
	modal := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(accent).
		Foreground(fg).
		Padding(1, 2)
	modalWarn := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(warn).
		Foreground(fg).
		Padding(1, 2)
	modalDanger := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(errCol).
		Foreground(fg).
		Padding(1, 2)

	if hasBg {
		// Use one unified surfaceBg across cards, modals, and inner text spans so ANSI resets
		// never poke transparent holes in the surface background.
		modalBg = surfaceBg
		card = card.Background(surfaceBg).BorderBackground(surfaceBg)
		cardAccent = cardAccent.Background(surfaceBg).BorderBackground(surfaceBg)
		modal = modal.Background(surfaceBg).BorderBackground(surfaceBg)
		modalWarn = modalWarn.Background(surfaceBg).BorderBackground(surfaceBg)
		modalDanger = modalDanger.Background(surfaceBg).BorderBackground(surfaceBg)
	}

	withSurf := func(st lipgloss.Style) lipgloss.Style {
		if hasBg {
			return st.Background(surfaceBg)
		}
		return st
	}

	return Styles{
		HasCanvasBg: hasBg,
		CanvasBg:    canvasBg,
		SurfaceBg:   surfaceBg,
		ModalBg:     modalBg,

		TopBar:      lipgloss.NewStyle().Background(barBg).Foreground(fg).Padding(0, 1),
		Brand:       lipgloss.NewStyle().Bold(true).Foreground(accentFg).Background(accent).Padding(0, 1),
		TabActive:   lipgloss.NewStyle().Bold(true).Foreground(accent).Background(barBg).Underline(true).Padding(0, 1),
		TabInactive: lipgloss.NewStyle().Foreground(muted).Background(barBg).Padding(0, 1),
		PillRunning: lipgloss.NewStyle().Bold(true).Foreground(ok).Background(barBg),
		PillStopped: lipgloss.NewStyle().Bold(true).Foreground(errCol).Background(barBg),
		FooterBar:   lipgloss.NewStyle().Background(barBg).Foreground(fg).Padding(0, 1),
		KeyCap:      withSurf(lipgloss.NewStyle().Bold(true).Foreground(keyCapFg)),
		KeyDesc:     withSurf(lipgloss.NewStyle().Foreground(muted)),
		Divider:     withSurf(lipgloss.NewStyle().Foreground(border)),

		Card:        card,
		CardAccent:  cardAccent,
		Modal:       modal,
		ModalWarn:   modalWarn,
		ModalDanger: modalDanger,

		Text:        withSurf(lipgloss.NewStyle().Foreground(fg)),
		Title:       withSurf(lipgloss.NewStyle().Bold(true).Foreground(fg)),
		Subtitle:    withSurf(lipgloss.NewStyle().Bold(true).Foreground(accent)),
		TableHeader: withSurf(lipgloss.NewStyle().Bold(true).Foreground(muted)),
		Muted:       withSurf(lipgloss.NewStyle().Foreground(muted)),
		Selected:    lipgloss.NewStyle().Bold(true).Foreground(selFg).Background(selBg),
		Highlight:   withSurf(lipgloss.NewStyle().Bold(true).Foreground(accent)),

		StateReady: withSurf(lipgloss.NewStyle().Bold(true).Foreground(ok)),
		StateBusy:  withSurf(lipgloss.NewStyle().Bold(true).Foreground(accent)),
		StateCool:  withSurf(lipgloss.NewStyle().Bold(true).Foreground(warn)),
		StateWarn:  withSurf(lipgloss.NewStyle().Bold(true).Foreground(warn)),
		StateErr:   withSurf(lipgloss.NewStyle().Bold(true).Foreground(errCol)),
		BannerCrit: lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#ffffff")).Background(errCol).Padding(0, 1),
		BannerWarn: lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#0d1117")).Background(warn).Padding(0, 1),
	}
}

func (s Styles) KeyHint(key, desc string) string {
	sep := " "
	if s.HasCanvasBg {
		sep = lipgloss.NewStyle().Background(s.SurfaceBg).Render(" ")
	}
	return s.KeyCap.Render(key) + sep + s.KeyDesc.Render(desc)
}

func (s Styles) JoinHints(hints ...string) string {
	sep := "   "
	if s.HasCanvasBg {
		sep = lipgloss.NewStyle().Background(s.SurfaceBg).Render("   ")
	}
	return strings.Join(hints, sep)
}

func (s Styles) Place(width, height int, hPos, vPos lipgloss.Position, content string) string {
	if s.HasCanvasBg {
		return lipgloss.Place(width, height, hPos, vPos, content, lipgloss.WithWhitespaceBackground(s.CanvasBg))
	}
	return lipgloss.Place(width, height, hPos, vPos, content)
}

// PadCell pads a potentially ANSI-styled string to an exact visible terminal column width.
func (s Styles) PadCell(text string, width int) string {
	vis := lipgloss.Width(text)
	if vis >= width {
		return text
	}
	pad := strings.Repeat(" ", width-vis)
	if s.HasCanvasBg {
		pad = lipgloss.NewStyle().Background(s.SurfaceBg).Render(pad)
	}
	return text + pad
}

// ColGap returns a surface-matched horizontal gap between table columns.
func (s Styles) ColGap(n int) string {
	gap := strings.Repeat(" ", max(n, 1))
	if s.HasCanvasBg {
		return lipgloss.NewStyle().Background(s.SurfaceBg).Render(gap)
	}
	return gap
}

// JoinRow joins pre-padded columns with a consistent horizontal column gap.
func (s Styles) JoinRow(gap int, cols ...string) string {
	return strings.Join(cols, s.ColGap(gap))
}

// StyleTextInput applies the active theme's text, placeholder, prompt, and
// surface background styles to a textinput so placeholders stay readable and
// inputs do not leave transparent gaps in cards or modals.
func (s Styles) StyleTextInput(ti *textinput.Model) {
	ti.TextStyle = s.Text
	ti.PlaceholderStyle = s.Muted
	ti.PromptStyle = s.Muted
	ti.Cursor.TextStyle = s.Text
}
