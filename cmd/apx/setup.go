package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/secrets"
	"github.com/bberka/agentpassage/internal/setup"
)

func cmdSetup(args []string) error {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "copy":
			return cmdSetupCopy(args[1:], bufio.NewReader(os.Stdin))
		case "remote":
			return cmdSetupRemote(args[1:], bufio.NewReader(os.Stdin))
		case "help", "-h", "--help":
			printSetupUsage()
			return nil
		default:
			return fmt.Errorf("unknown setup subcommand %q (expected 'copy' or 'remote')", args[0])
		}
	}

	reader := bufio.NewReader(os.Stdin)
	fmt.Println("Connect to an existing apx install:")
	fmt.Println("  1. Copy the setup and run here (agents run on this device)")
	fmt.Println("  2. Use the other apx as a remote API (agents stay on the host; API-key models pass tool calls through)")
	choice, err := promptLine(reader, "Choose [1/2]: ")
	if err != nil {
		return err
	}
	switch strings.TrimSpace(choice) {
	case "1", "copy":
		return cmdSetupCopy(args, reader)
	case "2", "remote":
		return cmdSetupRemote(args, reader)
	default:
		fmt.Println("Cancelled.")
		return nil
	}
}

func printSetupUsage() {
	fmt.Println(`Set up this device from an existing apx install.

Usage:
  apx setup                      Interactive choice between copy and remote API
  apx setup copy [flags]         Copy accounts, models, routing and settings to run here
  apx setup remote [flags]       Add another apx install as a remote HTTP API account

Copy flags:
  --url <url>                    Existing apx URL (must be https:// or loopback/SSH-forwarded)
  --key <admin-key>              Admin API key on the existing apx
  --key-env <VAR>                Read the admin API key from environment variable VAR
  --copy-keys                    Also copy API-key account secrets from the source keychain
  --enable-subscriptions         Enable imported ACP/CLI subscription accounts on this device
  --allow-commands               Keep imported start, stop, and custom commands
  --yes                          Apply without final confirmation prompt

Remote flags:
  --url <url>                    Existing apx URL (e.g. https://host.tailnet.ts.net)
  --key <api-key>                API key on the existing apx (client or admin role)
  --key-env <VAR>                Read the API key from environment variable VAR
  --name <name>                  Account name on this device (default: remote-apx)

For docs, skills, MCP definitions, usage and selective sections, use
apx bundle pull <url> (or Settings -> Maintenance -> Backup & transfer ->
Pull encrypted bundle in the TUI). An admin key can run ACP/CLI agents on the host.`)
}

