package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/bberka/agentpassage/internal/bundle"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/profilesync"
	"github.com/bberka/agentpassage/internal/setup"
	"github.com/bberka/agentpassage/internal/sharing"
)

type bundleModalMode int

const (
	bundleModeExport bundleModalMode = iota
	bundleModeInspect
	bundleModeImport
	bundleModePull
)

type bundleModalStep int

const (
	bundleStepForm bundleModalStep = iota
	bundleStepPreview
	bundleStepSummary
)

type bundleRowKind int

const (
	bundleRowPath bundleRowKind = iota
	bundleRowURL
	bundleRowKey
	bundleRowPassphrase
	bundleRowConfirm
	bundleRowSection
	bundleRowFullProfile
	bundleRowConflict
	bundleRowApplyMCP
	bundleRowSyncProfiles
)

type bundleFormRow struct {
	kind    bundleRowKind
	section string
	label   string
}

type bundleModalState struct {
	mode   bundleModalMode
	step   bundleModalStep
	focus  int
	scroll int

	pathInput    textinput.Model
	urlInput     textinput.Model
	keyInput     textinput.Model
	passInput    textinput.Model
	confirmInput textinput.Model

	sections     map[string]bool
	fullProfile  bool
	conflict     bundle.ConflictMode
	applyMCP     bool
	syncProfiles bool
	loading      bool

	summaryTitle string
	lines        []string
	errMsg       string

	bundle     *bundle.Bundle
	plan       *bundle.ImportPlan
	mcpPlan    *bundle.MCPPlan
	importOpts bundle.ImportOptions
}

// Tests replace bundleHomeDir so they never touch the real home directory.
var bundleHomeDir = os.UserHomeDir

func (a *App) openBundleModal(mode bundleModalMode) tea.Cmd {
	pathIn := textinput.New()
	pathIn.Prompt = ""
	pathIn.CharLimit = 512
	switch mode {
	case bundleModeExport:
		pathIn.Placeholder = "output .apxbundle path"
		pathIn.SetValue(filepath.Join(a.srv.DataDir(), "apx-export.apxbundle"))
	case bundleModeInspect:
		pathIn.Placeholder = "bundle path to inspect"
	case bundleModeImport:
		pathIn.Placeholder = "bundle path to import"
	case bundleModePull:
		pathIn.Placeholder = "save path (optional)"
	}

	urlIn := textinput.New()
	urlIn.Prompt = ""
	urlIn.CharLimit = 512
	urlIn.Placeholder = "https://host.tailnet.ts.net"

	keyIn := textinput.New()
	keyIn.Prompt = ""
	keyIn.CharLimit = 256
	keyIn.Placeholder = "admin API key"
	keyIn.EchoMode = textinput.EchoPassword
	keyIn.EchoCharacter = '•'

	passIn := textinput.New()
	passIn.Prompt = ""
	passIn.CharLimit = 256
	passIn.Placeholder = "passphrase"
	passIn.EchoMode = textinput.EchoPassword
	passIn.EchoCharacter = '•'

	confirmIn := textinput.New()
	confirmIn.Prompt = ""
	confirmIn.CharLimit = 256
	confirmIn.Placeholder = "repeat passphrase"
	confirmIn.EchoMode = textinput.EchoPassword
	confirmIn.EchoCharacter = '•'

	st := &bundleModalState{
		mode:         mode,
		step:         bundleStepForm,
		pathInput:    pathIn,
		urlInput:     urlIn,
		keyInput:     keyIn,
		passInput:    passIn,
		confirmInput: confirmIn,
		sections:     make(map[string]bool),
		conflict:     bundle.ConflictSkip,
	}
	st.styleInputs(a)
	for _, s := range bundle.ValidSections {
		if mode == bundleModeExport || mode == bundleModePull {
			st.sections[s] = s != "logins"
		} else {
			st.sections[s] = true
		}
	}
	a.bundleModal = st
	a.modal = modalBundle
	st.syncFocus()
	return textinput.Blink
}

func (st *bundleModalState) styleInputs(a *App) {
	a.styles.StyleTextInput(&st.pathInput)
	a.styles.StyleTextInput(&st.urlInput)
	a.styles.StyleTextInput(&st.keyInput)
	a.styles.StyleTextInput(&st.passInput)
	a.styles.StyleTextInput(&st.confirmInput)
}

func (a *App) closeBundleModal() {
	if a.bundleModal != nil {
		a.bundleModal.clearSecrets()
	}
	a.bundleModal = nil
	a.modal = modalNone
}

func (st *bundleModalState) clearSecrets() {
	st.keyInput.Reset()
	st.passInput.Reset()
	st.confirmInput.Reset()
	st.keyInput.Blur()
	st.passInput.Blur()
	st.confirmInput.Blur()
}

