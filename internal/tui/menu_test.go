package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/service"
)

var (
	enterKey = tea.KeyMsg{Type: tea.KeyEnter}
	escKey   = tea.KeyMsg{Type: tea.KeyEsc}
)

// newMenuApp opens a screen of the render fixture and moves down to a row.
// Returned commands are never run, so nothing reaches a model or the network.
func newMenuApp(t *testing.T, screen string, down int) *App {
	t.Helper()
	testClipboard, testOpenedURLs, testUninstalls = nil, nil, 0
	testService = service.StatusInfo{}
	app := newRenderApp(t)
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	app.Update(runes(screen))
	for range down {
		app.Update(runes("j"))
	}
	return app
}

// pickMenuItem moves to the item with this label in the open menu and runs it.
// It fails if the item is not listed.
func pickMenuItem(t *testing.T, app *App, label string) {
	t.Helper()
	if app.modal != modalMenu || app.menu == nil {
		t.Fatalf("no menu open to pick %q from, modal=%v", label, app.modal)
	}
	if app.menu.cursor != 0 {
		t.Fatalf("menu opened with the cursor on item %d", app.menu.cursor)
	}
	idx := -1
	for i, it := range app.menu.items {
		if it.label == label {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatalf("menu %q does not list %q: %v", app.menu.title, label, menuLabels(app))
	}
	for range idx {
		app.Update(runes("j"))
	}
	if view := stripANSI(app.View()); !strings.Contains(view, "> "+label) {
		t.Fatalf("%q is not shown as the selected item:\n%s", label, view)
	}
	app.Update(enterKey)
}

func menuLabels(app *App) []string {
	if app.menu == nil {
		return nil
	}
	var out []string
	for _, it := range app.menu.items {
		out = append(out, it.label)
	}
	return out
}

func account(app *App, id string) config.AccountConfig {
	if acct := app.srv.Config().FindAccount(id); acct != nil {
		return *acct
	}
	return config.AccountConfig{}
}

// saveLogin writes the auth file the agent leaves in an account's own profile
// after a login.
func saveLogin(app *App, id string) {
	acct := account(app, id)
	dir, err := config.ProfileDir(app.srv.DataDir(), acct.Backend, acct.Name)
	if err != nil {
		panic(err)
	}
	file := filepath.Join(dir, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		panic(err)
	}
	if err := os.WriteFile(file, []byte(`{"token":{"access_token":"a","refresh_token":"r"},"id_token_email":"test@example.com"}`), 0o600); err != nil {
		panic(err)
	}
	app.srv.Pool().RefreshLogins()
}

func hiddenModels(app *App) int {
	n := 0
	for _, m := range app.srv.Router().ListModels(true) {
		if m.Hidden {
			n++
		}
	}
	return n
}

func lastCopied() string {
	if len(testClipboard) == 0 {
		return ""
	}
	return testClipboard[len(testClipboard)-1]
}

// Fixture rows: Accounts 0 is agy/main (ACP), 1 is deepseek/main (API key).
// Routing 0 is agy/*. Settings 2 is the local key, 6 the background service.
const (
	acpAccount = "agy-main"
	keyAccount = "deepseek-main"
)

// menuCase is one menu item. Running it through the menu must produce the
// expected effect; items that also have a shortcut are checked both ways.
type menuCase struct {
	name   string
	screen string       // number key of the screen
	down   int          // rows below the first
	setup  func(a *App) // state the item needs, before the menu opens
	path   []string     // labels to pick, submenu first
	key    string       // screen shortcut, "" when reached only via the menu
	after  []tea.KeyMsg // keys to answer a confirmation
	ok     func(a *App) bool
	opened modalKind // window the item must leave open, when ok is nil
	title  string    // title of the edit box, when opened is modalEditText
}

var menuCases = []menuCase{
	// Accounts, selected row
	{name: "accounts/models", screen: "2", path: []string{"Models"}, key: "M", opened: modalAccountModels},
	{name: "accounts/edit", screen: "2", path: []string{"Edit"}, key: "e", opened: modalEditAccount},
	{name: "accounts/test", screen: "2", path: []string{"Test"}, key: "t",
		ok: func(a *App) bool { return a.statusMsg == "Testing agy/main..." }},
	{name: "accounts/sign in", screen: "2", path: []string{"Sign in"}, key: "l",
		ok: func(a *App) bool { return a.modal == modalLoginPrompt && a.loginTarget.ID == acpAccount }},
	{name: "accounts/re-sign in", screen: "2", path: []string{"Re-sign in"}, key: "l",
		setup: func(a *App) { saveLogin(a, acpAccount) },
		ok:    func(a *App) bool { return a.modal == modalLoginPrompt && a.loginTarget.ID == acpAccount }},
	{name: "accounts/change API key", screen: "2", down: 1, path: []string{"Change API key"}, key: "l",
		opened: modalEditText, title: "Update API Key"},
	{name: "accounts/tools", screen: "2", path: []string{"Tools and skills"}, key: "s",
		// The temp home has no agent configs, so apx's own server is the only row, and it is off.
		ok: func(a *App) bool {
			return a.modal == modalTools && len(a.toolItems) == 1 && a.toolItems[0].Name == "apx" && !a.toolOn[0]
		}},
	{name: "accounts/limits", screen: "2", path: []string{"Custom usage limits"}, key: "L", opened: modalLimits},
	{name: "accounts/disable", screen: "2", path: []string{"Disable"}, key: "d",
		ok: func(a *App) bool { return !account(a, acpAccount).Enabled }},
	{name: "accounts/enable", screen: "2", path: []string{"Enable"}, key: "d",
		setup: func(a *App) { a.toggleAccount(acpAccount) },
		ok:    func(a *App) bool { return account(a, acpAccount).Enabled }},
	{name: "accounts/delete", screen: "2", down: 1, path: []string{"Delete"}, key: "x", after: []tea.KeyMsg{runes("y")},
		ok: func(a *App) bool {
			return a.srv.Config().FindAccount(keyAccount) == nil && len(a.srv.Config().Accounts) == 3
		}},
	{name: "accounts/delete cancelled", screen: "2", down: 1, path: []string{"Delete"}, key: "x", after: []tea.KeyMsg{runes("n")},
		ok: func(a *App) bool {
			return (a.modal == modalNone || a.modal == modalMenu) && len(a.srv.Config().Accounts) == 4
		}},
	{name: "accounts/model names", screen: "2", path: []string{"Model names"}, key: "m",
		ok: func(a *App) bool { return account(a, acpAccount).ExposeMode == config.ExposePool }},
	{name: "accounts/prefix", screen: "2", path: []string{"Prefix"}, key: "P",
		opened: modalEditText, title: "Model Prefix"},
	{name: "accounts/permissions", screen: "2", path: []string{"Permissions"}, key: "p",
		ok: func(a *App) bool { return account(a, acpAccount).PermissionMode == config.PermDeny }},
	{name: "accounts/host profile", screen: "2", path: []string{"Host profile"}, key: "H",
		ok: func(a *App) bool { return account(a, acpAccount).UseHostProfile }},
	// Accounts, Configure sandbox
	{name: "accounts/sandbox", screen: "2", path: []string{"Configure sandbox", "Mode"}, key: "S",
		ok: func(a *App) bool { return account(a, acpAccount).Sandbox == "landlock" }},
	{name: "accounts/sandbox folders", screen: "2", path: []string{"Configure sandbox", "Folders"},
		opened: modalEditText, title: "Sandbox Folders"},
	{name: "accounts/sandbox read folders", screen: "2", path: []string{"Configure sandbox", "Read-only folders"},
		opened: modalEditText, title: "Sandbox Read Folders"},
	{name: "accounts/sandbox network", screen: "2", path: []string{"Configure sandbox", "Network"},
		setup: func(a *App) {
			cfg := a.srv.Config()
			cfg.FindAccount(acpAccount).Sandbox = "bwrap"
			_ = a.srv.ReloadConfig(cfg)
		},
		ok: func(a *App) bool { return account(a, acpAccount).SandboxNetwork == "proxy" }},
	{name: "accounts/environment set", screen: "2", path: []string{"Environment", "Set variable"},
		opened: modalEditText, title: "Set Environment Variable"},
	{name: "accounts/context window", screen: "2", down: 1, path: []string{"Context window"},
		opened: modalEditText, title: "Context Window (tokens)"},
	{name: "accounts/start command", screen: "2", down: 1, path: []string{"Start command"},
		setup: func(a *App) {
			cfg := a.srv.Config()
			cfg.Accounts[1].BaseURL = "http://127.0.0.1:8080/v1"
			_ = a.srv.ReloadConfig(cfg)
		},
		opened: modalEditText, title: "Start Command"},
	{name: "accounts/rename", screen: "2", path: []string{"Rename"}, key: "r",
		opened: modalEditText, title: "Rename Account"},
	// Accounts, whole screen
	{name: "accounts/add", screen: "2", path: []string{"Add account"}, key: "a", opened: modalAddAccount},
	{name: "accounts/install", screen: "2", path: []string{"Install tools"}, key: "i", opened: modalWelcome},
	{name: "accounts/update_all", screen: "2", path: []string{"Update all CLIs"}, key: "U", opened: modalUpdate},
	{name: "accounts/free", screen: "2", path: []string{"Free model sources"}, key: "f", opened: modalFreeSources},
	{name: "accounts/host logins", screen: "2", path: []string{"Find host logins"}, key: "c",
		// Logins can also come from the environment, so either outcome counts.
		ok: func(a *App) bool {
			return a.modal == modalHostAuth || strings.HasPrefix(a.statusMsg, "No existing host CLI logins")
		}},
	{name: "accounts/health", screen: "2", path: []string{"Check health of all"}, key: "T",
		ok: func(a *App) bool { return strings.HasPrefix(a.statusMsg, "Running health check") }},
	{name: "accounts/connect", screen: "2", path: []string{"Connect apps"}, key: "C", opened: modalConnect},
	{name: "accounts/existing_apx", screen: "2", path: []string{"Use existing apx"}, opened: modalDeviceSetup},
	{name: "accounts/shared_tools", screen: "2", path: []string{"Shared tools"}, opened: modalTools},

	// Models, selected row
	{name: "models/disable", screen: "3", path: []string{"Disable"}, key: " ",
		ok: func(a *App) bool { return hiddenModels(a) == 1 }},
	{name: "models/enable", screen: "3", path: []string{"Enable"}, key: " ",
		setup: func(a *App) { a.toggleModel(a.filteredModels()[0]); a.showHidden = true },
		ok:    func(a *App) bool { return hiddenModels(a) == 0 }},
	{name: "models/rename", screen: "3", path: []string{"Rename"}, key: "r", opened: modalEditText, title: "Rename Model"},
	{name: "models/alias", screen: "3", path: []string{"Alias"}, key: "a", opened: modalEditText, title: "Set Model Alias"},
	// Models, whole screen
	{name: "models/enable all", screen: "3", path: []string{"Enable all"}, key: "E",
		setup: func(a *App) { a.toggleModel(a.filteredModels()[1]) },
		ok:    func(a *App) bool { return hiddenModels(a) == 0 && strings.HasPrefix(a.statusMsg, "Enabled 1 model") }},
	{name: "models/disable all", screen: "3", path: []string{"Disable all"}, key: "X", after: []tea.KeyMsg{runes("y")},
		ok: func(a *App) bool { return len(a.srv.Router().ListModels(false)) == 0 && hiddenModels(a) > 1 }},
	{name: "models/disable all cancelled", screen: "3", path: []string{"Disable all"}, key: "X", after: []tea.KeyMsg{escKey},
		ok: func(a *App) bool { return (a.modal == modalNone || a.modal == modalMenu) && hiddenModels(a) == 0 }},
	{name: "models/show disabled", screen: "3", path: []string{"Show disabled"}, key: "H",
		ok: func(a *App) bool { return a.showHidden }},
	{name: "models/hide disabled", screen: "3", path: []string{"Hide disabled"}, key: "H",
		setup: func(a *App) { a.showHidden = true },
		ok:    func(a *App) bool { return !a.showHidden }},
	{name: "models/names", screen: "3", path: []string{"Names"}, key: "v",
		ok: func(a *App) bool { return a.srv.Config().Catalog.EffectiveMode() == config.CatalogModeProviderAccount }},
	{name: "models/thinking", screen: "3", path: []string{"Thinking levels"}, key: "t",
		ok: func(a *App) bool { return a.srv.Config().Catalog.ShowEffortVariants }},
	{name: "models/fetch", screen: "3", path: []string{"Fetch models"}, key: "f",
		ok: func(a *App) bool { return strings.HasPrefix(a.statusMsg, "Fetching all models") }},
	{name: "models/disable duplicates", screen: "3", path: []string{"Disable duplicates"},
		ok: func(a *App) bool { return a.statusMsg == "No duplicate agent models found" }},
	{name: "models/import local servers", screen: "3", path: []string{"Import local servers"},
		ok: func(a *App) bool { return strings.HasPrefix(a.statusMsg, "Scanning local model servers") }},

	// Routing, selected row
	{name: "routing/strategy", screen: "4", path: []string{"Strategy"}, key: "s",
		ok: func(a *App) bool { return a.srv.Config().Routing[0].Strategy == config.StrategySticky }},
	{name: "routing/strategy warns", screen: "4", path: []string{"Strategy"}, key: "s",
		setup: func(a *App) {
			cfg := a.srv.Config()
			cfg.Routing[0].Strategy = config.StrategyManual
			_ = a.srv.ReloadConfig(cfg)
		},
		ok: func(a *App) bool {
			return a.modal == modalSubStrategyWarn && a.srv.Config().Routing[0].Strategy == config.StrategyManual
		}},
	{name: "routing/accounts", screen: "4", path: []string{"Accounts"}, key: "e", opened: modalEditText, title: "Rule Accounts"},
	{name: "routing/project", screen: "4", path: []string{"Project"}, key: "p", opened: modalEditText, title: "Rule Project Scope"},
	{name: "routing/fallbacks", screen: "4", path: []string{"Fallback models"}, key: "b", opened: modalEditText, title: "Model Fallback Chain"},
	{name: "routing/retry on 429", screen: "4", path: []string{"Retry on 429"},
		ok: func(a *App) bool { return !a.srv.Config().Routing[0].AllowCrossAccountRetryOn429 }},
	{name: "routing/quota limit", screen: "4", path: []string{"Quota limit"}, key: "t", opened: modalEditText, title: "Quota Threshold %"},
	{name: "routing/thinking", screen: "4", path: []string{"Thinking"}, key: "o",
		ok: func(a *App) bool { return a.srv.Config().Routing[0].DefaultEffort == "off" }},
	{name: "routing/system prompt", screen: "4", path: []string{"System prompt"}, key: "P", opened: modalEditText, title: "Route System Prompt"},
	{name: "routing/cache", screen: "4", path: []string{"Cache"}, key: "c",
		ok: func(a *App) bool { return a.srv.Config().Routing[0].Cache }},
	{name: "routing/delete", screen: "4", path: []string{"Delete"}, key: "x", after: []tea.KeyMsg{enterKey},
		ok: func(a *App) bool { return len(a.srv.Config().Routing) == 0 }},
	{name: "routing/delete cancelled", screen: "4", path: []string{"Delete"}, key: "x", after: []tea.KeyMsg{runes("n")},
		ok: func(a *App) bool {
			return (a.modal == modalNone || a.modal == modalMenu) && len(a.srv.Config().Routing) == 1
		}},
	// Routing, whole screen
	{name: "routing/add", screen: "4", path: []string{"Add rule"}, key: "a", opened: modalEditText, title: "Add Routing Rule"},
	{name: "routing/explain route", screen: "4", path: []string{"Explain route"},
		ok: func(a *App) bool {
			return a.modal == modalMenu && a.menu != nil && strings.HasSuffix(a.menu.title, " · Explain Route") && len(a.menu.items) > 0
		}},

	// Dashboard
	{name: "dashboard/install", screen: "1", path: []string{"Install tools"}, key: "i", opened: modalWelcome},
	{name: "dashboard/free", screen: "1", path: []string{"Free model sources"}, key: "f", opened: modalFreeSources},
	{name: "dashboard/connect", screen: "1", path: []string{"Connect apps"}, key: "C", opened: modalConnect},
	{name: "dashboard/shared_tools", screen: "1", path: []string{"Shared tools"}, opened: modalTools},
	{name: "dashboard/service", screen: "1", path: []string{"Background service"}, key: "S", opened: modalService},
	{name: "dashboard/update_all", screen: "1", path: []string{"Update all CLIs"}, key: "U", opened: modalUpdate},
	{name: "dashboard/health", screen: "1", path: []string{"Check health of all"}, key: "T",
		ok: func(a *App) bool { return strings.HasPrefix(a.statusMsg, "Running health check") }},
	{name: "dashboard/copy URL", screen: "1", path: []string{"Copy URL"}, key: "c",
		ok: func(a *App) bool { return lastCopied() == a.srv.Config().BaseURL() }},
	{name: "dashboard/copy key", screen: "1", path: []string{"Copy key"}, key: "k",
		ok: func(a *App) bool { return lastCopied() == a.srv.Config().Server.LocalKey }},
	{name: "dashboard/show key", screen: "1", path: []string{"Show key"}, key: "v",
		ok: func(a *App) bool { return a.revealKey }},
	{name: "dashboard/hide key", screen: "1", path: []string{"Hide key"}, key: "v",
		setup: func(a *App) { a.revealKey = true },
		ok:    func(a *App) bool { return !a.revealKey }},
	{name: "dashboard/add", screen: "1", path: []string{"Add account"}, key: "a", opened: modalAddAccount},

	// Usage
	{name: "usage/view", screen: "6", path: []string{"View"}, key: "v",
		ok: func(a *App) bool { return a.usageView == usageViewTotal }},
	{name: "usage/period", screen: "6", path: []string{"Period"}, key: "p",
		ok: func(a *App) bool { return a.usagePeriod == "1h" }},
	{name: "usage/chart range", screen: "6", path: []string{"Chart range"}, key: "t",
		ok: func(a *App) bool { return a.usageShow14d }},
	{name: "usage/refresh", screen: "6", path: []string{"Refresh provider limits"}, key: "r",
		ok: func(a *App) bool { return strings.HasPrefix(a.statusMsg, "Refreshing live subscription limits") }},
	{name: "usage/copy URL", screen: "6", path: []string{"Copy web page URL"}, key: "u",
		ok: func(a *App) bool { return lastCopied() == a.srv.UsageHubURL(true) }},
	{name: "usage/open page", screen: "6", path: []string{"Open web page"}, key: "o",
		ok: func(a *App) bool { return len(testOpenedURLs) == 1 && testOpenedURLs[0] == a.srv.UsageHubURL(true) }},

	// Settings, local key row
	{name: "settings/copy key", screen: "7", down: settingLocalKey, path: []string{"Copy key"}, key: "c",
		ok: func(a *App) bool { return lastCopied() == a.srv.Config().Server.LocalKey }},
	{name: "settings/show key", screen: "7", down: settingLocalKey, path: []string{"Show key"}, key: "v",
		ok: func(a *App) bool { return a.revealKey }},
	{name: "settings/new key", screen: "7", down: settingLocalKey, path: []string{"New key"}, key: "g", after: []tea.KeyMsg{runes("y")},
		ok: func(a *App) bool { return strings.HasPrefix(a.statusMsg, "Rotated local API key") }},
	{name: "settings/new key cancelled", screen: "7", down: settingLocalKey, path: []string{"New key"}, key: "g", after: []tea.KeyMsg{runes("n")},
		ok: func(a *App) bool { return !strings.HasPrefix(a.statusMsg, "Rotated local API key") }},
	// Settings, background service row
	{name: "settings/uninstall service", screen: "7", down: settingService, path: []string{"Uninstall"}, key: "S", after: []tea.KeyMsg{runes("y")},
		setup: func(a *App) { testService = service.StatusInfo{Installed: true, Running: true} },
		ok:    func(a *App) bool { return testUninstalls == 1 }},
	{name: "settings/uninstall service cancelled", screen: "7", down: settingService, path: []string{"Uninstall"}, key: "S", after: []tea.KeyMsg{runes("n")},
		setup: func(a *App) { testService = service.StatusInfo{Installed: true, Running: true} },
		ok:    func(a *App) bool { return testUninstalls == 0 }},
}

func TestMenuItems(t *testing.T) {
	for _, tc := range menuCases {
		check := func(t *testing.T, app *App) {
			t.Helper()
			for _, k := range tc.after {
				app.Update(k)
			}
			switch {
			case tc.ok != nil:
				if !tc.ok(app) {
					t.Errorf("wrong effect: modal=%v status=%q", app.modal, app.statusMsg)
				}
			case app.modal != tc.opened:
				t.Errorf("modal=%v, want %v", app.modal, tc.opened)
			case tc.title != "" && app.editTitle != tc.title:
				t.Errorf("edit box %q, want %q", app.editTitle, tc.title)
			}
		}
		start := func(t *testing.T) *App {
			app := newMenuApp(t, tc.screen, tc.down)
			if tc.setup != nil {
				tc.setup(app)
			}
			return app
		}
		t.Run(tc.name+"/menu", func(t *testing.T) {
			app := start(t)
			app.Update(enterKey)
			for _, label := range tc.path {
				pickMenuItem(t, app, label)
			}
			check(t, app)
		})
		if tc.key == "" {
			continue
		}
		t.Run(tc.name+"/key", func(t *testing.T) {
			app := start(t)
			app.Update(runes(tc.key))
			check(t, app)
		})
	}
}

// Every item a menu can show has a case above, so a new item cannot ship
// untested. The service row's first item is the exception: see
// TestServiceMenuFollowsServiceState.
func TestEveryMenuItemHasACase(t *testing.T) {
	covered := map[string]bool{}
	for _, tc := range menuCases {
		covered[tc.screen+"/"+strings.Join(tc.path, "/")] = true
	}
	opens := []struct {
		screen string
		down   int
		setup  func(a *App)
	}{
		{screen: "1"},
		{screen: "2"},
		{screen: "2", down: 1},
		{screen: "2", setup: func(a *App) { a.toggleAccount(acpAccount) }},
		{screen: "2", setup: func(a *App) { saveLogin(a, acpAccount) }},
		{screen: "3"},
		{screen: "3", setup: func(a *App) { a.toggleModel(a.filteredModels()[0]); a.showHidden = true }},
		{screen: "4"},
		{screen: "6"},
		{screen: "1", setup: func(a *App) { a.revealKey = true }},
		{screen: "3", setup: func(a *App) { a.showHidden = true }},
		{screen: "7", down: settingLocalKey},
	}
	for _, o := range opens {
		app := newMenuApp(t, o.screen, o.down)
		if o.setup != nil {
			o.setup(app)
		}
		app.Update(enterKey)
		if app.menu == nil {
			t.Fatalf("screen %s row %d: enter opened no menu", o.screen, o.down)
		}
		for _, it := range app.menu.items {
			paths := []string{it.label}
			if it.sub != nil && !covered[o.screen+"/"+it.label] {
				paths = nil
				for _, s := range it.sub() {
					paths = append(paths, it.label+"/"+s.label)
				}
			}
			for _, p := range paths {
				if !covered[o.screen+"/"+p] {
					t.Errorf("screen %s row %d: menu item %q has no case in menuCases", o.screen, o.down, p)
				}
			}
		}
	}
}

func TestMenuHidesItemsThatDoNotApply(t *testing.T) {
	has := func(labels []string, want string) bool {
		return slices.Contains(labels, want)
	}

	// An API-key account has no login, permissions, host profile or sandbox,
	// and a remote one has no start command either.
	app := newMenuApp(t, "2", 1)
	app.Update(enterKey)
	if labels := menuLabels(app); has(labels, "Sign in") || !has(labels, "Change API key") {
		t.Errorf("API-key account menu: %v", labels)
	}
	if labels := menuLabels(app); has(labels, "Permissions") || has(labels, "Host profile") ||
		has(labels, "Configure sandbox") || has(labels, "Start command") || !has(labels, "Prefix") {
		t.Errorf("API-key account menu: %v", labels)
	}

	// A local server account may have a start command, but still no sandbox.
	app = newMenuApp(t, "2", 1)
	local := app.srv.Config()
	local.Accounts[1].BaseURL = "http://127.0.0.1:8080/v1"
	_ = app.srv.ReloadConfig(local)
	app.Update(enterKey)
	if labels := menuLabels(app); !has(labels, "Start command") || has(labels, "Configure sandbox") {
		t.Errorf("local server account menu: %v", labels)
	}

	// With no accounts there is no row, so only the screen items are left.
	app = newMenuApp(t, "2", 0)
	cfg := app.srv.Config()
	cfg.Accounts = nil
	_ = app.srv.ReloadConfig(cfg)
	app.Update(enterKey)
	if labels := menuLabels(app); len(labels) == 0 || labels[0] != "Add account" || has(labels, "Delete") {
		t.Errorf("menu with no accounts: %v", labels)
	}

	// With no rules, only the screen-level actions remain.
	app = newMenuApp(t, "4", 0)
	cfg = app.srv.Config()
	cfg.Routing = nil
	_ = app.srv.ReloadConfig(cfg)
	app.Update(enterKey)
	if labels := menuLabels(app); len(labels) != 2 || labels[0] != "Add rule" || labels[1] != "Explain route" {
		t.Errorf("menu with no rules: %v", labels)
	}
}

// TestSandboxAndStartCommandEditorsSave checks that the editors write what
// was typed into the config, splitting it into folders and arguments the way
// config.toml stores them.
func TestSandboxAndStartCommandEditorsSave(t *testing.T) {
	// clearEdit empties the edit box, which opens with the current value.
	clearEdit := func(app *App) {
		for range 40 {
			app.Update(tea.KeyMsg{Type: tea.KeyBackspace})
		}
	}
	// closeMenu leaves the menu an applied edit came back to, so enter opens
	// the screen's menu again.
	closeMenu := func(app *App) {
		for app.modal == modalMenu {
			app.Update(escKey)
		}
	}

	// Sandbox folders keep quoted folders with spaces as one entry, and a
	// blank box clears the list.
	app := newMenuApp(t, "2", 0)
	app.Update(enterKey)
	pickMenuItem(t, app, "Configure sandbox")
	pickMenuItem(t, app, "Folders")
	if app.modal != modalEditText || app.editTitle != "Sandbox Folders" {
		t.Fatalf("Sandbox folders opened modal %v %q", app.modal, app.editTitle)
	}
	clearEdit(app)
	app.Update(runes(`~/work 'My Docs'`))
	app.Update(enterKey)
	if got := account(app, acpAccount); len(got.SandboxFolders) != 2 || got.SandboxFolders[0] != "~/work" || got.SandboxFolders[1] != "My Docs" {
		t.Errorf("sandbox folders saved: %q", got.SandboxFolders)
	}

	closeMenu(app)
	app.Update(enterKey)
	pickMenuItem(t, app, "Configure sandbox")
	pickMenuItem(t, app, "Folders")
	clearEdit(app)
	app.Update(enterKey)
	if got := account(app, acpAccount); len(got.SandboxFolders) != 0 {
		t.Errorf("sandbox folders not cleared: %q", got.SandboxFolders)
	}

	// A start command is stored as argv, and an empty box clears it.
	app = newMenuApp(t, "2", 1)
	cfg := app.srv.Config()
	cfg.Accounts[1].BaseURL = "http://127.0.0.1:8080/v1"
	_ = app.srv.ReloadConfig(cfg)
	app.Update(enterKey)
	pickMenuItem(t, app, "Start command")
	if app.modal != modalEditText || app.editTitle != "Start Command" {
		t.Fatalf("Start command opened modal %v %q", app.modal, app.editTitle)
	}
	app.Update(runes("llama-server --port 8080"))
	app.Update(enterKey)
	got := account(app, keyAccount)
	if want := []string{"llama-server", "--port", "8080"}; !reflect.DeepEqual(got.StartCommand, want) {
		t.Errorf("start command saved: %q", got.StartCommand)
	}

	closeMenu(app)
	app.Update(enterKey)
	pickMenuItem(t, app, "Start command")
	clearEdit(app)
	app.Update(enterKey)
	if got := account(app, keyAccount); len(got.StartCommand) != 0 {
		t.Errorf("start command not cleared: %q", got.StartCommand)
	}

	// A start command for a remote server is refused, and nothing is saved.
	cfg = app.srv.Config()
	cfg.Accounts[1].BaseURL = "https://api.deepseek.com/v1"
	cfg.Accounts[1].StartCommand = []string{"llama-server"}
	_ = app.srv.ReloadConfig(cfg)
	closeMenu(app)
	app.Update(enterKey)
	for _, l := range menuLabels(app) {
		if l == "Start command" {
			t.Fatalf("remote account lists Start command: %v", menuLabels(app))
		}
	}
}
func TestServiceMenuFollowsServiceState(t *testing.T) {
	for _, tc := range []struct {
		status service.StatusInfo
		want   []string
	}{
		{service.StatusInfo{}, []string{"Install and start"}},
		{service.StatusInfo{Installed: true}, []string{"Start", "Uninstall"}},
		{service.StatusInfo{Installed: true, Running: true}, []string{"Restart", "Uninstall"}},
	} {
		app := newMenuApp(t, "7", settingService)
		testService = tc.status
		app.Update(enterKey)
		if got := menuLabels(app); strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("service %+v: menu %v, want %v", tc.status, got, tc.want)
		}
	}
}

