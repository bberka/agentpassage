package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/atotto/clipboard"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/bberka/agentpassage/internal/agylogin"
	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/connect"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/health"
	"github.com/bberka/agentpassage/internal/hostauth"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/quota"
	"github.com/bberka/agentpassage/internal/service"
	"github.com/bberka/agentpassage/internal/sharing"
)

type Screen int

const (
	ScreenDashboard Screen = iota
	ScreenAccounts
	ScreenModels
	ScreenRouting
	ScreenLogs
	ScreenUsage
	ScreenSettings
)

var screenNames = []string{
	"1 Dashboard",
	"2 Accounts",
	"3 Models",
	"4 Routing",
	"5 Logs",
	"6 Usage",
	"7 Settings",
}

type modalKind int

const (
	modalNone modalKind = iota
	modalHelp
	modalWelcome
	modalHostAuth
	modalAddAccount
	modalEditAccount
	modalAccountModels
	modalInstalling
	modalLoginPrompt
	modalConnect
	modalService
	modalAPIKeys
	modalRemoteGuide
	modalConfirm
	modalMenu
	modalSubStrategyWarn
	modalEditText
	modalPermission
	modalTools
	modalLimits
	modalFreeSources
	modalDeviceSetup
	modalUpdate
	modalInfo
	modalBundle
)

type tickMsg time.Time
type logEntryMsg logbuf.Entry
type permReqMsg backend.PermissionRequest

type testResultMsg struct {
	accountID       string
	models          []string
	labels          map[string]string
	efforts         map[string][]string
	effortsComplete bool
	meta            map[string]config.ModelMeta
	err             error
}

type loginDoneMsg struct {
	accountID string
	err       error
}

type registrySyncMsg struct {
	count int
	err   error
}

type healthCheckDoneMsg struct {
	report health.Report
	err    error
}

type quotaRefreshDoneMsg struct {
	report quota.Report
	err    error
}

// App is the root Bubble Tea model for apx.
type App struct {
	srv      *gateway.Server
	styles   Styles
	width    int
	height   int
	spinTick int

	screen Screen
	modal  modalKind

	limitsEditor *limitsEditorState
	deviceSetup  *deviceSetupState
	updater      *updateModalState
	bundleModal  *bundleModalState

	toolChoices   sharing.Choices
	toolItems     []sharing.Item
	toolOn        []bool
	toolTitle     string
	toolCursor    int
	toolSearch    textinput.Model
	toolSearching bool

	freeRows    []descriptors.FreeSourceStatus
	freeCursor  int
	freeConfirm bool

	statusMsg string
	statusErr bool

	filtering   bool
	filterInput textinput.Model
	filterText  string

	revealKey bool

	acctCursor       int
	modelCursor      int
	showHidden       bool
	routingCursor    int
	logCursor        int
	logLevel         string
	logInspect       bool
	usageShow14d     bool
	usageView        usageViewKind
	usagePeriod      string
	usageQuotaOffset int
	settingCursor    int

	// Welcome / ACP Registry Detect & Install modal
	detected            []descriptors.DetectedCLI
	detectCursor        int
	detectSelected      map[string]bool
	detectSearch        textinput.Model
	detectSearching     bool
	detectInstalledOnly bool

	// Detected Host Logins (copy/reuse/re-authenticate confirmation modal)
	hostAuthItems    []hostauth.DetectedLogin
	hostAuthSelected map[string]bool
	hostAuthCursor   int
	hostAuthFromInit bool
	hostAuthTargets  map[string]string // optional backend -> existing account ID created in Setup

	// Connect CLI / T3 Code modal
	connectTargets       []connect.Target
	connectCursor        int
	connectSearch        textinput.Model
	connectSearching     bool
	connectConfirmAction string // "", "connect", "disconnect", "disconnect_all"
	connectConfirmTarget connect.Target

	// API Keys modal cursor
	keyCursor int

	// Cached OS background service status (refreshed asynchronously)
	svcStatus service.StatusInfo

	// Live in-app ACP installer
	installer *installState

	// Pre-login confirmation target
	loginTarget *config.AccountConfig

	// Add Account wizard
	addStep       int
	addKind       string
	addBackend    string
	addListCur    int
	addSearch     textinput.Model
	addSearching  bool
	addFocus      int
	addInputs     []textinput.Model
	addAuthStyle  string
	addACPHarness string
	addTesting    bool

	// Interactive Model Picker & Account Editor modals
	modelPicker *modelPickerState
	acctEditor  *accountEditorState

	// Generic single-line text edit modal
	editTitle       string
	editHint        string
	editInput       textinput.Model
	editOnSubmit    func(val string) error
	editOnSubmitCmd func(val string) (tea.Cmd, error)

	// Action menu opened with enter
	menu *menuState

	// Yes/no window before a delete or a bulk change
	confirmTitle  string
	confirmText   string
	confirmYes    string
	confirmRun    func() tea.Cmd
	confirmReturn modalKind

	// Read-only scrollable text modal (doctor, explain route, bench, export env)
	infoTitle     string
	infoBody      string
	infoCopyLabel string
	infoCopyValue string
	infoScroll    int

	// Load-balancing strategy confirmation / subscription ban-risk warning
	warnRuleIdx  int
	warnStrategy string
	warnHasSub   bool

	// Live permission approval prompt
	activePerm *backend.PermissionRequest
	permCh     chan backend.PermissionRequest

	// Live log subscription
	logSubID int
	logSubCh <-chan logbuf.Entry
}