func (st *bundleModalState) formRows() []bundleFormRow {
	rows := []bundleFormRow{{kind: bundleRowPath, label: "path"}}
	switch st.mode {
	case bundleModeExport:
		for _, s := range bundle.ValidSections {
			rows = append(rows, bundleFormRow{kind: bundleRowSection, section: s, label: s})
		}
		rows = append(rows,
			bundleFormRow{kind: bundleRowFullProfile, label: "full profile (all profile files)"},
			bundleFormRow{kind: bundleRowPassphrase, label: "passphrase"},
			bundleFormRow{kind: bundleRowConfirm, label: "confirm"},
		)
	case bundleModeInspect:
		rows = append(rows, bundleFormRow{kind: bundleRowPassphrase, label: "passphrase"})
	case bundleModeImport:
		rows = append(rows, bundleFormRow{kind: bundleRowPassphrase, label: "passphrase"})
		for _, s := range bundle.ValidSections {
			rows = append(rows, bundleFormRow{kind: bundleRowSection, section: s, label: s})
		}
		rows = append(rows,
			bundleFormRow{kind: bundleRowConflict, label: "conflict mode"},
			bundleFormRow{kind: bundleRowApplyMCP, label: "apply MCP configs"},
			bundleFormRow{kind: bundleRowSyncProfiles, label: "sync profiles after import"},
		)
	case bundleModePull:
		rows = []bundleFormRow{
			{kind: bundleRowURL, label: "url"},
			{kind: bundleRowKey, label: "admin key"},
			{kind: bundleRowPassphrase, label: "passphrase"},
			{kind: bundleRowPath, label: "save path"},
		}
		for _, s := range bundle.ValidSections {
			rows = append(rows, bundleFormRow{kind: bundleRowSection, section: s, label: s})
		}
		rows = append(rows,
			bundleFormRow{kind: bundleRowFullProfile, label: "full profile (all profile files)"},
			bundleFormRow{kind: bundleRowConflict, label: "conflict mode"},
			bundleFormRow{kind: bundleRowApplyMCP, label: "apply MCP configs"},
			bundleFormRow{kind: bundleRowSyncProfiles, label: "sync profiles after import"},
		)
	}
	return rows
}

func (st *bundleModalState) focusedRow() bundleFormRow {
	rows := st.formRows()
	if len(rows) == 0 {
		return bundleFormRow{}
	}
	st.focus = clamp(st.focus, 0, len(rows)-1)
	return rows[st.focus]
}

func (st *bundleModalState) syncFocus() {
	st.pathInput.Blur()
	st.urlInput.Blur()
	st.keyInput.Blur()
	st.passInput.Blur()
	st.confirmInput.Blur()
	switch st.focusedRow().kind {
	case bundleRowPath:
		st.pathInput.Focus()
	case bundleRowURL:
		st.urlInput.Focus()
	case bundleRowKey:
		st.keyInput.Focus()
	case bundleRowPassphrase:
		st.passInput.Focus()
	case bundleRowConfirm:
		st.confirmInput.Focus()
	}
}

func (st *bundleModalState) moveFocus(delta int) tea.Cmd {
	rows := st.formRows()
	if len(rows) == 0 {
		return nil
	}
	st.focus = (st.focus + delta + len(rows)) % len(rows)
	st.syncFocus()
	switch st.focusedRow().kind {
	case bundleRowPath, bundleRowURL, bundleRowKey, bundleRowPassphrase, bundleRowConfirm:
		return textinput.Blink
	}
	return nil
}

func (st *bundleModalState) toggleFocused() bool {
	switch row := st.focusedRow(); row.kind {
	case bundleRowSection:
		st.sections[row.section] = !st.sections[row.section]
		return true
	case bundleRowFullProfile:
		st.fullProfile = !st.fullProfile
		return true
	case bundleRowConflict:
		st.cycleConflict(1)
		return true
	case bundleRowApplyMCP:
		st.applyMCP = !st.applyMCP
		return true
	case bundleRowSyncProfiles:
		st.syncProfiles = !st.syncProfiles
		return true
	}
	return false
}

func (st *bundleModalState) cycleConflict(delta int) {
	modes := []bundle.ConflictMode{bundle.ConflictSkip, bundle.ConflictOverwrite, bundle.ConflictFail}
	idx := 0
	for i, m := range modes {
		if m == st.conflict {
			idx = i
		}
	}
	st.conflict = modes[(idx+delta+len(modes))%len(modes)]
}

func bundleConflictName(m bundle.ConflictMode) string {
	switch m {
	case bundle.ConflictOverwrite:
		return "overwrite"
	case bundle.ConflictFail:
		return "fail"
	default:
		return "skip"
	}
}

func (a *App) updateBundleModal(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	st := a.bundleModal
	if st == nil {
		a.modal = modalNone
		return a, nil
	}
	if st.loading {
		if msg.String() == "esc" {
			st.loading = false
			st.clearSecrets()
			st.errMsg = "Cancelled."
		}
		return a, nil
	}
	switch st.step {
	case bundleStepSummary:
		switch msg.String() {
		case "esc":
			a.closeBundleModal()
		case "j", "down":
			a.scrollBundleLines(st, 1)
		case "k", "up":
			a.scrollBundleLines(st, -1)
		}
		return a, nil

	case bundleStepPreview:
		switch msg.String() {
		case "y", "Y":
			return a.applyBundleImport()
		case "n", "N":
			a.closeBundleModal()
			a.setStatus("Bundle import cancelled", false)
		case "esc":
			st.step = bundleStepForm
			st.errMsg = ""
			st.lines = nil
			st.scroll = 0
			st.bundle = nil
			st.plan = nil
			st.mcpPlan = nil
			st.syncFocus()
		case "j", "down":
			a.scrollBundleLines(st, 1)
		case "k", "up":
			a.scrollBundleLines(st, -1)
		}
		return a, nil
	}

	switch msg.String() {
	case "esc":
		a.closeBundleModal()
		return a, nil
	case "tab":
		return a, st.moveFocus(1)
	case "shift+tab":
		return a, st.moveFocus(-1)
	case "up":
		return a, st.moveFocus(-1)
	case "down":
		return a, st.moveFocus(1)
	case "enter":
		rows := st.formRows()
		if st.focus < len(rows)-1 {
			return a, st.moveFocus(1)
		}
		return a.submitBundleForm()
	case " ":
		if st.toggleFocused() {
			st.errMsg = ""
			return a, nil
		}
	case "left":
		if st.focusedRow().kind == bundleRowConflict {
			st.cycleConflict(-1)
			return a, nil
		}
	case "right":
		if st.focusedRow().kind == bundleRowConflict {
			st.cycleConflict(1)
			return a, nil
		}
	}

	var cmd tea.Cmd
	switch st.focusedRow().kind {
	case bundleRowPath:
		st.pathInput, cmd = st.pathInput.Update(msg)
	case bundleRowURL:
		st.urlInput, cmd = st.urlInput.Update(msg)
	case bundleRowKey:
		st.keyInput, cmd = st.keyInput.Update(msg)
	case bundleRowPassphrase:
		st.passInput, cmd = st.passInput.Update(msg)
	case bundleRowConfirm:
		st.confirmInput, cmd = st.confirmInput.Update(msg)
	}
	return a, cmd
}