// Where enter already did something, that action is the first item, so a
// second enter still reaches it.
func TestEnterTwiceKeepsTheOldEnterAction(t *testing.T) {
	app := newMenuApp(t, "2", 0)
	app.Update(enterKey)
	app.Update(enterKey)
	if app.modal != modalAccountModels {
		t.Errorf("Accounts: enter, enter opened modal %v, want the model picker", app.modal)
	}

	app = newMenuApp(t, "7", settingLocalKey)
	app.Update(enterKey)
	app.Update(enterKey)
	if lastCopied() != app.srv.Config().Server.LocalKey {
		t.Errorf("Settings local key: enter, enter did not copy the key")
	}

	// Other settings rows still edit on the first enter.
	app = newMenuApp(t, "7", 0)
	app.Update(enterKey)
	if app.modal != modalEditText || app.editTitle != "Server Port" {
		t.Errorf("Settings port row: enter opened modal %v %q", app.modal, app.editTitle)
	}
}

func TestMenuNavigation(t *testing.T) {
	app := newMenuApp(t, "2", 0)
	app.Update(enterKey)
	if app.menu.title != "agy/main" {
		t.Fatalf("menu title %q", app.menu.title)
	}

	// The cursor stops at both ends, with arrows and with j/k.
	app.Update(tea.KeyMsg{Type: tea.KeyUp})
	app.Update(runes("k"))
	if app.menu.cursor != 0 {
		t.Errorf("cursor moved above the first item: %d", app.menu.cursor)
	}
	app.Update(tea.KeyMsg{Type: tea.KeyDown})
	app.Update(runes("j"))
	if app.menu.cursor != 2 {
		t.Errorf("cursor after down, j = %d, want 2", app.menu.cursor)
	}
	for range 40 {
		app.Update(runes("j"))
	}
	if last := len(app.menu.items) - 1; app.menu.cursor != last {
		t.Errorf("cursor ran past the last item: %d of %d", app.menu.cursor, last)
	}

	// Screen items sit below the row items, after the section rule.
	lines := strings.Split(stripANSI(app.viewMenu()), "\n")
	row := func(label string) int {
		for i, l := range lines {
			if strings.Contains(l, label) {
				return i
			}
		}
		return -1
	}
	if del, add := row("Delete"), row("Add account"); del < 0 || add != del+2 {
		t.Errorf("Delete on line %d, Add account on line %d; want one line between", del, add)
	} else if rule := strings.Trim(lines[del+1], " │"); !strings.HasPrefix(rule, "── Page actions ─") {
		t.Errorf("line between the sections is %q, want the Page actions rule", rule)
	}

	// esc leaves a submenu for its parent, then closes the menu.
	app = newMenuApp(t, "2", 0)
	app.Update(enterKey)
	pickMenuItem(t, app, "Configure sandbox")
	if app.menu.parent == nil || app.menu.title != "agy/main · Sandbox" {
		t.Fatalf("Configure sandbox did not open its submenu: %q", app.menu.title)
	}
	if got, want := menuLabels(app), []string{"Mode", "Folders", "Read-only folders", "Network"}; !reflect.DeepEqual(got, want) {
		t.Errorf("sandbox submenu lists %v, want %v", got, want)
	}
	app.Update(escKey)
	if app.modal != modalMenu || app.menu.parent != nil {
		t.Errorf("esc in a submenu: modal=%v", app.modal)
	}
	app.Update(escKey)
	if app.modal != modalNone || app.menu != nil {
		t.Errorf("esc did not close the menu: modal=%v", app.modal)
	}

	// An action keeps the menu open and refreshes it, from the top list or a
	// submenu, so the new value shows at once.
	app = newMenuApp(t, "2", 0)
	app.Update(enterKey)
	pickMenuItem(t, app, "Disable")
	if app.modal != modalMenu || app.menu == nil {
		t.Fatalf("Disable closed the menu: modal=%v", app.modal)
	}
	if got := app.menu.items[app.menu.cursor].label; got != "Enable" {
		t.Errorf("account row shows %q after Disable, want Enable", got)
	}

	app = newMenuApp(t, "2", 0)
	app.Update(enterKey)
	pickMenuItem(t, app, "Configure sandbox")
	pickMenuItem(t, app, "Mode")
	if app.modal != modalMenu || app.menu == nil {
		t.Fatalf("Mode closed the menu: modal=%v", app.modal)
	}
	if got := app.menu.items[app.menu.cursor].value; got != "landlock" {
		t.Errorf("Mode shows %q after cycling, want landlock", got)
	}
	// Back in the parent, the summary follows the change.
	app.Update(escKey)
	if it := app.menu.items[app.menu.cursor]; it.label != "Configure sandbox" || it.value != "landlock" {
		t.Errorf("parent menu shows %q %q after esc, want Configure sandbox landlock", it.label, it.value)
	}
}

