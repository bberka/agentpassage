package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

const (
	KindACP     = "acp"
	KindCLI     = "cli"
	KindAPIKey  = "api_key"
	KindWebChat = "webchat"

	AuthBearer    = "bearer"
	AuthAnthropic = "anthropic"
	AuthNone      = "none"

	PermDeny        = "deny"
	PermAutoApprove = "auto-approve"
	PermAsk         = "ask"

	StrategyFailover   = "failover"
	StrategySticky     = "sticky"
	StrategyManual     = "manual"
	StrategyRoundRobin = "round-robin"
	StrategyLeastBusy  = "least-busy"
	StrategyMostQuota  = "most-quota"
	StrategyFastest    = "fastest"

	ToolActivityDrop = "drop"
	ToolActivityText = "text"

	APIKeyHarnessPi       = "pi"
	APIKeyHarnessOpenCode = "opencode"
	APIKeyHarnessBuiltin  = "builtin"

	APIKeyHarnessModeManaged = "managed"
	APIKeyHarnessModeSystem  = "system"
	APIKeyHarnessModeCustom  = "custom"

	ExposePool   = "pool"
	ExposePrefix = "prefix"
	ExposeBoth   = "both"

	DefaultBind = "127.0.0.1"
	DefaultPort = 8787
)

var validNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

type Config struct {
	Server   ServerConfig    `toml:"server"`
	UI       UIConfig        `toml:"ui"`
	ACP      ACPConfig       `toml:"acp"`
	Catalog  CatalogConfig   `toml:"catalog"`
	Health   HealthConfig    `toml:"health"`
	Privacy  PrivacyConfig   `toml:"privacy"`
	Alerts   AlertsConfig    `toml:"alerts"`
	Cache    CacheConfig     `toml:"cache"`
	Decision DecisionConfig  `toml:"decision"`
	Sessions SessionsConfig  `toml:"sessions"`
	Limits   LimitsConfig    `toml:"limits"`
	Images   ImagesConfig    `toml:"images"`
	WebChat  WebChatConfig   `toml:"webchat"`
	GC       GCConfig        `toml:"gc"`
	Accounts []AccountConfig `toml:"accounts"`
	Models   []ModelOverride `toml:"models"`
	Routing  []RoutingRule   `toml:"routing"`
}

// ImagesConfig sets how chat requests to an image model are answered.
type ImagesConfig struct {
	// PromptWriter names a text model that writes the prompt for an image
	// model when a chat request names one. Empty (the default) sends the last
	// user message straight to the image model as the prompt.
	PromptWriter string `toml:"prompt_writer,omitempty" json:"prompt_writer,omitempty"`
}

// WebChatConfig configures the browser-extension web chat bridge.
type WebChatConfig struct {
	// SystemPrompt is appended to the built-in webchat tool-calling system
	// prompt on Turn 1 of every webchat thread.
	SystemPrompt string `toml:"system_prompt,omitempty" json:"system_prompt,omitempty"`
	// MaxToolOutputChars caps a single tool result pasted into a web chat
	// input box (0 = default 24000).
	MaxToolOutputChars int `toml:"max_tool_output_chars,omitempty" json:"max_tool_output_chars,omitempty"`
}

// GCConfig configures optional automatic background cleanup of zero-risk
// leftovers (stale bin/*.old files, old dated config backups, stale session
// *.tmp files, and unreferenced agy units older than OrphanAgeHours).
// Off by default; never prunes apx sessions or active/recent agy units.
type GCConfig struct {
	Enabled        bool `toml:"enabled" json:"enabled"`
	IntervalHours  int  `toml:"interval_hours,omitempty" json:"interval_hours,omitempty"`
	OrphanAgeHours int  `toml:"orphan_age_hours,omitempty" json:"orphan_age_hours,omitempty"`
	KeepBackups    int  `toml:"keep_backups,omitempty" json:"keep_backups,omitempty"`
}

// EffectiveIntervalHours returns hours between automatic GC runs. Defaults to 24.
func (g GCConfig) EffectiveIntervalHours() int {
	if g.IntervalHours <= 0 {
		return 24
	}
	return g.IntervalHours
}

// Interval returns how often automatic GC runs. Defaults to 24 hours.
func (g GCConfig) Interval() time.Duration {
	return time.Duration(g.EffectiveIntervalHours()) * time.Hour
}

// EffectiveOrphanAgeHours returns the minimum age in hours before an
// unreferenced agy conversation/brain unit is pruned. Defaults to 24.
func (g GCConfig) EffectiveOrphanAgeHours() int {
	if g.OrphanAgeHours <= 0 {
		return 24
	}
	return g.OrphanAgeHours
}

// EffectiveKeepBackups returns how many dated config.toml backups to keep per
// prefix during automatic GC. Defaults to 5.
func (g GCConfig) EffectiveKeepBackups() int {
	if g.KeepBackups <= 0 {
		return 5
	}
	return g.KeepBackups
}

// SessionsConfig controls how a conversation (requests sharing a session key)
// is routed once it has run on an account.
type SessionsConfig struct {
	// WaitForResetWhenExhausted keeps a conversation on its pinned account and
	// fails with 429 until quota resets instead of switching to another account.
	// Off by default: conversations swap to another eligible account when their
	// current account runs out of quota or hits a 429 cooldown.
	WaitForResetWhenExhausted bool `toml:"wait_for_reset_when_exhausted" json:"wait_for_reset_when_exhausted"`
	// AutoCompactPercent (50 to 95) shrinks a conversation when its context is
	// this full. An agent session gets its /compact command. An API-key
	// account's older messages are replaced by a summary, when the account
	// sets context_window. 0 is off.
	AutoCompactPercent int `toml:"auto_compact_percent,omitempty" json:"auto_compact_percent,omitempty"`
	// AutoCompactTokens does the same at a fixed number of context tokens, and
	// needs no context_window. When both are set, whichever is reached first
	// compacts. 0 is off.
	AutoCompactTokens int `toml:"auto_compact_tokens,omitempty" json:"auto_compact_tokens,omitempty"`
	// AutoCompactIdleSeconds compacts an idle conversation after this many
	// seconds so summarization runs while the provider's prompt cache is still
	// warm (for example, 3300s / 55m for a 1h cache or 82800s / 23h for a 24h
	// cache). 0 is off.
	AutoCompactIdleSeconds int `toml:"auto_compact_idle_seconds,omitempty" json:"auto_compact_idle_seconds,omitempty"`
}

// AutoCompactIdle returns how long a conversation sits idle before apx
// compacts it proactively. Zero means disabled.
func (s SessionsConfig) AutoCompactIdle() time.Duration {
	if s.AutoCompactIdleSeconds <= 0 {
		return 0
	}
	return time.Duration(s.AutoCompactIdleSeconds) * time.Second
}

type CacheConfig struct {
	Enabled    bool `toml:"enabled" json:"enabled"`
	MaxEntries int  `toml:"max_entries,omitempty" json:"max_entries,omitempty"`
	TTLSeconds int  `toml:"ttl_seconds,omitempty" json:"ttl_seconds,omitempty"`
}