func New(srv *gateway.Server) *App {
	cfg := srv.Config()
	fi := textinput.New()
	fi.Prompt = ""
	fi.Placeholder = "type to filter..."
	fi.CharLimit = 64

	ds := textinput.New()
	ds.Prompt = ""
	ds.Placeholder = "search 45+ ACP agents (codex, claude, cursor, opencode, cline, muse...)"
	ds.CharLimit = 64

	as := textinput.New()
	as.Prompt = ""
	as.Placeholder = "search providers (openai, openrouter, claude, codex, custom...)"
	as.CharLimit = 64

	cs := textinput.New()
	cs.Prompt = ""
	cs.Placeholder = "search IDEs & CLIs (t3, cursor, zed, vscode, claude, codex...)"
	cs.CharLimit = 64

	ei := textinput.New()
	ei.Prompt = ""
	ei.CharLimit = 256

	subID, subCh := srv.Logs().Subscribe()

	a := &App{
		srv:            srv,
		width:          100,
		height:         30,
		screen:         ScreenDashboard,
		filterInput:    fi,
		detectSearch:   ds,
		addSearch:      as,
		connectSearch:  cs,
		editInput:      ei,
		detectSelected: make(map[string]bool),
		permCh:         make(chan backend.PermissionRequest, 8),
		logSubID:       subID,
		logSubCh:       subCh,
	}
	a.applyTheme(cfg.UI.Theme)

	srv.ACP().SetPermissionHandler(func(ctx context.Context, req backend.PermissionRequest) backend.PermissionDecision {
		req.ReplyCh = make(chan backend.PermissionDecision, 1)
		select {
		case a.permCh <- req:
		case <-ctx.Done():
			return backend.PermissionDecision{Approved: false}
		}
		select {
		case dec := <-req.ReplyCh:
			return dec
		case <-ctx.Done():
			return backend.PermissionDecision{Approved: false}
		}
	})

	if !cfg.UI.OnboardingComplete && len(cfg.Accounts) == 0 {
		a.openWelcome()
	} else if !cfg.UI.HostAuthPromptDismissed {
		a.openStartupHostAuthIfNeeded("")
	}

	a.reviewNewTools()
	return a
}

// applyTheme updates the TUI styles and restyles all text inputs so they pick
// up the active theme's foreground, placeholder, and surface background.
func (a *App) applyTheme(theme string) {
	a.styles = NewStyles(theme)
	a.styles.StyleTextInput(&a.filterInput)
	a.styles.StyleTextInput(&a.detectSearch)
	a.styles.StyleTextInput(&a.addSearch)
	a.styles.StyleTextInput(&a.connectSearch)
	a.styles.StyleTextInput(&a.editInput)
	a.styles.StyleTextInput(&a.toolSearch)
	for i := range a.addInputs {
		a.styles.StyleTextInput(&a.addInputs[i])
	}
	if a.acctEditor != nil {
		for i := range a.acctEditor.inputs {
			a.styles.StyleTextInput(&a.acctEditor.inputs[i])
		}
	}
	if a.limitsEditor != nil {
		for i := range a.limitsEditor.inputs {
			a.styles.StyleTextInput(&a.limitsEditor.inputs[i])
		}
	}
	if a.modelPicker != nil {
		a.styles.StyleTextInput(&a.modelPicker.searchInput)
		a.styles.StyleTextInput(&a.modelPicker.addInput)
		a.styles.StyleTextInput(&a.modelPicker.effortInput)
	}
	if a.bundleModal != nil {
		a.bundleModal.styleInputs(a)
	}
}

func (a *App) Close() {
	if a.installer != nil && a.installer.cancel != nil {
		a.installer.cancel()
	}
	if a.updater != nil && a.updater.cancel != nil {
		a.updater.cancel()
	}
	if a.bundleModal != nil {
		a.bundleModal.clearSecrets()
	}
	a.srv.Logs().Unsubscribe(a.logSubID)
	a.srv.ACP().SetPermissionHandler(nil)
}

func (a *App) Init() tea.Cmd {
	return tea.Batch(
		tickCmd(),
		waitLogCmd(a.logSubCh),
		waitPermCmd(a.permCh),
		a.refreshServiceCmd(),
	)
}

func tickCmd() tea.Cmd {
	return tea.Tick(150*time.Millisecond, func(t time.Time) tea.Msg {
		return tickMsg(t)
	})
}

func waitLogCmd(ch <-chan logbuf.Entry) tea.Cmd {
	return func() tea.Msg {
		e, ok := <-ch
		if !ok {
			return nil
		}
		return logEntryMsg(e)
	}
}

func waitPermCmd(ch <-chan backend.PermissionRequest) tea.Cmd {
	return func() tea.Msg {
		req, ok := <-ch
		if !ok {
			return nil
		}
		return permReqMsg(req)
	}
}

func (a *App) setStatus(msg string, isErr bool) {
	a.statusMsg = msg
	a.statusErr = isErr
}

// Tests replace these so they don't touch the desktop.
var (
	clipboardWrite = clipboard.WriteAll
	openBrowser    = openBrowserOS
)

func (a *App) copyToClipboard(label, text string) {
	if err := clipboardWrite(text); err != nil {
		a.setStatus(fmt.Sprintf("%s ready (clipboard unavailable)", label), false)
		return
	}
	a.setStatus(fmt.Sprintf("Copied %s to clipboard", label), false)
}

