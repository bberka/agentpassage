package tui

import (
	"fmt"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/health"
	"github.com/bberka/agentpassage/internal/hostauth"
	"github.com/bberka/agentpassage/internal/pool"
	"github.com/bberka/agentpassage/internal/quota"
	"github.com/bberka/agentpassage/internal/router"
	"github.com/bberka/agentpassage/internal/sandbox"
	"github.com/bberka/agentpassage/internal/usage"
)

func (a *App) filteredAccounts() []config.AccountConfig {
	cfg := a.srv.Config()
	if a.filterText == "" {
		return cfg.Accounts
	}
	q := strings.ToLower(a.filterText)
	var out []config.AccountConfig
	for _, acct := range cfg.Accounts {
		if strings.Contains(strings.ToLower(acct.Name), q) ||
			strings.Contains(strings.ToLower(acct.Backend), q) ||
			strings.Contains(strings.ToLower(acct.Kind), q) ||
			strings.Contains(strings.ToLower(acct.ModelPrefix), q) {
			out = append(out, acct)
		}
	}
	return out
}

func isSubscription(acct config.AccountConfig) bool {
	return acct.Kind == config.KindACP || acct.Kind == config.KindCLI
}

func (a *App) updateAccounts(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	accts := a.filteredAccounts()
	if a.acctCursor >= len(accts) && len(accts) > 0 {
		a.acctCursor = len(accts) - 1
	}

	switch msg.String() {
	case "up", "k":
		if a.acctCursor > 0 {
			a.acctCursor--
		}
	case "down", "j":
		if a.acctCursor < len(accts)-1 {
			a.acctCursor++
		}
	case "a":
		a.openAddAccount()
		return a, nil
	case "c":
		a.detectHostLogins()
		return a, nil
	}

	if len(accts) == 0 {
		if msg.String() == "enter" {
			a.openMenu("Accounts", a.accountMenu(""))
		}
		return a, nil
	}
	selected := accts[a.acctCursor]

	switch msg.String() {
	case "enter":
		a.openMenu(selected.Backend+"/"+selected.Name, a.accountMenu(selected.ID))
	case "s":
		a.openAccountTools(selected)
	case "L":
		return a, a.openLimitsModal(&selected)
	case "M": // interactive model picker (fetches live models for API-key accounts)
		return a, a.openAccountModelsModal(selected)
	case "d":
		a.toggleAccount(selected.ID)
	case "m":
		a.cycleAccountExpose(selected.ID)
	case "P":
		return a, a.editAccountPrefix(selected)
	case "r":
		return a, a.editAccountName(selected)
	case "e":
		return a, a.openAccountEditor(selected)
	case "H":
		a.toggleHostProfile(selected.ID)
	case "p":
		a.cycleAccountPermission(selected.ID)
	case "S":
		a.cycleAccountSandbox(selected.ID)
	case "l":
		return a, a.signInAccount(selected)
	case "t":
		return a, a.testAccount(selected)
	case "x", "delete":
		a.confirmDeleteAccount(selected)
	}

	return a, nil
}

