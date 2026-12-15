package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/backend/webchat"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/gateway"
)

func cmdWebChat(args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		printWebChatUsage()
		return nil
	}

	switch args[0] {
	case "sites":
		fmt.Println("Built-in WebChat sites:")
		for _, s := range webchat.BuiltInSites {
			fmt.Printf("  %-16s %-16s %s\n", s.BackendID, s.DisplayName, s.URL)
		}
		fmt.Println("\nBuilt-in browser adapters: chatgpt, gemini, claude, deepseek, grok, perplexity, minimax (extensible in extensions/apx-webchat/content/adapters/).")
		return nil

	case "add":
		if len(args) < 2 {
			return fmt.Errorf("usage: apx webchat add <site> [account-name]")
		}
		siteDef, _ := webchat.SiteForBackend(args[1])
		if siteDef.BackendID == "" {
			return fmt.Errorf("invalid site %q", args[1])
		}
		name := "default"
		if len(args) >= 3 && strings.TrimSpace(args[2]) != "" {
			name = strings.TrimSpace(args[2])
		}
		if err := config.ValidateName(name); err != nil {
			return err
		}

		dataDir, err := config.DataDir()
		if err != nil {
			return err
		}
		cfg, _, err := config.Load(dataDir)
		if err != nil {
			return err
		}
		id := config.SanitizeSlug(siteDef.BackendID + "-" + name)
		if cfg.FindAccount(id) != nil {
			return fmt.Errorf("account %q already exists", id)
		}
		acct := config.AccountConfig{
			ID:              id,
			Name:            name,
			Kind:            config.KindWebChat,
			Backend:         siteDef.BackendID,
			Enabled:         true,
			AuthStyle:       config.AuthNone,
			ExposeMode:      config.ExposePool,
			MaxConcurrency:  1,
			Models:          append([]string(nil), siteDef.DefaultModels...),
			AvailableModels: append([]string(nil), siteDef.DefaultModels...),
		}
		cfg.Accounts = append(cfg.Accounts, acct)
		cfg.Normalize()
		if err := config.Save(dataDir, cfg); err != nil {
			return err
		}
		gateway.NotifyRunningDaemon(cfg)
		fmt.Printf("Added webchat account %s (%s/%s)\n", acct.ID, acct.Backend, acct.Name)
		fmt.Printf("Models: %s\n", strings.Join(acct.Models, ", "))
		fmt.Printf("Next: load extensions/apx-webchat in Chrome/Edge and connect to http://%s:%d\n", cfg.Server.Bind, cfg.Server.Port)
		return nil

	case "status":
		dataDir, err := config.DataDir()
		if err != nil {
			return err
		}
		cfg, _, err := config.Load(dataDir)
		if err != nil {
			return err
		}
		url := fmt.Sprintf("http://%s:%d/admin/webchat/status", cfg.Server.Bind, cfg.Server.Port)
		req, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		if cfg.Server.LocalKey != "" {
			req.Header.Set("Authorization", "Bearer "+cfg.Server.LocalKey)
		}
		client := &http.Client{Timeout: 5 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("apx gateway is not reachable at %s: %w", url, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("gateway returned HTTP %d", resp.StatusCode)
		}
		var st webchat.BridgeStatus
		if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
			return err
		}
		if st.Connected {
			fmt.Printf("Extension: connected (v%s, sites: %s)\n", st.ExtensionVersion, strings.Join(st.Sites, ", "))
		} else {
			fmt.Println("Extension: disconnected")
		}
		for site, models := range st.Models {
			names := make([]string, 0, len(models))
			for _, m := range models {
				if m.DisplayName != "" {
					names = append(names, m.ID+" ("+m.DisplayName+")")
				} else {
					names = append(names, m.ID)
				}
			}
			fmt.Printf("  %s models: %s\n", site, strings.Join(names, ", "))
		}
		fmt.Printf("Tracked threads: %d\n", len(st.Threads))
		return nil

	case "threads":
		dataDir, err := config.DataDir()
		if err != nil {
			return err
		}
		store := webchat.NewThreadStore(dataDir)
		threads := store.List()
		if len(threads) == 0 {
			fmt.Println("No saved webchat threads.")
			return nil
		}
		for _, t := range threads {
			fmt.Printf("%s  [%s/%s]  msgs=%d  compactions=%d  url=%s  title=%q\n",
				t.ThreadID, t.Site, t.Model, t.LastMsgCount, t.Compactions, t.RemoteURL, t.Title)
		}
		return nil

	case "forget":
		if len(args) < 2 {
			return fmt.Errorf("usage: apx webchat forget <thread-id>")
		}
		target := strings.TrimSpace(args[1])
		dataDir, err := config.DataDir()
		if err != nil {
			return err
		}
		store := webchat.NewThreadStore(dataDir)
		removed := 0
		for _, t := range store.List() {
			if t.ThreadID == target {
				if err := store.Delete(t.AccountID, t.ThreadID); err != nil {
					return err
				}
				removed++
			}
		}
		if removed == 0 {
			return fmt.Errorf("thread %q not found", target)
		}
		fmt.Printf("Forgot %d webchat thread record(s) for %s\n", removed, target)
		return nil

	default:
		printWebChatUsage()
		return fmt.Errorf("unknown webchat subcommand %q", args[0])
	}
}

func printWebChatUsage() {
	fmt.Println(`Usage: apx webchat <command>

Commands:
  sites                 List supported web chat sites
  add <site> [name]     Add a webchat account (e.g. apx webchat add chatgpt-web)
  status                Show browser extension connection status and discovered models
  threads               List saved thread-to-tab mappings
  forget <thread-id>    Reset a saved thread mapping so its next turn opens a new tab`)
}