func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		a.width = max(msg.Width, 60)
		a.height = max(msg.Height, 18)
		return a, nil

	case tickMsg:
		a.spinTick++
		var cmds []tea.Cmd
		cmds = append(cmds, tickCmd())
		if a.srv.Attached() && a.spinTick%10 == 0 {
			cmds = append(cmds, a.syncDaemonCmd())
		}
		if a.spinTick%35 == 0 {
			cmds = append(cmds, a.refreshServiceCmd())
		}
		return a, tea.Batch(cmds...)

	case serviceStatusMsg:
		a.svcStatus = service.StatusInfo(msg)
		return a, nil

	case logEntryMsg:
		return a, waitLogCmd(a.logSubCh)

	case installEventMsg:
		return a.handleInstallEvent(msg)

	case updateEventMsg:
		return a.handleUpdateEvent(msg)

	case registrySyncMsg:
		if msg.err != nil {
			a.setStatus("Registry sync failed: "+msg.err.Error(), true)
			return a, nil
		}
		reg, _ := descriptors.LoadRegistry(a.srv.DataDir())
		a.srv.ACP().SetRegistry(reg)
		a.detected = reg.DetectInstalled()
		a.setStatus(fmt.Sprintf("Synced official ACP registry (%d agents)", msg.count), false)
		return a, nil

	case permReqMsg:
		req := backend.PermissionRequest(msg)
		a.activePerm = &req
		a.modal = modalPermission
		return a, waitPermCmd(a.permCh)

	case fetchModelsMsg:
		if a.modelPicker != nil && (a.modelPicker.accountID == "" || a.modelPicker.accountID == msg.accountID) {
			a.modelPicker.loading = false
			if msg.err != nil {
				a.modelPicker.fetchErr = msg.err.Error()
				a.setStatus("Model fetch failed: "+msg.err.Error(), true)
			} else {
				a.modelPicker.fetchErr = ""
				a.modelPicker.mergeDiscovered(msg.models)
				a.modelPicker.mergeMeta(msg.meta)
				a.modelPicker.mergeEfforts(msg.efforts)
				if suffix := a.modelPicker.preselectSuffix; suffix != "" {
					a.modelPicker.preselectOnly(msg.models, suffix)
				}
				a.setStatus(fmt.Sprintf("Loaded %d models (%d enabled)", len(a.modelPicker.models), a.modelPicker.enabledCount()), false)
			}
			return a, nil
		}
		// If the user saved & closed the wizard/picker before the fetch returned, still merge discovered models!
		if msg.err == nil && msg.accountID != "" && len(msg.models) > 0 {
			cfg := a.srv.Config()
			if acct := cfg.FindAccount(msg.accountID); acct != nil {
				acct.MergeDiscoveredModels(msg.models, cfg.Accounts...)
				acct.MergeModelMeta(msg.meta)
				acct.MergeModelEfforts(msg.efforts)
				_ = a.srv.ReloadConfig(cfg)
				a.setStatus(fmt.Sprintf("Loaded %d models for %s/%s (%d enabled)", len(acct.AvailableModels), acct.Backend, acct.Name, len(acct.Models)), false)
			}
		}
		return a, nil

	case fetchAllModelsMsg:
		if len(msg.errors) > 0 && msg.updatedAccounts == 0 {
			a.setStatus("Model fetch failed: "+strings.Join(msg.errors, "; "), true)
		} else if msg.warning != "" {
			a.setStatus(msg.warning, true)
		} else {
			a.setStatus(fmt.Sprintf("Loaded %d models across %d account(s)", msg.totalModels, msg.updatedAccounts), false)
		}
		return a, nil

	case testResultMsg:
		a.addTesting = false
		if msg.err != nil {
			a.setStatus("Test failed: "+msg.err.Error(), true)
			return a, nil
		}
		cfg := a.srv.Config()
		if acct := cfg.FindAccount(msg.accountID); acct != nil {
			acct.MergeModelMeta(msg.meta)
			if len(msg.labels) > 0 {
				acct.MergeModelLabels(msg.labels)
			}
			if acct.Kind == config.KindACP && msg.effortsComplete {
				acct.ReplaceModelEfforts(msg.efforts)
			} else if len(msg.efforts) > 0 {
				acct.MergeModelEfforts(msg.efforts)
			}
			if len(msg.models) > 0 {
				acct.MergeDiscoveredModels(msg.models, cfg.Accounts...)
			}
			if acct.DisabledReason != "" {
				acct.Enabled = true
				acct.DisabledReason = ""
			}
			a.srv.Pool().ClearHealth(acct.ID)
			_ = a.srv.ReloadConfig(cfg)
			if acct.Kind == config.KindACP && len(acct.CustomCommand) == 0 {
				if warning := a.srv.Registry().AdapterWarning(acct.Backend); warning != "" {
					a.setStatus(warning, true)
					return a, nil
				}
			}
			a.setStatus(fmt.Sprintf("Account %s OK (%d enabled / %d total models)", acct.Name, len(acct.Models), len(acct.AvailableModels)), false)
		} else {
			a.setStatus(fmt.Sprintf("Connection OK (%d models)", len(msg.models)), false)
		}
		return a, nil

	case loginDoneMsg:
		// The login ran in the terminal, outside the menu that started it. Return
		// to the Accounts screen with that menu closed, so the result is visible.
		a.menu = nil
		a.modal = modalNone
		a.switchScreen(ScreenAccounts)
		if msg.err != nil {
			a.setStatus("Login exited: "+msg.err.Error(), true)
		} else {
			a.srv.ACP().StopAccount(msg.accountID)
			a.srv.Pool().ClearHealth(msg.accountID)
			cfg := a.srv.Config()
			if acct := cfg.FindAccount(msg.accountID); acct != nil {
				// One Google account lives on one profile only. The fresh sign-in wins;
				// other profiles still holding it are stale copies and are signed out.
				if evicted := agylogin.EvictDuplicates(a.srv.DataDir(), cfg.Accounts, *acct); len(evicted) > 0 {
					a.srv.Pool().RefreshLogins()
					a.setStatus(fmt.Sprintf("%s/%s signed in. Signed out %s, which held the same Google account.", acct.Backend, acct.Name, strings.Join(evicted, ", ")), false)
				}
				acct.Enabled = true
				acct.DisabledReason = ""
				_ = a.srv.ReloadConfig(cfg)
				a.srv.Pool().RefreshLogins()
				a.setStatus("Login finished for "+acct.Backend+"/"+acct.Name+" — testing & fetching models...", false)
				return a, a.testAccountCmd(*acct)
			}
			a.setStatus("Login finished. Test the account from the Accounts screen.", false)
		}
		return a, nil

	case healthCheckDoneMsg:
		if msg.err != nil {
			a.setStatus("Health check failed: "+msg.err.Error(), true)
			return a, nil
		}
		rep := msg.report
		if rep.UnhealthyCount > 0 {
			a.setStatus(fmt.Sprintf("Health check: %d/%d healthy, %d unhealthy/degraded", rep.HealthyCount, rep.TotalCount, rep.UnhealthyCount), true)
		} else {
			a.setStatus(fmt.Sprintf("Health check: %d/%d accounts healthy", rep.HealthyCount, rep.TotalCount), false)
		}
		return a, nil

	case quotaRefreshDoneMsg:
		if msg.err != nil {
			a.setStatus("Quota refresh failed: "+msg.err.Error(), true)
			return a, nil
		}
		live := 0
		for _, q := range msg.report.Accounts {
			if strings.HasSuffix(q.Source, "-live") {
				live++
			}
		}
		a.setStatus(fmt.Sprintf("Updated subscription limits (%d live / %d accounts)", live, len(msg.report.Accounts)), false)
		return a, nil

	case deviceSetupFetchedMsg:
		return a.handleDeviceSetupFetched(msg)

	case bundlePullDoneMsg:
		return a.handleBundlePullDone(msg)

	case deviceSetupKeysMsg:
		return a.handleDeviceSetupKeys(msg)

	case deviceSetupRemoteMsg:
		return a.handleDeviceSetupRemote(msg)

	case benchDoneMsg:
		if msg.err != nil {
			a.setStatus("Benchmark failed: "+msg.err.Error(), true)
			a.openInfoModal("Benchmark Failed", fmt.Sprintf("Model: %s\nError: %s", msg.model, msg.err.Error()), "", "")
			return a, nil
		}
		body := fmt.Sprintf("Model:  %s\nTTFT:   %dms\nTotal:  %dms\nSpeed:  ~%.1f tok/s", msg.model, msg.ttft.Milliseconds(), msg.total.Milliseconds(), msg.estTPS)
		a.openInfoModal("Benchmark Result", body, "", "")
		a.setStatus(fmt.Sprintf("Bench %s: TTFT %dms, total %dms, ~%.1f tok/s", msg.model, msg.ttft.Milliseconds(), msg.total.Milliseconds(), msg.estTPS), false)
		return a, nil

	case localImportDoneMsg:
		if msg.err != nil {
			a.setStatus("Local server scan failed: "+msg.err.Error(), true)
			return a, nil
		}
		if len(msg.hits) == 0 {
			a.setStatus("No local model servers found (Ollama, LM Studio, llama.cpp, vLLM)", false)
			return a, nil
		}
		cfg := a.srv.Config()
		var lines []string
		totalModels := 0
		for _, hit := range msg.hits {
			totalModels += len(hit.models)
			id := config.SanitizeSlug(hit.backend + "-" + hit.name)
			if existing := cfg.FindAccount(id); existing != nil {
				existing.BaseURL = hit.baseURL
				existing.AuthStyle = config.AuthNone
				existing.MergeDiscoveredModels(hit.models, cfg.Accounts...)
			} else {
				cfg.Accounts = append(cfg.Accounts, config.AccountConfig{
					ID:              id,
					Name:            hit.name,
					Kind:            config.KindAPIKey,
					Backend:         hit.backend,
					Enabled:         true,
					BaseURL:         hit.baseURL,
					AuthStyle:       config.AuthNone,
					Models:          hit.models,
					AvailableModels: append([]string(nil), hit.models...),
					ExposeMode:      config.ExposePool,
					MaxConcurrency:  4,
				})
			}
			lines = append(lines, fmt.Sprintf("%s/%s (%s): %d model(s)\n  %s", hit.backend, hit.name, hit.baseURL, len(hit.models), strings.Join(hit.models, ", ")))
		}
		_ = a.srv.ReloadConfig(cfg)
		a.openInfoModal("Imported Local Servers", strings.Join(lines, "\n\n"), "", "")
		a.setStatus(fmt.Sprintf("Imported %d local server(s), %d model(s)", len(msg.hits), totalModels), false)
		return a, nil

	case explainRouteDoneMsg:
		if msg.err != nil {
			a.setStatus("Explain route failed: "+msg.err.Error(), true)
			return a, nil
		}
		a.openInfoModal("Route Explanation", formatRouteExplanation(msg.ex), "", "")
		return a, nil

	case tea.KeyMsg:
		if msg.String() == "ctrl+c" {
			return a, tea.Quit
		}

		if a.modal != modalNone {
			// Setup screens end by asking which of the found tools to share.
			prev := a.modal
			model, cmd := a.updateModal(msg)
			if prev == modalWelcome || prev == modalHostAuth || prev == modalAddAccount || prev == modalLoginPrompt {
				a.reviewNewTools()
			}
			// A window opened from the action menu goes back to it, refreshed.
			if a.menu != nil && a.modal == modalNone {
				a.returnToMenu()
			}
			return model, cmd
		}

		if a.filtering {
			switch msg.String() {
			case "esc", "enter":
				a.filtering = false
				a.filterText = strings.TrimSpace(a.filterInput.Value())
				a.filterInput.Blur()
				return a, nil
			default:
				var cmd tea.Cmd
				a.filterInput, cmd = a.filterInput.Update(msg)
				a.filterText = strings.TrimSpace(a.filterInput.Value())
				return a, cmd
			}
		}

		switch msg.String() {
		case "?":
			a.modal = modalHelp
			return a, nil
		case "q":
			if a.screen != ScreenDashboard {
				a.screen = ScreenDashboard
				a.clearFilter()
				return a, nil
			}
			return a, tea.Quit
		case "/":
			if a.screen == ScreenAccounts || a.screen == ScreenModels || a.screen == ScreenRouting || a.screen == ScreenLogs || a.screen == ScreenUsage || a.screen == ScreenSettings {
				a.filtering = true
				a.filterInput.Focus()
				return a, textinput.Blink
			}
		case "i", "W":
			if a.screen == ScreenDashboard || a.screen == ScreenAccounts {
				a.openWelcome()
				return a, nil
			}
		case "f":
			if a.screen == ScreenDashboard || a.screen == ScreenAccounts {
				a.openFreeSources()
				return a, nil
			}
		case "C":
			a.openConnectModal()
			return a, nil
		case "S":
			if a.screen == ScreenDashboard {
				return a, a.openServiceModal()
			}
		case "T":
			if a.screen == ScreenDashboard || a.screen == ScreenAccounts {
				return a, a.healthCheckAll()
			}
		case "U":
			if a.screen == ScreenDashboard || a.screen == ScreenAccounts {
				a.openUpdateModal()
				return a, nil
			}
		case "1":
			a.switchScreen(ScreenDashboard)
			return a, nil
		case "2":
			a.switchScreen(ScreenAccounts)
			return a, nil
		case "3":
			a.switchScreen(ScreenModels)
			return a, nil
		case "4":
			a.switchScreen(ScreenRouting)
			return a, nil
		case "5":
			a.switchScreen(ScreenLogs)
			return a, nil
		case "6":
			a.switchScreen(ScreenUsage)
			return a, nil
		case "7":
			a.switchScreen(ScreenSettings)
			return a, nil
		case "tab":
			a.switchScreen(Screen((int(a.screen) + 1) % len(screenNames)))
			return a, nil
		case "shift+tab":
			a.switchScreen(Screen((int(a.screen) + len(screenNames) - 1) % len(screenNames)))
			return a, nil
		}

		switch a.screen {
		case ScreenDashboard:
			return a.updateDashboard(msg)
		case ScreenAccounts:
			return a.updateAccounts(msg)
		case ScreenModels:
			return a.updateModels(msg)
		case ScreenRouting:
			return a.updateRouting(msg)
		case ScreenLogs:
			return a.updateLogs(msg)
		case ScreenUsage:
			return a.updateUsage(msg)
		case ScreenSettings:
			return a.updateSettings(msg)
		}
	}

	return a, nil
}