type DecisionConfig struct {
	Enabled        bool   `toml:"enabled" json:"enabled"`
	ModelID        string `toml:"model_id,omitempty" json:"model_id,omitempty"`               // virtual model ID (default "apx/auto")
	DefaultModel   string `toml:"default_model,omitempty" json:"default_model,omitempty"`     // fallback target model
	FastModel      string `toml:"fast_model,omitempty" json:"fast_model,omitempty"`           // short/simple queries
	CodingModel    string `toml:"coding_model,omitempty" json:"coding_model,omitempty"`       // code/debugging queries
	ReasoningModel string `toml:"reasoning_model,omitempty" json:"reasoning_model,omitempty"` // deep math/architecture/planning queries
	VisionModel    string `toml:"vision_model,omitempty" json:"vision_model,omitempty"`       // image/multimodal queries
}

// AlertsConfig sets where alerts go and when they fire. The thresholds are
// always written to config.toml: an omitted 0 would load back as the default.
type AlertsConfig struct {
	Enabled           bool   `toml:"enabled" json:"enabled"`
	Desktop           bool   `toml:"desktop" json:"desktop"`
	WebhookURL        string `toml:"webhook_url,omitempty" json:"webhook_url,omitempty"`
	QuotaThresholdPct int    `toml:"quota_threshold_pct" json:"quota_threshold_pct,omitempty"`
	// BalanceThreshold alerts when a prepaid balance (DeepSeek, OpenRouter)
	// drops below this amount, in the balance's own currency. 0 = off.
	BalanceThreshold float64 `toml:"balance_threshold" json:"balance_threshold,omitempty"`
	// ReminderHours repeats the low-balance alert while the balance stays low.
	// 0 = alert once.
	ReminderHours int `toml:"reminder_hours" json:"reminder_hours,omitempty"`
}

type PrivacyPattern struct {
	Name    string `toml:"name" json:"name"`
	Pattern string `toml:"pattern" json:"pattern"`
}

type PrivacyConfig struct {
	Enabled        bool             `toml:"enabled" json:"enabled"`
	RedactAPIKeys  bool             `toml:"redact_api_keys" json:"redact_api_keys"`
	RedactEmails   bool             `toml:"redact_emails" json:"redact_emails"`
	RedactPhones   bool             `toml:"redact_phones" json:"redact_phones"`
	CustomPatterns []PrivacyPattern `toml:"custom_patterns,omitempty" json:"custom_patterns,omitempty"`
}

type HealthConfig struct {
	Enabled         bool `toml:"enabled"`
	IntervalSeconds int  `toml:"interval_seconds"` // 0 = manual only, default 300 (5m)
}

const (
	CatalogModeProvider        = "provider"         // <provider>/<model> only (default; never merges across providers, no bare trimmed names)
	CatalogModeProviderAccount = "provider+account" // <provider>/<model> + <provider>/<account>/<model>
	CatalogModeAccount         = "account"          // <provider>/<account>/<model> only (every provider & account individually)
	CatalogModeBare            = "bare"             // legacy unambiguous bare names
)

type CatalogConfig struct {
	Mode                 string `toml:"mode,omitempty"`                 // "provider" (default), "provider+account", "account", or "bare"
	ExposeDirectModels   bool   `toml:"expose_direct_models"`           // legacy: show <backend>/<account>/<model> in /v1/models
	HideBackendQualified bool   `toml:"hide_backend_qualified"`         // legacy: hide <backend>/<model> when bare <model> exists
	ShowEffortVariants   bool   `toml:"show_effort_variants,omitempty"` // expand -low/-medium/-high/[xhigh] as separate models (default false = grouped into thinking effort levels)
}

// EffectiveMode returns the normalized catalog listing mode, preserving legacy boolean flags when Mode is unset.
func (c CatalogConfig) EffectiveMode() string {
	switch strings.ToLower(strings.TrimSpace(c.Mode)) {
	case CatalogModeProvider:
		return CatalogModeProvider
	case CatalogModeProviderAccount:
		return CatalogModeProviderAccount
	case CatalogModeAccount:
		return CatalogModeAccount
	case CatalogModeBare:
		return CatalogModeBare
	}
	if c.HideBackendQualified {
		return CatalogModeBare
	}
	if c.ExposeDirectModels {
		return CatalogModeProviderAccount
	}
	return CatalogModeProvider
}

const (
	KeyRoleClient    = "client"    // /v1/* inference endpoints only (recommended for remote devices/tunnels)
	KeyRoleAdmin     = "admin"     // full access including /admin/* and Usage Hub
	KeyRoleDashboard = "dashboard" // read-only /admin/* dashboard and /usage, never /v1/* or agents
)

type ClientKey struct {
	ID               string   `toml:"id" json:"id"`
	Name             string   `toml:"name" json:"name"`
	Key              string   `toml:"key" json:"key"`
	Role             string   `toml:"role,omitempty" json:"role,omitempty"`                             // "client" (default) or "admin"
	Project          string   `toml:"project,omitempty" json:"project,omitempty"`                       // optional project scope for project-based routing & usage
	Models           []string `toml:"models,omitempty" json:"models,omitempty"`                         // optional glob allowlist (empty = all)
	Agents           bool     `toml:"agents,omitempty" json:"agents,omitempty"`                         // lets a client key run ACP and CLI accounts
	DailyBudgetUSD   float64  `toml:"daily_budget_usd,omitempty" json:"daily_budget_usd,omitempty"`     // USD spend cap per calendar day (0 = unlimited)
	MonthlyBudgetUSD float64  `toml:"monthly_budget_usd,omitempty" json:"monthly_budget_usd,omitempty"` // USD spend cap per calendar month (0 = unlimited)
	Disabled         bool     `toml:"disabled,omitempty" json:"disabled,omitempty"`
	CreatedAt        string   `toml:"created_at,omitempty" json:"created_at,omitempty"`
}

func (k ClientKey) EffectiveRole() string {
	switch strings.ToLower(strings.TrimSpace(k.Role)) {
	case KeyRoleAdmin:
		return KeyRoleAdmin
	case KeyRoleDashboard:
		return KeyRoleDashboard
	default:
		return KeyRoleClient
	}
}

// AllowsAgents reports whether the key may call ACP and CLI accounts, which
// run an agent on this machine. Admin keys always may.
func (k ClientKey) AllowsAgents() bool {
	return k.Agents || k.EffectiveRole() == KeyRoleAdmin
}

func (k ClientKey) AllowsModel(modelID string) bool {
	if len(k.Models) == 0 {
		return true
	}
	for _, pat := range k.Models {
		pat = strings.TrimSpace(pat)
		if pat == "" || pat == "*" {
			return true
		}
		if pat == modelID {
			return true
		}
		if ok, _ := path.Match(pat, modelID); ok {
			return true
		}
	}
	return false
}

