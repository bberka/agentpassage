package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/secrets"
)

// ExportRequest is sent to POST /admin/export on an existing apx server.
type ExportRequest struct {
	IncludeAPIKeys bool `json:"include_api_keys,omitempty"`
}

// APIKeyAccountInfo identifies an API-key account whose secret exists in the
// source apx keychain/store, without exposing the secret itself.
type APIKeyAccountInfo struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Backend string `json:"backend"`
}

// ExportBundle is returned by POST /admin/export.
type ExportBundle struct {
	Version        string              `json:"version,omitempty"`
	Config         config.Config       `json:"config"`
	APIKeyAccounts []APIKeyAccountInfo `json:"api_key_accounts,omitempty"`
	APIKeys        map[string]string   `json:"api_keys,omitempty"`
}

// SubscriptionAccountInfo describes an imported ACP or CLI account that needs
// a fresh sign-in on this device.
type SubscriptionAccountInfo struct {
	ID      string
	Name    string
	Backend string
	Enabled bool
}

// ImportedCommand describes a command from the source config that would run on
// this device if kept.
type ImportedCommand struct {
	AccountID   string
	AccountName string
	Field       string // "start_command", "stop_command", "custom_command", "custom_login"
	Command     []string
}

// ImportedPath describes a folder path from the source config and whether it
// exists on this device.
type ImportedPath struct {
	AccountID   string
	AccountName string
	Field       string // "default_cwd", "sandbox_folders", "sandbox_read_folders"
	Path        string
	Exists      bool
}

// ImportSummary is shown to the user before applying a copied setup.
type ImportSummary struct {
	TotalAccounts        int
	APIKeyAccountCount   int
	SubscriptionAccounts []SubscriptionAccountInfo
	StoredAPIKeys        []APIKeyAccountInfo
	ModelsCount          int
	RoutingCount         int
	Commands             []ImportedCommand
	FolderPaths          []ImportedPath
}

// MissingPaths returns only the folder paths that do not exist on this device.
func (s ImportSummary) MissingPaths() []ImportedPath {
	var out []ImportedPath
	for _, p := range s.FolderPaths {
		if !p.Exists {
			out = append(out, p)
		}
	}
	return out
}

// NormalizeGatewayURL normalizes an existing apx URL into its root base URL
// (for /admin/export) and its /v1 API URL (for /v1/models and remote API use).
func NormalizeGatewayURL(raw string) (baseURL, v1URL string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", fmt.Errorf("apx URL is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", fmt.Errorf("invalid URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", "", fmt.Errorf("URL must start with https:// or http://")
	}
	if u.Host == "" {
		return "", "", fmt.Errorf("URL is missing a host")
	}
	u.RawQuery = ""
	u.Fragment = ""
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/v1")
	baseURL = strings.TrimRight(u.String(), "/")
	v1URL = baseURL + "/v1"
	return baseURL, v1URL, nil
}

// ValidateSecureURL checks that rawURL uses an encrypted transport (HTTPS) or
// a loopback address (such as an SSH local port forward) before sending an
// admin key, a passphrase, or receiving sensitive data. action names the caller
// in the error message, for example "copying setup" or "pulling a bundle".
func ValidateSecureURL(rawURL, action string) error {
	baseURL, _, err := NormalizeGatewayURL(rawURL)
	if err != nil {
		return err
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return err
	}
	if strings.EqualFold(u.Scheme, "https") {
		return nil
	}
	if IsLoopbackHost(u.Hostname()) {
		return nil
	}
	action = strings.TrimSpace(action)
	if action == "" {
		action = "this request"
	}
	return fmt.Errorf("%s requires an https:// URL (or a loopback/SSH-forwarded address) so your admin key and data stay encrypted", action)
}

// ValidateExportURL checks that raw uses an encrypted transport (HTTPS) or a
// loopback address (such as an SSH local port forward) before sending an admin
// key or receiving API keys.
func ValidateExportURL(raw string) error {
	return ValidateSecureURL(raw, "copying setup")
}