// TestMenuReturnsFromChildWindows checks that an edit box or confirm dialog
// opened from the menu comes back to the same menu, refreshed, whether it is
// submitted or cancelled.
func TestMenuReturnsFromChildWindows(t *testing.T) {
	app := newMenuApp(t, "4", 0)
	app.Update(enterKey)
	pickMenuItem(t, app, "Project")
	for range 20 {
		app.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	}
	app.Update(runes("web"))
	app.Update(enterKey)
	if app.modal != modalMenu || app.menu == nil {
		t.Fatalf("submitted edit left modal=%v, menu=%v", app.modal, app.menu)
	}
	if got := app.menu.items[app.menu.cursor].value; got != "web" {
		t.Errorf("Project shows %q after the edit, want web", got)
	}

	// Esc in the same edit box also returns, without changing the value.
	app.Update(enterKey)
	if app.modal != modalEditText {
		t.Fatalf("enter on Project opened modal=%v", app.modal)
	}
	app.Update(escKey)
	if app.modal != modalMenu || app.menu == nil {
		t.Fatalf("cancelled edit left modal=%v, menu=%v", app.modal, app.menu)
	}
	if got := app.menu.items[app.menu.cursor].value; got != "web" {
		t.Errorf("Project shows %q after cancelling, want web", got)
	}

	// A confirm dialog returns to the menu after yes.
	app = newMenuApp(t, "3", 0)
	app.Update(enterKey)
	pickMenuItem(t, app, "Disable all")
	app.Update(runes("y"))
	if app.modal != modalMenu || app.menu == nil || hiddenModels(app) == 0 {
		t.Errorf("confirmed Disable all: modal=%v hidden=%d", app.modal, hiddenModels(app))
		if app.menu != nil {
			t.Errorf("menu after confirm: %v", menuLabels(app))
		}
	}
}