func (a *App) switchScreen(s Screen) {
	a.screen = s
	a.clearFilter()
}

func (a *App) clearFilter() {
	a.filtering = false
	a.filterText = ""
	a.filterInput.SetValue("")
	a.filterInput.Blur()
}

func (a *App) updateModal(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch a.modal {
	case modalHelp:
		if msg.String() == "?" || msg.String() == "q" || msg.String() == "esc" || msg.String() == "enter" {
			a.modal = modalNone
		}
		return a, nil

	case modalWelcome:
		return a.updateWelcomeModal(msg)

	case modalHostAuth:
		return a.updateHostAuthModal(msg)

	case modalInstalling:
		return a.updateInstallModal(msg)

	case modalAddAccount:
		return a.updateAddAccountModal(msg)

	case modalEditAccount:
		return a.updateAccountEditorModal(msg)

	case modalAccountModels:
		return a.updateAccountModelsModal(msg)

	case modalLoginPrompt:
		return a.updateLoginPromptModal(msg)

	case modalTools:
		return a.updateToolsModal(msg)

	case modalFreeSources:
		return a.updateFreeSourcesModal(msg)

	case modalDeviceSetup:
		return a.updateDeviceSetupModal(msg)
	case modalUpdate:
		return a.updateUpdateModal(msg)

	case modalLimits:
		return a.updateLimitsModal(msg)

	case modalConnect:
		return a.updateConnectModal(msg)

	case modalService:
		return a.updateServiceModal(msg)

	case modalAPIKeys:
		return a.updateKeysModal(msg)

	case modalRemoteGuide:
		return a.updateRemoteModal(msg)

	case modalConfirm:
		return a.updateConfirm(msg)

	case modalMenu:
		return a.updateMenu(msg)

	case modalInfo:
		return a.updateInfoModal(msg)

	case modalBundle:
		return a.updateBundleModal(msg)

	case modalSubStrategyWarn:
		switch msg.String() {
		case "y", "Y":
			cfg := a.srv.Config()
			if a.warnRuleIdx >= 0 && a.warnRuleIdx < len(cfg.Routing) {
				cfg.Routing[a.warnRuleIdx].Strategy = a.warnStrategy
				if a.warnHasSub {
					cfg.Routing[a.warnRuleIdx].SubscriptionWarningAcked = true
				}
				_ = a.srv.ReloadConfig(cfg)
				if a.warnHasSub {
					a.setStatus("Enabled "+a.warnStrategy+" (subscription ban-risk warning acknowledged)", false)
				} else {
					a.setStatus("Enabled "+a.warnStrategy+" for API-key rule", false)
				}
			}
			a.modal = modalNone
		case "f", "F":
			cfg := a.srv.Config()
			if a.warnRuleIdx >= 0 && a.warnRuleIdx < len(cfg.Routing) {
				cfg.Routing[a.warnRuleIdx].Strategy = config.StrategyFailover
				_ = a.srv.ReloadConfig(cfg)
				a.setStatus("Kept primary-first failover strategy", false)
			}
			a.modal = modalNone
		case "n", "N", "q", "esc":
			a.modal = modalNone
		}
		return a, nil

	case modalEditText:
		switch msg.String() {
		case "esc":
			a.modal = modalNone
			return a, nil
		case "enter":
			val := strings.TrimSpace(a.editInput.Value())
			fn := a.editOnSubmit
			fnCmd := a.editOnSubmitCmd
			a.editOnSubmit = nil
			a.editOnSubmitCmd = nil
			a.modal = modalNone
			if fnCmd != nil {
				cmd, err := fnCmd(val)
				if err != nil {
					a.setStatus(err.Error(), true)
					return a, nil
				}
				return a, cmd
			}
			if fn != nil {
				if err := fn(val); err != nil {
					a.setStatus(err.Error(), true)
				}
			}
			return a, nil
		default:
			var cmd tea.Cmd
			a.editInput, cmd = a.editInput.Update(msg)
			return a, cmd
		}

	case modalPermission:
		if a.activePerm == nil {
			a.modal = modalNone
			return a, nil
		}
		switch msg.String() {
		case "y", "Y", "a":
			a.activePerm.ReplyCh <- backend.PermissionDecision{Approved: true}
			a.activePerm = nil
			a.modal = modalNone
			a.setStatus("Approved ACP tool permission", false)
		case "n", "N", "d", "esc", "q":
			a.activePerm.ReplyCh <- backend.PermissionDecision{Approved: false}
			a.activePerm = nil
			a.modal = modalNone
			a.setStatus("Denied ACP tool permission", false)
		}
		return a, nil
	}
	return a, nil
}