// IsLoopbackHost reports whether host is localhost or a loopback IP address.
func IsLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// BuildExport constructs a sanitized ExportBundle from the running config and
// secret store. Local server keys and client API keys are never exported, and
// subscription (ACP/CLI) tokens are never exported. API keys for KindAPIKey
// accounts are included only when includeAPIKeys is true.
func BuildExport(cfg *config.Config, store *secrets.Store, version string, includeAPIKeys bool) ExportBundle {
	sanitized := *cfg
	sanitized.Server.LocalKey = ""
	sanitized.Server.APIKeys = nil
	sanitized.UI.OnboardingComplete = false
	sanitized.UI.HostAuthPromptDismissed = false

	sanitized.Accounts = make([]config.AccountConfig, len(cfg.Accounts))
	for i, acct := range cfg.Accounts {
		cp := cloneAccount(acct)
		if cp.Kind == config.KindACP || cp.Kind == config.KindCLI {
			cp.UseHostProfile = false
		}
		sanitized.Accounts[i] = cp
	}
	sanitized.Models = append([]config.ModelOverride(nil), cfg.Models...)
	sanitized.Routing = append([]config.RoutingRule(nil), cfg.Routing...)

	bundle := ExportBundle{
		Version: version,
		Config:  sanitized,
	}
	if store != nil {
		for _, acct := range cfg.Accounts {
			if acct.Kind != config.KindAPIKey {
				continue
			}
			key, err := store.Get(acct.ID)
			if err != nil || strings.TrimSpace(key) == "" {
				continue
			}
			bundle.APIKeyAccounts = append(bundle.APIKeyAccounts, APIKeyAccountInfo{
				ID:      acct.ID,
				Name:    acct.Name,
				Backend: acct.Backend,
			})
			if includeAPIKeys {
				if bundle.APIKeys == nil {
					bundle.APIKeys = make(map[string]string)
				}
				bundle.APIKeys[acct.ID] = key
			}
		}
	}
	return bundle
}

// FetchExport requests an ExportBundle from an existing apx server over HTTPS
// (or loopback). It validates the URL before sending the admin key.
func FetchExport(ctx context.Context, client *http.Client, rawURL, adminKey string, includeAPIKeys bool) (*ExportBundle, error) {
	if err := ValidateExportURL(rawURL); err != nil {
		return nil, err
	}
	baseURL, _, err := NormalizeGatewayURL(rawURL)
	if err != nil {
		return nil, err
	}
	adminKey = strings.TrimSpace(adminKey)
	if adminKey == "" {
		return nil, fmt.Errorf("an admin API key is required to export setup")
	}
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	payload, err := json.Marshal(ExportRequest{IncludeAPIKeys: includeAPIKeys})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/admin/export", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+adminKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", baseURL, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("read export response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		msg := extractAPIError(body)
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			if msg == "" {
				msg = "invalid or missing admin API key"
			}
			return nil, fmt.Errorf("authentication failed: %s", msg)
		case http.StatusForbidden:
			if msg == "" {
				msg = "export requires an admin API key over HTTPS"
			}
			return nil, fmt.Errorf("export refused: %s", msg)
		case http.StatusNotFound:
			return nil, fmt.Errorf("the other apx server does not support /admin/export yet (update it to a newer build)")
		default:
			if msg == "" {
				msg = strings.TrimSpace(string(body))
			}
			return nil, fmt.Errorf("export failed (%s): %s", resp.Status, msg)
		}
	}
	var bundle ExportBundle
	if err := json.Unmarshal(body, &bundle); err != nil {
		return nil, fmt.Errorf("decode export bundle: %w", err)
	}
	return &bundle, nil
}

// BundleExportRequest is sent to POST /admin/bundle on an existing apx server
// to build an encrypted bundle from that machine. The passphrase travels in
// the POST body, never in the URL or query string. Logins are excluded unless
// IncludeLogins is explicitly true.
type BundleExportRequest struct {
	Passphrase    string   `json:"passphrase"`
	Sections      []string `json:"sections,omitempty"`
	IncludeLogins bool     `json:"include_logins,omitempty"`
	FullProfile   bool     `json:"full_profile,omitempty"`
}

