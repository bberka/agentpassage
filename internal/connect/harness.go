package connect

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/router"
)

// HarnessSyncOptions controls writing or previewing the `apx` provider entry
// inside an external ACP harness's config file (Pi or OpenCode).
type HarnessSyncOptions struct {
	Harness    string              // "pi" or "opencode"
	ConfigPath string              // target JSON file path
	BaseURL    string              // e.g. "http://127.0.0.1:8787/v1"
	APIKey     string              // gateway auth token
	Config     *config.Config      // used for defaults and API-key model filtering
	Models     []router.ModelEntry // catalog entries (filtered to api_key-only)
	Apply      bool                // false = preview only, true = merge and write
}

// HarnessSystemConfigPath returns the user's system config file for a harness.
func HarnessSystemConfigPath(harness string) string {
	home, _ := os.UserHomeDir()
	if home == "" {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(harness)) {
	case config.APIKeyHarnessPi:
		return filepath.Join(home, ".pi", "agent", "models.json")
	case config.APIKeyHarnessOpenCode:
		return filepath.Join(home, ".config", "opencode", "opencode.json")
	default:
		return ""
	}
}

// HarnessManagedConfigPath returns the config file inside an apx-managed
// harness profile directory.
func HarnessManagedConfigPath(harness, profileDir string) string {
	if strings.TrimSpace(profileDir) == "" {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(harness)) {
	case config.APIKeyHarnessPi:
		return filepath.Join(profileDir, "models.json")
	case config.APIKeyHarnessOpenCode:
		return filepath.Join(profileDir, ".config", "opencode", "opencode.json")
	default:
		return ""
	}
}

// HarnessCustomConfigPath returns the config file for a user-supplied custom
// harness directory.
func HarnessCustomConfigPath(harness, customDir string) string {
	dir := strings.TrimSpace(customDir)
	if dir == "" {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(harness)) {
	case config.APIKeyHarnessPi:
		if strings.EqualFold(filepath.Base(dir), "models.json") {
			return dir
		}
		return filepath.Join(dir, "models.json")
	case config.APIKeyHarnessOpenCode:
		if strings.EqualFold(filepath.Base(dir), "opencode.json") {
			return dir
		}
		if strings.EqualFold(filepath.Base(dir), "opencode") {
			return filepath.Join(dir, "opencode.json")
		}
		return filepath.Join(dir, "opencode", "opencode.json")
	default:
		return ""
	}
}