// menuKey is the key the menu should show for a table row. The space key is
// shown as its name.
func menuKey(key string) string {
	if key == " " {
		return "space"
	}
	return key
}

// TestMenuShowsTheShortcutOfEachItem checks the key column against the table
// above. An item shows the key that triggers it, and an item the table gives no
// key shows none.
func TestMenuShowsTheShortcutOfEachItem(t *testing.T) {
	for _, tc := range menuCases {
		t.Run(tc.name, func(t *testing.T) {
			app := newMenuApp(t, tc.screen, tc.down)
			if tc.setup != nil {
				tc.setup(app)
			}
			app.Update(enterKey)
			last := len(tc.path) - 1
			for _, label := range tc.path[:last] {
				pickMenuItem(t, app, label)
			}
			var item *menuItem
			for i := range app.menu.items {
				if app.menu.items[i].label == tc.path[last] {
					item = &app.menu.items[i]
				}
			}
			if item == nil {
				t.Fatalf("menu does not list %q: %v", tc.path[last], menuLabels(app))
			}
			if want := menuKey(tc.key); item.key != want {
				t.Errorf("%q shows key %q, but its shortcut is %q", item.label, item.key, want)
			}
		})
	}
}

// menuBody is one rendered line without the card border and the outer padding.
func menuBody(line string) string {
	return strings.TrimPrefix(strings.Trim(line, " │"), "> ")
}