// FetchEncryptedBundle asks an existing apx server to build an encrypted
// .apxbundle and returns the raw bundle bytes. It validates that rawURL uses
// HTTPS or loopback before sending the admin key and passphrase. Callers must
// never log the passphrase, the admin key, or the returned encrypted bytes.
func FetchEncryptedBundle(ctx context.Context, client *http.Client, rawURL, adminKey string, req BundleExportRequest) ([]byte, error) {
	if err := ValidateSecureURL(rawURL, "pulling a bundle"); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Passphrase) == "" {
		return nil, fmt.Errorf("a passphrase is required to export a remote bundle")
	}
	baseURL, _, err := NormalizeGatewayURL(rawURL)
	if err != nil {
		return nil, err
	}
	adminKey = strings.TrimSpace(adminKey)
	if adminKey == "" {
		return nil, fmt.Errorf("an admin API key is required to pull a bundle")
	}
	if client == nil {
		client = &http.Client{Timeout: 120 * time.Second}
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("encode bundle request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/admin/bundle", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+adminKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/octet-stream")

	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", baseURL, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("read bundle response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		msg := extractAPIError(body)
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			if msg == "" {
				msg = "invalid or missing admin API key"
			}
			return nil, fmt.Errorf("authentication failed: %s", msg)
		case http.StatusForbidden:
			if msg == "" {
				msg = "bundle export requires an admin API key over HTTPS"
			}
			return nil, fmt.Errorf("bundle export refused: %s", msg)
		case http.StatusNotFound:
			return nil, fmt.Errorf("the other apx server does not support /admin/bundle yet (update it to a newer build)")
		default:
			if msg == "" {
				msg = strings.TrimSpace(string(body))
			}
			return nil, fmt.Errorf("bundle export failed (%s): %s", resp.Status, msg)
		}
	}
	if len(body) == 0 {
		return nil, fmt.Errorf("bundle export returned an empty bundle")
	}
	return body, nil
}

// ProbeRemoteAPI tests connecting to an existing apx server's /v1/models
// endpoint and returns the discovered model IDs.
func ProbeRemoteAPI(ctx context.Context, client *http.Client, rawURL, apiKey string) ([]string, error) {
	_, v1URL, err := NormalizeGatewayURL(rawURL)
	if err != nil {
		return nil, err
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v1URL+"/models", nil)
	if err != nil {
		return nil, err
	}
	if key := strings.TrimSpace(apiKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", v1URL, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("read /v1/models: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		msg := extractAPIError(body)
		if msg == "" {
			msg = strings.TrimSpace(string(body))
		}
		return nil, fmt.Errorf("remote apx returned %s: %s", resp.Status, msg)
	}
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decode /v1/models: %w", err)
	}
	seen := make(map[string]bool, len(parsed.Data))
	models := make([]string, 0, len(parsed.Data))
	for _, m := range parsed.Data {
		id := strings.TrimSpace(m.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		models = append(models, id)
	}
	return models, nil
}

// InspectImport analyzes an ExportBundle so the CLI or TUI can preview
// accounts, subscription warnings, commands, and folder paths before applying.
func InspectImport(bundle *ExportBundle) ImportSummary {
	var sum ImportSummary
	if bundle == nil {
		return sum
	}
	sum.TotalAccounts = len(bundle.Config.Accounts)
	sum.StoredAPIKeys = append([]APIKeyAccountInfo(nil), bundle.APIKeyAccounts...)
	sum.ModelsCount = len(bundle.Config.Models)
	sum.RoutingCount = len(bundle.Config.Routing)

	for _, acct := range bundle.Config.Accounts {
		switch acct.Kind {
		case config.KindACP, config.KindCLI:
			sum.SubscriptionAccounts = append(sum.SubscriptionAccounts, SubscriptionAccountInfo{
				ID:      acct.ID,
				Name:    acct.Name,
				Backend: acct.Backend,
				Enabled: acct.Enabled,
			})
		case config.KindAPIKey:
			sum.APIKeyAccountCount++
		}
		if len(acct.StartCommand) > 0 {
			sum.Commands = append(sum.Commands, ImportedCommand{
				AccountID:   acct.ID,
				AccountName: acct.Name,
				Field:       "start_command",
				Command:     append([]string(nil), acct.StartCommand...),
			})
		}
		if len(acct.StopCommand) > 0 {
			sum.Commands = append(sum.Commands, ImportedCommand{
				AccountID:   acct.ID,
				AccountName: acct.Name,
				Field:       "stop_command",
				Command:     append([]string(nil), acct.StopCommand...),
			})
		}
		if len(acct.CustomCommand) > 0 {
			sum.Commands = append(sum.Commands, ImportedCommand{
				AccountID:   acct.ID,
				AccountName: acct.Name,
				Field:       "custom_command",
				Command:     append([]string(nil), acct.CustomCommand...),
			})
		}
		if len(acct.CustomLogin) > 0 {
			sum.Commands = append(sum.Commands, ImportedCommand{
				AccountID:   acct.ID,
				AccountName: acct.Name,
				Field:       "custom_login",
				Command:     append([]string(nil), acct.CustomLogin...),
			})
		}
		addPath := func(field, p string) {
			p = strings.TrimSpace(p)
			if p == "" {
				return
			}
			_, err := os.Stat(p)
			sum.FolderPaths = append(sum.FolderPaths, ImportedPath{
				AccountID:   acct.ID,
				AccountName: acct.Name,
				Field:       field,
				Path:        p,
				Exists:      err == nil,
			})
		}
		addPath("default_cwd", acct.DefaultCwd)
		for _, p := range acct.SandboxFolders {
			addPath("sandbox_folders", p)
		}
		for _, p := range acct.SandboxReadFolders {
			addPath("sandbox_read_folders", p)
		}
	}
	return sum
}