func (a *App) openEditModal(title, hint, initial string, onSubmit func(string) error) tea.Cmd {
	a.editTitle = title
	a.editHint = hint
	a.editInput.SetValue(initial)
	a.editInput.CursorEnd()
	a.editInput.Focus()
	a.editOnSubmit = onSubmit
	a.editOnSubmitCmd = nil
	a.modal = modalEditText
	return textinput.Blink
}

func (a *App) openEditModalCmd(title, hint, initial string, onSubmit func(string) (tea.Cmd, error)) tea.Cmd {
	a.editTitle = title
	a.editHint = hint
	a.editInput.SetValue(initial)
	a.editInput.CursorEnd()
	a.editInput.Focus()
	a.editOnSubmit = nil
	a.editOnSubmitCmd = onSubmit
	a.modal = modalEditText
	return textinput.Blink
}

func (a *App) renderTopBar() string {
	brand := a.styles.Brand.Render("◆ apx")

	tabs := make([]string, 0, len(screenNames))
	compact := a.width < 94
	for i, name := range screenNames {
		label := name
		if compact {
			parts := strings.SplitN(name, " ", 2)
			label = parts[0] + ":" + parts[1][:min(len(parts[1]), 4)]
		}
		if Screen(i) == a.screen {
			tabs = append(tabs, a.styles.TabActive.Render(label))
		} else {
			tabs = append(tabs, a.styles.TabInactive.Render(label))
		}
	}
	left := brand + " " + strings.Join(tabs, "")

	right := a.styles.PillStopped.Render("○ stopped")
	if a.srv.Running() {
		label := "● " + a.srv.Addr()
		if a.srv.Attached() {
			label += " (attached)"
		}
		right = a.styles.PillRunning.Render(label)
	}

	gap := max(a.width-lipgloss.Width(left)-lipgloss.Width(right)-2, 1)
	line := left + strings.Repeat(" ", gap) + right
	return a.styles.TopBar.Width(a.width).Render(line)
}