// APIKeyOnlyModels filters a router catalog to models backed exclusively by
// api_key accounts so an external ACP harness cannot recursively invoke ACP
// backends through apx.
func APIKeyOnlyModels(cfg *config.Config, models []router.ModelEntry) []router.ModelEntry {
	if cfg == nil {
		return nil
	}
	apiKeyAccounts := make(map[string]bool, len(cfg.Accounts))
	for _, a := range cfg.Accounts {
		if a.Enabled && a.Kind == config.KindAPIKey {
			apiKeyAccounts[a.ID] = true
		}
	}
	var out []router.ModelEntry
	seen := make(map[string]bool)
	for _, m := range models {
		if m.ID == "" || seen[m.ID] || m.ModelType != "" {
			continue
		}
		allAPIKey := false
		if len(m.AccountIDs) > 0 {
			allAPIKey = true
			for _, aid := range m.AccountIDs {
				if !apiKeyAccounts[aid] {
					allAPIKey = false
					break
				}
			}
		} else if m.AccountID != "" {
			allAPIKey = apiKeyAccounts[m.AccountID]
		} else if m.Kind == config.KindAPIKey {
			allAPIKey = true
		}
		if allAPIKey {
			seen[m.ID] = true
			out = append(out, m)
		}
	}
	if len(out) > 0 {
		return out
	}
	// Fallback: derive directly from enabled api_key accounts when no catalog was supplied.
	for _, a := range cfg.Accounts {
		if !a.Enabled || a.Kind != config.KindAPIKey {
			continue
		}
		for _, m := range a.Models {
			id := m
			if !strings.Contains(id, "/") && a.Backend != "" {
				id = a.Backend + "/" + id
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			label := a.ModelLabels[m]
			if label == "" {
				label = id
			}
			out = append(out, router.ModelEntry{
				ID:          id,
				DisplayName: label,
				Backend:     a.Backend,
				Kind:        config.KindAPIKey,
				AccountIDs:  []string{a.ID},
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// SyncHarnessConfig previews or applies the `apx` provider block for Pi or
// OpenCode at opts.ConfigPath, exposing only api_key models.
func SyncHarnessConfig(opts HarnessSyncOptions) (*Result, error) {
	harness := strings.ToLower(strings.TrimSpace(opts.Harness))
	if harness != config.APIKeyHarnessPi && harness != config.APIKeyHarnessOpenCode {
		return nil, fmt.Errorf("unsupported API-key harness %q (supported: pi, opencode)", opts.Harness)
	}
	path := strings.TrimSpace(opts.ConfigPath)
	if path == "" {
		return nil, fmt.Errorf("no config path for harness %q", harness)
	}
	baseURL := strings.TrimSpace(opts.BaseURL)
	if baseURL == "" && opts.Config != nil {
		bind := opts.Config.Server.Bind
		if bind == "" || bind == "0.0.0.0" {
			bind = "127.0.0.1"
		}
		port := opts.Config.Server.Port
		if port <= 0 {
			port = config.DefaultPort
		}
		baseURL = "http://" + net.JoinHostPort(bind, strconv.Itoa(port)) + "/v1"
	}
	key := strings.TrimSpace(opts.APIKey)
	if key == "" && opts.Config != nil {
		key = opts.Config.Server.LocalKey
	}

	filtered := APIKeyOnlyModels(opts.Config, opts.Models)
	res := &Result{
		Target: Target{ID: harness, ConfigPath: path},
		Path:   path,
	}

	switch harness {
	case config.APIKeyHarnessPi:
		piModels := make([]map[string]any, 0, len(filtered))
		for _, m := range filtered {
			label := m.DisplayName
			if label == "" {
				label = m.ID
			}
			piModels = append(piModels, map[string]any{
				"id":   m.ID,
				"name": label,
			})
		}
		piProv := map[string]any{
			"baseUrl": baseURL,
			"apiKey":  key,
			"api":     "openai-completions",
			"headers": map[string]string{
				"X-Apx-Client": "pi",
			},
			"models": piModels,
		}
		res.Snippet = fmt.Sprintf(
			"Pi provider `apx` in %s:\n"+
				"  Base URL: %s\n"+
				"  Models:   %d API-key models (ACP models excluded)\n",
			path, baseURL, len(filtered),
		)
		if opts.Apply {
			bak, err := mergeJSONFile(path, func(root map[string]any) {
				provs, _ := root["providers"].(map[string]any)
				if provs == nil {
					provs = make(map[string]any)
				}
				provs["apx"] = piProv
				root["providers"] = provs
			})
			if err != nil {
				return nil, err
			}
			res.Applied = true
			res.Backup = bak
			res.Message = fmt.Sprintf("Synced apx provider (%d API-key models) in %s", len(filtered), path)
		}

	case config.APIKeyHarnessOpenCode:
		modelMap := make(map[string]any, len(filtered))
		for _, m := range filtered {
			label := m.DisplayName
			if label == "" {
				label = m.ID
			}
			modelMap[m.ID] = map[string]any{"name": label}
		}
		providerObj := map[string]any{
			"npm":  "@ai-sdk/openai-compatible",
			"name": "apx",
			"options": map[string]any{
				"baseURL": baseURL,
				"apiKey":  key,
				"headers": map[string]string{
					"X-Apx-Client": "opencode",
				},
			},
			"models": modelMap,
		}
		res.Snippet = fmt.Sprintf(
			"OpenCode provider `apx` in %s:\n"+
				"  Base URL: %s\n"+
				"  Models:   %d API-key models (ACP models excluded)\n",
			path, baseURL, len(filtered),
		)
		if opts.Apply {
			bak, err := mergeJSONFile(path, func(root map[string]any) {
				if _, ok := root["$schema"]; !ok {
					root["$schema"] = "https://opencode.ai/config.json"
				}
				prov, _ := root["provider"].(map[string]any)
				if prov == nil {
					prov = make(map[string]any)
				}
				prov["apx"] = providerObj
				root["provider"] = prov
			})
			if err != nil {
				return nil, err
			}
			res.Applied = true
			res.Backup = bak
			res.Message = fmt.Sprintf("Synced apx provider (%d API-key models) in %s", len(filtered), path)
		}
	}

	return res, nil
}