// ApplyCopyOptions controls how a copied setup is written to this device.
type ApplyCopyOptions struct {
	DataDir             string
	EnableSubscriptions bool
	AllowCommands       bool
	CopyAPIKeys         bool
	APIKeys             map[string]string
}

// ApplyCopyResult summarizes what ApplyCopy wrote to this device.
type ApplyCopyResult struct {
	AccountsImported      int
	ModelsImported        int
	RoutingImported       int
	APIKeysCopied         int
	CommandsStripped      int
	SubscriptionsDisabled int
	NeedsLogin            []string
}

// ApplyCopy applies an ExportBundle onto cur (the local config) while keeping
// this device's own server bind/port/keys. Subscription tokens are never
// copied; empty isolated profile directories are prepared instead.
func ApplyCopy(cur *config.Config, bundle *ExportBundle, store *secrets.Store, opts ApplyCopyOptions) (ApplyCopyResult, error) {
	var res ApplyCopyResult
	if cur == nil || bundle == nil {
		return res, fmt.Errorf("missing config or export bundle")
	}

	// Preserve local server listener and keys.
	localServer := cur.Server
	incoming := bundle.Config

	cur.Server = localServer
	cur.Server.AgentSilenceTimeoutSeconds = incoming.Server.AgentSilenceTimeoutSeconds
	cur.UI.Theme = incoming.UI.Theme
	cur.UI.OnboardingComplete = true
	cur.ACP = incoming.ACP
	cur.Catalog = incoming.Catalog
	cur.Health = incoming.Health
	cur.Privacy = incoming.Privacy
	cur.Alerts = incoming.Alerts
	cur.Cache = incoming.Cache
	cur.Decision = incoming.Decision
	cur.Sessions = incoming.Sessions
	cur.Limits = incoming.Limits
	cur.Images = incoming.Images

	cur.Models = append([]config.ModelOverride(nil), incoming.Models...)
	cur.Routing = append([]config.RoutingRule(nil), incoming.Routing...)
	res.ModelsImported = len(cur.Models)
	res.RoutingImported = len(cur.Routing)

	apiKeyIDs := make(map[string]bool)
	accounts := make([]config.AccountConfig, 0, len(incoming.Accounts))
	for _, rawAcct := range incoming.Accounts {
		acct := cloneAccount(rawAcct)
		if acct.Kind == config.KindACP || acct.Kind == config.KindCLI {
			acct.UseHostProfile = false
			res.NeedsLogin = append(res.NeedsLogin, acct.ID)
			if !opts.EnableSubscriptions {
				if acct.Enabled {
					res.SubscriptionsDisabled++
				}
				acct.Enabled = false
				if strings.TrimSpace(acct.DisabledReason) == "" {
					acct.DisabledReason = "sign in on this device"
				}
			}
			if opts.DataDir != "" {
				_, _ = config.EnsureProfileDir(opts.DataDir, acct.Backend, acct.Name)
			}
		} else if acct.Kind == config.KindAPIKey {
			apiKeyIDs[acct.ID] = true
		}

		if !opts.AllowCommands {
			if len(acct.StartCommand) > 0 {
				acct.StartCommand = nil
				acct.StartTimeoutSeconds = 0
				res.CommandsStripped++
			}
			if len(acct.StopCommand) > 0 {
				acct.StopCommand = nil
				acct.StopAfterIdleSeconds = 0
				res.CommandsStripped++
			}
			if len(acct.CustomCommand) > 0 {
				acct.CustomCommand = nil
				res.CommandsStripped++
				if acct.Backend == "custom-acp" || acct.Backend == "custom-cli" {
					acct.Enabled = false
					acct.DisabledReason = "custom command skipped on import"
				}
			}
			if len(acct.CustomLogin) > 0 {
				acct.CustomLogin = nil
				res.CommandsStripped++
			}
		}
		accounts = append(accounts, acct)
	}
	cur.Accounts = accounts
	res.AccountsImported = len(accounts)
	cur.Normalize()

	if opts.CopyAPIKeys && store != nil {
		keys := opts.APIKeys
		if len(keys) == 0 {
			keys = bundle.APIKeys
		}
		for acctID, secret := range keys {
			if !apiKeyIDs[acctID] || strings.TrimSpace(secret) == "" {
				continue
			}
			if err := store.Set(acctID, secret); err != nil {
				return res, fmt.Errorf("store API key for %s: %w", acctID, err)
			}
			res.APIKeysCopied++
		}
	}

	return res, nil
}

