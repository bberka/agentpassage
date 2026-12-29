package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/setup"
)

type deviceSetupMode int

const (
	dsModeCopy deviceSetupMode = iota
	dsModeRemote
)

type deviceSetupStep int

const (
	dsStepChoice deviceSetupStep = iota
	dsStepForm
	dsStepPreview
)

type deviceSetupToggleKind int

const (
	dsToggleSubs deviceSetupToggleKind = iota
	dsToggleAPIKeys
	dsToggleCommands
)

type deviceSetupToggle struct {
	kind  deviceSetupToggleKind
	label string
	note  string
	on    bool
}

type deviceSetupState struct {
	step         deviceSetupStep
	mode         deviceSetupMode
	choiceCursor int

	urlInput  textinput.Model
	keyInput  textinput.Model
	nameInput textinput.Model
	focus     int

	loading bool
	errMsg  string

	bundle  *setup.ExportBundle
	summary setup.ImportSummary
	toggles []deviceSetupToggle
	cursor  int
}

type deviceSetupFetchedMsg struct {
	bundle *setup.ExportBundle
	err    error
}

type deviceSetupKeysMsg struct {
	apiKeys map[string]string
	err     error
}

type deviceSetupRemoteMsg struct {
	url    string
	apiKey string
	name   string
	models []string
	err    error
}

func (a *App) openDeviceSetup() {
	urlIn := textinput.New()
	urlIn.Placeholder = "https://host.tailnet.ts.net"
	urlIn.CharLimit = 256

	keyIn := textinput.New()
	keyIn.Placeholder = "apx-..."
	keyIn.EchoMode = textinput.EchoPassword
	keyIn.EchoCharacter = '•'
	keyIn.CharLimit = 256

	nameIn := textinput.New()
	nameIn.Placeholder = "remote-apx"
	nameIn.SetValue("remote-apx")
	nameIn.CharLimit = 48

	a.deviceSetup = &deviceSetupState{
		step:      dsStepChoice,
		mode:      dsModeCopy,
		urlInput:  urlIn,
		keyInput:  keyIn,
		nameInput: nameIn,
	}
	a.modal = modalDeviceSetup
}

func (ds *deviceSetupState) fieldCount() int {
	if ds.mode == dsModeRemote {
		return 3
	}
	return 2
}

func (ds *deviceSetupState) syncFocus() {
	ds.urlInput.Blur()
	ds.keyInput.Blur()
	ds.nameInput.Blur()
	switch ds.focus {
	case 0:
		ds.urlInput.Focus()
	case 1:
		ds.keyInput.Focus()
	case 2:
		ds.nameInput.Focus()
	}
}

func (ds *deviceSetupState) toggleValue(kind deviceSetupToggleKind) bool {
	for _, t := range ds.toggles {
		if t.kind == kind {
			return t.on
		}
	}
	return false
}