type ServerConfig struct {
	Bind        string      `toml:"bind"`
	Port        int         `toml:"port"`
	LocalKey    string      `toml:"local_key"`
	APIKeys     []ClientKey `toml:"api_keys,omitempty"`
	AllowRemote bool        `toml:"allow_remote"`

	// AgentSilenceTimeoutSeconds is how long an ACP or CLI agent turn may go
	// without output before apx cancels it. Waiting on a permission prompt
	// does not count. 0 uses DefaultAgentSilenceTimeout; a negative value
	// never times out.
	AgentSilenceTimeoutSeconds int `toml:"agent_silence_timeout_seconds,omitzero"`
}

// DefaultAgentSilenceTimeout is the silence limit used when the setting is 0.
const DefaultAgentSilenceTimeout = 10 * time.Minute

// AgentSilenceTimeout is how long an ACP or CLI agent turn may stay silent.
// Zero disables the limit.
func (s ServerConfig) AgentSilenceTimeout() time.Duration {
	if s.AgentSilenceTimeoutSeconds < 0 {
		return 0
	}
	if s.AgentSilenceTimeoutSeconds == 0 {
		return DefaultAgentSilenceTimeout
	}
	return time.Duration(s.AgentSilenceTimeoutSeconds) * time.Second
}

type UIConfig struct {
	Theme                   string `toml:"theme"`
	OnboardingComplete      bool   `toml:"onboarding_complete"`
	HostAuthPromptDismissed bool   `toml:"host_auth_prompt_dismissed,omitempty"`
	// CascadeExhaustedQuota clamps shorter quota windows (such as 5h or Weekly)
	// to 0% left when an enclosing longer window in the same scope is exhausted
	// (0% left). Defaults to true when unset.
	CascadeExhaustedQuota *bool `toml:"cascade_exhausted_quota,omitempty" json:"cascade_exhausted_quota,omitempty"`
}

// EffectiveCascadeExhaustedQuota reports whether exhausted longer windows should
// cascade 0% remaining down to shorter windows in the same scope (default true).
func (u UIConfig) EffectiveCascadeExhaustedQuota() bool {
	if u.CascadeExhaustedQuota == nil {
		return true
	}
	return *u.CascadeExhaustedQuota
}

type ACPConfig struct {
	ToolActivity string `toml:"tool_activity"` // "drop" or "text"
	// ExposeModes shows apx's own Mode menu (Manual, Accept edits, Auto, Full
	// access, Plan) to ACP hosts. Off by default, and then each account's
	// permission_mode decides how permission requests are answered. A mode the
	// host sets explicitly is honored either way.
	ExposeModes bool `toml:"expose_modes,omitempty"`
	// DisableHostMCP stops apx from giving `apx acp` sessions the MCP servers
	// in the user's own agent config.
	DisableHostMCP bool `toml:"disable_host_mcp,omitempty"`
	// APIKeyHarness selects how `apx acp` runs API-key models: "pi" (default),
	// "opencode", or "builtin" (apx's minimal tool loop). When a harness binary
	// is not installed, apx falls back to "builtin".
	APIKeyHarness string `toml:"api_key_harness,omitempty"`
	// APIKeyHarnessMode chooses where the harness runs: "managed" (default,
	// isolated apx-managed profile), "system" (user's system installation), or
	// "custom" (user-specified dir/command).
	APIKeyHarnessMode string `toml:"api_key_harness_mode,omitempty"`
	// APIKeyHarnessAccount optionally names an existing ACP account ID (e.g.
	// "opencode-default" or "pi-work") to reuse as the harness instance.
	APIKeyHarnessAccount string `toml:"api_key_harness_account,omitempty"`
	// APIKeyHarnessDir is the custom profile/config directory when
	// api_key_harness_mode is "custom".
	APIKeyHarnessDir string `toml:"api_key_harness_dir,omitempty"`
	// APIKeyHarnessCommand optionally overrides the harness command when
	// api_key_harness_mode is "custom" (space-separated argv or binary path).
	APIKeyHarnessCommand string `toml:"api_key_harness_command,omitempty"`
}

// LimitsConfig rations weekly, monthly and balance limits per period. In an
// account, zero keeps the default and a negative value removes the limit.
type LimitsConfig struct {
	Every   string  `toml:"every,omitempty" json:"every,omitempty"`       // "1d" (default) to "30d", or "pace"
	Weekly  float64 `toml:"weekly,omitempty" json:"weekly,omitempty"`     // percentage points of the window
	Monthly float64 `toml:"monthly,omitempty" json:"monthly,omitempty"`   // percentage points of the window
	Balance float64 `toml:"balance,omitempty" json:"balance,omitempty"`   // in the balance's currency
	APXOnly *bool   `toml:"apx_only,omitempty" json:"apx_only,omitempty"` // count only quota changes after requests sent through this apx
}

// ModelMeta is what a provider's model list said about one model. Free models
// cost nothing, TrainsOnPrompts marks a free model whose use needs the
// provider's training opt-in, Embedding marks a model that turns text into
// vectors instead of chatting, and ContextWindow/MaxTokens record the limits
// advertised by /v1/models when present.
type ModelMeta struct {
	Free            bool `toml:"free,omitempty" json:"free,omitempty"`
	TrainsOnPrompts bool `toml:"trains_on_prompts,omitempty" json:"trains_on_prompts,omitempty"`
	Embedding       bool `toml:"embedding,omitempty" json:"embedding,omitempty"`
	ContextWindow   int  `toml:"context_window,omitempty" json:"context_window,omitempty"`
	MaxTokens       int  `toml:"max_tokens,omitempty" json:"max_tokens,omitempty"`
}