func (a *App) scrollBundleLines(st *bundleModalState, delta int) {
	maxScroll := max(len(st.lines)-a.bundleLinesScrollRows(st), 0)
	st.scroll = clamp(st.scroll+delta, 0, maxScroll)
}

func (a *App) bundleLinesScrollRows(st *bundleModalState) int {
	chrome := lipgloss.Height(a.renderTopBar()) + lipgloss.Height(a.renderFooter())
	for _, b := range a.renderBanners() {
		chrome += lipgloss.Height(b)
	}
	bodyHeight := max(a.height-chrome, 10)
	errReserve := 0
	if st.errMsg != "" {
		errReserve = 1
	}
	// Modal border and padding take four rows; title and divider take two.
	return max(bodyHeight-6-errReserve, 2)
}

func (a *App) submitBundleForm() (tea.Model, tea.Cmd) {
	st := a.bundleModal
	if st == nil {
		a.modal = modalNone
		return a, nil
	}
	st.errMsg = ""
	path := strings.TrimSpace(st.pathInput.Value())
	pass := st.passInput.Value()
	switch st.mode {
	case bundleModeExport:
		return a.submitBundleExport(path, pass)
	case bundleModeInspect:
		return a.submitBundleInspect(path, pass)
	case bundleModeImport:
		return a.submitBundleImportPreview(path, pass)
	case bundleModePull:
		return a.submitBundlePull()
	}
	return a, nil
}

type bundlePullDoneMsg struct {
	bundle  *bundle.Bundle
	raw     []byte
	outPath string
	err     error
}

func (a *App) submitBundlePull() (tea.Model, tea.Cmd) {
	st := a.bundleModal
	if st == nil {
		return a, nil
	}
	rawURL := strings.TrimSpace(st.urlInput.Value())
	adminKey := strings.TrimSpace(st.keyInput.Value())
	pass := st.passInput.Value()
	if rawURL == "" {
		st.errMsg = "Source URL is required."
		return a, nil
	}
	if err := setup.ValidateSecureURL(rawURL, "pulling a bundle"); err != nil {
		st.errMsg = err.Error()
		return a, nil
	}
	if adminKey == "" {
		st.errMsg = "An admin API key is required to pull a bundle."
		return a, nil
	}
	if pass == "" {
		st.errMsg = "Passphrase is required."
		return a, nil
	}
	requested := bundleSelectedSections(st.sections)
	if len(requested) == 0 {
		st.errMsg = "Select at least one section."
		return a, nil
	}
	outPath := strings.TrimSpace(st.pathInput.Value())
	fullProfile := st.fullProfile
	includeLogins := st.sections["logins"] || fullProfile
	sections := append([]string(nil), requested...)
	if fullProfile && !slices.Contains(sections, "logins") {
		sections = append(sections, "logins")
	}
	st.loading = true
	st.errMsg = ""
	return a, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		raw, err := setup.FetchEncryptedBundle(ctx, nil, rawURL, adminKey, setup.BundleExportRequest{
			Passphrase:    pass,
			Sections:      sections,
			IncludeLogins: includeLogins,
			FullProfile:   fullProfile,
		})
		if err != nil {
			return bundlePullDoneMsg{err: err}
		}
		b, err := bundle.Decode(raw, pass)
		if err != nil {
			return bundlePullDoneMsg{err: err}
		}
		return bundlePullDoneMsg{bundle: b, raw: raw, outPath: outPath}
	}
}

