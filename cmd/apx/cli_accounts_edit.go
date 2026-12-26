package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/sandbox"
	"github.com/bberka/agentpassage/internal/secrets"
)

// cliAccountFlagByField maps every user-editable AccountConfig field name to
// its CLI flag / subcommand. TestAllConfigSettingsCoveredByCLI enforces that
// every exported AccountConfig field is in this map or cliExemptAccountFields.
var cliAccountFlagByField = map[string]string{
	"Name":                 "--name",
	"Enabled":              "apx accounts enable|disable",
	"DisabledReason":       "--disabled-reason",
	"BaseURL":              "--base-url",
	"AuthStyle":            "--auth-style",
	"DefaultCwd":           "--default-cwd",
	"PermissionMode":       "--permission",
	"ACPHarness":           "--acp-harness",
	"SystemPrompt":         "--system-prompt",
	"UseHostProfile":       "--use-host-profile",
	"CustomCommand":        "--custom-command",
	"CustomLogin":          "--custom-login",
	"CustomEnv":            "--env / --unset-env",
	"Models":               "apx models enable|disable",
	"DisabledModels":       "apx models enable|disable",
	"CustomEfforts":        "apx models efforts",
	"ExposeMode":           "--expose",
	"ModelPrefix":          "--prefix",
	"MaxConcurrency":       "--concurrency",
	"HourlyLimit":          "--hourly-limit",
	"DailyLimit":           "--daily-limit",
	"WeeklyLimit":          "--weekly-limit",
	"ContextWindow":        "--context-window",
	"ExtraUsage":           "--extra-usage",
	"DailyBudgetUSD":       "--daily-budget-usd",
	"MonthlyBudgetUSD":     "--monthly-budget-usd",
	"ActiveHours":          "--active-hours",
	"Limits":               "apx limits set",
	"Sandbox":              "--sandbox",
	"SandboxFolders":       "--sandbox-folders",
	"SandboxReadFolders":   "--sandbox-read-folders",
	"SandboxNetwork":       "--sandbox-network",
	"StartCommand":         "apx accounts start-command",
	"StartTimeoutSeconds":  "--start-timeout",
	"StopCommand":          "--stop-command",
	"StopAfterIdleSeconds": "--stop-after-idle",
}

// cliExemptAccountFields lists AccountConfig fields that are derived, set at
// creation time, populated by discovery, or internal-only.
var cliExemptAccountFields = map[string]string{
	"ID":                     "derived from backend and name",
	"Kind":                   "set when adding the account with `apx add`",
	"Backend":                "set when adding the account with `apx add`",
	"AvailableModels":        "populated by `apx models fetch`",
	"ModelMeta":              "populated by `apx models fetch`",
	"ModelLabels":            "populated by `apx models fetch` (user overrides use `apx models rename`)",
	"ModelEfforts":           "populated by `apx models fetch` (user overrides use `apx models efforts`)",
	"PermissionModeExplicit": "internal flag (toml:\"-\")",
}