// TestMenuRowsFitTheScreen renders the Accounts menu at two terminal sizes. No
// line may be wider than the terminal, and each item line must end with its key.
func TestMenuRowsFitTheScreen(t *testing.T) {
	for _, size := range []struct{ width, height int }{{80, 24}, {160, 50}} {
		app := newMenuApp(t, "2", 0)
		app.Update(tea.WindowSizeMsg{Width: size.width, Height: size.height})
		app.Update(enterKey)
		name := fmt.Sprintf("%dx%d", size.width, size.height)

		// Short terminals scroll the list, so walk it to see every item.
		var lines []string
		for range app.menu.items {
			lines = append(lines, strings.Split(stripANSI(app.viewMenu()), "\n")...)
			app.Update(runes("j"))
		}
		checked := 0
		for _, line := range lines {
			if w := lipgloss.Width(line); w > size.width {
				t.Errorf("%s: a line is %d cells wide: %q", name, w, line)
			}
			body := menuBody(line)
			for _, it := range app.menu.items {
				if it.key == "" || !strings.HasPrefix(body, it.label+" ") {
					continue
				}
				fields := strings.Fields(body)
				if fields[len(fields)-1] != it.key {
					t.Errorf("%s: %q does not end with its key %q: %q", name, it.label, it.key, line)
				}
				checked++
				break
			}
		}
		if checked == 0 {
			t.Errorf("%s: no item line with a key was rendered", name)
		}
	}
}