func (a *App) handleBundlePullDone(msg bundlePullDoneMsg) (tea.Model, tea.Cmd) {
	st := a.bundleModal
	if st == nil || st.mode != bundleModePull {
		return a, nil
	}
	st.loading = false
	st.clearSecrets()
	if msg.err != nil {
		if errors.Is(msg.err, bundle.ErrWrongPassphrase) {
			st.errMsg = "Wrong passphrase."
		} else {
			st.errMsg = msg.err.Error()
		}
		return a, nil
	}
	if msg.outPath != "" {
		if err := bundle.WriteEncryptedFile(msg.outPath, msg.raw); err != nil {
			st.errMsg = err.Error()
			return a, nil
		}
	}
	if msg.bundle == nil {
		st.errMsg = "Bundle response was empty."
		return a, nil
	}
	requested := bundleExportSections(st.sections, st.fullProfile)
	if len(requested) == 0 {
		st.errMsg = "Select at least one section."
		return a, nil
	}
	homeDir, err := bundleHomeDir()
	if err != nil {
		st.errMsg = "Resolve home directory: " + err.Error()
		return a, nil
	}
	opts := bundle.ImportOptions{
		ConfigDir: homeDir,
		DataDir:   a.srv.DataDir(),
		Sections:  requested,
		Conflict:  st.conflict,
	}
	plan, err := bundle.PlanImport(msg.bundle, opts)
	if err != nil {
		st.errMsg = err.Error()
		return a, nil
	}
	effective := bundleEffectiveSections(msg.bundle.Manifest.Sections, requested)
	runMCP := st.applyMCP && effective["mcp"]
	var mcpPlan *bundle.MCPPlan
	if runMCP {
		mcpPlan, err = bundle.PlanMCPApply(msg.bundle, bundle.MCPOptions{
			ConfigDir: homeDir,
			Conflict:  st.conflict,
		})
		if err != nil {
			st.errMsg = err.Error()
			return a, nil
		}
	}
	label := strings.TrimSpace(st.urlInput.Value())
	if label == "" {
		label = "pulled bundle"
	}
	lines := bundleImportPreviewLines(label, msg.bundle, plan, effective, mcpPlan, runMCP, st.syncProfiles)
	if msg.outPath != "" {
		lines = append([]string{"Saved encrypted bundle to " + msg.outPath}, lines...)
	}
	st.lines = lines
	st.bundle = msg.bundle
	st.plan = plan
	st.mcpPlan = mcpPlan
	st.importOpts = opts
	st.step = bundleStepPreview
	st.scroll = 0
	st.errMsg = ""
	return a, nil
}

func (a *App) submitBundleExport(path, pass string) (tea.Model, tea.Cmd) {
	st := a.bundleModal
	if path == "" {
		st.errMsg = "Output path is required."
		return a, nil
	}
	if pass == "" {
		st.errMsg = "Passphrase is required."
		return a, nil
	}
	if st.passInput.Value() != st.confirmInput.Value() {
		st.errMsg = "Passphrases do not match."
		return a, nil
	}
	sections := bundleExportSections(st.sections, st.fullProfile)
	if len(sections) == 0 {
		st.errMsg = "Select at least one section."
		return a, nil
	}
	homeDir, err := bundleHomeDir()
	if err != nil {
		st.errMsg = "Resolve home directory: " + err.Error()
		return a, nil
	}
	dataDir := a.srv.DataDir()
	var secretMap map[string]string
	if bundleSectionIncluded(sections, "secrets") {
		if cfg := a.srv.Config(); cfg != nil {
			if store := a.srv.Secrets(); store != nil {
				secretMap = make(map[string]string)
				for _, acct := range cfg.Accounts {
					if acct.ID == "" {
						continue
					}
					if v, err := store.Get(acct.ID); err == nil && v != "" {
						secretMap[acct.ID] = v
					}
				}
			}
		}
	}
	b, err := bundle.Build(bundle.InventoryOptions{
		DataDir:     dataDir,
		HomeDir:     homeDir,
		APXVersion:  gateway.BuildVersion(),
		Sections:    sections,
		Secrets:     secretMap,
		FullProfile: st.fullProfile,
	})
	if err != nil {
		st.clearSecrets()
		st.errMsg = err.Error()
		return a, nil
	}
	if err := bundle.WriteFile(path, b, pass); err != nil {
		st.clearSecrets()
		st.errMsg = err.Error()
		return a, nil
	}
	st.clearSecrets()
	st.summaryTitle = "Bundle Export Complete"
	st.lines = bundleExportResultLines(path, b)
	st.step = bundleStepSummary
	st.scroll = 0
	st.errMsg = ""
	a.setStatus("Exported encrypted bundle to "+path, false)
	return a, nil
}

func (a *App) submitBundleInspect(path, pass string) (tea.Model, tea.Cmd) {
	st := a.bundleModal
	if path == "" {
		st.errMsg = "Bundle path is required."
		return a, nil
	}
	if pass == "" {
		st.errMsg = "Passphrase is required."
		return a, nil
	}
	b, err := bundle.ReadFile(path, pass)
	st.clearSecrets()
	if err != nil {
		if errors.Is(err, bundle.ErrWrongPassphrase) {
			st.errMsg = "Wrong passphrase."
		} else {
			st.errMsg = err.Error()
		}
		return a, nil
	}
	st.summaryTitle = "Bundle Inspect"
	st.lines = bundleInspectLines(path, b)
	st.step = bundleStepSummary
	st.scroll = 0
	st.errMsg = ""
	return a, nil
}