const accountsEditUsage = `usage: apx accounts edit <id|name> [flags]
Flags:
  --name <name>                 Rename account (moves profile & updates routing)
  --expose pool|prefix|both     Model exposure mode
  --prefix <p->                 Model prefix when exposed by prefix
  --base-url <url>              API base URL (api_key)
  --auth-style bearer|anthropic|none
  --default-cwd <dir>           Default working directory (acp/cli)
  --system-prompt <text>        Per-account system prompt addition
  --acp-harness <harness>       Harness for api_key/webchat ("", builtin, pi, opencode, system:*, or account ID)
  --permission deny|auto-approve|ask
  --use-host-profile true|false Use host CLI login instead of isolated profile
  --extra-usage true|false      Allow Console credit past subscription limits
  --custom-command "<cmd>"      Override agent command (quoted string; blank clears)
  --custom-login "<cmd>"        Override login command (quoted string; blank clears)
  --env KEY=VAL                 Set env var (repeatable)
  --unset-env KEY               Remove env var (repeatable)
  --concurrency N               Max concurrent requests (>= 1)
  --hourly-limit N              Legacy hourly request cap (>= 0)
  --daily-limit N               Legacy daily request cap (>= 0)
  --weekly-limit N              Legacy weekly request cap (>= 0)
  --context-window N            Model context window tokens (0 = unset)
  --daily-budget-usd F          Daily USD spend cap (0 = unlimited)
  --monthly-budget-usd F        Monthly USD spend cap (0 = unlimited)
  --active-hours SCHEDULE       Active schedule or "" for always active
  --disabled-reason <text>      Reason stored with disabled account
  --sandbox off|landlock|bwrap  Agent sandbox mode (Linux)
  --sandbox-folders "<dirs>"    Space-separated writable folders (blank clears)
  --sandbox-read-folders "<dirs>"
  --sandbox-network open|proxy|none
  --start-timeout N             Local server start timeout seconds (0 = 60s, max 600)
  --stop-command "<cmd>"        Local server stop command (blank clears)
  --stop-after-idle N           Idle seconds before stop command (0 = never)`