// TestMenuTruncatesALongLabelBeforeItsKey gives one item a label too long for
// the card. It must be cut with an ellipsis on one line, and the key must still
// end the line.
func TestMenuTruncatesALongLabelBeforeItsKey(t *testing.T) {
	long := strings.Repeat("Very long action name ", 4)
	for _, size := range []struct{ width, height int }{{80, 24}, {160, 50}} {
		app := newRenderApp(t)
		app.Update(tea.WindowSizeMsg{Width: size.width, Height: size.height})
		app.menu = &menuState{title: "Test", items: []menuItem{
			{label: long, value: "on", key: "x"},
			{label: "Short", key: "f"},
		}}
		app.modal = modalMenu
		name := fmt.Sprintf("%dx%d", size.width, size.height)

		var longLines, shortLines []string
		for line := range strings.SplitSeq(stripANSI(app.viewMenu()), "\n") {
			if w := lipgloss.Width(line); w > size.width {
				t.Errorf("%s: line is %d cells wide: %q", name, w, line)
			}
			switch body := menuBody(line); {
			case strings.HasPrefix(body, "Very long"):
				longLines = append(longLines, body)
			case strings.HasPrefix(body, "Short"):
				shortLines = append(shortLines, body)
			}
		}
		if len(longLines) != 1 || !strings.Contains(longLines[0], "…") {
			t.Errorf("%s: long label lines %q, want one line cut with an ellipsis", name, longLines)
		} else if f := strings.Fields(longLines[0]); f[len(f)-1] != "x" {
			t.Errorf("%s: long label line does not end with its key: %q", name, longLines[0])
		}
		if len(shortLines) != 1 || !strings.HasSuffix(shortLines[0], "f") {
			t.Errorf("%s: short item lines %q, want one line ending with its key", name, shortLines)
		}
	}
}

// TestSandboxNetworkMenu checks the network setting follows what can enforce
// it: it steps open -> proxy -> none under bwrap, is not switched on without
// bwrap, and can always be cleared.
func TestSandboxNetworkMenu(t *testing.T) {
	app := newMenuApp(t, "2", 0)
	set := func(mode config.SandboxMode, network config.SandboxNetwork) {
		cfg := app.srv.Config()
		acct := cfg.FindAccount(acpAccount)
		acct.Sandbox, acct.SandboxNetwork = mode, network
		_ = app.srv.ReloadConfig(cfg)
	}
	network := func() config.SandboxNetwork { return account(app, acpAccount).SandboxNetwork }

	set("bwrap", "")
	for _, want := range []config.SandboxNetwork{"proxy", "none", ""} {
		app.cycleAccountSandboxNetwork(acpAccount)
		if network() != want || app.statusErr {
			t.Fatalf("under bwrap: network %q, status %q; want %q", network(), app.statusMsg, want)
		}
	}
	if got := sandboxNetworkLabel(account(app, acpAccount)); got != "open" {
		t.Errorf("label under bwrap: %q", got)
	}

	for _, mode := range []config.SandboxMode{"", "landlock"} {
		set(mode, "")
		app.cycleAccountSandboxNetwork(acpAccount)
		if network() != "" || !app.statusErr || !strings.Contains(app.statusMsg, "bwrap") {
			t.Errorf("sandbox %q: network %q, status %q; want it left open and bwrap named", mode, network(), app.statusMsg)
		}
		if got := sandboxNetworkLabel(account(app, acpAccount)); got != "open (needs bwrap)" {
			t.Errorf("sandbox %q: label %q", mode, got)
		}
		// A limit left over from bwrap can be cleared, so the agent starts again.
		set(mode, "none")
		app.cycleAccountSandboxNetwork(acpAccount)
		if network() != "" {
			t.Errorf("sandbox %q: a set limit was not cleared: %q", mode, network())
		}
	}

	// Leaving bwrap with a limit set: the agent will be refused, and the
	// status line says so instead of reporting a plain change.
	set("bwrap", "proxy")
	app.cycleAccountSandbox(acpAccount)
	if got := account(app, acpAccount); got.Sandbox != "" || got.SandboxNetwork != "proxy" || !app.statusErr || !strings.Contains(app.statusMsg, "will not start") {
		t.Errorf("after leaving bwrap: sandbox %q, network %q, status %q", got.Sandbox, got.SandboxNetwork, app.statusMsg)
	}
}