// accountMenu lists the actions for one account, read fresh on every build so
// the values follow the config. An unknown id leaves only the screen items.
func (a *App) accountMenu(id string) menuBuilder {
	return func() (row, screen []menuItem) {
		screen = []menuItem{
			{label: "Add account", key: "a", run: func() tea.Cmd { a.openAddAccount(); return nil }},
			{label: "Install tools", key: "i", run: func() tea.Cmd { a.openWelcome(); return nil }},
			{label: "Update all CLIs", key: "U", run: func() tea.Cmd { a.openUpdateModal(); return nil }},
			{label: "Free model sources", key: "f", run: func() tea.Cmd { a.openFreeSources(); return nil }},
			{label: "Find host logins", key: "c", run: func() tea.Cmd { a.detectHostLogins(); return nil }},
			{label: "Check health of all", key: "T", run: a.healthCheckAll},
			{label: "Connect apps", key: "C", run: func() tea.Cmd { a.openConnectModal(); return nil }},
			{label: "Use existing apx", run: func() tea.Cmd { a.openDeviceSetup(); return nil }},
			{label: "Shared tools", run: func() tea.Cmd { a.openAllToolsModal(); return nil }},
		}
		found := a.srv.Config().FindAccount(id)
		if found == nil {
			return nil, screen
		}
		acct := *found
		on, total := accountGroupedModelCounts(acct, !a.srv.Config().Catalog.ShowEffortVariants)
		signIn := "Change API key"
		if isSubscription(acct) {
			signIn = "Sign in"
			if a.accountSignedIn(acct) {
				signIn = "Re-sign in"
			}
		}
		toggle := "Disable"
		if !acct.Enabled {
			toggle = "Enable"
		}
		expose := acct.ExposeMode
		if expose == "" {
			expose = config.ExposePool
		}
		row = []menuItem{
			{label: "Models", key: "M", value: fmt.Sprintf("%d of %d on", on, total), run: func() tea.Cmd { return a.openAccountModelsModal(acct) }},
			{label: "Edit", key: "e", run: func() tea.Cmd { return a.openAccountEditor(acct) }},
			{label: "Test", key: "t", run: func() tea.Cmd { return a.testAccount(acct) }},
			{label: signIn, key: "l", run: func() tea.Cmd { return a.signInAccount(acct) }},
			{label: "Tools and skills", key: "s", run: func() tea.Cmd { a.openAccountTools(acct); return nil }},
			{label: "Custom usage limits", key: "L", run: func() tea.Cmd { return a.openLimitsModal(&acct) }},
			{label: toggle, key: "d", run: func() tea.Cmd { a.toggleAccount(id); return nil }},
			{label: "Model names", key: "m", value: expose, run: func() tea.Cmd { a.cycleAccountExpose(id); return nil }},
			{label: "Prefix", key: "P", value: acct.EffectivePrefix(), run: func() tea.Cmd { return a.editAccountPrefix(acct) }},
		}
		if isSubscription(acct) {
			profile := "isolated"
			if acct.UseHostProfile {
				profile = "host login"
			}
			row = append(row,
				menuItem{label: "Permissions", key: "p", value: acct.PermissionMode, run: func() tea.Cmd { a.cycleAccountPermission(id); return nil }},
				menuItem{label: "Host profile", key: "H", value: profile, run: func() tea.Cmd { a.toggleHostProfile(id); return nil }},
				menuItem{label: "Configure sandbox", value: sandboxSummary(acct), subTitle: "Sandbox", sub: func() []menuItem { return a.accountSandboxItems(id) }},
				menuItem{label: "Environment", value: envSummary(acct.CustomEnv), subTitle: "Environment", sub: func() []menuItem { return a.accountEnvItems(id) }},
			)
		}
		if acct.Kind == config.KindAPIKey {
			ctxVal := "none"
			if acct.ContextWindow > 0 {
				ctxVal = fmt.Sprintf("%d tokens", acct.ContextWindow)
			}
			row = append(row,
				menuItem{label: "Context window", value: ctxVal, run: func() tea.Cmd { return a.editAccountContextWindow(acct) }},
			)
		}
		if acct.Kind == config.KindAPIKey && acct.LocalServer() {
			startTimeoutVal := "60s (default)"
			if acct.StartTimeoutSeconds > 0 {
				startTimeoutVal = fmt.Sprintf("%ds", acct.StartTimeoutSeconds)
			}
			stopIdleVal := "off"
			if acct.StopAfterIdleSeconds > 0 {
				stopIdleVal = fmt.Sprintf("%ds", acct.StopAfterIdleSeconds)
			}
			row = append(row,
				menuItem{label: "Start command", value: argvList(acct.StartCommand), run: func() tea.Cmd { return a.editAccountStartCommand(acct) }},
				menuItem{label: "Start timeout", value: startTimeoutVal, run: func() tea.Cmd { return a.editAccountStartTimeout(acct) }},
				menuItem{label: "Stop command", value: argvList(acct.StopCommand), run: func() tea.Cmd { return a.editAccountStopCommand(acct) }},
				menuItem{label: "Stop after idle", value: stopIdleVal, run: func() tea.Cmd { return a.editAccountStopAfterIdle(acct) }},
			)
		}
		row = append(row,
			menuItem{label: "Rename", key: "r", run: func() tea.Cmd { return a.editAccountName(acct) }},
			menuItem{label: "Delete", key: "x", run: func() tea.Cmd { a.confirmDeleteAccount(acct); return nil }},
		)
		return row, screen
	}
}

// accountSignedIn reports whether a subscription account already holds a
// login: its own profile has the agent's auth files, or it uses the host
// profile and the host is logged in. An account whose last request was
// refused for auth counts as signed out. Agents apx cannot check count as
// signed out too.
func (a *App) accountSignedIn(acct config.AccountConfig) bool {
	for _, snap := range a.srv.Pool().Snapshots() {
		if snap.ID == acct.ID && snap.State == pool.StateLoginNeeded {
			return false
		}
	}
	if acct.UseHostProfile {
		_, ok := hostauth.Detect(acct.Backend, "")
		return ok
	}
	dir, err := config.ProfileDir(a.srv.DataDir(), acct.Backend, acct.Name)
	return err == nil && hostauth.ProfileHasAuth(acct.Backend, dir)
}

// accountSandboxItems is the list behind Configure sandbox.
func (a *App) accountSandboxItems(id string) []menuItem {
	found := a.srv.Config().FindAccount(id)
	if found == nil {
		return nil
	}
	acct := *found
	return []menuItem{
		{label: "Mode", key: "S", value: sandboxLabel(acct), run: func() tea.Cmd { a.cycleAccountSandbox(id); return nil }},
		{label: "Folders", value: folderList(acct.SandboxFolders), run: func() tea.Cmd { return a.editAccountSandboxFolders(acct, false) }},
		{label: "Read-only folders", value: folderList(acct.SandboxReadFolders), run: func() tea.Cmd { return a.editAccountSandboxFolders(acct, true) }},
		{label: "Network", value: sandboxNetworkLabel(acct), run: func() tea.Cmd { a.cycleAccountSandboxNetwork(id); return nil }},
	}
}

// sandboxSummary is the sandbox mode with a set network limit after it, as
// the account menu shows it: "off", "bwrap", "bwrap · proxy".
func sandboxSummary(acct config.AccountConfig) string {
	mode := string(acct.Sandbox)
	if mode == "" {
		mode = "off"
	}
	if acct.SandboxNetwork != "" {
		mode += " · " + string(acct.SandboxNetwork)
	}
	if sandboxOS != "linux" {
		mode += " (Linux only)"
	}
	return mode
}