// splitCLIArgs splits a space-separated command/folder string with single/double
// quote handling, matching the TUI's splitArgv behavior.
func splitCLIArgs(line string) ([]string, error) {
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

// applyAccountEditFlags parses `apx accounts edit` flags (excluding the target
// account arg) and applies them to acct. If --name is set, it returns the
// requested newName so the caller can perform the full rename (profile move,
// secret migration, routing/override rewrite).
func applyAccountEditFlags(acct *config.AccountConfig, args []string) (newName string, err error) {
	requireVal := func(i int, flag string) (string, int, error) {
		if i+1 >= len(args) {
			return "", i, fmt.Errorf("%s requires a value", flag)
		}
		return args[i+1], i + 1, nil
	}

	for i := 0; i < len(args); i++ {
		flag := args[i]
		val, next, err := requireVal(i, flag)
		if err != nil {
			return "", err
		}
		i = next

		switch flag {
		case "--name":
			if err := config.ValidateName(val); err != nil {
				return "", err
			}
			newName = val
		case "--expose":
			if !slices.Contains([]string{config.ExposePool, config.ExposePrefix, config.ExposeBoth}, val) {
				return "", fmt.Errorf("invalid --expose %q (expected pool, prefix, or both)", val)
			}
			acct.ExposeMode = val
		case "--prefix":
			acct.ModelPrefix = val
		case "--base-url":
			acct.BaseURL = strings.TrimSpace(val)
		case "--auth-style":
			if !slices.Contains([]string{config.AuthBearer, config.AuthAnthropic, config.AuthNone}, val) {
				return "", fmt.Errorf("invalid --auth-style %q (expected bearer, anthropic, or none)", val)
			}
			acct.AuthStyle = val
		case "--default-cwd":
			acct.DefaultCwd = strings.TrimSpace(val)
		case "--system-prompt":
			acct.SystemPrompt = val
		case "--acp-harness":
			acct.ACPHarness = strings.TrimSpace(val)
		case "--disabled-reason":
			acct.DisabledReason = val
		case "--use-host-profile":
			b, err := parseConfigBool(val)
			if err != nil {
				return "", fmt.Errorf("--use-host-profile: %w", err)
			}
			acct.UseHostProfile = b
		case "--extra-usage":
			b, err := parseConfigBool(val)
			if err != nil {
				return "", fmt.Errorf("--extra-usage: %w", err)
			}
			acct.ExtraUsage = b
		case "--custom-command":
			argv, err := splitCLIArgs(val)
			if err != nil {
				return "", fmt.Errorf("--custom-command: %w", err)
			}
			acct.CustomCommand = argv
		case "--custom-login":
			argv, err := splitCLIArgs(val)
			if err != nil {
				return "", fmt.Errorf("--custom-login: %w", err)
			}
			acct.CustomLogin = argv
		case "--env":
			k, v, ok := strings.Cut(val, "=")
			k = strings.TrimSpace(k)
			if !ok || k == "" {
				return "", fmt.Errorf("--env requires KEY=VALUE, got %q", val)
			}
			if acct.CustomEnv == nil {
				acct.CustomEnv = map[string]string{}
			}
			acct.CustomEnv[k] = v
		case "--unset-env":
			k := strings.TrimSpace(val)
			if k == "" {
				return "", fmt.Errorf("--unset-env requires a variable name")
			}
			if acct.CustomEnv != nil {
				delete(acct.CustomEnv, k)
				if len(acct.CustomEnv) == 0 {
					acct.CustomEnv = nil
				}
			}
		case "--hourly-limit":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				return "", fmt.Errorf("invalid --hourly-limit %q", val)
			}
			acct.HourlyLimit = n
		case "--daily-limit":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				return "", fmt.Errorf("invalid --daily-limit %q", val)
			}
			acct.DailyLimit = n
		case "--weekly-limit":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				return "", fmt.Errorf("invalid --weekly-limit %q", val)
			}
			acct.WeeklyLimit = n
		case "--concurrency":
			n, err := strconv.Atoi(val)
			if err != nil || n < 1 {
				return "", fmt.Errorf("invalid --concurrency %q", val)
			}
			acct.MaxConcurrency = n
		case "--context-window":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				return "", fmt.Errorf("invalid --context-window %q (expected >= 0)", val)
			}
			acct.ContextWindow = n
		case "--active-hours":
			if strings.HasPrefix(val, "--") {
				return "", fmt.Errorf("--active-hours requires a schedule (pass an empty string for always active)")
			}
			if _, err := config.ParseActiveHours(val); err != nil {
				return "", err
			}
			acct.ActiveHours = strings.TrimSpace(val)
		case "--permission":
			if val != "" && !slices.Contains([]string{config.PermDeny, config.PermAutoApprove, config.PermAsk}, val) {
				return "", fmt.Errorf("invalid --permission %q (expected deny, auto-approve, or ask)", val)
			}
			acct.PermissionMode = val
			acct.PermissionModeExplicit = val != ""
		case "--daily-budget-usd":
			v, err := strconv.ParseFloat(val, 64)
			if err != nil || v < 0 {
				return "", fmt.Errorf("invalid --daily-budget-usd %q", val)
			}
			acct.DailyBudgetUSD = v
		case "--monthly-budget-usd":
			v, err := strconv.ParseFloat(val, 64)
			if err != nil || v < 0 {
				return "", fmt.Errorf("invalid --monthly-budget-usd %q", val)
			}
			acct.MonthlyBudgetUSD = v
		case "--sandbox":
			switch strings.ToLower(strings.TrimSpace(val)) {
			case "", "off", "none":
				acct.Sandbox = ""
			case string(sandbox.ModeLandlock):
				acct.Sandbox = sandbox.ModeLandlock
			case string(sandbox.ModeBwrap):
				acct.Sandbox = sandbox.ModeBwrap
			default:
				return "", fmt.Errorf("invalid --sandbox %q (expected off, landlock, or bwrap)", val)
			}
		case "--sandbox-folders":
			folders, err := splitCLIArgs(val)
			if err != nil {
				return "", fmt.Errorf("--sandbox-folders: %w", err)
			}
			acct.SandboxFolders = folders
		case "--sandbox-read-folders":
			folders, err := splitCLIArgs(val)
			if err != nil {
				return "", fmt.Errorf("--sandbox-read-folders: %w", err)
			}
			acct.SandboxReadFolders = folders
		case "--sandbox-network":
			switch strings.ToLower(strings.TrimSpace(val)) {
			case "", "open":
				acct.SandboxNetwork = ""
			case string(sandbox.NetworkProxy):
				acct.SandboxNetwork = sandbox.NetworkProxy
			case string(sandbox.NetworkNone):
				acct.SandboxNetwork = sandbox.NetworkNone
			default:
				return "", fmt.Errorf("invalid --sandbox-network %q (expected open, proxy, or none)", val)
			}
		case "--start-timeout":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 || n > 600 {
				return "", fmt.Errorf("invalid --start-timeout %q (expected 0-600 seconds)", val)
			}
			acct.StartTimeoutSeconds = n
		case "--stop-command":
			argv, err := splitCLIArgs(val)
			if err != nil {
				return "", fmt.Errorf("--stop-command: %w", err)
			}
			acct.StopCommand = argv
		case "--stop-after-idle":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				return "", fmt.Errorf("invalid --stop-after-idle %q (expected >= 0 seconds)", val)
			}
			acct.StopAfterIdleSeconds = n
		default:
			return "", fmt.Errorf("unknown flag %q\n%s", flag, accountsEditUsage)
		}
	}
	if len(acct.StopCommand) > 0 && acct.StopAfterIdleSeconds > 0 {
		if err := acct.CheckStopCommand(); err != nil {
			return "", err
		}
	}
	return newName, nil
}