func (a *App) updateDeviceSetupModal(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	ds := a.deviceSetup
	if ds == nil {
		a.modal = modalNone
		return a, nil
	}
	if ds.loading {
		if msg.String() == "esc" {
			ds.loading = false
			ds.errMsg = "Cancelled."
		}
		return a, nil
	}

	switch ds.step {
	case dsStepChoice:
		switch msg.String() {
		case "up", "k":
			if ds.choiceCursor > 0 {
				ds.choiceCursor--
			}
		case "down", "j":
			if ds.choiceCursor < 1 {
				ds.choiceCursor++
			}
		case "1":
			ds.choiceCursor = 0
			ds.mode = dsModeCopy
			ds.step = dsStepForm
			ds.focus = 0
			ds.errMsg = ""
			ds.syncFocus()
			return a, textinput.Blink
		case "2":
			ds.choiceCursor = 1
			ds.mode = dsModeRemote
			ds.step = dsStepForm
			ds.focus = 0
			ds.errMsg = ""
			ds.syncFocus()
			return a, textinput.Blink
		case "enter":
			if ds.choiceCursor == 0 {
				ds.mode = dsModeCopy
			} else {
				ds.mode = dsModeRemote
			}
			ds.step = dsStepForm
			ds.focus = 0
			ds.errMsg = ""
			ds.syncFocus()
			return a, textinput.Blink
		case "esc", "q":
			a.modal = modalNone
			a.deviceSetup = nil
		}
		return a, nil

	case dsStepForm:
		switch msg.String() {
		case "esc":
			ds.step = dsStepChoice
			ds.errMsg = ""
			return a, nil
		case "tab", "down":
			ds.focus = (ds.focus + 1) % ds.fieldCount()
			ds.syncFocus()
			return a, textinput.Blink
		case "shift+tab", "up":
			ds.focus = (ds.focus - 1 + ds.fieldCount()) % ds.fieldCount()
			ds.syncFocus()
			return a, textinput.Blink
		case "enter":
			if ds.focus < ds.fieldCount()-1 {
				ds.focus++
				ds.syncFocus()
				return a, textinput.Blink
			}
			return a.submitDeviceSetupForm()
		case "ctrl+s":
			return a.submitDeviceSetupForm()
		default:
			var cmd tea.Cmd
			switch ds.focus {
			case 0:
				ds.urlInput, cmd = ds.urlInput.Update(msg)
			case 1:
				ds.keyInput, cmd = ds.keyInput.Update(msg)
			case 2:
				ds.nameInput, cmd = ds.nameInput.Update(msg)
			}
			return a, cmd
		}

	case dsStepPreview:
		switch msg.String() {
		case "esc":
			ds.step = dsStepForm
			ds.errMsg = ""
			ds.syncFocus()
			return a, textinput.Blink
		case "up", "k":
			if ds.cursor > 0 {
				ds.cursor--
			}
		case "down", "j":
			if ds.cursor < len(ds.toggles)-1 {
				ds.cursor++
			}
		case " ":
			if ds.cursor >= 0 && ds.cursor < len(ds.toggles) {
				ds.toggles[ds.cursor].on = !ds.toggles[ds.cursor].on
			}
		case "enter":
			if ds.toggleValue(dsToggleAPIKeys) && len(ds.summary.StoredAPIKeys) > 0 {
				ds.loading = true
				ds.errMsg = ""
				rawURL := strings.TrimSpace(ds.urlInput.Value())
				key := strings.TrimSpace(ds.keyInput.Value())
				return a, func() tea.Msg {
					ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					defer cancel()
					b, err := setup.FetchExport(ctx, nil, rawURL, key, true)
					if err != nil {
						return deviceSetupKeysMsg{err: err}
					}
					return deviceSetupKeysMsg{apiKeys: b.APIKeys}
				}
			}
			return a.finishDeviceCopy(nil)
		}
		return a, nil
	}
	return a, nil
}

func (a *App) submitDeviceSetupForm() (tea.Model, tea.Cmd) {
	ds := a.deviceSetup
	rawURL := strings.TrimSpace(ds.urlInput.Value())
	key := strings.TrimSpace(ds.keyInput.Value())

	if ds.mode == dsModeCopy {
		if err := setup.ValidateExportURL(rawURL); err != nil {
			ds.errMsg = err.Error()
			return a, nil
		}
		if key == "" {
			ds.errMsg = "An admin API key is required to copy setup."
			return a, nil
		}
		ds.loading = true
		ds.errMsg = ""
		return a, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			bundle, err := setup.FetchExport(ctx, nil, rawURL, key, false)
			return deviceSetupFetchedMsg{bundle: bundle, err: err}
		}
	}

	if _, _, err := setup.NormalizeGatewayURL(rawURL); err != nil {
		ds.errMsg = err.Error()
		return a, nil
	}
	name := strings.TrimSpace(ds.nameInput.Value())
	if name == "" {
		name = "remote-apx"
	}
	ds.loading = true
	ds.errMsg = ""
	return a, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		models, err := setup.ProbeRemoteAPI(ctx, nil, rawURL, key)
		return deviceSetupRemoteMsg{url: rawURL, apiKey: key, name: name, models: models, err: err}
	}
}

func (a *App) handleDeviceSetupFetched(msg deviceSetupFetchedMsg) (tea.Model, tea.Cmd) {
	ds := a.deviceSetup
	if ds == nil {
		return a, nil
	}
	ds.loading = false
	if msg.err != nil {
		ds.errMsg = msg.err.Error()
		return a, nil
	}
	ds.bundle = msg.bundle
	ds.summary = setup.InspectImport(msg.bundle)
	ds.toggles = nil
	if len(ds.summary.SubscriptionAccounts) > 0 {
		ds.toggles = append(ds.toggles, deviceSetupToggle{
			kind:  dsToggleSubs,
			label: fmt.Sprintf("Enable %d subscription account(s) on this device", len(ds.summary.SubscriptionAccounts)),
			note:  "Quota tracks separately and may flag account sharing. Sign in again here.",
			on:    false,
		})
	}
	if len(ds.summary.StoredAPIKeys) > 0 {
		ds.toggles = append(ds.toggles, deviceSetupToggle{
			kind:  dsToggleAPIKeys,
			label: fmt.Sprintf("Copy %d API key(s) from source keychain", len(ds.summary.StoredAPIKeys)),
			note:  "API keys are transferred separately over HTTPS into this device's keychain.",
			on:    false,
		})
	}
	if len(ds.summary.Commands) > 0 {
		ds.toggles = append(ds.toggles, deviceSetupToggle{
			kind:  dsToggleCommands,
			label: fmt.Sprintf("Keep %d imported start/custom command(s)", len(ds.summary.Commands)),
			note:  "Commands run on this device; leave off to strip them.",
			on:    false,
		})
	}
	ds.cursor = 0
	ds.step = dsStepPreview
	ds.errMsg = ""
	return a, nil
}