type AccountConfig struct {
	ID               string               `toml:"id"`
	Name             string               `toml:"name"`
	Kind             string               `toml:"kind"`    // "acp" or "api_key"
	Backend          string               `toml:"backend"` // descriptor id or preset id
	Enabled          bool                 `toml:"enabled"`
	DisabledReason   string               `toml:"disabled_reason,omitempty"`
	BaseURL          string               `toml:"base_url,omitempty"`
	AuthStyle        string               `toml:"auth_style,omitempty"` // bearer, anthropic, none
	DefaultCwd       string               `toml:"default_cwd,omitempty"`
	PermissionMode   string               `toml:"permission_mode,omitempty"` // deny, auto-approve, ask
	ACPHarness       string               `toml:"acp_harness,omitempty"`     // "", "builtin", "pi", "opencode", "system:pi", "system:opencode", or an ACP account ID
	SystemPrompt     string               `toml:"system_prompt,omitempty"`   // optional per-account system prompt addition (used by webchat)
	UseHostProfile   bool                 `toml:"use_host_profile,omitempty"`
	CustomCommand    []string             `toml:"custom_command,omitempty"`
	CustomLogin      []string             `toml:"custom_login,omitempty"`
	CustomEnv        map[string]string    `toml:"custom_env,omitempty"`
	Models           []string             `toml:"models,omitempty"`           // enabled models served by this account
	AvailableModels  []string             `toml:"available_models,omitempty"` // full discovered catalog for enable/disable toggling
	DisabledModels   []string             `toml:"disabled_models,omitempty"`  // explicitly disabled models from the catalog
	ModelMeta        map[string]ModelMeta `toml:"model_meta,omitempty"`       // upstream model id -> what its provider's model list said
	ModelLabels      map[string]string    `toml:"model_labels,omitempty"`     // upstream model id -> human display name (e.g. "fable" -> "Fable 5.2")
	CustomEfforts    map[string][]string  `toml:"custom_efforts,omitempty"`   // user-set thinking levels per model id (or "*"); replace discovered ones and survive rediscovery
	ModelEfforts     map[string][]string  `toml:"model_efforts,omitempty"`    // upstream model id (or "*" default) -> ACP thought_level options (e.g. ["low","medium","high"])
	ExposeMode       string               `toml:"expose_mode,omitempty"`      // "pool" (default), "prefix", "both"
	ModelPrefix      string               `toml:"model_prefix,omitempty"`     // e.g. "a-", "b-" (defaults to "<name>-")
	MaxConcurrency   int                  `toml:"max_concurrency"`
	HourlyLimit      int                  `toml:"hourly_limit,omitempty"`
	DailyLimit       int                  `toml:"daily_limit,omitempty"`
	WeeklyLimit      int                  `toml:"weekly_limit,omitempty"`
	ContextWindow    int                  `toml:"context_window,omitempty"` // tokens; lets sessions.auto_compact_percent summarize an API-key account's history
	ExtraUsage       bool                 `toml:"extra_usage,omitempty"`    // OpenCode Go pays past its meters with Console credit
	DailyBudgetUSD   float64              `toml:"daily_budget_usd,omitempty"`
	MonthlyBudgetUSD float64              `toml:"monthly_budget_usd,omitempty"`
	ActiveHours      string               `toml:"active_hours,omitempty"` // optional daily windows or a provider schedule (e.g. "deepseek-off-peak")
	Limits           *LimitsConfig        `toml:"limits,omitempty"`

	// Sandbox limits the files the agent process can reach (Linux only, off
	// by default). SandboxFolders are the folders sessions may work in;
	// SandboxReadFolders are extra folders the agent may only read.
	// SandboxNetwork limits the network of a bwrap sandbox: "proxy" or
	// "none"; left out, the agent stays on the host's network.
	Sandbox            SandboxMode    `toml:"sandbox,omitempty"`
	SandboxFolders     []string       `toml:"sandbox_folders,omitempty"`
	SandboxReadFolders []string       `toml:"sandbox_read_folders,omitempty"`
	SandboxNetwork     SandboxNetwork `toml:"sandbox_network,omitempty"`

	// StartCommand is run, without a shell, when a request finds this
	// account's local server not listening. StartTimeoutSeconds is how long
	// the server may take to answer after that (0 = 60, at most 600).
	StartCommand        []string `toml:"start_command,omitempty"`
	StartTimeoutSeconds int      `toml:"start_timeout_seconds,omitzero"`

	// StopCommand is run, without a shell, when a server apx started has
	// had no requests for StopAfterIdleSeconds. apx stops only a server it
	// started itself, and the idle time counts requests through any apx
	// process. Zero seconds never stops it.
	StopCommand          []string `toml:"stop_command,omitempty"`
	StopAfterIdleSeconds int      `toml:"stop_after_idle_seconds,omitzero"`

	// PermissionModeExplicit records that permission_mode came from the config
	// rather than the Normalize default, so an ACP host with no mode of its own
	// can decide which requests to forward. It is not read from or written to
	// config.toml.
	PermissionModeExplicit bool `toml:"-" json:"-"`
}

const (
	defaultStartTimeout = 60 * time.Second
	maxStartTimeout     = 10 * time.Minute
)

// StartsOnRequest reports whether apx may start this account's server.
func (a AccountConfig) StartsOnRequest() bool {
	return len(a.StartCommand) > 0 && a.CheckStartCommand() == nil
}

// StartTimeout is how long a started server may take to answer.
func (a AccountConfig) StartTimeout() time.Duration {
	d := time.Duration(a.StartTimeoutSeconds) * time.Second
	if d <= 0 {
		return defaultStartTimeout
	}
	return min(d, maxStartTimeout)
}

// StopAfterIdle is how long a server apx started may go without a request
// before apx runs the account's stop command. Zero never stops it.
func (a AccountConfig) StopAfterIdle() time.Duration {
	if a.StopAfterIdleSeconds <= 0 {
		return 0
	}
	return time.Duration(a.StopAfterIdleSeconds) * time.Second
}

// StopsWhenIdle reports whether apx may stop this account's server once it
// has been idle after apx started it.
func (a AccountConfig) StopsWhenIdle() bool {
	return len(a.StopCommand) > 0 && a.StopAfterIdle() > 0 && a.CheckStopCommand() == nil
}

// CheckStartCommand says why this account's start command must not run.
func (a AccountConfig) CheckStartCommand() error {
	return a.checkLocalCommand("start", a.StartCommand)
}

// CheckStopCommand says why this account's stop command must not run. apx
// stops only a server it started, so a stop command needs the start
// command and an idle time to go with it.
func (a AccountConfig) CheckStopCommand() error {
	if len(a.StopCommand) == 0 {
		return nil
	}
	if err := a.checkLocalCommand("stop", a.StopCommand); err != nil {
		return err
	}
	if len(a.StartCommand) == 0 {
		return fmt.Errorf("apx will not run the stop command of %s/%s: apx stops only a server it started, and this account has no start command", a.Backend, a.Name)
	}
	if a.StopAfterIdleSeconds <= 0 {
		return fmt.Errorf("apx will not run the stop command of %s/%s: stop_after_idle_seconds is missing", a.Backend, a.Name)
	}
	return nil
}

// LocalServer says whether this account points at a server on this machine
// or network: the only kind that may have start or stop commands. Its base
// URL has to name localhost or a loopback or private IP address, without a
// DNS lookup.
func (a AccountConfig) LocalServer() bool {
	if a.Kind == KindACP || a.Kind == KindCLI {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(a.BaseURL))
	if err != nil || u.Hostname() == "" {
		return false
	}
	return localHostname(u.Hostname())
}

// localHostname says whether a URL host name is one apx serves commands to
// without a DNS lookup.
func localHostname(host string) bool {
	host = strings.ToLower(host)
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate()
	}
	return false
}

// checkLocalCommand says why apx must not run one of an account's local
// server commands.
func (a AccountConfig) checkLocalCommand(what string, command []string) error {
	if len(command) == 0 {
		return nil
	}
	refuse := func(why string) error {
		return fmt.Errorf("apx will not run the %s command of %s/%s: %s", what, a.Backend, a.Name, why)
	}
	if strings.TrimSpace(command[0]) == "" {
		return refuse("it is empty")
	}
	if a.Kind == KindACP || a.Kind == KindCLI {
		return refuse("only an HTTP account for a local server can have one")
	}
	u, err := url.Parse(strings.TrimSpace(a.BaseURL))
	if err != nil || u.Hostname() == "" {
		return refuse("the account has no base URL")
	}
	if !localHostname(u.Hostname()) {
		return refuse(u.Hostname() + " is not a local server")
	}
	return nil
}