// renameAccountInStore renames an account, moving its isolated profile dir,
// migrating its API key secret, and rewriting routing rules and model overrides.
func renameAccountInStore(dataDir string, sec *secrets.Store, target, newName string) (*config.Config, string, error) {
	if err := config.ValidateName(newName); err != nil {
		return nil, "", err
	}
	var finalID string
	cfg, err := config.Update(dataDir, func(cfg *config.Config) error {
		acct := cfg.FindAccount(target)
		if acct == nil {
			return fmt.Errorf("account %q not found", target)
		}
		if acct.Name == newName {
			finalID = acct.ID
			return nil
		}
		newID := config.SanitizeSlug(acct.Backend + "-" + newName)
		if existing := cfg.FindAccount(newID); existing != nil && existing.ID != acct.ID {
			return fmt.Errorf("account %q already exists", acct.Backend+"/"+newName)
		}
		oldID := acct.ID
		oldName := acct.Name

		if acct.Kind == config.KindACP || acct.Kind == config.KindCLI {
			oldDir, err1 := config.ProfileDir(dataDir, acct.Backend, oldName)
			newDir, err2 := config.ProfileDir(dataDir, acct.Backend, newName)
			if err1 == nil && err2 == nil {
				if _, statErr := os.Stat(oldDir); statErr == nil {
					if err := os.MkdirAll(filepath.Dir(newDir), 0o700); err != nil {
						return fmt.Errorf("prepare profile parent: %w", err)
					}
					if err := os.Rename(oldDir, newDir); err != nil {
						return fmt.Errorf("move profile dir: %w", err)
					}
				}
			}
		}

		if acct.Kind == config.KindAPIKey && sec != nil {
			if secVal, err := sec.Get(oldID); err == nil && secVal != "" {
				if err := sec.Set(newID, secVal); err != nil {
					return fmt.Errorf("migrate API key: %w", err)
				}
				_ = sec.Delete(oldID)
			}
		}

		for i := range cfg.Routing {
			for j, ref := range cfg.Routing[i].Accounts {
				if ref == oldID || ref == oldName || ref == acct.Backend+"/"+oldName {
					cfg.Routing[i].Accounts[j] = newID
				}
			}
		}
		oldPrefix := acct.Backend + "/" + oldName + "/"
		newPrefix := acct.Backend + "/" + newName + "/"
		for i := range cfg.Models {
			if after, ok := strings.CutPrefix(cfg.Models[i].ID, oldPrefix); ok {
				cfg.Models[i].ID = newPrefix + after
			}
		}
		acct.ID = newID
		acct.Name = newName
		finalID = newID
		return nil
	})
	return cfg, finalID, err
}