// TestSandboxMenuSaysLinuxOnly checks what issue #2 asks for outside Linux:
// the menu marks both sandbox settings as Linux only, choosing one says so
// and changes nothing, and a setting that came with the config can be
// switched off.
func TestSandboxMenuSaysLinuxOnly(t *testing.T) {
	sandboxOS = "darwin"
	t.Cleanup(func() { sandboxOS = "linux" })
	app := newMenuApp(t, "2", 0)

	app.Update(enterKey)
	if got := sandboxSummary(account(app, acpAccount)); got != "off (Linux only)" {
		t.Errorf("sandbox summary on macOS: %q", got)
	}
	if view := stripANSI(app.View()); !strings.Contains(view, "off (Linux only)") {
		t.Errorf("the account menu does not mark the sandbox as Linux only:\n%s", view)
	}
	pickMenuItem(t, app, "Configure sandbox")
	view := stripANSI(app.View())
	for _, row := range []string{"off (Linux only)", "open (Linux only)"} {
		if !strings.Contains(view, row) {
			t.Errorf("the menu does not show %q:\n%s", row, view)
		}
	}
	for app.modal == modalMenu {
		app.Update(escKey)
	}

	app.cycleAccountSandbox(acpAccount)
	if got := account(app, acpAccount).Sandbox; got != "" || !app.statusErr || !strings.Contains(app.statusMsg, "Linux only") {
		t.Errorf("sandbox on macOS: %q, status %q; want it left off and the reason shown", got, app.statusMsg)
	}
	app.cycleAccountSandboxNetwork(acpAccount)
	if got := account(app, acpAccount).SandboxNetwork; got != "" || !app.statusErr || !strings.Contains(app.statusMsg, "Linux only") {
		t.Errorf("sandbox network on macOS: %q, status %q; want it left open and the reason shown", got, app.statusMsg)
	}

	cfg := app.srv.Config()
	acct := cfg.FindAccount(acpAccount)
	acct.Sandbox, acct.SandboxNetwork = "bwrap", "none"
	_ = app.srv.ReloadConfig(cfg)
	app.cycleAccountSandboxNetwork(acpAccount)
	app.cycleAccountSandbox(acpAccount)
	if got := account(app, acpAccount); got.Sandbox != "" || got.SandboxNetwork != "" {
		t.Errorf("settings from a Linux config were not switched off: sandbox %q, network %q", got.Sandbox, got.SandboxNetwork)
	}
}

// TestSignInLabelFollowsTheLogin checks the account menu offers Sign in until
// the account holds a login, Re-sign in after, and Sign in again once the
// provider refuses that login.
func TestSignInLabelFollowsTheLogin(t *testing.T) {
	has := func(app *App, want string) bool {
		return slices.Contains(menuLabels(app), want)
	}
	app := newMenuApp(t, "2", 0)
	app.Update(enterKey)
	if !has(app, "Sign in") || has(app, "Re-sign in") {
		t.Fatalf("account with no login: %v", menuLabels(app))
	}
	app.Update(escKey)

	saveLogin(app, acpAccount)
	app.Update(enterKey)
	if !has(app, "Re-sign in") || has(app, "Sign in") {
		t.Fatalf("account with a saved login: %v", menuLabels(app))
	}
	if view := stripANSI(app.View()); !strings.Contains(view, "Re-sign in") {
		t.Errorf("the menu does not show Re-sign in:\n%s", view)
	}
	app.Update(escKey)

	app.srv.Pool().RecordError(acpAccount, &backend.BackendError{Kind: backend.ErrKindAuth, StatusCode: 401, Message: "unauthorized"}, config.RoutingRule{})
	app.Update(enterKey)
	if !has(app, "Sign in") || has(app, "Re-sign in") {
		t.Errorf("account whose login was refused: %v", menuLabels(app))
	}
	app.Update(escKey)

	// An account on the host profile follows the host's login, and the test
	// home has none.
	app.toggleHostProfile(acpAccount)
	app.Update(enterKey)
	if !has(app, "Sign in") {
		t.Errorf("host-profile account with no host login: %v", menuLabels(app))
	}

	// An API-key account has a key to change, never a login.
	app = newMenuApp(t, "2", 1)
	app.Update(enterKey)
	if has(app, "Sign in") || has(app, "Re-sign in") || !has(app, "Change API key") {
		t.Errorf("API-key account: %v", menuLabels(app))
	}
}

// TestMenuSectionRule checks the section rules on two-section menus: both the
// selected-item section and Page actions get a consistent rule, one-section
// menus draw none, and the cursor steps over them.
func TestMenuSectionRule(t *testing.T) {
	rules := func(app *App) []string {
		var out []string
		for line := range strings.SplitSeq(stripANSI(app.viewMenu()), "\n") {
			if body := strings.Trim(line, " │"); strings.HasPrefix(body, "── ") {
				out = append(out, body)
			}
		}
		return out
	}
	for _, tc := range []struct {
		screen string
		down   int
		want   string // "" for a menu with one section
	}{
		{screen: "1"},
		{screen: "2", want: "Selected account"},
		{screen: "3", want: "Selected model"},
		{screen: "4", want: "Selected rule"},
		{screen: "6"},
		{screen: "7", down: settingLocalKey},
	} {
		app := newMenuApp(t, tc.screen, tc.down)
		app.Update(enterKey)
		got := rules(app)
		if tc.want == "" {
			if len(got) != 0 {
				t.Errorf("screen %s: a one-section menu draws a rule: %q", tc.screen, got)
			}
			continue
		}
		if len(got) != 2 || !strings.HasPrefix(got[0], "── "+tc.want+" ─") || !strings.HasPrefix(got[1], "── Page actions ─") {
			t.Errorf("screen %s: section rules %q, want [%q, %q]", tc.screen, got, tc.want, "Page actions")
			continue
		}
		// Both rules are as wide as the divider under the title.
		for _, r := range got {
			if w, want := lipgloss.Width(r), clamp(app.width-16, 36, 52)-4; w != want {
				t.Errorf("screen %s: rule %q is %d cells wide, want %d", tc.screen, r, w, want)
			}
		}
		// One step down from the last row item lands on the first screen item.
		m := app.menu
		for m.cursor < m.split-1 {
			app.Update(runes("j"))
		}
		app.Update(runes("j"))
		if m.cursor != m.split {
			t.Errorf("screen %s: cursor %d after stepping over the rule, want %d", tc.screen, m.cursor, m.split)
		}
		if view := stripANSI(app.viewMenu()); !strings.Contains(view, "> "+m.items[m.split].label) {
			t.Errorf("screen %s: first screen item is not selected:\n%s", tc.screen, view)
		}
		app.Update(runes("k"))
		if m.cursor != m.split-1 {
			t.Errorf("screen %s: cursor %d after stepping back, want %d", tc.screen, m.cursor, m.split-1)
		}
	}

	// A submenu has one section.
	app := newMenuApp(t, "2", 0)
	app.Update(enterKey)
	pickMenuItem(t, app, "Configure sandbox")
	if got := rules(app); len(got) != 0 {
		t.Errorf("the sandbox submenu draws a rule: %q", got)
	}
}