// sandboxOS is the system apx runs on. The sandbox works on Linux only, and
// the menu says so elsewhere. Tests replace it.
var sandboxOS = runtime.GOOS

const sandboxLinuxOnly = "The sandbox works on Linux only; macOS and Windows have none"

// sandboxLabel is an account's sandbox mode as the menu shows it.
func sandboxLabel(acct config.AccountConfig) string {
	mode := string(acct.Sandbox)
	if mode == "" {
		mode = "off"
	}
	if sandboxOS != "linux" {
		return mode + " (Linux only)"
	}
	return mode
}

// sandboxNetworkLabel is an account's sandbox_network as the menu shows it,
// with what stands in its way.
func sandboxNetworkLabel(acct config.AccountConfig) string {
	network := string(acct.SandboxNetwork)
	if network == "" {
		network = "open"
	}
	switch {
	case sandboxOS != "linux":
		return network + " (Linux only)"
	case acct.Sandbox != sandbox.ModeBwrap:
		return network + " (needs bwrap)"
	}
	return network
}

// folderList joins an account's sandbox folders for the menu, or "none".
func folderList(folders []string) string {
	if len(folders) == 0 {
		return "none"
	}
	return joinArgs(folders)
}

// joinArgs joins folders or arguments the way they are typed back into an
// edit box, empty for none.
func joinArgs(args []string) string {
	parts := make([]string, len(args))
	for i, arg := range args {
		parts[i] = quoteArg(arg)
	}
	return strings.Join(parts, " ")
}

// argvList joins a command's arguments for the menu, or "none".
func argvList(argv []string) string {
	if len(argv) == 0 {
		return "none"
	}
	return joinArgs(argv)
}

// quoteArg wraps an argument in quotes when it holds spaces, so typing it
// back into an edit box gives the same words again.
func quoteArg(arg string) string {
	if !strings.ContainsAny(arg, " \t") {
		return arg
	}
	if !strings.Contains(arg, "'") {
		return "'" + arg + "'"
	}
	return `"` + arg + `"`
}

// splitArgv splits an edit box's text into arguments: words separated by
// spaces, with a single- or double-quoted part counted as one word so a
// folder or file name with spaces survives. Backslashes are plain
// characters, not escapes.
func splitArgv(line string) ([]string, error) {
	var args []string
	var cur strings.Builder
	inWord := false
	for i := 0; i < len(line); {
		c := line[i]
		switch {
		case c == ' ' || c == '\t':
			if inWord {
				args = append(args, cur.String())
				cur.Reset()
				inWord = false
			}
			i++
		case c == '"' || c == '\'':
			end := strings.IndexByte(line[i+1:], c)
			if end < 0 {
				return nil, fmt.Errorf("a %c quote is left open", c)
			}
			cur.WriteString(line[i+1 : i+1+end])
			inWord = true
			i += end + 2
		default:
			cur.WriteByte(c)
			inWord = true
			i++
		}
	}
	if inWord || cur.Len() > 0 {
		args = append(args, cur.String())
	}
	return args, nil
}

// cycleAccountSandbox steps the agent sandbox: off -> landlock -> bwrap. The
// ACP worker restarts, so the next turn runs under the new mode. Outside
// Linux there is nothing to switch on: a setting that came with the config
// is switched off, and otherwise the status line says why nothing changed.
func (a *App) cycleAccountSandbox(id string) {
	cfg := a.srv.Config()
	acct := cfg.FindAccount(id)
	if acct == nil || !isSubscription(*acct) {
		return
	}
	switch {
	case sandboxOS != "linux" && acct.Sandbox == "":
		a.setStatus(sandboxLinuxOnly, true)
		return
	case sandboxOS != "linux", acct.Sandbox == sandbox.ModeBwrap:
		acct.Sandbox = ""
	case acct.Sandbox == sandbox.ModeLandlock:
		acct.Sandbox = sandbox.ModeBwrap
	default:
		acct.Sandbox = sandbox.ModeLandlock
	}
	if acct.Kind == config.KindACP {
		a.srv.ACP().StopAccount(acct.ID)
	}
	_ = a.srv.ReloadConfig(cfg)
	if acct.SandboxNetwork != "" && acct.Sandbox != sandbox.ModeBwrap {
		// apx refuses to start the agent rather than open its network.
		a.setStatus(fmt.Sprintf("%s sandbox: %s; its network limit needs bwrap, so the agent will not start", acct.Name, sandboxLabel(*acct)), true)
		return
	}
	a.setStatus(fmt.Sprintf("%s sandbox: %s", acct.Name, sandboxLabel(*acct)), false)
}