func cmdAccountsLogin(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: apx accounts login <id|name> [--api-key <key>]")
	}
	target := ""
	apiKey := ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--api-key":
			if i+1 >= len(args) {
				return fmt.Errorf("--api-key requires a value")
			}
			i++
			apiKey = args[i]
		default:
			if !strings.HasPrefix(args[i], "-") && target == "" {
				target = args[i]
			} else {
				return fmt.Errorf("unknown argument %q\nusage: apx accounts login <id|name> [--api-key <key>]", args[i])
			}
		}
	}
	if target == "" {
		return fmt.Errorf("usage: apx accounts login <id|name> [--api-key <key>]")
	}
	dataDir, cfg, sec, reg, logs, err := loadRuntime(0, "", false)
	if err != nil {
		return err
	}
	defer logs.Close()
	acct := cfg.FindAccount(target)
	if acct == nil {
		return fmt.Errorf("account %q not found", target)
	}
	if acct.Kind == config.KindAPIKey {
		if apiKey == "" {
			return fmt.Errorf("API-key account %s/%s requires --api-key <key>", acct.Backend, acct.Name)
		}
		if err := sec.Set(acct.ID, apiKey); err != nil {
			return err
		}
		gateway.NotifyRunningDaemon(cfg)
		fmt.Printf("Updated API key for %s/%s.\n", acct.Backend, acct.Name)
		return nil
	}
	if acct.Kind == config.KindWebChat {
		return fmt.Errorf("webchat account %s/%s signs in through the browser extension", acct.Backend, acct.Name)
	}
	srv := gateway.New(dataDir, cfg, sec, reg, logs)
	defer func() { _ = srv.Usage().Close() }()
	defer srv.ACP().Close()

	var runErr error
	if acct.Kind == config.KindCLI {
		cmd, _, err := srv.CLI().LoginCommand(*acct)
		if err != nil {
			return err
		}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		runErr = cmd.Run()
	} else {
		cmd, _, err := srv.ACP().LoginCommand(*acct)
		if err != nil {
			return err
		}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		runErr = cmd.Run()
	}
	if runErr != nil {
		return fmt.Errorf("login failed for %s/%s: %w", acct.Backend, acct.Name, runErr)
	}
	gateway.NotifyRunningDaemon(cfg)
	fmt.Printf("Signed in %s/%s.\n", acct.Backend, acct.Name)
	return nil
}

func cmdModelsOverride(dataDir string, args []string, kind string) error {
	if len(args) != 2 {
		return fmt.Errorf("usage: apx models %s <model-id> <value|clear>", kind)
	}
	modelID := strings.TrimSpace(args[0])
	val := strings.TrimSpace(args[1])
	if val == "clear" {
		val = ""
	}
	if modelID == "" {
		return fmt.Errorf("model ID is required")
	}
	saved, err := config.Update(dataDir, func(cfg *config.Config) error {
		found := false
		for i := range cfg.Models {
			if cfg.Models[i].ID == modelID {
				if kind == "rename" {
					cfg.Models[i].DisplayName = val
				} else {
					cfg.Models[i].Alias = val
				}
				found = true
				break
			}
		}
		if !found {
			ov := config.ModelOverride{ID: modelID}
			if kind == "rename" {
				ov.DisplayName = val
			} else {
				ov.Alias = val
			}
			cfg.Models = append(cfg.Models, ov)
		}
		return nil
	})
	if err != nil {
		return err
	}
	reloaded := ""
	if gateway.NotifyRunningDaemon(saved) {
		reloaded = " (reloaded)"
	}
	if val == "" {
		fmt.Printf("Cleared %s for %s%s.\n", kind, modelID, reloaded)
	} else {
		fmt.Printf("Set %s for %s to %q%s.\n", kind, modelID, val, reloaded)
	}
	return nil
}