// TestMenuRowsKeepSurfaceBackground checks that unselected rows with values do
// not leave unstyled spaces after an ANSI reset, which would poke transparent
// holes through a dark/tinted modal in transparent terminals.
func TestMenuRowsKeepSurfaceBackground(t *testing.T) {
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(0) // termenv.TrueColor
	t.Cleanup(func() { lipgloss.SetColorProfile(prev) })

	app := newMenuApp(t, "3", 0)
	app.styles = NewStyles("dark")
	if !app.styles.HasCanvasBg {
		t.Fatal("expected dark theme to set HasCanvasBg")
	}
	row := app.menuRow(menuItem{label: "Alias", value: "none"}, false, 14, 5, 48)
	// After the value's reset (\x1b[0m), the trailing padding must not be raw
	// unstyled spaces without a background escape.
	_, after0, ok := strings.Cut(row, "none")
	if !ok {
		t.Fatalf("row missing value: %q", row)
	}
	after := after0
	if strings.Contains(after, "\x1b[0m   ") {
		t.Errorf("menuRow has unstyled spaces after ANSI reset (transparent hole): %q", after)
	}
}

// TestAccountEditorStylesPlaceholdersAndSurfaceBg checks that the Edit Account
// modal styles textinput placeholders and values with the active theme's
// foreground and surface background (instead of bubbles' dim color 240 with no
// background), and leaves no unstyled gaps after ANSI resets.
func TestAccountEditorStylesPlaceholdersAndSurfaceBg(t *testing.T) {
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(0) // termenv.TrueColor
	t.Cleanup(func() { lipgloss.SetColorProfile(prev) })

	app := newMenuApp(t, "2", 0)
	app.applyTheme("auto")
	if !app.styles.HasCanvasBg {
		t.Fatal("expected auto theme to set HasCanvasBg")
	}
	acct := app.srv.Config().Accounts[0]
	app.openAccountEditor(acct)
	if app.acctEditor == nil {
		t.Fatal("expected acctEditor to open")
	}
	for i, in := range app.acctEditor.inputs {
		if got, want := in.PlaceholderStyle.GetForeground(), app.styles.Muted.GetForeground(); got != want {
			t.Errorf("input %d placeholder fg = %v, want %v", i, got, want)
		}
		if got, want := in.PlaceholderStyle.GetBackground(), app.styles.SurfaceBg; got != want {
			t.Errorf("input %d placeholder bg = %v, want %v", i, got, want)
		}
		if got, want := in.TextStyle.GetForeground(), app.styles.Text.GetForeground(); got != want {
			t.Errorf("input %d text fg = %v, want %v", i, got, want)
		}
		if got, want := in.TextStyle.GetBackground(), app.styles.SurfaceBg; got != want {
			t.Errorf("input %d text bg = %v, want %v", i, got, want)
		}
	}
	view := app.viewAccountEditorModal()
	for idx, line := range strings.Split(view, "\n") {
		for _, bad := range []string{"\x1b[0m  ", "\x1b[0m ◀"} {
			if strings.Contains(line, bad) {
				t.Errorf("viewAccountEditorModal line %d contains unstyled gap %q after ANSI reset: %q", idx, bad, line)
			}
		}
	}
	app.applyTheme("light")
	if got, want := app.acctEditor.inputs[1].PlaceholderStyle.GetBackground(), app.styles.SurfaceBg; got != want {
		t.Errorf("after theme switch to light, placeholder bg = %v, want %v", got, want)
	}
}

// TestMenuMarksSubmenusAndScroll checks an item that opens a second list ends
// its line with the mark, next to its summary, and that a scrolled menu counts
// its items and points to the side that has more.
func TestMenuMarksSubmenusAndScroll(t *testing.T) {
	app := newMenuApp(t, "2", 0)
	cfg := app.srv.Config()
	acct := cfg.FindAccount(acpAccount)
	acct.Sandbox, acct.SandboxNetwork = "bwrap", "proxy"
	_ = app.srv.ReloadConfig(cfg)
	app.Update(enterKey)
	wantMarked := map[string]bool{
		"Configure sandbox bwrap · proxy " + subMark: false,
		"Environment none " + subMark:                false,
	}
	for line := range strings.SplitSeq(stripANSI(app.viewMenu()), "\n") {
		body := menuBody(line)
		if strings.HasSuffix(body, subMark) {
			got := strings.Join(strings.Fields(body), " ")
			if _, ok := wantMarked[got]; !ok {
				t.Errorf("unexpected marked line %q", body)
			} else {
				wantMarked[got] = true
			}
		}
	}
	for want, seen := range wantMarked {
		if !seen {
			t.Errorf("missing marked submenu line %q", want)
		}
	}

	for _, tc := range []struct {
		mode    config.SandboxMode
		network config.SandboxNetwork
		want    string
	}{
		{"", "", "off"}, {"landlock", "", "landlock"}, {"bwrap", "", "bwrap"}, {"bwrap", "proxy", "bwrap · proxy"},
	} {
		got := sandboxSummary(config.AccountConfig{Sandbox: tc.mode, SandboxNetwork: tc.network})
		if got != tc.want {
			t.Errorf("sandboxSummary(%q, %q) = %q, want %q", tc.mode, tc.network, got, tc.want)
		}
	}

	// At 80x24 the Accounts menu scrolls: the title counts the items and the
	// arrows follow the window from the top to the bottom.
	app = newMenuApp(t, "2", 0)
	app.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	app.Update(enterKey)
	total := len(app.menu.items)
	title := func() string { return strings.Split(stripANSI(app.viewMenu()), "\n")[2] }
	if want := fmt.Sprintf("1/%d ↓", total); !strings.Contains(title(), want) || strings.Contains(title(), "↑") {
		t.Errorf("title at the top is %q, want %q", title(), want)
	}
	for range total / 2 {
		app.Update(runes("j"))
	}
	if !strings.Contains(title(), "↑↓") {
		t.Errorf("title in the middle is %q, want both arrows", title())
	}
	for range total {
		app.Update(runes("j"))
	}
	if want := fmt.Sprintf("%d/%d ↑", total, total); !strings.Contains(title(), want) || strings.Contains(title(), "↓") {
		t.Errorf("title at the bottom is %q, want %q", title(), want)
	}

	// A menu that fits shows no count.
	app = newMenuApp(t, "2", 0)
	app.Update(tea.WindowSizeMsg{Width: 160, Height: 50})
	app.Update(enterKey)
	if got := strings.Trim(title(), " │"); got != "agy/main" {
		t.Errorf("title of a menu that fits is %q, want agy/main alone", got)
	}
}

// A login runs outside the menu that started it. When it ends the Accounts
// screen shows again with no menu or dialog left open.
func TestLoginDoneClosesMenuAndReturnsToAccounts(t *testing.T) {
	app := newMenuApp(t, "2", 0)
	app.Update(enterKey)
	if app.modal != modalMenu {
		t.Fatalf("modal = %v, want the account menu open before the login", app.modal)
	}
	app.screen = ScreenDashboard
	app.Update(loginDoneMsg{accountID: "none", err: fmt.Errorf("closed")})
	if app.modal != modalNone || app.menu != nil {
		t.Fatalf("modal=%v menu=%v, want everything closed", app.modal, app.menu)
	}
	if app.screen != ScreenAccounts {
		t.Fatalf("screen = %v, want the Accounts screen", app.screen)
	}
}