// cycleAccountSandboxNetwork steps what a bwrap sandbox may reach: open (the
// host's network) -> proxy (the internet through apx, nothing local) -> none.
// Only bwrap can enforce it, so without bwrap a limit is not switched on; one
// that is set can still be cleared.
func (a *App) cycleAccountSandboxNetwork(id string) {
	cfg := a.srv.Config()
	acct := cfg.FindAccount(id)
	if acct == nil || !isSubscription(*acct) {
		return
	}
	switch {
	case acct.SandboxNetwork != "" && (sandboxOS != "linux" || acct.Sandbox != sandbox.ModeBwrap):
		acct.SandboxNetwork = ""
	case sandboxOS != "linux":
		a.setStatus(sandboxLinuxOnly, true)
		return
	case acct.Sandbox != sandbox.ModeBwrap:
		a.setStatus("Only the bwrap sandbox can limit the network; set Sandbox to bwrap first", true)
		return
	case acct.SandboxNetwork == "":
		acct.SandboxNetwork = sandbox.NetworkProxy
	case acct.SandboxNetwork == sandbox.NetworkProxy:
		acct.SandboxNetwork = sandbox.NetworkNone
	default:
		acct.SandboxNetwork = ""
	}
	if acct.Kind == config.KindACP {
		a.srv.ACP().StopAccount(acct.ID)
	}
	_ = a.srv.ReloadConfig(cfg)
	notes := map[config.SandboxNetwork]string{
		"":                   "open",
		sandbox.NetworkProxy: "proxy (internet through apx, nothing local)",
		sandbox.NetworkNone:  "none (offline)",
	}
	a.setStatus(fmt.Sprintf("%s sandbox network: %s", acct.Name, notes[acct.SandboxNetwork]), false)
}

// editAccountSandboxFolders edits the folders sessions may work in, or the
// read-only ones. The agent restarts, so the next turn runs with them.
func (a *App) editAccountSandboxFolders(selected config.AccountConfig, readOnly bool) tea.Cmd {
	title, field := "Sandbox Folders", &selected.SandboxFolders
	hint := "Folders sessions may work in, separated by spaces; quote a folder that has spaces (blank = none)"
	if readOnly {
		title, field = "Sandbox Read Folders", &selected.SandboxReadFolders
		hint = "Extra folders sessions may only read, separated by spaces (blank = none)"
	}
	return a.openEditModal(title, hint, joinArgs(*field), func(val string) error {
		folders, err := splitArgv(val)
		if err != nil {
			return err
		}
		cfg := a.srv.Config()
		acct := cfg.FindAccount(selected.ID)
		if acct == nil {
			return fmt.Errorf("account %q is gone", selected.ID)
		}
		if readOnly {
			acct.SandboxReadFolders = folders
		} else {
			acct.SandboxFolders = folders
		}
		if acct.Kind == config.KindACP {
			a.srv.ACP().StopAccount(acct.ID)
		}
		_ = a.srv.ReloadConfig(cfg)
		a.setStatus(fmt.Sprintf("%s %s: %s", acct.Name, strings.ToLower(title), folderList(folders)), false)
		return nil
	})
}

// editAccountStartCommand edits the command apx runs, without a shell, when
// the account's local server is not listening.
func (a *App) editAccountStartCommand(selected config.AccountConfig) tea.Cmd {
	return a.openEditModal("Start Command", "Run without a shell when the local server is not listening, e.g. llama-server --port 8080 (blank = clear)", joinArgs(selected.StartCommand), func(val string) error {
		argv, err := splitArgv(val)
		if err != nil {
			return err
		}
		cfg := a.srv.Config()
		acct := cfg.FindAccount(selected.ID)
		if acct == nil {
			return fmt.Errorf("account %q is gone", selected.ID)
		}
		acct.StartCommand = argv
		if len(argv) > 0 {
			if err := acct.CheckStartCommand(); err != nil {
				return err
			}
		}
		_ = a.srv.ReloadConfig(cfg)
		a.setStatus("Start command for "+acct.Backend+"/"+acct.Name+": "+argvList(argv), false)
		return nil
	})
}

func (a *App) editAccountStartTimeout(selected config.AccountConfig) tea.Cmd {
	return a.openEditModal("Start Timeout (seconds)", "Seconds to wait for local server to answer (0 = 60s default, max 600)", strconv.Itoa(selected.StartTimeoutSeconds), func(val string) error {
		v, err := strconv.Atoi(orZero(val))
		if err != nil || v < 0 || v > 600 {
			return fmt.Errorf("enter 0 (default) or 1-600 seconds")
		}
		cfg := a.srv.Config()
		acct := cfg.FindAccount(selected.ID)
		if acct == nil {
			return fmt.Errorf("account %q is gone", selected.ID)
		}
		acct.StartTimeoutSeconds = v
		_ = a.srv.ReloadConfig(cfg)
		a.setStatus(fmt.Sprintf("Start timeout for %s/%s: %ds", acct.Backend, acct.Name, v), false)
		return nil
	})
}

func (a *App) editAccountStopCommand(selected config.AccountConfig) tea.Cmd {
	return a.openEditModal("Stop Command", "Run without a shell when the started local server is idle (blank = clear)", joinArgs(selected.StopCommand), func(val string) error {
		argv, err := splitArgv(val)
		if err != nil {
			return err
		}
		cfg := a.srv.Config()
		acct := cfg.FindAccount(selected.ID)
		if acct == nil {
			return fmt.Errorf("account %q is gone", selected.ID)
		}
		acct.StopCommand = argv
		if len(argv) > 0 && acct.StopAfterIdleSeconds > 0 {
			if err := acct.CheckStopCommand(); err != nil {
				return err
			}
		}
		_ = a.srv.ReloadConfig(cfg)
		a.setStatus("Stop command for "+acct.Backend+"/"+acct.Name+": "+argvList(argv), false)
		return nil
	})
}