func (a *App) renderBanners() []string {
	var out []string
	for _, ban := range a.srv.LiveBanners() {
		out = append(out, a.styles.BannerCrit.Width(a.width).Render(fmt.Sprintf("! %s: %s", ban.AccountName, ban.Message)))
	}
	if a.srv.Secrets().UsingFileFallback() {
		out = append(out, a.styles.BannerWarn.Width(a.width).Render("Keychain unavailable — API keys stored in 0600 file ("+a.srv.DataDir()+"/secrets.json)"))
	}
	if a.filtering || a.filterText != "" {
		if a.filtering {
			out = append(out, " "+a.styles.Highlight.Render("Filter:")+" "+a.filterInput.View()+"  "+a.styles.Muted.Render("(enter/esc done)"))
		} else {
			out = append(out, " "+a.styles.Muted.Render(fmt.Sprintf("Active filter: %q  (/ edit, switch tab to clear)", a.filterText)))
		}
	}
	return out
}

func (a *App) renderFooter() string {
	var hints []string
	if a.modal != modalNone {
		switch a.modal {
		case modalLimits:
			hints = []string{
				a.styles.KeyHint("↑/↓", "period"),
				a.styles.KeyHint("tab", "next"),
				a.styles.KeyHint("enter", "save"),
				a.styles.KeyHint("ctrl+a", "allow more"),
				a.styles.KeyHint("esc", "cancel"),
			}
		case modalFreeSources:
			hints = []string{
				a.styles.KeyHint("j/k", "move"),
				a.styles.KeyHint("enter", "add or install"),
				a.styles.KeyHint("esc", "close"),
			}
		case modalTools:
			if a.toolSearching {
				hints = []string{
					a.styles.KeyHint("enter/esc", "done"),
				}
			} else {
				hints = []string{
					a.styles.KeyHint("j/k", "move"),
					a.styles.KeyHint("/", "search"),
					a.styles.KeyHint("space", "on/off"),
					a.styles.KeyHint("enter", "save"),
					a.styles.KeyHint("esc", "cancel"),
				}
			}
		case modalConnect:
			if a.connectConfirmAction != "" {
				hints = []string{
					a.styles.KeyHint("y/enter", "confirm"),
					a.styles.KeyHint("n/esc", "cancel"),
				}
			} else {
				hints = []string{
					a.styles.KeyHint("j/k", "move"),
					a.styles.KeyHint("/", "search"),
					a.styles.KeyHint("enter", "connect"),
					a.styles.KeyHint("u", "disconnect"),
					a.styles.KeyHint("U", "disconnect all"),
					a.styles.KeyHint("c", "copy"),
					a.styles.KeyHint("esc", "close"),
				}
			}
		case modalMenu:
			back := "close"
			if a.menu != nil && a.menu.parent != nil {
				back = "back"
			}
			hints = []string{
				a.styles.KeyHint("j/k", "move"),
				a.styles.KeyHint("enter", "select"),
				a.styles.KeyHint("esc", back),
			}
		case modalInfo:
			hints = []string{
				a.styles.KeyHint("j/k", "scroll"),
				a.styles.KeyHint("enter/esc", "close"),
			}
			if a.infoCopyValue != "" {
				hints = append([]string{a.styles.KeyHint("c", "copy")}, hints...)
			}
		case modalBundle:
			if a.bundleModal != nil {
				hints = a.bundleModal.footerHints(a)
			}
		case modalUpdate:
			if a.updater != nil && a.updater.running {
				hints = []string{
					a.styles.KeyHint("esc", "cancel"),
				}
			} else {
				hints = []string{
					a.styles.KeyHint("j/k", "move"),
					a.styles.KeyHint("space", "on/off"),
					a.styles.KeyHint("a", "all/none"),
					a.styles.KeyHint("enter", "update"),
					a.styles.KeyHint("r", "rescan"),
					a.styles.KeyHint("esc", "close"),
				}
			}
		default:
			esc := "close"
			if a.menu != nil {
				esc = "back"
			}
			hints = []string{
				a.styles.KeyHint("esc", esc),
				a.styles.KeyHint("ctrl+c", "quit"),
			}
		}
	} else {
		enter := a.styles.KeyHint("enter", "actions")
		add := a.styles.KeyHint("a", "add")
		filter := a.styles.KeyHint("/", "filter")
		help := a.styles.KeyHint("?", "help")
		back := a.styles.KeyHint("q", "back")
		switch a.screen {
		case ScreenDashboard:
			hints = []string{enter, a.styles.KeyHint("a", "add account"), help, a.styles.KeyHint("q", "quit")}
		case ScreenAccounts, ScreenRouting:
			hints = []string{enter, add, filter, help, back}
		case ScreenModels:
			hints = []string{a.styles.KeyHint("space", "on/off"), enter, filter, help, back}
		case ScreenLogs:
			hints = []string{
				a.styles.KeyHint("j/k", "scroll"),
				a.styles.KeyHint("enter", "inspect"),
				a.styles.KeyHint("l", "level"),
				filter,
				back,
			}
		case ScreenUsage:
			hints = []string{enter, filter, help, back}
		case ScreenSettings:
			hints = []string{a.styles.KeyHint("enter", "edit"), filter, help, back}
		}
	}

	maxW := max(a.width-2, 20)
	var hintLines []string
	curLine := ""
	for _, h := range hints {
		if curLine == "" {
			curLine = h
			continue
		}
		if lipgloss.Width(curLine)+2+lipgloss.Width(h) <= maxW {
			curLine += "  " + h
		} else {
			hintLines = append(hintLines, curLine)
			curLine = h
		}
	}
	if curLine != "" {
		hintLines = append(hintLines, curLine)
	}
	if len(hintLines) == 0 {
		hintLines = []string{""}
	}

	if a.statusMsg != "" {
		st := a.styles.StateReady
		if a.statusErr {
			st = a.styles.StateErr
		}
		last := hintLines[len(hintLines)-1]
		avail := maxW - lipgloss.Width(last) - 2
		if avail >= 16 {
			right := st.Render(truncate(a.statusMsg, avail))
			gap := max(maxW-lipgloss.Width(last)-lipgloss.Width(right), 1)
			hintLines[len(hintLines)-1] = last + strings.Repeat(" ", gap) + right
		} else {
			hintLines = append(hintLines, st.Render(truncate(a.statusMsg, maxW)))
		}
	}

	return a.styles.FooterBar.Width(a.width).Render(strings.Join(hintLines, "\n"))
}