func (a *App) submitBundleImportPreview(path, pass string) (tea.Model, tea.Cmd) {
	st := a.bundleModal
	if path == "" {
		st.errMsg = "Bundle path is required."
		return a, nil
	}
	if pass == "" {
		st.errMsg = "Passphrase is required."
		return a, nil
	}
	requested := bundleSelectedSections(st.sections)
	if len(requested) == 0 {
		st.errMsg = "Select at least one section."
		return a, nil
	}
	homeDir, err := bundleHomeDir()
	if err != nil {
		st.errMsg = "Resolve home directory: " + err.Error()
		return a, nil
	}
	b, err := bundle.ReadFile(path, pass)
	if err != nil {
		st.clearSecrets()
		if errors.Is(err, bundle.ErrWrongPassphrase) {
			st.errMsg = "Wrong passphrase."
		} else {
			st.errMsg = err.Error()
		}
		return a, nil
	}
	opts := bundle.ImportOptions{
		ConfigDir: homeDir,
		DataDir:   a.srv.DataDir(),
		Sections:  requested,
		Conflict:  st.conflict,
	}
	plan, err := bundle.PlanImport(b, opts)
	st.clearSecrets()
	if err != nil {
		st.errMsg = err.Error()
		return a, nil
	}
	effective := bundleEffectiveSections(b.Manifest.Sections, requested)
	runMCP := st.applyMCP && effective["mcp"]
	var mcpPlan *bundle.MCPPlan
	if runMCP {
		mcpPlan, err = bundle.PlanMCPApply(b, bundle.MCPOptions{
			ConfigDir: homeDir,
			Conflict:  st.conflict,
		})
		if err != nil {
			st.errMsg = err.Error()
			return a, nil
		}
	}
	st.bundle = b
	st.plan = plan
	st.mcpPlan = mcpPlan
	st.importOpts = opts
	st.lines = bundleImportPreviewLines(path, b, plan, effective, mcpPlan, runMCP, st.syncProfiles)
	st.step = bundleStepPreview
	st.scroll = 0
	st.errMsg = ""
	return a, nil
}

func (a *App) applyBundleImport() (tea.Model, tea.Cmd) {
	st := a.bundleModal
	if st == nil || st.bundle == nil || st.plan == nil {
		a.closeBundleModal()
		return a, nil
	}
	if st.importOpts.Conflict == bundle.ConflictFail && st.plan.Conflicts() > 0 {
		st.errMsg = fmt.Sprintf("%d conflict(s); change conflict mode to skip or overwrite", st.plan.Conflicts())
		return a, nil
	}
	if st.importOpts.Conflict == bundle.ConflictFail && st.mcpPlan != nil && st.mcpPlan.Conflicts() > 0 {
		st.errMsg = fmt.Sprintf("%d MCP config conflict(s); change conflict mode to skip or overwrite", st.mcpPlan.Conflicts())
		return a, nil
	}
	opts := st.importOpts
	if st.plan.Secrets() > 0 {
		if store := a.srv.Secrets(); store != nil {
			opts.SecretSetter = store.Set
		}
	}
	res, err := bundle.ApplyImport(st.bundle, st.plan, opts)
	if err != nil {
		st.errMsg = err.Error()
		return a, nil
	}
	var mcpRes *bundle.MCPApplyResult
	if st.mcpPlan != nil {
		mcpRes, err = bundle.ApplyMCPApply(st.bundle, st.mcpPlan, bundle.MCPOptions{
			ConfigDir: st.importOpts.ConfigDir,
			Conflict:  st.importOpts.Conflict,
		})
		if err != nil {
			st.errMsg = err.Error()
			return a, nil
		}
	}
	var syncRes *profilesync.Result
	var syncErr error
	if st.syncProfiles {
		syncRes, syncErr = a.syncBundleProfiles()
	}
	st.clearSecrets()
	st.bundle = nil
	st.plan = nil
	st.mcpPlan = nil
	st.summaryTitle = "Bundle Import Complete"
	st.lines = bundleImportResultLines(res, mcpRes, st.syncProfiles, syncRes, syncErr)
	status := fmt.Sprintf("Imported bundle: %d applied, %d skipped, %d secrets re-sealed", res.Applied, res.Skipped, res.SecretsApplied)
	if mcpRes != nil {
		status += fmt.Sprintf(", %d MCP file(s)", mcpRes.FilesChanged)
	}
	if st.syncProfiles {
		summary := bundle.SummarizeProfileSync(syncRes, syncErr)
		status += fmt.Sprintf(", %d profile link(s)", summary.Linked+summary.Updated)
	}
	st.step = bundleStepSummary
	st.scroll = 0
	st.errMsg = ""
	a.setStatus(status, false)
	return a, nil
}

func (a *App) syncBundleProfiles() (*profilesync.Result, error) {
	home, err := bundleHomeDir()
	if err != nil {
		return nil, err
	}
	var off []string
	if choices, err := sharing.Load(a.srv.DataDir()); err == nil {
		off = choices.SkillsOff
	}
	return profilesync.SyncAll(profilesync.Options{
		DataDir:   a.srv.DataDir(),
		Home:      home,
		SkillsOff: off,
	})
}

func (st *bundleModalState) footerHints(a *App) []string {
	switch st.step {
	case bundleStepSummary:
		return []string{
			a.styles.KeyHint("j/k", "scroll"),
			a.styles.KeyHint("esc", "close"),
		}
	case bundleStepPreview:
		return []string{
			a.styles.KeyHint("j/k", "scroll"),
			a.styles.KeyHint("y", "apply"),
			a.styles.KeyHint("n", "cancel"),
			a.styles.KeyHint("esc", "edit"),
		}
	}
	enterDesc := "next"
	last := st.focus >= len(st.formRows())-1
	switch st.mode {
	case bundleModeExport:
		if last {
			enterDesc = "export"
		}
		return []string{
			a.styles.KeyHint("tab", "field"),
			a.styles.KeyHint("space", "toggle"),
			a.styles.KeyHint("enter", enterDesc),
			a.styles.KeyHint("esc", "close"),
		}
	case bundleModeInspect:
		if last {
			enterDesc = "inspect"
		}
		return []string{
			a.styles.KeyHint("tab", "field"),
			a.styles.KeyHint("enter", enterDesc),
			a.styles.KeyHint("esc", "close"),
		}
	case bundleModePull:
		if last {
			enterDesc = "pull"
		}
		if st.loading {
			return []string{a.styles.KeyHint("esc", "cancel")}
		}
		return []string{
			a.styles.KeyHint("tab", "field"),
			a.styles.KeyHint("space", "toggle"),
			a.styles.KeyHint("enter", enterDesc),
			a.styles.KeyHint("esc", "close"),
		}
	default:
		if last {
			enterDesc = "preview"
		}
		return []string{
			a.styles.KeyHint("tab", "field"),
			a.styles.KeyHint("space", "toggle"),
			a.styles.KeyHint("enter", enterDesc),
			a.styles.KeyHint("esc", "close"),
		}
	}
}