// EffectivePrefix returns the model prefix used when ExposeMode is "prefix" or "both".
func (a AccountConfig) EffectivePrefix() string {
	if strings.TrimSpace(a.ModelPrefix) != "" {
		return a.ModelPrefix
	}
	return a.Name + "-"
}

// DuplicatesDirectModel reports whether an agent account's model ID
// "<backend>/<model>" repeats a model that an enabled direct account of that
// backend already serves. OpenCode's "ollama/dolphin-llama3:8b" is one such
// duplicate when a direct "ollama" account serves "dolphin-llama3:8b".
// Only agent accounts (ACP and CLI) are checked; siblings is the full account list.
func DuplicatesDirectModel(agent AccountConfig, modelID string, siblings []AccountConfig) bool {
	return directServing(agent, modelID, siblings) != nil
}

// directServing returns the enabled direct account of the backend named in
// modelID that already serves model, or nil. Direct accounts are API-key
// accounts; ACP and CLI accounts are agents like the caller.
func directServing(agent AccountConfig, modelID string, siblings []AccountConfig) *AccountConfig {
	if agent.Kind != KindACP && agent.Kind != KindCLI {
		return nil
	}
	backend, model, ok := strings.Cut(modelID, "/")
	if !ok || backend == "" || model == "" {
		return nil
	}
	for i := range siblings {
		d := &siblings[i]
		if !d.Enabled || d.ID == agent.ID || d.Backend != backend || d.Kind == KindACP || d.Kind == KindCLI {
			continue
		}
		for _, m := range d.Models {
			if strings.TrimSpace(m) == model {
				return d
			}
		}
	}
	return nil
}

// DirectDuplicate is one enabled model on an enabled agent account that an
// enabled direct account of the same backend also serves.
type DirectDuplicate struct {
	AccountID   string // agent account that lists the duplicate
	AccountName string
	Backend     string // agent account's backend
	Model       string // agent model ID ("<backend>/<model>")
	DirectID    string // direct account that already serves the model
	DirectName  string
	// DirectBackend is the direct account's backend, which names the model's
	// "<backend>/" prefix.
	DirectBackend string
}

// FindDirectDuplicates returns the enabled models of enabled agent accounts
// (ACP and CLI) that an enabled direct account of the same backend also
// serves. Newly discovered duplicates never get enabled (see
// MergeDiscoveredModels), so these are the duplicates a config already had
// before that rule, still enabled. Accounts already switched off by the user
// are not reported again.
func FindDirectDuplicates(accounts []AccountConfig) []DirectDuplicate {
	var out []DirectDuplicate
	for i := range accounts {
		a := &accounts[i]
		if !a.Enabled {
			continue
		}
		seen := make(map[string]bool, len(a.Models))
		for _, m := range a.Models {
			if seen[m] {
				continue
			}
			seen[m] = true
			d := directServing(*a, m, accounts)
			if d == nil {
				continue
			}
			out = append(out, DirectDuplicate{
				AccountID:     a.ID,
				AccountName:   a.Name,
				Backend:       a.Backend,
				Model:         m,
				DirectID:      d.ID,
				DirectName:    d.Name,
				DirectBackend: d.Backend,
			})
		}
	}
	return out
}

// MergeDiscoveredModels updates AvailableModels with newly fetched models and enables
// any model that has not been explicitly disabled. A model new to the catalog that
// DuplicatesDirectModel flags starts switched off and is written to DisabledModels.
// Models already in the catalog keep their state, so a later refresh never
// overrides a choice the user has made.
func (a *AccountConfig) MergeDiscoveredModels(fetched []string, siblings ...AccountConfig) {
	disabled := make(map[string]bool, len(a.DisabledModels))
	for _, m := range a.DisabledModels {
		disabled[m] = true
	}
	known := make(map[string]bool, len(a.AvailableModels)+len(a.Models))
	for _, m := range a.AvailableModels {
		known[m] = true
	}
	for _, m := range a.Models {
		known[m] = true
	}
	seen := make(map[string]bool)
	var catalog []string
	addCatalog := func(list []string) {
		for _, m := range list {
			m = strings.TrimSpace(m)
			if m == "" || seen[m] {
				continue
			}
			seen[m] = true
			catalog = append(catalog, m)
		}
	}
	addCatalog(fetched)
	// WebChat accounts discover their live model picker from the browser tab;
	// replace stale entries when live models are returned instead of keeping
	// old/wrongly scraped models forever.
	if a.Kind != KindWebChat || len(catalog) == 0 {
		addCatalog(a.AvailableModels)
		addCatalog(a.Models)
	}

	var enabled, keptDisabled []string
	for _, m := range catalog {
		if disabled[m] {
			keptDisabled = append(keptDisabled, m)
			continue
		}
		if !known[m] && DuplicatesDirectModel(*a, m, siblings) {
			keptDisabled = append(keptDisabled, m)
			continue
		}
		enabled = append(enabled, m)
	}
	if a.Kind == KindWebChat && len(fetched) > 0 {
		a.DisabledModels = keptDisabled
	} else if len(keptDisabled) > 0 {
		// Preserve any existing disabled entries plus newly auto-disabled ones.
		seenDis := make(map[string]bool, len(a.DisabledModels)+len(keptDisabled))
		var mergedDis []string
		for _, m := range a.DisabledModels {
			if !seenDis[m] {
				seenDis[m] = true
				mergedDis = append(mergedDis, m)
			}
		}
		for _, m := range keptDisabled {
			if !seenDis[m] {
				seenDis[m] = true
				mergedDis = append(mergedDis, m)
			}
		}
		a.DisabledModels = mergedDis
	}
	// If real models were fetched from the provider, drop placeholder "default" unless it was returned by the provider.
	if len(fetched) > 0 {
		fetchedHasDefault := false
		for _, m := range fetched {
			if strings.TrimSpace(m) == "default" {
				fetchedHasDefault = true
				break
			}
		}
		if !fetchedHasDefault && len(catalog) > 1 {
			cleanCat := catalog[:0]
			for _, m := range catalog {
				if m != "default" {
					cleanCat = append(cleanCat, m)
				}
			}
			catalog = cleanCat
			cleanEn := enabled[:0]
			for _, m := range enabled {
				if m != "default" {
					cleanEn = append(cleanEn, m)
				}
			}
			enabled = cleanEn
		}
	}
	a.AvailableModels = catalog
	a.Models = enabled
}