func (a *App) View() string {
	topBar := a.renderTopBar()
	banners := a.renderBanners()
	footer := a.renderFooter()

	chromeLines := lipgloss.Height(topBar) + lipgloss.Height(footer)
	for _, b := range banners {
		// A banner can wrap onto several rows at narrow widths.
		chromeLines += lipgloss.Height(b)
	}
	bodyHeight := max(a.height-chromeLines, 10)

	var body string
	if a.modal != modalNone {
		modalCard := a.viewModal()
		body = a.styles.Place(a.width, bodyHeight, lipgloss.Center, lipgloss.Center, modalCard)
	} else {
		switch a.screen {
		case ScreenDashboard:
			body = a.viewDashboard(bodyHeight)
		case ScreenAccounts:
			body = a.viewAccounts(bodyHeight)
		case ScreenModels:
			body = a.viewModels(bodyHeight)
		case ScreenRouting:
			body = a.viewRouting(bodyHeight)
		case ScreenLogs:
			body = a.viewLogs(bodyHeight)
		case ScreenUsage:
			body = a.viewUsage(bodyHeight)
		case ScreenSettings:
			body = a.viewSettings(bodyHeight)
		}
		body = a.styles.Place(a.width, bodyHeight, lipgloss.Left, lipgloss.Top, body)
	}

	parts := []string{topBar}
	parts = append(parts, banners...)
	parts = append(parts, body, footer)
	return strings.Join(parts, "\n")
}