func (a *App) editAccountStopAfterIdle(selected config.AccountConfig) tea.Cmd {
	return a.openEditModal("Stop After Idle (seconds)", "Idle seconds before running stop command (blank or 0 = never)", strconv.Itoa(selected.StopAfterIdleSeconds), func(val string) error {
		v, err := strconv.Atoi(orZero(val))
		if err != nil || v < 0 {
			return fmt.Errorf("enter 0 (never) or a positive number of seconds")
		}
		cfg := a.srv.Config()
		acct := cfg.FindAccount(selected.ID)
		if acct == nil {
			return fmt.Errorf("account %q is gone", selected.ID)
		}
		acct.StopAfterIdleSeconds = v
		_ = a.srv.ReloadConfig(cfg)
		a.setStatus(fmt.Sprintf("Stop after idle for %s/%s: %ds", acct.Backend, acct.Name, v), false)
		return nil
	})
}

func (a *App) editAccountContextWindow(selected config.AccountConfig) tea.Cmd {
	return a.openEditModal("Context Window (tokens)", "Model context window for auto-compact % (blank or 0 = unset)", strconv.Itoa(selected.ContextWindow), func(val string) error {
		v, err := strconv.Atoi(orZero(val))
		if err != nil || v < 0 {
			return fmt.Errorf("enter 0 (unset) or a positive token count")
		}
		cfg := a.srv.Config()
		acct := cfg.FindAccount(selected.ID)
		if acct == nil {
			return fmt.Errorf("account %q is gone", selected.ID)
		}
		acct.ContextWindow = v
		_ = a.srv.ReloadConfig(cfg)
		a.setStatus(fmt.Sprintf("Context window for %s/%s: %d", acct.Backend, acct.Name, v), false)
		return nil
	})
}

func envSummary(env map[string]string) string {
	if len(env) == 0 {
		return "none"
	}
	return fmt.Sprintf("%d var(s)", len(env))
}

func (a *App) accountEnvItems(id string) []menuItem {
	found := a.srv.Config().FindAccount(id)
	if found == nil {
		return nil
	}
	acct := *found
	items := []menuItem{
		{label: "Set variable", run: func() tea.Cmd {
			return a.openEditModal("Set Environment Variable", "Format: KEY=value (restarts ACP worker on next turn)", "", func(val string) error {
				k, v, ok := strings.Cut(strings.TrimSpace(val), "=")
				k = strings.TrimSpace(k)
				if !ok || k == "" {
					return fmt.Errorf("use KEY=value")
				}
				cfg := a.srv.Config()
				target := cfg.FindAccount(id)
				if target == nil {
					return fmt.Errorf("account %q is gone", id)
				}
				if target.CustomEnv == nil {
					target.CustomEnv = map[string]string{}
				}
				target.CustomEnv[k] = v
				if target.Kind == config.KindACP {
					a.srv.ACP().StopAccount(target.ID)
				}
				_ = a.srv.ReloadConfig(cfg)
				a.setStatus(fmt.Sprintf("Set %s for %s/%s", k, target.Backend, target.Name), false)
				return nil
			})
		}},
	}
	keys := make([]string, 0, len(acct.CustomEnv))
	for k := range acct.CustomEnv {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		key := k
		items = append(items, menuItem{
			label: "Remove " + key,
			value: acct.CustomEnv[key],
			run: func() tea.Cmd {
				cfg := a.srv.Config()
				target := cfg.FindAccount(id)
				if target != nil && target.CustomEnv != nil {
					delete(target.CustomEnv, key)
					if target.Kind == config.KindACP {
						a.srv.ACP().StopAccount(target.ID)
					}
					_ = a.srv.ReloadConfig(cfg)
					a.setStatus(fmt.Sprintf("Removed %s from %s/%s", key, target.Backend, target.Name), false)
				}
				return nil
			},
		})
	}
	return items
}

func (a *App) toggleAccount(id string) {
	cfg := a.srv.Config()
	acct := cfg.FindAccount(id)
	if acct == nil {
		return
	}
	acct.Enabled = !acct.Enabled
	if acct.Enabled {
		acct.DisabledReason = ""
		a.srv.Pool().ClearHealth(acct.ID)
		a.setStatus("Enabled "+acct.Name, false)
	} else {
		a.srv.ACP().StopAccount(acct.ID)
		a.setStatus("Disabled "+acct.Name, false)
	}
	_ = a.srv.ReloadConfig(cfg)
}

// cycleAccountExpose steps the model naming: pool -> prefix -> both.
func (a *App) cycleAccountExpose(id string) {
	cfg := a.srv.Config()
	acct := cfg.FindAccount(id)
	if acct == nil {
		return
	}
	switch acct.ExposeMode {
	case config.ExposePool, "":
		acct.ExposeMode = config.ExposePrefix
	case config.ExposePrefix:
		acct.ExposeMode = config.ExposeBoth
	default:
		acct.ExposeMode = config.ExposePool
	}
	_ = a.srv.ReloadConfig(cfg)
	a.setStatus(fmt.Sprintf("%s model exposure: %s (prefix=%q)", acct.Name, acct.ExposeMode, acct.EffectivePrefix()), false)
}

