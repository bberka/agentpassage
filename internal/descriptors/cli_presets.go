package descriptors

import (
	"os/exec"
	"sort"
)

// CLIDescriptor defines how to proxy requests directly through an official CLI's
// non-interactive / streaming print mode (no ACP adapter required).
type CLIDescriptor struct {
	ID              string            `yaml:"id" json:"id"`
	Name            string            `yaml:"name" json:"name"`
	Description     string            `yaml:"description,omitempty" json:"description,omitempty"`
	Binary          string            `yaml:"binary" json:"binary"`
	BaseArgs        []string          `yaml:"base_args,omitempty" json:"base_args,omitempty"`
	ModelFlag       string            `yaml:"model_flag,omitempty" json:"model_flag,omitempty"`
	EffortFlag      string            `yaml:"effort_flag,omitempty" json:"effort_flag,omitempty"`
	ResumeFlag      string            `yaml:"resume_flag,omitempty" json:"resume_flag,omitempty"`
	ResumeSubcmd    bool              `yaml:"resume_subcmd,omitempty" json:"resume_subcmd,omitempty"` // true for `codex exec resume <sid>`
	CwdFlag         string            `yaml:"cwd_flag,omitempty" json:"cwd_flag,omitempty"`
	AutoApproveArgs []string          `yaml:"auto_approve_args,omitempty" json:"auto_approve_args,omitempty"`
	AcceptEditsArgs []string          `yaml:"accept_edits_args,omitempty" json:"accept_edits_args,omitempty"`
	PlanArgs        []string          `yaml:"plan_args,omitempty" json:"plan_args,omitempty"`
	PromptFlag      string            `yaml:"prompt_flag,omitempty" json:"prompt_flag,omitempty"` // empty = positional arg at end
	OutputFormat    string            `yaml:"output_format" json:"output_format"`                 // "stream-json", "codex-jsonl", "opencode-json", "text"
	ModelsCmd       []string          `yaml:"models_cmd,omitempty" json:"models_cmd,omitempty"`
	LoginCmd        []string          `yaml:"login_cmd,omitempty" json:"login_cmd,omitempty"`
	ProfileEnv      map[string]string `yaml:"profile_env,omitempty" json:"profile_env,omitempty"`
	DefaultModels   []string          `yaml:"default_models,omitempty" json:"default_models,omitempty"`
	// CompactCmd is the prompt that compacts a resumed session, for an agent
	// that reports its context use. Empty means apx cannot compact it.
	CompactCmd string `yaml:"compact_cmd,omitempty" json:"compact_cmd,omitempty"`
}

