package tui

import (
	"fmt"
	"strings"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/connect"
)

type harnessOption struct {
	value string
	label string
}

// apiKeyHarnessOptions returns the cycleable harness choices for a single
// API-key account (used in Account Editor and Add Account wizard).
func (a *App) apiKeyHarnessOptions(cfg *config.Config) []harnessOption {
	global := config.APIKeyHarnessPi
	if cfg != nil && cfg.ACP.APIKeyHarness != "" {
		global = cfg.ACP.APIKeyHarness
	}
	opts := []harnessOption{
		{value: "", label: fmt.Sprintf("inherit global (%s)", global)},
		{value: config.APIKeyHarnessPi, label: "managed pi"},
		{value: config.APIKeyHarnessOpenCode, label: "managed opencode"},
		{value: "system:" + config.APIKeyHarnessPi, label: "system pi"},
		{value: "system:" + config.APIKeyHarnessOpenCode, label: "system opencode"},
	}
	if cfg != nil {
		for _, acct := range cfg.Accounts {
			if !acct.Enabled || acct.Kind != config.KindACP {
				continue
			}
			ref := acct.Backend + "/" + acct.Name
			opts = append(opts, harnessOption{
				value: ref,
				label: "account: " + ref,
			})
		}
	}
	opts = append(opts, harnessOption{
		value: config.APIKeyHarnessBuiltin,
		label: "built-in loop",
	})
	return opts
}

func (a *App) nextAPIKeyHarness(cfg *config.Config, current string) string {
	opts := a.apiKeyHarnessOptions(cfg)
	for i, o := range opts {
		if strings.EqualFold(o.value, strings.TrimSpace(current)) {
			return opts[(i+1)%len(opts)].value
		}
	}
	return opts[0].value
}

func (a *App) labelAPIKeyHarness(cfg *config.Config, val string) string {
	val = strings.TrimSpace(val)
	for _, o := range a.apiKeyHarnessOptions(cfg) {
		if strings.EqualFold(o.value, val) {
			return o.label
		}
	}
	if val == "" {
		return "inherit global"
	}
	return val
}

// promptInstallHarnessConfig previews and asks for confirmation before writing
// the `apx` provider block into a system or custom harness config file.
func (a *App) promptInstallHarnessConfig(harness, configPath string) {
	cfg := a.srv.Config()
	if harness != config.APIKeyHarnessPi && harness != config.APIKeyHarnessOpenCode {
		return
	}
	if strings.TrimSpace(configPath) == "" {
		a.setStatus("Set a custom harness directory first", true)
		return
	}
	preview, err := connect.SyncHarnessConfig(connect.HarnessSyncOptions{
		Harness:    harness,
		ConfigPath: configPath,
		Config:     cfg,
		Models:     a.srv.Router().ListChatModels(false),
		Apply:      false,
	})
	if err != nil {
		a.setStatus("Harness config preview failed: "+err.Error(), true)
		return
	}
	body := fmt.Sprintf(
		"Install/update the `apx` provider in %s?\nOnly the `apx` entry is changed; a backup is saved.\n\n%s",
		configPath, strings.TrimSpace(preview.Snippet),
	)
	a.askConfirm("Install Harness Config", body, "install", func() {
		res, err := connect.SyncHarnessConfig(connect.HarnessSyncOptions{
			Harness:    harness,
			ConfigPath: configPath,
			Config:     a.srv.Config(),
			Models:     a.srv.Router().ListChatModels(false),
			Apply:      true,
		})
		if err != nil {
			a.setStatus("Failed to update harness config: "+err.Error(), true)
			return
		}
		a.setStatus(res.Message, false)
	})
}