func (a *App) editAccountPrefix(selected config.AccountConfig) tea.Cmd {
	return a.openEditModal("Model Prefix", "Prefix for "+selected.Backend+"/"+selected.Name+" (e.g. a- -> a-gemini-4-neon)", selected.EffectivePrefix(), func(val string) error {
		cfg := a.srv.Config()
		if acct := cfg.FindAccount(selected.ID); acct != nil {
			acct.ModelPrefix = val
			if val != "" && acct.ExposeMode == config.ExposePool {
				acct.ExposeMode = config.ExposePrefix
			}
			_ = a.srv.ReloadConfig(cfg)
			a.setStatus(fmt.Sprintf("Set %s prefix=%q (mode=%s)", acct.Name, acct.EffectivePrefix(), acct.ExposeMode), false)
		}
		return nil
	})
}

func (a *App) editAccountName(selected config.AccountConfig) tea.Cmd {
	return a.openEditModal("Rename Account", "New name for "+selected.Backend+"/"+selected.Name+" (moves profile & updates routing)", selected.Name, func(val string) error {
		if err := a.renameAccount(selected.ID, val); err != nil {
			return err
		}
		a.setStatus("Renamed account to "+selected.Backend+"/"+val, false)
		return nil
	})
}

// toggleHostProfile switches a subscription account between its isolated
// profile and the host's own login (~/.claude, ~/.codex, ~/.gemini).
func (a *App) toggleHostProfile(id string) {
	cfg := a.srv.Config()
	acct := cfg.FindAccount(id)
	if acct == nil || !isSubscription(*acct) {
		return
	}
	acct.UseHostProfile = !acct.UseHostProfile
	if acct.Kind == config.KindACP {
		a.srv.ACP().StopAccount(acct.ID)
	}
	_ = a.srv.ReloadConfig(cfg)
	mode := "isolated profile"
	if acct.UseHostProfile {
		mode = "host CLI login"
	}
	a.setStatus(fmt.Sprintf("%s switched to %s", acct.Name, mode), false)
}

func (a *App) cycleAccountPermission(id string) {
	cfg := a.srv.Config()
	acct := cfg.FindAccount(id)
	if acct == nil || !isSubscription(*acct) {
		return
	}
	switch acct.PermissionMode {
	case config.PermDeny:
		acct.PermissionMode = config.PermAsk
	case config.PermAsk:
		acct.PermissionMode = config.PermAutoApprove
	default:
		acct.PermissionMode = config.PermDeny
	}
	acct.PermissionModeExplicit = true
	_ = a.srv.ReloadConfig(cfg)
	a.setStatus(fmt.Sprintf("%s permission mode: %s", acct.Name, acct.PermissionMode), false)
}

// signInAccount starts the login flow for a subscription account, or asks for
// a new key for an API-key account.
func (a *App) signInAccount(selected config.AccountConfig) tea.Cmd {
	if isSubscription(selected) {
		a.openLoginPrompt(selected)
		return nil
	}
	return a.openEditModalCmd("Update API Key", "Paste new API key for "+selected.Backend+"/"+selected.Name, "", func(val string) (tea.Cmd, error) {
		if val == "" {
			return nil, fmt.Errorf("API key cannot be empty")
		}
		if err := a.srv.Secrets().Set(selected.ID, val); err != nil {
			return nil, err
		}
		a.srv.Pool().ClearHealth(selected.ID)
		_ = a.srv.ReloadConfig(a.srv.Config())
		a.setStatus("Updated API key for "+selected.Name+" — fetching models...", false)
		return a.testAccountCmd(selected), nil
	})
}

func (a *App) testAccount(selected config.AccountConfig) tea.Cmd {
	a.setStatus("Testing "+selected.Backend+"/"+selected.Name+"...", false)
	return a.testAccountCmd(selected)
}

func (a *App) confirmDeleteAccount(target config.AccountConfig) {
	text := fmt.Sprintf("Delete account %q?", target.Backend+"/"+target.Name)
	if target.Kind == config.KindACP {
		text += "\nIts isolated profile directory will also be permanently deleted."
	}
	a.askConfirm("Confirm Account Deletion", text, "delete permanently", func() { a.performDeleteAccount(target) })
}

func (a *App) performDeleteAccount(target config.AccountConfig) {
	a.srv.ACP().StopAccount(target.ID)
	_ = a.srv.Secrets().Delete(target.ID)
	if target.Kind == config.KindACP {
		_ = config.DeleteProfileDir(a.srv.DataDir(), target.Backend, target.Name)
	}
	cfg := a.srv.Config()
	kept := cfg.Accounts[:0]
	for _, acct := range cfg.Accounts {
		if acct.ID != target.ID {
			kept = append(kept, acct)
		}
	}
	cfg.Accounts = kept
	_ = a.srv.ReloadConfig(cfg)
	a.setStatus("Deleted account "+target.Backend+"/"+target.Name, false)
}