// RemoteAPIOptions configures Option 2: adding another apx install as a custom
// OpenAI-compatible HTTP account.
type RemoteAPIOptions struct {
	URL    string
	APIKey string
	Name   string
	Models []string
}

// ApplyRemoteAPI adds another apx install as a custom HTTP account in cur and
// stores its API key in store.
func ApplyRemoteAPI(cur *config.Config, store *secrets.Store, opts RemoteAPIOptions) (config.AccountConfig, error) {
	if cur == nil {
		return config.AccountConfig{}, fmt.Errorf("missing config")
	}
	_, v1URL, err := NormalizeGatewayURL(opts.URL)
	if err != nil {
		return config.AccountConfig{}, err
	}
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		name = "remote-apx"
	}
	baseName := name
	id := config.SanitizeSlug("custom-" + name)
	for n := 2; cur.FindAccount(id) != nil; n++ {
		name = fmt.Sprintf("%s-%d", baseName, n)
		id = config.SanitizeSlug("custom-" + name)
	}

	authStyle := config.AuthBearer
	if strings.TrimSpace(opts.APIKey) == "" {
		authStyle = config.AuthNone
	}
	models := append([]string(nil), opts.Models...)
	acct := config.AccountConfig{
		ID:              id,
		Name:            name,
		Kind:            config.KindAPIKey,
		Backend:         "custom",
		Enabled:         true,
		BaseURL:         v1URL,
		AuthStyle:       authStyle,
		Models:          models,
		AvailableModels: append([]string(nil), models...),
		ExposeMode:      config.ExposePool,
		MaxConcurrency:  8,
	}
	cur.Accounts = append(cur.Accounts, acct)
	cur.UI.OnboardingComplete = true
	cur.Normalize()

	if store != nil && strings.TrimSpace(opts.APIKey) != "" {
		if err := store.Set(acct.ID, strings.TrimSpace(opts.APIKey)); err != nil {
			return config.AccountConfig{}, fmt.Errorf("store remote API key: %w", err)
		}
	}
	return acct, nil
}

func cloneAccount(a config.AccountConfig) config.AccountConfig {
	cp := a
	cp.CustomCommand = append([]string(nil), a.CustomCommand...)
	cp.CustomLogin = append([]string(nil), a.CustomLogin...)
	if a.CustomEnv != nil {
		cp.CustomEnv = make(map[string]string, len(a.CustomEnv))
		maps.Copy(cp.CustomEnv, a.CustomEnv)
	}
	cp.Models = append([]string(nil), a.Models...)
	cp.AvailableModels = append([]string(nil), a.AvailableModels...)
	cp.DisabledModels = append([]string(nil), a.DisabledModels...)
	if a.ModelMeta != nil {
		cp.ModelMeta = make(map[string]config.ModelMeta, len(a.ModelMeta))
		maps.Copy(cp.ModelMeta, a.ModelMeta)
	}
	if a.ModelLabels != nil {
		cp.ModelLabels = make(map[string]string, len(a.ModelLabels))
		maps.Copy(cp.ModelLabels, a.ModelLabels)
	}
	if a.CustomEfforts != nil {
		cp.CustomEfforts = make(map[string][]string, len(a.CustomEfforts))
		for k, v := range a.CustomEfforts {
			cp.CustomEfforts[k] = append([]string(nil), v...)
		}
	}
	if a.ModelEfforts != nil {
		cp.ModelEfforts = make(map[string][]string, len(a.ModelEfforts))
		for k, v := range a.ModelEfforts {
			cp.ModelEfforts[k] = append([]string(nil), v...)
		}
	}
	if a.Limits != nil {
		lim := *a.Limits
		if a.Limits.APXOnly != nil {
			v := *a.Limits.APXOnly
			lim.APXOnly = &v
		}
		cp.Limits = &lim
	}
	cp.SandboxFolders = append([]string(nil), a.SandboxFolders...)
	cp.SandboxReadFolders = append([]string(nil), a.SandboxReadFolders...)
	cp.StartCommand = append([]string(nil), a.StartCommand...)
	cp.StopCommand = append([]string(nil), a.StopCommand...)
	return cp
}

func extractAPIError(body []byte) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err == nil && strings.TrimSpace(parsed.Error.Message) != "" {
		return strings.TrimSpace(parsed.Error.Message)
	}
	return ""
}