func (a *App) handleDeviceSetupKeys(msg deviceSetupKeysMsg) (tea.Model, tea.Cmd) {
	ds := a.deviceSetup
	if ds == nil {
		return a, nil
	}
	ds.loading = false
	if msg.err != nil {
		ds.errMsg = msg.err.Error()
		return a, nil
	}
	return a.finishDeviceCopy(msg.apiKeys)
}

func (a *App) finishDeviceCopy(apiKeys map[string]string) (tea.Model, tea.Cmd) {
	ds := a.deviceSetup
	if ds == nil || ds.bundle == nil {
		return a, nil
	}
	cfg := a.srv.Config()
	res, err := setup.ApplyCopy(cfg, ds.bundle, a.srv.Secrets(), setup.ApplyCopyOptions{
		DataDir:             a.srv.DataDir(),
		EnableSubscriptions: ds.toggleValue(dsToggleSubs),
		AllowCommands:       ds.toggleValue(dsToggleCommands),
		CopyAPIKeys:         ds.toggleValue(dsToggleAPIKeys),
		APIKeys:             apiKeys,
	})
	if err != nil {
		ds.errMsg = err.Error()
		return a, nil
	}
	if err := a.srv.ReloadConfig(cfg); err != nil {
		ds.errMsg = err.Error()
		return a, nil
	}
	a.modal = modalNone
	a.deviceSetup = nil
	a.screen = ScreenAccounts
	status := fmt.Sprintf("Copied %d account(s), %d routing rule(s), %d API key(s).",
		res.AccountsImported, res.RoutingImported, res.APIKeysCopied)
	if len(res.NeedsLogin) > 0 {
		status += fmt.Sprintf(" Sign in fresh for %d subscription account(s).", len(res.NeedsLogin))
	}
	a.setStatus(status, false)
	return a, nil
}

func (a *App) handleDeviceSetupRemote(msg deviceSetupRemoteMsg) (tea.Model, tea.Cmd) {
	ds := a.deviceSetup
	if ds == nil {
		return a, nil
	}
	ds.loading = false
	if msg.err != nil {
		ds.errMsg = msg.err.Error()
		return a, nil
	}
	cfg := a.srv.Config()
	acct, err := setup.ApplyRemoteAPI(cfg, a.srv.Secrets(), setup.RemoteAPIOptions{
		URL:    msg.url,
		APIKey: msg.apiKey,
		Name:   msg.name,
		Models: msg.models,
	})
	if err != nil {
		ds.errMsg = err.Error()
		return a, nil
	}
	if err := a.srv.ReloadConfig(cfg); err != nil {
		ds.errMsg = err.Error()
		return a, nil
	}
	a.modal = modalNone
	a.deviceSetup = nil
	a.screen = ScreenAccounts
	a.setStatus(fmt.Sprintf("Added remote apx %q (%d models). Agents stay on the host; API-key tool calls pass through.", acct.Name, len(acct.Models)), false)
	return a, nil
}