func (a *App) viewAccounts(bodyHeight int) string {
	accts := a.filteredAccounts()
	snaps := make(map[string]pool.AccountSnapshot)
	for _, s := range a.srv.LiveSnapshots() {
		snaps[s.ID] = s
	}
	healthRep := a.srv.LiveHealth()
	healthByID := make(map[string]health.Result, len(healthRep.Accounts))
	for _, hr := range healthRep.Accounts {
		healthByID[hr.AccountID] = hr
	}

	fullW := max(a.width-2, 40)
	innerW := fullW - 4

	// Fixed columns plus two cursor cells and the two-cell gaps must stay
	// inside the card or rows wrap. Narrow terminals drop the PROBE column
	// (the selected account's health is still in the footer below).
	acctW, kindW, stateW, exposeW, modelW := 16, 7, 8, 10, 6
	probeW := 0
	if innerW >= 90 {
		probeW = 10
		acctW, kindW, stateW, exposeW, modelW = 18, 8, 10, 13, 7
	}
	gaps := 5
	if probeW > 0 {
		gaps = 6
	}
	detailsW := max(innerW-2-(acctW+kindW+stateW+probeW+exposeW+modelW)-2*gaps, 0)
	if detailsW < 8 {
		// Too narrow for a DETAILS cell: the row ends at MODELS.
		detailsW = 0
	}

	var lines []string
	lines = append(lines, a.styles.Title.Render(fmt.Sprintf("Accounts (%d)", len(accts))))
	lines = append(lines, a.styles.Divider.Render(strings.Repeat("─", innerW)))

	if len(accts) == 0 {
		lines = append(lines, "")
		lines = append(lines, a.styles.Muted.Render("  No matching accounts. Add one or install tools from the actions menu."))
		return a.styles.Card.Width(fullW).Height(bodyHeight - 2).Render(strings.Join(lines, "\n"))
	}

	headerCells := []string{
		a.styles.TableHeader.Render(fmt.Sprintf("%-*s", acctW, "ACCOUNT")),
		a.styles.TableHeader.Render(fmt.Sprintf("%-*s", kindW, "KIND")),
		a.styles.TableHeader.Render(fmt.Sprintf("%-*s", stateW, "STATE")),
	}
	if probeW > 0 {
		headerCells = append(headerCells, a.styles.TableHeader.Render(fmt.Sprintf("%-*s", probeW, "PROBE")))
	}
	headerCells = append(headerCells,
		a.styles.TableHeader.Render(fmt.Sprintf("%-*s", exposeW, "EXPOSE")),
		a.styles.TableHeader.Render(fmt.Sprintf("%-*s", modelW, "MODELS")),
	)
	if detailsW > 0 {
		headerCells = append(headerCells, a.styles.TableHeader.Render("DETAILS"))
	}
	lines = append(lines, "  "+a.styles.JoinRow(2, headerCells...))

	maxRows := max(bodyHeight-11, 1)
	start := 0
	if a.acctCursor >= maxRows {
		start = a.acctCursor - maxRows + 1
	}

	for i := start; i < len(accts) && i < start+maxRows; i++ {
		acct := accts[i]
		snap := snaps[acct.ID]
		hr := healthByID[acct.ID]
		expose := acct.ExposeMode
		if expose == "" {
			expose = config.ExposePool
		}
		if expose == config.ExposePrefix || expose == config.ExposeBoth {
			expose = fmt.Sprintf("%s:%s", expose, acct.EffectivePrefix())
		}
		extra := acct.BaseURL
		if acct.Kind == config.KindACP || acct.Kind == config.KindCLI {
			prof := "iso"
			if acct.UseHostProfile {
				prof = "host"
			}
			extra = fmt.Sprintf("perm=%s %s cap=%d", acct.PermissionMode, prof, acct.MaxConcurrency)
		}
		enabledModels, totalModels := accountGroupedModelCounts(acct, !a.srv.Config().Catalog.ShowEffortVariants)
		modelCol := fmt.Sprintf("%d/%d", enabledModels, totalModels)
		if i == a.acctCursor {
			cells := []string{
				fmt.Sprintf("%-*s", acctW, truncate(acct.Backend+"/"+acct.Name, acctW)),
				fmt.Sprintf("%-*s", kindW, truncate(acct.Kind, kindW)),
				fmt.Sprintf("%-*s", stateW, truncate(plainStateText(snap), stateW)),
			}
			if probeW > 0 {
				cells = append(cells, fmt.Sprintf("%-*s", probeW, truncate(plainProbeText(hr), probeW)))
			}
			cells = append(cells,
				fmt.Sprintf("%-*s", exposeW, truncate(expose, exposeW)),
				fmt.Sprintf("%-*s", modelW, truncate(modelCol, modelW)),
			)
			if detailsW > 0 {
				cells = append(cells, truncate(extra, detailsW))
			}
			row := strings.Join(cells, "  ")
			lines = append(lines, a.styles.Selected.Width(innerW).Render("> "+row))
		} else {
			cells := []string{
				a.styles.PadCell(truncate(acct.Backend+"/"+acct.Name, acctW), acctW),
				a.styles.PadCell(a.styles.Muted.Render(truncate(acct.Kind, kindW)), kindW),
				a.styles.PadCell(a.renderState(snap), stateW),
			}
			if probeW > 0 {
				cells = append(cells, a.styles.PadCell(a.renderProbeShort(hr), probeW))
			}
			cells = append(cells,
				a.styles.PadCell(truncate(expose, exposeW), exposeW),
				a.styles.PadCell(truncate(modelCol, modelW), modelW),
			)
			if detailsW > 0 {
				cells = append(cells, truncate(extra, detailsW))
			}
			lines = append(lines, "  "+a.styles.JoinRow(2, cells...))
		}
	}

	// Detail footer inside card for selected account
	if a.acctCursor >= 0 && a.acctCursor < len(accts) {
		sel := accts[a.acctCursor]
		snap := snaps[sel.ID]
		hr := healthByID[sel.ID]
		lines = append(lines, "")
		lines = append(lines, a.styles.Divider.Render(strings.Repeat("─", innerW)))
		if sel.Kind == config.KindACP {
			pdir, _ := config.ProfileDir(a.srv.DataDir(), sel.Backend, sel.Name)
			lines = append(lines, a.styles.Muted.Render("Profile: "+truncate(pdir, innerW-10)))
		} else {
			lines = append(lines, a.styles.Muted.Render("Base URL: "+truncate(sel.BaseURL, innerW-11)))
		}
		healthSummary := "not probed yet"
		if !hr.CheckedAt.IsZero() {
			ago := time.Since(hr.CheckedAt).Round(time.Second)
			healthSummary = fmt.Sprintf("%s · %s · %d models · checked %s ago", hr.Status, usage.FormatLatency(hr.LatencyMs), hr.ModelsFound, ago)
			if hr.Error != "" {
				healthSummary += " · " + hr.Error
			}
			if hr.Status == health.StatusStopped {
				healthSummary = fmt.Sprintf("stopped, %s · checked %s ago", health.StoppedNote, ago)
			}
		}
		lines = append(lines, a.styles.Muted.Render("Health:  "+truncate(healthSummary, innerW-10)))
		modelSummary := formatAccountModelsSummary(sel, !a.srv.Config().Catalog.ShowEffortVariants)
		lines = append(lines, a.styles.Muted.Render("Models:  "+truncate(modelSummary, innerW-10)))
		if sel.ActiveHours != "" {
			hoursLine := sel.ActiveHours
			if snap.State == pool.StateOffHours && snap.NextActiveAt != nil {
				if now := time.Now(); snap.NextActiveAt.After(now) {
					hoursLine += " (opens in " + quota.FormatResetIn(snap.NextActiveAt, now) + ")"
				}
			}
			lines = append(lines, a.styles.Muted.Render("Hours:   "+truncate(hoursLine, innerW-10)))
		}
		if snap.LastError != "" {
			lines = append(lines, a.styles.StateErr.Render("Error:   "+truncate(snap.LastError, innerW-10)))
		}
	}

	return a.styles.Card.Width(fullW).Height(bodyHeight - 2).Render(strings.Join(lines, "\n"))
}