// MergeModelMeta merges what a provider's model list said about its models.
// Returns true if any entry was added or changed.
func (a *AccountConfig) MergeModelMeta(meta map[string]ModelMeta) bool {
	if len(meta) == 0 {
		return false
	}
	if a.ModelMeta == nil {
		a.ModelMeta = make(map[string]ModelMeta, len(meta))
	}
	changed := false
	for id, m := range meta {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if old, ok := a.ModelMeta[id]; !ok || old != m {
			a.ModelMeta[id] = m
			changed = true
		}
	}
	return changed
}

// MergeModelLabels merges upstream display names (e.g. "fable" -> "Fable 5.2") onto the account.
// Returns true if any label was added or updated.
func (a *AccountConfig) MergeModelLabels(labels map[string]string) bool {
	if len(labels) == 0 {
		return false
	}
	if a.ModelLabels == nil {
		a.ModelLabels = make(map[string]string, len(labels))
	}
	changed := false
	for k, v := range labels {
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k == "" || v == "" || v == k {
			continue
		}
		if a.ModelLabels[k] != v {
			a.ModelLabels[k] = v
			changed = true
		}
	}
	return changed
}

// IsLabelAlias reports whether model is a short alias that shares its display
// name with a longer model ID on the same account (e.g. "fable" and
// "claude-fable-5-2" are both "Fable 5.2"). Catalogs hide such aliases so the
// model appears once; requests for the alias still route.
func (a AccountConfig) IsLabelAlias(model string) bool {
	lbl := strings.TrimSpace(a.ModelLabels[model])
	if lbl == "" {
		return false
	}
	for _, other := range a.Models {
		if other != model && len(other) > len(model) && strings.TrimSpace(a.ModelLabels[other]) == lbl {
			return true
		}
	}
	return false
}

func cleanEffortValues(vals []string) []string {
	clean := make([]string, 0, len(vals))
	seen := make(map[string]bool, len(vals))
	for _, v := range vals {
		v = strings.ToLower(strings.TrimSpace(v))
		if v == "" || v == "default" || v == "auto" || v == "none" || v == "off" || seen[v] {
			continue
		}
		seen[v] = true
		clean = append(clean, v)
	}
	return clean
}

func sameStringSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// MergeModelEfforts merges ACP-discovered thought_level/effort options onto the account.
// Key "*" represents account-wide effort options for backends that expose a shared thought_level
// configOption instead of suffixed model IDs (e.g. claude-agent-acp).
func (a *AccountConfig) MergeModelEfforts(efforts map[string][]string) bool {
	if len(efforts) == 0 {
		return false
	}
	if a.ModelEfforts == nil {
		a.ModelEfforts = make(map[string][]string, len(efforts))
	}
	changed := false
	for k, vals := range efforts {
		k = strings.TrimSpace(k)
		if k == "" || len(vals) == 0 {
			continue
		}
		clean := cleanEffortValues(vals)
		if len(clean) == 0 {
			continue
		}
		if !sameStringSlice(a.ModelEfforts[k], clean) {
			a.ModelEfforts[k] = clean
			changed = true
		}
	}
	return changed
}

// ReplaceModelEfforts replaces the account's discovered thought_level/effort options
// with a fresh snapshot from ACP discovery, removing stale entries (such as a previous "*"
// fallback or models that no longer report reasoning support).
func (a *AccountConfig) ReplaceModelEfforts(efforts map[string][]string) bool {
	next := make(map[string][]string, len(efforts))
	for k, vals := range efforts {
		k = strings.TrimSpace(k)
		if k == "" || len(vals) == 0 {
			continue
		}
		if clean := cleanEffortValues(vals); len(clean) > 0 {
			next[k] = clean
		}
	}
	if len(next) == 0 {
		if len(a.ModelEfforts) == 0 {
			return false
		}
		a.ModelEfforts = nil
		return true
	}
	if len(a.ModelEfforts) == len(next) {
		same := true
		for k, vals := range next {
			if !sameStringSlice(a.ModelEfforts[k], vals) {
				same = false
				break
			}
		}
		if same {
			return false
		}
	}
	a.ModelEfforts = next
	return true
}

// CustomEffortsFor returns the thinking levels the user set for a model, or
// for "*" when the model has none of its own.
func (a *AccountConfig) CustomEffortsFor(model string) []string {
	if v := a.CustomEfforts[model]; len(v) > 0 {
		return v
	}
	return a.CustomEfforts["*"]
}

// SetCustomEfforts sets the thinking levels for a model (or "*"). No levels
// removes the entry. It reports whether anything changed.
func (a *AccountConfig) SetCustomEfforts(model string, levels []string) bool {
	model = strings.TrimSpace(model)
	clean := cleanEffortValues(levels)
	if len(clean) == 0 {
		if _, ok := a.CustomEfforts[model]; !ok {
			return false
		}
		delete(a.CustomEfforts, model)
		if len(a.CustomEfforts) == 0 {
			a.CustomEfforts = nil
		}
		return true
	}
	if sameStringSlice(a.CustomEfforts[model], clean) {
		return false
	}
	if a.CustomEfforts == nil {
		a.CustomEfforts = make(map[string][]string)
	}
	a.CustomEfforts[model] = clean
	return true
}

// SetModelEnabled enables or disables one model ID on this account.
func (a *AccountConfig) SetModelEnabled(modelID string, enabled bool) {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return
	}
	// Ensure present in AvailableModels
	inCatalog := slices.Contains(a.AvailableModels, modelID)
	if !inCatalog {
		a.AvailableModels = append(a.AvailableModels, modelID)
	}

	disabled := make(map[string]bool, len(a.DisabledModels))
	for _, m := range a.DisabledModels {
		disabled[m] = true
	}
	if enabled {
		delete(disabled, modelID)
	} else {
		disabled[modelID] = true
	}

	var newDisabled []string
	var newEnabled []string
	seen := make(map[string]bool)
	for _, m := range a.AvailableModels {
		if seen[m] {
			continue
		}
		seen[m] = true
		if disabled[m] {
			newDisabled = append(newDisabled, m)
		} else {
			newEnabled = append(newEnabled, m)
		}
	}
	a.DisabledModels = newDisabled
	a.Models = newEnabled
}

// SetAllModelsEnabled enables or disables every model in AvailableModels.
func (a *AccountConfig) SetAllModelsEnabled(enabled bool) {
	if len(a.AvailableModels) == 0 {
		a.AvailableModels = append([]string(nil), a.Models...)
	}
	if enabled {
		a.DisabledModels = nil
		a.Models = append([]string(nil), a.AvailableModels...)
	} else {
		a.DisabledModels = append([]string(nil), a.AvailableModels...)
		a.Models = nil
	}
}

type ModelOverride struct {
	ID          string `toml:"id"`
	DisplayName string `toml:"display_name,omitempty"`
	Alias       string `toml:"alias,omitempty"`
	Hidden      bool   `toml:"hidden,omitempty"`
}