func (a *App) viewBundleModal() string {
	st := a.bundleModal
	if st == nil {
		return ""
	}
	cardW := clamp(a.width-8, 60, 100)
	innerW := cardW - 6
	switch st.step {
	case bundleStepPreview:
		return a.viewBundleLines(st, "Bundle Import Preview", cardW, innerW)
	case bundleStepSummary:
		return a.viewBundleLines(st, st.summaryTitle, cardW, innerW)
	default:
		return a.viewBundleForm(st, cardW, innerW)
	}
}

func (a *App) viewBundleForm(st *bundleModalState, cardW, innerW int) string {
	rows := st.formRows()
	title := "Bundle Export"
	switch st.mode {
	case bundleModeInspect:
		title = "Bundle Inspect"
	case bundleModeImport:
		title = "Bundle Import"
	case bundleModePull:
		title = "Bundle Pull"
	}
	contentMax := max(a.height-6, 8)
	warn := (st.mode == bundleModeExport || st.mode == bundleModePull) && (st.sections["logins"] || st.fullProfile)
	fixed := 2
	if warn {
		fixed++
	}
	if st.mode == bundleModePull {
		fixed += 2
	}
	if st.errMsg != "" {
		fixed++
	}
	rowsAvailable := max(min(contentMax-fixed, a.height-13), 3)
	start, end := 0, len(rows)
	if len(rows) > rowsAvailable {
		start = clamp(st.focus-rowsAvailable/2, 0, len(rows)-rowsAvailable)
		end = start + rowsAvailable
		arrows := ""
		if start > 0 {
			arrows += "↑"
		}
		if end < len(rows) {
			arrows += "↓"
		}
		title = fmt.Sprintf("%s  %d/%d %s", title, st.focus+1, len(rows), arrows)
	}

	lines := []string{
		a.styles.Title.Render(title),
		a.styles.Divider.Render(strings.Repeat("─", innerW)),
	}
	const labelW = 10
	for i := start; i < end; i++ {
		row := rows[i]
		focused := i == st.focus
		switch row.kind {
		case bundleRowPath, bundleRowURL, bundleRowKey, bundleRowPassphrase, bundleRowConfirm:
			prefix := a.surfaceText("  ")
			labelStyle := a.styles.Muted
			if focused {
				prefix = a.styles.Highlight.Render("> ")
				labelStyle = a.styles.Highlight
			}
			label := labelStyle.Render(bundlePadRight(row.label, labelW))
			var in textinput.Model
			switch row.kind {
			case bundleRowPath:
				in = st.pathInput
			case bundleRowURL:
				in = st.urlInput
			case bundleRowKey:
				in = st.keyInput
			case bundleRowPassphrase:
				in = st.passInput
			case bundleRowConfirm:
				in = st.confirmInput
			}
			in.Width = max(innerW-2-labelW-2, 8)
			lines = append(lines, prefix+label+a.surfaceText("  ")+in.View())
		default:
			text := ""
			switch row.kind {
			case bundleRowSection:
				box := "[ ]"
				if st.sections[row.section] {
					box = "[x]"
				}
				text = fmt.Sprintf("%s %s", box, row.label)
			case bundleRowFullProfile:
				box := "[ ]"
				if st.fullProfile {
					box = "[x]"
				}
				text = fmt.Sprintf("%s %s", box, row.label)
			case bundleRowConflict:
				text = "conflict mode: " + bundleConflictName(st.conflict)
			case bundleRowApplyMCP:
				box := "[ ]"
				if st.applyMCP {
					box = "[x]"
				}
				text = fmt.Sprintf("%s %s", box, row.label)
			case bundleRowSyncProfiles:
				box := "[ ]"
				if st.syncProfiles {
					box = "[x]"
				}
				text = fmt.Sprintf("%s %s", box, row.label)
			}
			if focused {
				lines = append(lines, a.styles.Selected.Width(innerW).Render(truncate("> "+text, innerW)))
			} else {
				lines = append(lines, a.surfaceText(truncate("  "+text, innerW)))
			}
		}
	}
	if st.mode == bundleModePull {
		if st.loading {
			lines = append(lines, a.styles.Highlight.Render(truncate("Pulling encrypted bundle...", innerW)))
		} else {
			lines = append(lines, a.styles.Muted.Render(truncate("Admin keys can run ACP/CLI agents on the host. Use HTTPS or loopback only.", innerW)))
		}
	}
	if warn {
		lines = append(lines, a.styles.StateWarn.Render(truncate("Warning: logins included (agent credentials). Keep it private.", innerW)))
	}
	if st.errMsg != "" {
		lines = append(lines, a.styles.StateErr.Render(truncate(st.errMsg, innerW)))
	}
	return a.styles.Modal.Width(cardW).Render(strings.Join(lines, "\n"))
}