func (a *App) viewDeviceSetupModal() string {
	ds := a.deviceSetup
	if ds == nil {
		return ""
	}
	cardW := clamp(a.width-10, 62, 88)
	innerW := cardW - 6

	var lines []string
	lines = append(lines, a.styles.Title.Render("◆ Connect to Existing apx"))
	lines = append(lines, a.styles.Divider.Render(strings.Repeat("─", innerW)))

	switch ds.step {
	case dsStepChoice:
		lines = append(lines, a.styles.Muted.Render("Choose how this device should use your existing apx install:"))
		lines = append(lines, "")

		opts := []struct {
			num  string
			name string
			desc string
		}{
			{"1", "Copy the setup and run here", "Copies accounts, models, routing & settings. Agents run on this device."},
			{"2", "Use the other apx as a remote API", "Agents stay on the host. API-key models pass tool calls through."},
		}
		for i, o := range opts {
			row := fmt.Sprintf("%s. %s", o.num, o.name)
			if i == ds.choiceCursor {
				lines = append(lines, a.styles.Selected.Width(innerW).MaxWidth(innerW).Render(truncate("> "+row, innerW)))
			} else {
				lines = append(lines, a.surfaceText("  "+truncate(row, innerW-2)))
			}
			lines = append(lines, a.styles.Muted.Render("   "+truncate(o.desc, innerW-3)))
			lines = append(lines, "")
		}
		lines = append(lines, a.styles.JoinHints(
			a.styles.KeyHint("1/2", "choose"),
			a.styles.KeyHint("enter", "continue"),
			a.styles.KeyHint("esc", "close"),
		))

	case dsStepForm:
		if ds.mode == dsModeCopy {
			lines = append(lines, a.surfaceText("Copy setup and run on this device"))
			lines = append(lines, a.styles.Muted.Render("Needs an admin key and HTTPS (or a loopback/SSH-forwarded address). Admin keys can run agents on the host."))
		} else {
			lines = append(lines, a.surfaceText("Use another apx as a remote API"))
			lines = append(lines, a.styles.Muted.Render("Agents stay on the host. For API-key models, tool calls pass through."))
		}
		lines = append(lines, "")

		urlLabel := "Existing apx URL:"
		keyLabel := "Admin API key:"
		if ds.mode == dsModeRemote {
			keyLabel = "API key (client or admin):"
		}
		lines = append(lines, a.styles.Muted.Render(urlLabel))
		lines = append(lines, ds.urlInput.View())
		lines = append(lines, "")
		lines = append(lines, a.styles.Muted.Render(keyLabel))
		lines = append(lines, ds.keyInput.View())
		if ds.mode == dsModeRemote {
			lines = append(lines, "")
			lines = append(lines, a.styles.Muted.Render("Account name on this device:"))
			lines = append(lines, ds.nameInput.View())
		}
		lines = append(lines, "")
		if ds.loading {
			lines = append(lines, a.styles.Highlight.Render("Connecting to existing apx..."))
		} else if ds.errMsg != "" {
			lines = append(lines, a.styles.StateErr.Render(truncate(ds.errMsg, innerW)))
		}
		lines = append(lines, a.styles.JoinHints(
			a.styles.KeyHint("tab", "next field"),
			a.styles.KeyHint("enter", "connect"),
			a.styles.KeyHint("esc", "back"),
		))

	case dsStepPreview:
		sum := ds.summary
		lines = append(lines, a.surfaceText(fmt.Sprintf("Ready to copy: %d account(s) (%d API-key, %d subscription), %d model(s), %d routing rule(s)",
			sum.TotalAccounts, sum.APIKeyAccountCount, len(sum.SubscriptionAccounts), sum.ModelsCount, sum.RoutingCount)))
		lines = append(lines, "")

		if len(sum.Commands) > 0 {
			lines = append(lines, a.styles.StateWarn.Render("Imported commands (preview before keeping):"))
			limit := min(len(sum.Commands), 4)
			for i := range limit {
				c := sum.Commands[i]
				lines = append(lines, a.styles.Muted.Render(truncate(fmt.Sprintf("  %s %s: %s", c.AccountID, c.Field, strings.Join(c.Command, " ")), innerW)))
			}
			if len(sum.Commands) > limit {
				lines = append(lines, a.styles.Muted.Render(fmt.Sprintf("  ... and %d more command(s)", len(sum.Commands)-limit)))
			}
			lines = append(lines, "")
		}

		if missing := sum.MissingPaths(); len(missing) > 0 {
			lines = append(lines, a.styles.StateWarn.Render(fmt.Sprintf("Folder paths not found on this device (%d):", len(missing))))
			limit := min(len(missing), 3)
			for i := range limit {
				p := missing[i]
				lines = append(lines, a.styles.Muted.Render(truncate(fmt.Sprintf("  %s (%s): %s", p.AccountID, p.Field, p.Path), innerW)))
			}
			if len(missing) > limit {
				lines = append(lines, a.styles.Muted.Render(fmt.Sprintf("  ... and %d more path(s)", len(missing)-limit)))
			}
			lines = append(lines, "")
		}

		for i, t := range ds.toggles {
			box := "[ ]"
			if t.on {
				box = "[x]"
			}
			row := fmt.Sprintf("%s %s", box, t.label)
			if i == ds.cursor {
				lines = append(lines, a.styles.Selected.Width(innerW).MaxWidth(innerW).Render(truncate("> "+row, innerW)))
			} else {
				lines = append(lines, a.surfaceText("  "+truncate(row, innerW-2)))
			}
			lines = append(lines, a.styles.Muted.Render("   "+truncate(t.note, innerW-3)))
		}
		lines = append(lines, "")

		if ds.loading {
			lines = append(lines, a.styles.Highlight.Render("Copying setup..."))
		} else if ds.errMsg != "" {
			lines = append(lines, a.styles.StateErr.Render(truncate(ds.errMsg, innerW)))
		}
		lines = append(lines, a.styles.JoinHints(
			a.styles.KeyHint("space", "toggle"),
			a.styles.KeyHint("enter", "apply setup"),
			a.styles.KeyHint("esc", "back"),
		))
	}

	return a.styles.Modal.Width(cardW).Render(strings.Join(lines, "\n"))
}

// Keep unused-import guard clean if config is used only via setup/srv.
var _ = config.KindAPIKey