func BuiltInCLI() []CLIDescriptor {
	return []CLIDescriptor{
		{
			ID:              "agy",
			Name:            "Antigravity CLI (Direct)",
			Description:     "Direct `agy --print --output-format stream-json` proxy",
			Binary:          "agy",
			BaseArgs:        []string{"--print", "--output-format", "stream-json"},
			ModelFlag:       "--model",
			EffortFlag:      "--effort",
			ResumeFlag:      "--conversation",
			AutoApproveArgs: []string{"--dangerously-skip-permissions"},
			OutputFormat:    "stream-json",
			ModelsCmd:       []string{"agy", "models"},
			LoginCmd:        []string{"agy", "acp", "--login", "--app-data-dir", "antigravity-cli"},
			ProfileEnv: map[string]string{
				"HOME":            "{profile}",
				"XDG_CONFIG_HOME": "{profile}/.config",
				// Windows reads the home from USERPROFILE, so agy would otherwise keep
				// its .gemini and its sign-in in the host account.
				"USERPROFILE":                 "{profile}",
				"AGY_ACP_FORCE_FILE_STORAGE":  "1",
				"AGY_CLI_DISABLE_AUTO_UPDATE": "true",
				"DBUS_SESSION_BUS_ADDRESS":    "disabled:",
				"SSH_CONNECTION":              "127.0.0.1 0 127.0.0.1 0",
			},
			DefaultModels: []string{"default"},
		},
		{
			ID:              "claude",
			Name:            "Claude Code CLI (Direct)",
			Description:     "Direct `claude --print --output-format stream-json` proxy (no adapter needed)",
			Binary:          "claude",
			BaseArgs:        []string{"--print", "--output-format", "stream-json", "--verbose", "--include-partial-messages"},
			ModelFlag:       "--model",
			EffortFlag:      "--effort",
			ResumeFlag:      "--resume",
			AutoApproveArgs: []string{"--dangerously-skip-permissions"},
			AcceptEditsArgs: []string{"--permission-mode", "acceptEdits"},
			PlanArgs:        []string{"--permission-mode", "plan"},
			OutputFormat:    "stream-json",
			LoginCmd:        []string{"claude"},
			ProfileEnv: map[string]string{
				"CLAUDE_CONFIG_DIR": "{profile}",
			},
			DefaultModels: []string{"default", "sonnet", "opus", "haiku"},
			CompactCmd:    "/compact",
		},
		{
			ID:              "codex",
			Name:            "Codex CLI (Direct)",
			Description:     "Direct `codex exec --json` proxy (no codex-acp adapter needed)",
			Binary:          "codex",
			BaseArgs:        []string{"exec", "--json", "--skip-git-repo-check"},
			ModelFlag:       "--model",
			ResumeSubcmd:    true,
			CwdFlag:         "--cd",
			AutoApproveArgs: []string{"--full-auto"},
			PlanArgs:        []string{"--sandbox", "read-only"},
			OutputFormat:    "codex-jsonl",
			LoginCmd:        []string{"codex", "login"},
			ProfileEnv: map[string]string{
				"CODEX_HOME": "{profile}",
			},
			DefaultModels: []string{"default"},
		},
		{
			ID:              "opencode",
			Name:            "OpenCode CLI (Direct)",
			Description:     "Direct `opencode run --format json` proxy",
			Binary:          "opencode",
			BaseArgs:        []string{"run", "--format", "json"},
			ModelFlag:       "--model",
			ResumeFlag:      "--session",
			AutoApproveArgs: []string{"--auto"},
			OutputFormat:    "opencode-json",
			ModelsCmd:       []string{"opencode", "models"},
			LoginCmd:        []string{"opencode", "auth", "login"},
			ProfileEnv: map[string]string{
				"XDG_CONFIG_HOME": "{profile}/.config",
				"XDG_DATA_HOME":   "{profile}/.local/share",
			},
			DefaultModels: []string{"default"},
		},
		{
			ID:              "gemini",
			Name:            "Gemini CLI (Direct)",
			Description:     "Direct `gemini -p` proxy. Needs an API key or Gemini Code Assist Enterprise",
			Binary:          "gemini",
			BaseArgs:        []string{"--output-format", "stream-json"},
			ModelFlag:       "--model",
			PromptFlag:      "-p",
			AcceptEditsArgs: []string{"--approval-mode", "auto_edit"},
			PlanArgs:        []string{"--approval-mode", "plan"},
			OutputFormat:    "stream-json",
			LoginCmd:        []string{"gemini"},
			ProfileEnv: map[string]string{
				"GEMINI_CLI_HOME": "{profile}",
				"XDG_CONFIG_HOME": "{profile}/.config",
			},
			DefaultModels: []string{"default"},
		},
		{
			ID:              "grok",
			Name:            "Grok CLI (Direct)",
			Description:     "Direct `grok -p` proxy",
			Binary:          "grok",
			ModelFlag:       "--model",
			EffortFlag:      "--reasoning-effort",
			PromptFlag:      "-p",
			AutoApproveArgs: []string{"--always-approve"},
			OutputFormat:    "text",
			ModelsCmd:       []string{"grok", "models"},
			LoginCmd:        []string{"grok", "login"},
			ProfileEnv: map[string]string{
				"HOME":            "{profile}",
				"XDG_CONFIG_HOME": "{profile}/.config",
			},
			DefaultModels: []string{"default"},
		},
		{
			ID:           "cursor",
			Name:         "Cursor Agent CLI (Direct)",
			Description:  "Direct `cursor-agent --print --output-format stream-json` proxy",
			Binary:       "cursor-agent",
			BaseArgs:     []string{"--print", "--output-format", "stream-json"},
			ModelFlag:    "--model",
			OutputFormat: "stream-json",
			LoginCmd:     []string{"cursor-agent", "login"},
			ProfileEnv: map[string]string{
				"HOME": "{profile}",
			},
			DefaultModels: []string{"default"},
		},
		{
			ID:            "custom-cli",
			Name:          "Custom CLI Command",
			Description:   "Any CLI command with {prompt}, {model}, {session} placeholders",
			OutputFormat:  "text",
			DefaultModels: []string{"default"},
		},
	}
}

func (r *Registry) GetCLI(id string) (CLIDescriptor, bool) {
	for _, d := range BuiltInCLI() {
		if d.ID == id {
			return d, true
		}
	}
	return CLIDescriptor{}, false
}

func (r *Registry) ListCLI() []CLIDescriptor {
	list := BuiltInCLI()
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].ID == "custom-cli" {
			return false
		}
		if list[j].ID == "custom-cli" {
			return true
		}
		return i < j
	})
	return list
}

func (d CLIDescriptor) FoundOnPath() (string, bool) {
	if d.Binary == "" {
		return "", false
	}
	p, err := exec.LookPath(d.Binary)
	return p, err == nil
}

func (d CLIDescriptor) ExpandEnv(profileDir, accountName string, customEnv map[string]string) []string {
	return expandEnv(profileDir, accountName, d.ProfileEnv, customEnv)
}