type RoutingRule struct {
	Pattern                     string   `toml:"pattern"`           // exact model id, prefix glob like "agy/*", or "*"
	Project                     string   `toml:"project,omitempty"` // optional project id or glob (matched from X-Apx-Project or API key)
	Accounts                    []string `toml:"accounts"`
	Strategy                    string   `toml:"strategy"`
	AllowCrossAccountRetryOn429 bool     `toml:"allow_cross_account_retry_on_429"`
	SubscriptionWarningAcked    bool     `toml:"subscription_warning_acked,omitempty"`
	QuotaThresholdPct           int      `toml:"quota_threshold_pct,omitempty"` // avoid accounts above this used % (e.g. 90) when alternatives exist
	DefaultEffort               string   `toml:"default_effort,omitempty"`      // default thinking effort ("off", "low", "medium", "high", "xhigh", "max")
	SystemPrompt                string   `toml:"system_prompt,omitempty"`       // optional system prompt prepended for requests matching this rule
	Cache                       bool     `toml:"cache,omitempty"`               // opt-in response caching for this route
	FallbackModels              []string `toml:"fallback_models,omitempty"`     // alternate models/providers tried after primary model fails
	FallbackOn                  []string `toml:"fallback_on,omitempty"`         // eligible error kinds: rate_limit, transient, unavailable
}

// EffectiveFallbackOn returns the error kinds eligible to trigger model fallback.
// Defaults strictly to safe, recoverable error cases (never auth/restricted/client-400).
func (r RoutingRule) EffectiveFallbackOn() []string {
	if len(r.FallbackOn) > 0 {
		return r.FallbackOn
	}
	return []string{"rate_limit", "transient", "unavailable"}
}

// DataDir resolves the AgentPassage (apx) storage directory.
func DataDir() (string, error) {
	if env := strings.TrimSpace(os.Getenv("APX_HOME")); env != "" {
		return filepath.Clean(env), nil
	}
	if env := strings.TrimSpace(os.Getenv("ACPX_HOME")); env != "" {
		return filepath.Clean(env), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "agentpassage"), nil
	case "windows":
		if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
			return filepath.Join(appData, "agentpassage"), nil
		}
		return filepath.Join(home, "AppData", "Roaming", "agentpassage"), nil
	default:
		if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
			return filepath.Join(xdg, "agentpassage"), nil
		}
		return filepath.Join(home, ".config", "agentpassage"), nil
	}
}

func GenerateLocalKey() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "apx_fallback_local_key_change_me"
	}
	return "apx_" + hex.EncodeToString(b)
}

func Default() *Config {
	return &Config{
		Server: ServerConfig{
			Bind:     DefaultBind,
			Port:     DefaultPort,
			LocalKey: GenerateLocalKey(),
		},
		UI: UIConfig{
			Theme: "auto",
		},
		ACP: ACPConfig{
			ToolActivity:      ToolActivityDrop,
			APIKeyHarness:     APIKeyHarnessPi,
			APIKeyHarnessMode: APIKeyHarnessModeManaged,
		},
		Health: HealthConfig{
			Enabled:         true,
			IntervalSeconds: 300,
		},
		Alerts: AlertsConfig{
			Enabled:           true,
			Desktop:           true,
			QuotaThresholdPct: 90,
			BalanceThreshold:  2,
			ReminderHours:     24,
		},
		Privacy: PrivacyConfig{
			Enabled:       false,
			RedactAPIKeys: true,
			RedactEmails:  true,
			RedactPhones:  true,
		},
	}
}

func EnsureDirs(dataDir string) error {
	dirs := []string{
		dataDir,
		filepath.Join(dataDir, "profiles"),
		filepath.Join(dataDir, "backends.d"),
		filepath.Join(dataDir, "logs"),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("create directory %s: %w", d, err)
		}
	}
	return nil
}

func ConfigPath(dataDir string) string {
	return filepath.Join(dataDir, "config.toml")
}

// Load reads config.toml. It does not take the cross-process lock: Save writes
// a temp file and renames it into place, so a reader sees the previous file or
// the new one. The first process to find no file creates it under the lock, and
// a second process creating at the same time reads that file instead of
// replacing it.
func Load(dataDir string) (*Config, bool, error) {
	cfg, err := readConfigFile(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return createIfAbsent(dataDir)
	}
	if err != nil {
		if recovered, ok := recoverConfigLocked(dataDir, err); ok {
			return recovered, false, nil
		}
		return nil, false, err
	}
	return cfg, false, nil
}

// Save replaces config.toml with cfg. It does not reload first. A caller that
// changed a previously loaded config must use Update, or it drops changes
// another process stored after that load.
func Save(dataDir string, cfg *Config) error {
	unlock, err := lockConfig(dataDir)
	if err != nil {
		return err
	}
	defer unlock()
	return saveUnlocked(dataDir, cfg)
}

func (c *Config) Normalize() {
	if c.Server.Bind == "" {
		c.Server.Bind = DefaultBind
	}
	if c.Server.Port <= 0 || c.Server.Port > 65535 {
		c.Server.Port = DefaultPort
	}
	for i := range c.Server.APIKeys {
		if c.Server.APIKeys[i].ID == "" {
			c.Server.APIKeys[i].ID = SanitizeSlug(c.Server.APIKeys[i].Name)
		}
		if c.Server.APIKeys[i].Role == "" {
			c.Server.APIKeys[i].Role = KeyRoleClient
		}
	}
	if c.Server.LocalKey == "" {
		c.Server.LocalKey = GenerateLocalKey()
	}
	if c.UI.Theme == "" {
		c.UI.Theme = "auto"
	}
	if c.ACP.ToolActivity != ToolActivityText && c.ACP.ToolActivity != ToolActivityDrop {
		c.ACP.ToolActivity = ToolActivityDrop
	}
	switch strings.ToLower(strings.TrimSpace(c.ACP.APIKeyHarness)) {
	case APIKeyHarnessPi, APIKeyHarnessOpenCode, APIKeyHarnessBuiltin:
		c.ACP.APIKeyHarness = strings.ToLower(strings.TrimSpace(c.ACP.APIKeyHarness))
	default:
		c.ACP.APIKeyHarness = APIKeyHarnessPi
	}
	switch strings.ToLower(strings.TrimSpace(c.ACP.APIKeyHarnessMode)) {
	case APIKeyHarnessModeManaged, APIKeyHarnessModeSystem, APIKeyHarnessModeCustom:
		c.ACP.APIKeyHarnessMode = strings.ToLower(strings.TrimSpace(c.ACP.APIKeyHarnessMode))
	default:
		c.ACP.APIKeyHarnessMode = APIKeyHarnessModeManaged
	}
	c.ACP.APIKeyHarnessAccount = strings.TrimSpace(c.ACP.APIKeyHarnessAccount)
	c.ACP.APIKeyHarnessDir = strings.TrimSpace(c.ACP.APIKeyHarnessDir)
	c.ACP.APIKeyHarnessCommand = strings.TrimSpace(c.ACP.APIKeyHarnessCommand)
	c.Sessions.AutoCompactTokens = max(c.Sessions.AutoCompactTokens, 0)
	c.Sessions.AutoCompactIdleSeconds = max(c.Sessions.AutoCompactIdleSeconds, 0)
	c.GC.IntervalHours = max(c.GC.IntervalHours, 0)
	c.GC.OrphanAgeHours = max(c.GC.OrphanAgeHours, 0)
	c.GC.KeepBackups = max(c.GC.KeepBackups, 0)
	if c.Sessions.AutoCompactPercent != 0 {
		c.Sessions.AutoCompactPercent = min(max(c.Sessions.AutoCompactPercent, 50), 95)
	}
	for i := range c.Accounts {
		a := &c.Accounts[i]
		if a.ID == "" {
			a.ID = SanitizeSlug(a.Backend + "-" + a.Name)
		}
		a.ACPHarness = strings.TrimSpace(a.ACPHarness)
		a.ActiveHours = strings.TrimSpace(a.ActiveHours)
		if a.ExposeMode != ExposePool && a.ExposeMode != ExposePrefix && a.ExposeMode != ExposeBoth {
			a.ExposeMode = ExposePool
		}
		if len(a.AvailableModels) == 0 && len(a.Models) > 0 {
			a.AvailableModels = append([]string(nil), a.Models...)
		}
		if a.PermissionMode != "" {
			a.PermissionModeExplicit = true
		}
		if a.Kind == KindACP || a.Kind == KindCLI {
			if a.MaxConcurrency <= 0 {
				if a.Kind == KindACP {
					a.MaxConcurrency = 8
				} else {
					a.MaxConcurrency = 1
				}
			}
			if a.PermissionMode == "" {
				a.PermissionMode = PermAutoApprove
			}
		} else if a.Kind == KindWebChat {
			if a.MaxConcurrency <= 0 {
				a.MaxConcurrency = 1
			}
			a.AuthStyle = AuthNone
		} else {
			if a.Kind != KindAPIKey {
				a.Kind = KindAPIKey
			}
			if a.MaxConcurrency <= 0 {
				a.MaxConcurrency = 8
			}
			if a.AuthStyle == "" {
				a.AuthStyle = AuthBearer
			}
		}
	}
	for i := range c.Routing {
		switch c.Routing[i].Strategy {
		case StrategyFailover, StrategySticky, StrategyManual, StrategyRoundRobin, StrategyLeastBusy, StrategyMostQuota, StrategyFastest:
			// valid (round-robin and least-busy are intended for API keys; subscription accounts require opt-in)
		default:
			c.Routing[i].Strategy = StrategyFailover
		}
	}
}