func (a *App) viewBundleLines(st *bundleModalState, title string, cardW, innerW int) string {
	maxRows := a.bundleLinesScrollRows(st)
	total := len(st.lines)
	start := clamp(st.scroll, 0, max(total-maxRows, 0))
	end := min(start+maxRows, total)
	titleLine := title
	if total > maxRows {
		titleLine = fmt.Sprintf("%s  %d-%d/%d", title, start+1, end, total)
	}
	lines := []string{
		a.styles.Title.Render(titleLine),
		a.styles.Divider.Render(strings.Repeat("─", innerW)),
	}
	for _, l := range st.lines[start:end] {
		lines = append(lines, a.surfaceText(truncate(l, innerW)))
	}
	if st.errMsg != "" {
		lines = append(lines, a.styles.StateErr.Render(truncate(st.errMsg, innerW)))
	}
	return a.styles.Modal.Width(cardW).Render(strings.Join(lines, "\n"))
}

func bundlePadRight(s string, w int) string {
	n := w - len([]rune(s))
	if n <= 0 {
		return s
	}
	return s + strings.Repeat(" ", n)
}

func bundleExportSections(toggles map[string]bool, fullProfile bool) []string {
	out := make([]string, 0, len(bundle.ValidSections))
	for _, s := range bundle.ValidSections {
		if toggles[s] || (s == "logins" && fullProfile) {
			out = append(out, s)
		}
	}
	return out
}

func bundleSelectedSections(toggles map[string]bool) []string {
	out := make([]string, 0, len(bundle.ValidSections))
	for _, s := range bundle.ValidSections {
		if toggles[s] {
			out = append(out, s)
		}
	}
	return out
}

func bundleExportResultLines(path string, b *bundle.Bundle) []string {
	lines := []string{
		"Exported encrypted bundle to " + path,
		"Sections: " + strings.Join(b.Manifest.Sections, ", "),
		fmt.Sprintf("Files: %d (%d bytes)", len(b.Manifest.Files), bundleManifestBytes(b.Manifest)),
		fmt.Sprintf("Symlinks: %d", len(b.Manifest.Symlinks)),
	}
	if info, err := os.Stat(path); err == nil {
		lines = append(lines, fmt.Sprintf("Bundle size: %d bytes", info.Size()))
	}
	if bundleSectionIncluded(b.Manifest.Sections, "logins") {
		lines = append(lines, "Warning: logins are included; agent credential files are in this bundle. Keep it private.")
	}
	return lines
}

func bundleInspectLines(path string, b *bundle.Bundle) []string {
	m := b.Manifest
	mcpFiles := bundleMCPFiles(m)
	sectionSet := bundleSectionsSet(m.Sections)
	needsRelogin := bundleNeedsRelogin(m.AuthItems, sectionSet)
	manualNotes := make([]string, 0, len(mcpFiles)+1)
	for _, p := range mcpFiles {
		manualNotes = append(manualNotes, p+": MCP entries require manual follow-up; configuration is written separately and not imported automatically")
	}
	if len(mcpFiles) == 0 && sectionSet["mcp"] {
		manualNotes = append(manualNotes, "MCP entries require manual follow-up; configuration is written separately and not imported automatically")
	}
	lines := []string{
		"Bundle: " + path,
		fmt.Sprintf("Schema version: %d", m.SchemaVersion),
		"APX version: " + m.APXVersion,
		"Created at: " + m.CreatedAt.Format(time.RFC3339),
		fmt.Sprintf("Source: %s/%s (data dir: %s)", m.Source.OS, m.Source.Arch, m.Source.DataDirKind),
		"Sections: " + strings.Join(m.Sections, ", "),
		fmt.Sprintf("Files: %d (%d bytes)", len(m.Files), bundleManifestBytes(m)),
		fmt.Sprintf("Symlinks dereferenced: %d (of %d)", bundleDereferencedSymlinks(m), len(m.Symlinks)),
		fmt.Sprintf("Machine path warnings: %d", len(m.MachinePaths)),
	}
	for _, mp := range m.MachinePaths {
		line := fmt.Sprintf("  - %s%s: %s", mp.Field, bundleAccountSuffix(mp.Account), mp.Value)
		if mp.Note != "" {
			line += " (" + mp.Note + ")"
		}
		lines = append(lines, line)
	}
	lines = append(lines, fmt.Sprintf("Accounts needing re-login: %d", len(needsRelogin)))
	for _, item := range needsRelogin {
		lines = append(lines, fmt.Sprintf("  - %s (%s, %s)", item.Account, item.Backend, item.Kind))
	}
	lines = append(lines, fmt.Sprintf("Manual follow-up: %d", len(manualNotes)))
	for _, note := range manualNotes {
		lines = append(lines, "  - "+note)
	}
	return lines
}