func plainStateText(s pool.AccountSnapshot) string {
	switch s.State {
	case pool.StateReady:
		return "● ready"
	case pool.StateBusy:
		return "◐ busy"
	case pool.StateCoolingDown:
		return "◷ cool"
	case pool.StateOffHours:
		if now := time.Now(); s.NextActiveAt != nil && s.NextActiveAt.After(now) {
			return "◷ " + quota.FormatResetIn(s.NextActiveAt, now)
		}
		return "◷ hours"
	case pool.StateLoginNeeded:
		return "▲ login"
	default:
		return "○ off"
	}
}

func plainProbeText(r health.Result) string {
	switch r.Status {
	case health.StatusHealthy:
		return usage.FormatLatency(r.LatencyMs)
	case health.StatusDegraded:
		return "degraded"
	case health.StatusUnhealthy:
		return "down"
	case health.StatusStopped:
		return "stopped"
	default:
		return "—"
	}
}

func accountGroupedModelCounts(acct config.AccountConfig, groupThinking bool) (enabledCount, totalCount int) {
	catalog := acct.AvailableModels
	if len(catalog) < len(acct.Models) {
		catalog = acct.Models
	}
	if !groupThinking {
		return len(acct.Models), len(catalog)
	}
	enGrouped, _ := router.GroupEffortVariants(acct.Models)
	totGrouped, _ := router.GroupEffortVariants(catalog)
	return len(enGrouped), max(len(totGrouped), len(enGrouped))
}

func formatAccountModelsSummary(acct config.AccountConfig, groupThinking bool) string {
	if !groupThinking {
		return strings.Join(acct.Models, ", ")
	}
	grouped, effortsByBase := router.GroupEffortVariants(acct.Models)
	parts := make([]string, 0, len(grouped))
	for _, m := range grouped {
		effs := effortsByBase[m]
		if len(effs) == 0 && len(acct.ModelEfforts) > 0 {
			if me := acct.ModelEfforts[m]; len(me) > 0 {
				effs = me
			} else if len(effortsByBase) == 0 && len(acct.ModelEfforts["*"]) > 0 {
				effs = acct.ModelEfforts["*"]
			}
		}
		if c := acct.CustomEffortsFor(m); len(c) > 0 {
			effs = c
		}
		if len(effs) > 0 {
			parts = append(parts, fmt.Sprintf("%s (%s)", m, strings.Join(effs, "/")))
		} else {
			parts = append(parts, m)
		}
	}
	return strings.Join(parts, ", ")
}