func ValidateName(name string) error {
	name = strings.TrimSpace(name)
	if !validNameRe.MatchString(name) {
		return fmt.Errorf("name %q must be 1-64 chars matching [a-zA-Z0-9._-]", name)
	}
	if strings.Contains(name, "..") {
		return fmt.Errorf("name %q must not contain '..'", name)
	}
	return nil
}

func SanitizeSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else if r == ' ' || r == '/' || r == ':' {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-._")
	if out == "" {
		return "default"
	}
	if len(out) > 64 {
		return out[:64]
	}
	return out
}

func ProfileDir(dataDir, backend, accountName string) (string, error) {
	if err := ValidateName(backend); err != nil {
		return "", fmt.Errorf("invalid backend name: %w", err)
	}
	if err := ValidateName(accountName); err != nil {
		return "", fmt.Errorf("invalid account name: %w", err)
	}
	base := filepath.Join(dataDir, "profiles")
	target := filepath.Join(base, backend, accountName)
	rel, err := filepath.Rel(base, target)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("unsafe profile path")
	}
	return target, nil
}

// OnProfileCreated, if non-nil, is called by EnsureProfileDir when a profile
// directory is newly created. Registered by the apx binary so new profiles
// automatically inherit shared rules, settings, and skills.
var OnProfileCreated func(dataDir, backend, profileDir string)

func EnsureProfileDir(dataDir, backend, accountName string) (string, error) {
	dir, err := ProfileDir(dataDir, backend, accountName)
	if err != nil {
		return "", err
	}
	_, statErr := os.Stat(dir)
	existed := statErr == nil
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create profile dir: %w", err)
	}
	if !existed && OnProfileCreated != nil {
		OnProfileCreated(dataDir, backend, dir)
	}
	return dir, nil
}

func DeleteProfileDir(dataDir, backend, accountName string) error {
	dir, err := ProfileDir(dataDir, backend, accountName)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

func (c *Config) FindAccount(idOrKey string) *AccountConfig {
	for i := range c.Accounts {
		a := &c.Accounts[i]
		if a.ID == idOrKey || a.Backend+"/"+a.Name == idOrKey || a.Name == idOrKey {
			return a
		}
	}
	return nil
}

func (c *Config) IsLoopbackBind() bool {
	b := strings.TrimSpace(c.Server.Bind)
	return b == "" || b == "127.0.0.1" || b == "localhost" || b == "::1"
}

func (c *Config) BaseURL() string {
	host := c.Server.Bind
	if host == "" || host == "0.0.0.0" {
		host = "127.0.0.1"
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	return fmt.Sprintf("http://%s:%d/v1", host, c.Server.Port)
}

func (c *Config) AddAPIKey(name, role string, models []string) (ClientKey, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return ClientKey{}, fmt.Errorf("key name is required")
	}
	if err := ValidateName(name); err != nil {
		return ClientKey{}, err
	}
	id := SanitizeSlug(name)
	for _, existing := range c.Server.APIKeys {
		if existing.ID == id || strings.EqualFold(existing.Name, name) {
			return ClientKey{}, fmt.Errorf("API key %q already exists", name)
		}
	}
	switch strings.ToLower(strings.TrimSpace(role)) {
	case KeyRoleAdmin:
		role = KeyRoleAdmin
	case KeyRoleDashboard:
		role = KeyRoleDashboard
	default:
		role = KeyRoleClient
	}
	var cleanModels []string
	for _, m := range models {
		if m = strings.TrimSpace(m); m != "" {
			cleanModels = append(cleanModels, m)
		}
	}
	ck := ClientKey{
		ID:        id,
		Name:      name,
		Key:       GenerateLocalKey(),
		Role:      role,
		Models:    cleanModels,
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	c.Server.APIKeys = append(c.Server.APIKeys, ck)
	return ck, nil
}

func (c *Config) FindAPIKey(idOrName string) *ClientKey {
	q := strings.TrimSpace(idOrName)
	for i := range c.Server.APIKeys {
		if c.Server.APIKeys[i].ID == q || strings.EqualFold(c.Server.APIKeys[i].Name, q) {
			return &c.Server.APIKeys[i]
		}
	}
	return nil
}

func (c *Config) DeleteAPIKey(idOrName string) bool {
	q := strings.TrimSpace(idOrName)
	for i := range c.Server.APIKeys {
		if c.Server.APIKeys[i].ID == q || strings.EqualFold(c.Server.APIKeys[i].Name, q) {
			c.Server.APIKeys = append(c.Server.APIKeys[:i], c.Server.APIKeys[i+1:]...)
			return true
		}
	}
	return false
}