func bundleImportPreviewLines(path string, b *bundle.Bundle, plan *bundle.ImportPlan, effective map[string]bool, mcpPlan *bundle.MCPPlan, applyMCP, syncProfiles bool) []string {
	lines := []string{
		"Bundle: " + path,
		"Sections: " + strings.Join(bundleOrderedSections(effective, b.Manifest.Sections), ", "),
		fmt.Sprintf("Creates: %d", plan.Creates()),
		fmt.Sprintf("Overwrites: %d", plan.Overwrites()),
		fmt.Sprintf("Skips: %d", plan.Skips()),
		fmt.Sprintf("Conflicts: %d", plan.Conflicts()),
	}
	var secretAccounts []string
	for _, item := range plan.Items {
		if item.Action == bundle.ActionSecret {
			secretAccounts = append(secretAccounts, item.Account)
		}
	}
	sort.Strings(secretAccounts)
	secretLine := fmt.Sprintf("Secrets to re-seal: %d", len(secretAccounts))
	if len(secretAccounts) > 0 {
		secretLine += " (" + strings.Join(secretAccounts, ", ") + ")"
	}
	lines = append(lines, secretLine)

	lines = append(lines, fmt.Sprintf("Machine path warnings: %d", len(plan.MachinePaths)))
	for _, mp := range plan.MachinePaths {
		line := fmt.Sprintf("  - %s%s: %s", mp.Field, bundleAccountSuffix(mp.Account), mp.Value)
		if mp.Note != "" {
			line += " (" + mp.Note + ")"
		}
		lines = append(lines, line)
	}
	relogin := bundleNeedsRelogin(plan.AuthItems, effective)
	lines = append(lines, fmt.Sprintf("Accounts needing re-login: %d", len(relogin)))
	for _, item := range relogin {
		lines = append(lines, fmt.Sprintf("  - %s (%s, %s)", item.Account, item.Backend, item.Kind))
	}
	lines = append(lines, fmt.Sprintf("Manual MCP notes: %d", len(plan.ManualNotes)))
	for _, note := range plan.ManualNotes {
		lines = append(lines, "  - "+note)
	}
	if plan.Manual() > 0 && !applyMCP {
		lines = append(lines, "MCP entries require manual follow-up unless apply MCP configs is on.")
	}
	lines = append(lines, mcpPlan.Lines(applyMCP)...)
	if syncProfiles {
		lines = append(lines, "Profile sync after import: on")
	} else {
		lines = append(lines, "Profile sync after import: off")
	}
	return lines
}

func bundleImportResultLines(res *bundle.ImportResult, mcpRes *bundle.MCPApplyResult, syncEnabled bool, syncRes *profilesync.Result, syncErr error) []string {
	lines := []string{
		"Import complete.",
		fmt.Sprintf("Applied: %d file(s)", res.Applied),
		fmt.Sprintf("Skipped: %d file(s)", res.Skipped),
		fmt.Sprintf("Secrets re-sealed: %d", res.SecretsApplied),
	}
	if len(res.Backups) == 0 {
		lines = append(lines, "Backups: none")
	} else {
		lines = append(lines, fmt.Sprintf("Backups: %d", len(res.Backups)))
		for _, backup := range res.Backups {
			lines = append(lines, "  - "+backup)
		}
	}
	for _, warning := range res.Warnings {
		lines = append(lines, "Warning: "+warning)
	}
	if mcpRes != nil {
		lines = append(lines, bundle.MCPResultLines(mcpRes, true)...)
	}
	if syncEnabled {
		summary := bundle.SummarizeProfileSync(syncRes, syncErr)
		lines = append(lines, bundle.ProfileSyncLines(summary, true, syncErr)...)
	}
	lines = append(lines, "Restart apx to load imported config and secrets.")
	return lines
}

func bundleSectionsSet(sections []string) map[string]bool {
	out := make(map[string]bool, len(sections))
	for _, s := range sections {
		out[s] = true
	}
	return out
}

func bundleSectionIncluded(sections []string, want string) bool {
	for _, s := range sections {
		if s == want {
			return true
		}
	}
	return false
}

func bundleManifestBytes(m bundle.Manifest) int64 {
	var total int64
	for _, f := range m.Files {
		total += f.Size
	}
	return total
}

func bundleDereferencedSymlinks(m bundle.Manifest) int {
	n := 0
	for _, s := range m.Symlinks {
		if s.DereferencedFrom != "" {
			n++
		}
	}
	return n
}

func bundleMCPFiles(m bundle.Manifest) []string {
	var out []string
	for _, f := range m.Files {
		if f.Section == "mcp" {
			out = append(out, f.Path)
		}
	}
	return out
}

func bundleAccountSuffix(account string) string {
	if account == "" {
		return ""
	}
	return " (" + account + ")"
}

func bundleNeedsRelogin(items []bundle.AuthItem, sections map[string]bool) []bundle.AuthItem {
	out := make([]bundle.AuthItem, 0)
	for _, item := range items {
		switch item.Kind {
		case "portable_api_key":
			continue
		case "file_login":
			if sections["logins"] {
				continue
			}
			out = append(out, item)
		default:
			out = append(out, item)
		}
	}
	return out
}

func bundleEffectiveSections(manifestSections, requested []string) map[string]bool {
	out := make(map[string]bool)
	if len(requested) == 0 {
		for _, s := range manifestSections {
			out[s] = true
		}
		return out
	}
	wanted := bundleSectionsSet(requested)
	for _, s := range manifestSections {
		if wanted[s] {
			out[s] = true
		}
	}
	return out
}

func bundleOrderedSections(set map[string]bool, order []string) []string {
	out := make([]string, 0, len(set))
	seen := make(map[string]bool, len(set))
	for _, s := range order {
		if set[s] && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, s := range bundle.ValidSections {
		if set[s] && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