func cmdSetupCopy(args []string, reader *bufio.Reader) error {
	fs := flag.NewFlagSet("setup copy", flag.ContinueOnError)
	rawURL := fs.String("url", "", "existing apx URL (https:// or loopback)")
	keyFlag := fs.String("key", "", "admin API key for the existing apx")
	keyEnv := fs.String("key-env", "", "environment variable holding the admin API key")
	copyKeys := fs.Bool("copy-keys", false, "copy API keys from the source keychain")
	enableSubs := fs.Bool("enable-subscriptions", false, "enable imported subscription accounts on this device")
	allowCmds := fs.Bool("allow-commands", false, "keep imported start/stop/custom commands")
	yes := fs.Bool("yes", false, "apply without final confirmation prompt")
	if err := fs.Parse(args); err != nil {
		return err
	}

	urlStr := strings.TrimSpace(*rawURL)
	if urlStr == "" {
		var err error
		urlStr, err = promptLine(reader, "Existing apx URL (https://... or http://127.0.0.1:...): ")
		if err != nil {
			return err
		}
	}
	if err := setup.ValidateExportURL(urlStr); err != nil {
		return err
	}

	adminKey := strings.TrimSpace(*keyFlag)
	if adminKey == "" && strings.TrimSpace(*keyEnv) != "" {
		adminKey = strings.TrimSpace(os.Getenv(strings.TrimSpace(*keyEnv)))
	}
	if adminKey == "" {
		var err error
		adminKey, err = promptLine(reader, "Admin API key on the existing apx: ")
		if err != nil {
			return err
		}
	}
	if strings.TrimSpace(adminKey) == "" {
		return fmt.Errorf("an admin API key is required to export setup")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Step 1: Fetch config metadata WITHOUT API keys first so the user can preview
	// and decide separately whether to copy API keys.
	bundle, err := setup.FetchExport(ctx, nil, urlStr, adminKey, false)
	if err != nil {
		return err
	}
	sum := setup.InspectImport(bundle)

	fmt.Printf("\nFound on %s:\n", urlStr)
	fmt.Printf("  Accounts: %d (%d API-key, %d subscription/agent)\n",
		sum.TotalAccounts, sum.APIKeyAccountCount, len(sum.SubscriptionAccounts))
	fmt.Printf("  Models:   %d override(s)\n", sum.ModelsCount)
	fmt.Printf("  Routing:  %d rule(s)\n", sum.RoutingCount)

	wantSubs := *enableSubs
	if len(sum.SubscriptionAccounts) > 0 {
		fmt.Println("\nSubscription accounts (tokens are never copied; sign in again on this device):")
		for _, s := range sum.SubscriptionAccounts {
			fmt.Printf("  - %s (%s/%s)\n", s.ID, s.Backend, s.Name)
		}
		fmt.Println("Warning: two devices on one subscription track quota separately, and providers may treat it as account sharing.")
		if !wantSubs && !*yes {
			wantSubs = promptYesNo(reader, "Enable these subscription accounts on this device? [y/N]: ")
		}
	}

	wantCmds := *allowCmds
	if len(sum.Commands) > 0 {
		fmt.Println("\nImported commands that would run on this device:")
		for _, c := range sum.Commands {
			fmt.Printf("  - %s (%s): %s\n", c.AccountID, c.Field, strings.Join(c.Command, " "))
		}
		if !wantCmds && !*yes {
			wantCmds = promptYesNo(reader, "Keep these start/custom commands on this device? [y/N]: ")
		}
	}

	if missing := sum.MissingPaths(); len(missing) > 0 {
		fmt.Println("\nFolder paths from the source that do not exist on this device:")
		for _, p := range missing {
			fmt.Printf("  - %s (%s): %s\n", p.AccountID, p.Field, p.Path)
		}
	}

	wantKeys := *copyKeys
	if len(sum.StoredAPIKeys) > 0 {
		names := make([]string, 0, len(sum.StoredAPIKeys))
		for _, k := range sum.StoredAPIKeys {
			names = append(names, k.ID)
		}
		fmt.Printf("\nSource keychain has %d API key(s): %s\n", len(sum.StoredAPIKeys), strings.Join(names, ", "))
		if !wantKeys && !*yes {
			wantKeys = promptYesNo(reader, "Copy these API keys into this device's keychain? [y/N]: ")
		}
	}

	if !*yes {
		if !promptYesNo(reader, "\nApply this setup to this device? [y/N]: ") {
			fmt.Println("Cancelled.")
			return nil
		}
	}

	var apiKeys map[string]string
	if wantKeys && len(sum.StoredAPIKeys) > 0 {
		ctxKeys, cancelKeys := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancelKeys()
		withKeys, err := setup.FetchExport(ctxKeys, nil, urlStr, adminKey, true)
		if err != nil {
			return fmt.Errorf("fetch API keys: %w", err)
		}
		apiKeys = withKeys.APIKeys
	}

	dataDir, err := config.DataDir()
	if err != nil {
		return err
	}
	store := secrets.New(dataDir)

	var applyRes setup.ApplyCopyResult
	cfg, err := config.Update(dataDir, func(cur *config.Config) error {
		var applyErr error
		applyRes, applyErr = setup.ApplyCopy(cur, bundle, store, setup.ApplyCopyOptions{
			DataDir:             dataDir,
			EnableSubscriptions: wantSubs,
			AllowCommands:       wantCmds,
			CopyAPIKeys:         wantKeys,
			APIKeys:             apiKeys,
		})
		return applyErr
	})
	if err != nil {
		return err
	}
	gateway.NotifyRunningDaemon(cfg)

	fmt.Printf("\nSetup copied: %d account(s), %d model override(s), %d routing rule(s), %d API key(s) copied.\n",
		applyRes.AccountsImported, applyRes.ModelsImported, applyRes.RoutingImported, applyRes.APIKeysCopied)
	if applyRes.CommandsStripped > 0 {
		fmt.Printf("Skipped %d imported command(s).\n", applyRes.CommandsStripped)
	}
	if applyRes.SubscriptionsDisabled > 0 {
		fmt.Printf("Imported %d subscription account(s) disabled. Enable and sign in when ready.\n", applyRes.SubscriptionsDisabled)
	}
	if len(applyRes.NeedsLogin) > 0 {
		fmt.Printf("Sign in fresh on this device for: %s\n", strings.Join(applyRes.NeedsLogin, ", "))
	}
	return nil
}

func cmdSetupRemote(args []string, reader *bufio.Reader) error {
	fs := flag.NewFlagSet("setup remote", flag.ContinueOnError)
	rawURL := fs.String("url", "", "existing apx URL (e.g. https://host.tailnet.ts.net)")
	keyFlag := fs.String("key", "", "API key for the existing apx")
	keyEnv := fs.String("key-env", "", "environment variable holding the API key")
	nameFlag := fs.String("name", "remote-apx", "account name on this device")
	if err := fs.Parse(args); err != nil {
		return err
	}

	urlStr := strings.TrimSpace(*rawURL)
	if urlStr == "" {
		var err error
		urlStr, err = promptLine(reader, "Existing apx URL (e.g. https://host.tailnet.ts.net): ")
		if err != nil {
			return err
		}
	}
	_, v1URL, err := setup.NormalizeGatewayURL(urlStr)
	if err != nil {
		return err
	}

	apiKey := strings.TrimSpace(*keyFlag)
	if apiKey == "" && strings.TrimSpace(*keyEnv) != "" {
		apiKey = strings.TrimSpace(os.Getenv(strings.TrimSpace(*keyEnv)))
	}
	if apiKey == "" {
		apiKey, err = promptLine(reader, "API key on the existing apx (leave blank if none): ")
		if err != nil {
			return err
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	models, err := setup.ProbeRemoteAPI(ctx, nil, urlStr, apiKey)
	if err != nil {
		return err
	}

	dataDir, err := config.DataDir()
	if err != nil {
		return err
	}
	store := secrets.New(dataDir)

	var added config.AccountConfig
	cfg, err := config.Update(dataDir, func(cur *config.Config) error {
		var applyErr error
		added, applyErr = setup.ApplyRemoteAPI(cur, store, setup.RemoteAPIOptions{
			URL:    v1URL,
			APIKey: apiKey,
			Name:   strings.TrimSpace(*nameFlag),
			Models: models,
		})
		return applyErr
	})
	if err != nil {
		return err
	}
	gateway.NotifyRunningDaemon(cfg)

	fmt.Printf("Added remote apx account %q (%s) with %d model(s).\n", added.ID, added.BaseURL, len(added.Models))
	fmt.Println("Note: ACP and CLI agents stay on the host apx. For API-key models, tool calls pass through so your client runs them.")
	return nil
}

func promptLine(reader *bufio.Reader, prompt string) (string, error) {
	fmt.Print(prompt)
	line, err := reader.ReadString('\n')
	if err != nil && len(line) == 0 {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func promptYesNo(reader *bufio.Reader, prompt string) bool {
	ans, err := promptLine(reader, prompt)
	if err != nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(ans)) {
	case "y", "yes":
		return true
	default:
		return false
	}
}