func (a *App) viewModal() string {
	switch a.modal {
	case modalHelp:
		return a.viewHelp()

	case modalWelcome:
		return a.viewWelcomeModal()

	case modalHostAuth:
		return a.viewHostAuthModal()

	case modalInstalling:
		return a.viewInstallModal()

	case modalAddAccount:
		return a.viewAddAccountModal()

	case modalEditAccount:
		return a.viewAccountEditorModal()

	case modalAccountModels:
		return a.viewAccountModelsModal()

	case modalLoginPrompt:
		return a.viewLoginPromptModal()

	case modalTools:
		return a.viewToolsModal()

	case modalFreeSources:
		return a.viewFreeSourcesModal()

	case modalDeviceSetup:
		return a.viewDeviceSetupModal()
	case modalUpdate:
		return a.viewUpdateModal()

	case modalLimits:
		return a.viewLimitsModal()

	case modalConnect:
		return a.viewConnectModal()

	case modalService:
		return a.viewServiceModal()

	case modalAPIKeys:
		return a.viewKeysModal()

	case modalRemoteGuide:
		return a.viewRemoteModal()

	case modalConfirm:
		return a.viewConfirm()

	case modalMenu:
		return a.viewMenu()

	case modalInfo:
		return a.viewInfoModal()

	case modalBundle:
		return a.viewBundleModal()

	case modalSubStrategyWarn:
		cardW := clamp(a.width-14, 54, 76)
		if a.warnHasSub {
			return a.styles.ModalDanger.Width(cardW).Render(strings.Join([]string{
				a.styles.StateErr.Render("Subscription Ban-Risk Warning"),
				"",
				fmt.Sprintf("Strategy %q spreads traffic across multiple accounts.", a.warnStrategy),
				"This rule includes subscription accounts.",
				"Enabling round-robin or least-busy on subscription accounts can",
				"violate provider Terms of Service and cause account bans.",
				"",
				"Recommended for subscriptions: primary-first failover (press f).",
				"",
				a.styles.KeyHint("y", "enable anyway (accept risk)") + "   " + a.styles.KeyHint("f", "use failover") + "   " + a.styles.KeyHint("n", "cancel"),
			}, "\n"))
		}
		return a.styles.ModalWarn.Width(cardW).Render(strings.Join([]string{
			a.styles.StateWarn.Render("Confirm Load-Balancing Strategy (" + a.warnStrategy + ")"),
			"",
			fmt.Sprintf("Strategy %q is intended for API-key accounts.", a.warnStrategy),
			"WARNING: If used on subscription accounts,",
			"spreading requests across accounts can cause provider bans.",
			"apx blocks subscription accounts unless you explicitly opt in.",
			"",
			a.styles.KeyHint("y", "enable "+a.warnStrategy) + "   " + a.styles.KeyHint("f", "use failover") + "   " + a.styles.KeyHint("n", "cancel"),
		}, "\n"))

	case modalEditText:
		cardW := clamp(a.width-14, 50, 72)
		return a.styles.Modal.Width(cardW).Render(strings.Join([]string{
			a.styles.Title.Render(a.editTitle),
			a.styles.Muted.Render(a.editHint),
			"",
			a.editInput.View(),
			"",
			a.styles.KeyHint("enter", "save") + "   " + a.styles.KeyHint("esc", "cancel"),
		}, "\n"))

	case modalPermission:
		if a.activePerm == nil {
			return ""
		}
		cardW := clamp(a.width-12, 54, 76)
		p := a.activePerm
		return a.styles.ModalWarn.Width(cardW).Render(strings.Join([]string{
			a.styles.StateWarn.Render("ACP Agent Permission Request"),
			"",
			fmt.Sprintf("Account: %s", p.AccountName),
			fmt.Sprintf("Action:  %s (%s)", p.Title, p.ToolName),
			"Args:    " + truncate(p.Arguments, cardW-16),
			"",
			a.styles.KeyHint("y", "approve once") + "   " + a.styles.KeyHint("n", "deny"),
		}, "\n"))
	}
	return ""
}

func clamp(v, lo, hi int) int {
	if hi < lo {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func truncate(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	if maxLen <= 1 {
		return string(r[:maxLen])
	}
	return string(r[:maxLen-1]) + "…"
}

// fitLines pads a card's content with blank lines to exactly n lines and
// clips anything beyond, so a bordered card renders exactly n+2 rows.
func fitLines(lines []string, n int) string {
	for len(lines) < n {
		lines = append(lines, "")
	}
	return strings.Join(lines[:min(len(lines), n)], "\n")
}

func (a *App) testAccountCmd(acct config.AccountConfig) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		res, err := a.srv.DiscoverAccount(ctx, acct, nil)
		return testResultMsg{
			accountID:       acct.ID,
			models:          res.Models,
			labels:          res.Labels,
			efforts:         res.Efforts,
			effortsComplete: res.EffortsComplete,
			meta:            res.ModelMeta,
			err:             err,
		}
	}
}

func (a *App) loginAccountCmd(acct config.AccountConfig) tea.Cmd {
	if acct.Kind == config.KindCLI {
		cmd, _, err := a.srv.CLI().LoginCommand(acct)
		if err != nil {
			return func() tea.Msg { return loginDoneMsg{accountID: acct.ID, err: err} }
		}
		return tea.ExecProcess(cmd, func(err error) tea.Msg {
			return loginDoneMsg{accountID: acct.ID, err: err}
		})
	}
	cmd, _, err := a.srv.ACP().LoginCommand(acct)
	if err != nil {
		return func() tea.Msg { return loginDoneMsg{accountID: acct.ID, err: err} }
	}
	if acct.Backend == "agy" {
		openLoginLink(cmd)
	}
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		return loginDoneMsg{accountID: acct.ID, err: err}
	})
}

func (a *App) syncRegistryCmd() tea.Cmd {
	return func() tea.Msg {
		count, err := descriptors.SyncRegistry(context.Background(), a.srv.DataDir())
		return registrySyncMsg{count: count, err: err}
	}
}

func (a *App) syncDaemonCmd() tea.Cmd {
	return func() tea.Msg {
		a.srv.SyncFromDaemon()
		return nil
	}
}

func (a *App) runHealthCheckCmd(accountID string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		rep, err := a.srv.CheckHealthNow(ctx, accountID)
		return healthCheckDoneMsg{report: rep, err: err}
	}
}

func (a *App) refreshQuotaCmd() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		rep, err := a.srv.RefreshQuotaNow(ctx, "")
		return quotaRefreshDoneMsg{report: rep, err: err}
	}
}

func (a *App) healthCheckAll() tea.Cmd {
	a.setStatus("Running health check across all accounts...", false)
	return a.runHealthCheckCmd("")
}
