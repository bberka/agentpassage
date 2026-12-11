package connect

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/router"
)

// applyContext holds precomputed connection details passed to each target adapter.
type applyContext struct {
	target          Target
	path            string
	cfg             *config.Config
	apply           bool
	baseURL         string
	anthURL         string
	key             string
	apxBin          string
	effectiveModels []string
	labels          map[string]string
	entriesByID     map[string]router.ModelEntry
	enabledCount    int
	loopNote        string
}

// targetAdapter encapsulates per-target connection, disconnection, and status detection logic.
type targetAdapter struct {
	// skipSelfLoopGuard disables excluding models whose Backend matches target.ID.
	// Editors/IDEs and tools that cannot act as apx backends set this to true.
	skipSelfLoopGuard bool

	// apply populates res.Snippet, res.Message, and (when ctx.apply && ctx.path != "")
	// writes the target config file.
	apply func(ctx applyContext, res *Result) error

	// disconnect removes apx's registration from path. Nil for manual-only targets.
	disconnect func(path string) (removed bool, backup string, err error)

	// isConnected reports whether raw file contents indicate apx is registered.
	// Nil for manual-only targets.
	isConnected func(raw []byte) bool
}

var targetAdapters = map[string]targetAdapter{}

func registerAdapter(id string, a targetAdapter) {
	if _, exists := targetAdapters[id]; exists {
		panic(fmt.Sprintf("connect: duplicate target adapter %q", id))
	}
	targetAdapters[id] = a
}

func registerAdapters(ids []string, a targetAdapter) {
	for _, id := range ids {
		registerAdapter(id, a)
	}
}

type Target struct {
	ID          string
	Name        string
	Description string
	ConfigPath  string
	AutoApply   bool // true if apx can safely write/merge its config file directly
	Detected    bool
	Connected   bool // true if apx is currently registered in ConfigPath
}

type Result struct {
	Target  Target
	Applied bool
	Removed bool
	Path    string
	Backup  string
	Snippet string
	Message string
}

func homeDir() string {
	h, _ := os.UserHomeDir()
	return h
}

func apxBinaryPath() string {
	if p, err := exec.LookPath("apx"); err == nil {
		return p
	}
	if exe, err := os.Executable(); err == nil {
		return exe
	}
	return "apx"
}

func vscodeUserDir(appName string) string {
	home := homeDir()
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", appName, "User")
	case "windows":
		if appData := os.Getenv("APPDATA"); appData != "" {
			return filepath.Join(appData, appName, "User")
		}
		return filepath.Join(home, "AppData", "Roaming", appName, "User")
	default:
		return filepath.Join(home, ".config", appName, "User")
	}
}

func zedSettingsPath() string {
	home := homeDir()
	if runtime.GOOS == "windows" {
		if appData := os.Getenv("APPDATA"); appData != "" {
			return filepath.Join(appData, "Zed", "settings.json")
		}
		return filepath.Join(home, "AppData", "Roaming", "Zed", "settings.json")
	}
	return filepath.Join(home, ".config", "zed", "settings.json")
}

func deltaDataDir() string {
	home := homeDir()
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "Delta")
	case "windows":
		if localAppData := os.Getenv("LOCALAPPDATA"); localAppData != "" {
			return filepath.Join(localAppData, "Delta")
		}
		return filepath.Join(home, "AppData", "Local", "Delta")
	default:
		if xdgData := os.Getenv("XDG_DATA_HOME"); xdgData != "" {
			return filepath.Join(xdgData, "delta")
		}
		return filepath.Join(home, ".local", "share", "delta")
	}
}

func gooseCustomProviderPath() string {
	home := homeDir()
	if runtime.GOOS == "windows" {
		if appData := os.Getenv("APPDATA"); appData != "" {
			return filepath.Join(appData, "Block", "goose", "config", "custom_providers", "apx.json")
		}
		return filepath.Join(home, "AppData", "Roaming", "Block", "goose", "config", "custom_providers", "apx.json")
	}
	return filepath.Join(home, ".config", "goose", "custom_providers", "apx.json")
}

func detectJetBrains(home string) bool {
	if _, err := os.Stat(filepath.Join(home, ".jetbrains")); err == nil {
		return true
	}
	switch runtime.GOOS {
	case "darwin":
		if _, err := os.Stat(filepath.Join(home, "Library", "Application Support", "JetBrains")); err == nil {
			return true
		}
	case "windows":
		if appData := os.Getenv("APPDATA"); appData != "" {
			if _, err := os.Stat(filepath.Join(appData, "JetBrains")); err == nil {
				return true
			}
		}
	default:
		if _, err := os.Stat(filepath.Join(home, ".config", "JetBrains")); err == nil {
			return true
		}
	}
	for _, bin := range []string{"idea", "rider", "pycharm", "webstorm", "goland", "rustrover", "clion", "phpstorm"} {
		if _, err := exec.LookPath(bin); err == nil {
			return true
		}
	}
	return false
}

// ListTargets returns all supported IDEs, editors, and coding CLIs that apx can connect/disconnect.
func ListTargets() []Target {
	home := homeDir()
	exists := func(p string) bool {
		if p == "" {
			return false
		}
		_, err := os.Stat(p)
		return err == nil
	}
	hasBin := func(name string) bool {
		_, err := exec.LookPath(name)
		return err == nil
	}

	codeDir := vscodeUserDir("Code")
	insidersDir := vscodeUserDir("Code - Insiders")
	codiumDir := vscodeUserDir("VSCodium")
	zedPath := zedSettingsPath()

	targets := []Target{
		{
			ID:          "t3code",
			Name:        "T3 Code",
			Description: "Native ACP agent (`apx acp`) in ~/.t3/userdata/settings.json",
			ConfigPath:  filepath.Join(home, ".t3", "userdata", "settings.json"),
			AutoApply:   true,
			Detected:    exists(filepath.Join(home, ".t3")),
		},
		{
			ID:          "bb",
			Name:        "GetBB (bb)",
			Description: "Native ACP custom agent (`apx acp`) + customModels in ~/.bb/config.json",
			ConfigPath:  filepath.Join(home, ".bb", "config.json"),
			AutoApply:   true,
			Detected:    hasBin("bb") || exists(filepath.Join(home, ".bb")),
		},
		{
			ID:          "paseo",
			Name:        "Paseo",
			Description: "Native ACP provider (`apx acp`) in ~/.paseo/config.json",
			ConfigPath:  filepath.Join(home, ".paseo", "config.json"),
			AutoApply:   true,
			Detected:    hasBin("paseo") || exists(filepath.Join(home, ".paseo")),
		},
		{
			ID:          "zed",
			Name:        "Zed",
			Description: "Native ACP custom agent_server (`apx acp`) in Zed settings.json",
			ConfigPath:  zedPath,
			AutoApply:   true,
			Detected:    hasBin("zed") || hasBin("zeditor") || exists(filepath.Dir(zedPath)),
		},
		{
			ID:          "delta",
			Name:        "Delta (Zed Agent IDE)",
			Description: "Native ACP custom agent (`apx acp`) or OpenAI-compatible provider for Zed Delta",
			ConfigPath:  "",
			AutoApply:   false,
			Detected:    hasBin("delta") || exists(deltaDataDir()),
		},
		{
			ID:          "vscode",
			Name:        "VS Code",
			Description: "Copilot BYOK OpenAI-compatible gateway in chatLanguageModels.json",
			ConfigPath:  filepath.Join(codeDir, "chatLanguageModels.json"),
			AutoApply:   true,
			Detected:    hasBin("code") || exists(codeDir),
		},
		{
			ID:          "vscode-insiders",
			Name:        "VS Code Insiders",
			Description: "Copilot BYOK OpenAI-compatible gateway in Code Insiders chatLanguageModels.json",
			ConfigPath:  filepath.Join(insidersDir, "chatLanguageModels.json"),
			AutoApply:   true,
			Detected:    hasBin("code-insiders") || exists(insidersDir),
		},
		{
			ID:          "vscodium",
			Name:        "VSCodium",
			Description: "OpenAI-compatible gateway in VSCodium chatLanguageModels.json",
			ConfigPath:  filepath.Join(codiumDir, "chatLanguageModels.json"),
			AutoApply:   true,
			Detected:    hasBin("codium") || exists(codiumDir),
		},
		{
			ID:          "jetbrains",
			Name:        "JetBrains IDEs",
			Description: "Native ACP agent (`apx acp`) in ~/.jetbrains/acp.json (IntelliJ, Rider, PyCharm, GoLand...)",
			ConfigPath:  filepath.Join(home, ".jetbrains", "acp.json"),
			AutoApply:   true,
			Detected:    detectJetBrains(home),
		},
		{
			ID:          "continue",
			Name:        "Continue.dev",
			Description: "OpenAI-compatible models in ~/.continue/config.yaml (VS Code & JetBrains)",
			ConfigPath:  filepath.Join(home, ".continue", "config.yaml"),
			AutoApply:   true,
			Detected:    exists(filepath.Join(home, ".continue")),
		},
		{
			ID:          "neovim",
			Name:        "Neovim",
			Description: "ACP + OpenAI Lua helper module at ~/.config/nvim/apx.lua (codecompanion/avante)",
			ConfigPath:  filepath.Join(home, ".config", "nvim", "apx.lua"),
			AutoApply:   true,
			Detected:    hasBin("nvim") || exists(filepath.Join(home, ".config", "nvim")),
		},
		{
			ID:          "opencode",
			Name:        "OpenCode",
			Description: "OpenAI-compatible `apx` provider in ~/.config/opencode/opencode.json",
			ConfigPath:  filepath.Join(home, ".config", "opencode", "opencode.json"),
			AutoApply:   true,
			Detected:    hasBin("opencode") || exists(filepath.Join(home, ".config", "opencode")),
		},
		{
			ID:          "codex",
			Name:        "Codex CLI",
			Description: "`[model_providers.apx]` block in ~/.codex/config.toml",
			ConfigPath:  filepath.Join(home, ".codex", "config.toml"),
			AutoApply:   true,
			Detected:    hasBin("codex") || exists(filepath.Join(home, ".codex")),
		},
		{
			ID:          "claude",
			Name:        "Claude Code",
			Description: "ANTHROPIC_BASE_URL & ANTHROPIC_AUTH_TOKEN in ~/.claude/settings.json",
			ConfigPath:  filepath.Join(home, ".claude", "settings.json"),
			AutoApply:   true,
			Detected:    hasBin("claude") || exists(filepath.Join(home, ".claude")),
		},
		{
			ID:          "pi",
			Name:        "Pi Coding Agent",
			Description: "`apx` provider in ~/.pi/agent/models.json",
			ConfigPath:  filepath.Join(home, ".pi", "agent", "models.json"),
			AutoApply:   true,
			Detected:    hasBin("pi") || exists(filepath.Join(home, ".pi")),
		},
		{
			ID:          "grok",
			Name:        "Grok CLI",
			Description: "baseURL & apiKey in ~/.grok/user-settings.json",
			ConfigPath:  filepath.Join(home, ".grok", "user-settings.json"),
			AutoApply:   true,
			Detected:    hasBin("grok") || exists(filepath.Join(home, ".grok")),
		},
		{
			ID:          "aider",
			Name:        "Aider",
			Description: "OpenAI base URL & API key block in ~/.aider.conf.yml",
			ConfigPath:  filepath.Join(home, ".aider.conf.yml"),
			AutoApply:   true,
			Detected:    hasBin("aider") || exists(filepath.Join(home, ".aider.conf.yml")),
		},
		{
			ID:          "goose",
			Name:        "Goose",
			Description: "Custom OpenAI-compatible provider in ~/.config/goose/custom_providers/apx.json",
			ConfigPath:  gooseCustomProviderPath(),
			AutoApply:   true,
			Detected:    hasBin("goose") || exists(filepath.Dir(filepath.Dir(gooseCustomProviderPath()))),
		},
		{
			ID:          "crush",
			Name:        "Charm Crush",
			Description: "OpenAI-compatible `apx` provider in ~/.config/crush/crush.json",
			ConfigPath:  filepath.Join(home, ".config", "crush", "crush.json"),
			AutoApply:   true,
			Detected:    hasBin("crush") || exists(filepath.Join(home, ".config", "crush")),
		},
		{
			ID:          "droid",
			Name:        "Factory Droid",
			Description: "Custom models in ~/.factory/settings.json",
			ConfigPath:  filepath.Join(home, ".factory", "settings.json"),
			AutoApply:   true,
			Detected:    hasBin("droid") || exists(filepath.Join(home, ".factory")),
		},
		{
			ID:          "kiro",
			Name:        "Kiro",
			Description: "Custom ACP agent in ~/.kiro/agents/apx.json",
			ConfigPath:  filepath.Join(home, ".kiro", "agents", "apx.json"),
			AutoApply:   true,
			Detected:    hasBin("kiro") || hasBin("kiro-cli") || exists(filepath.Join(home, ".kiro")),
		},
		{
			ID:          "openclaw",
			Name:        "OpenClaw",
			Description: "OpenAI-compatible `apx` provider in ~/.openclaw/openclaw.json",
			ConfigPath:  filepath.Join(home, ".openclaw", "openclaw.json"),
			AutoApply:   true,
			Detected:    hasBin("openclaw") || exists(filepath.Join(home, ".openclaw")),
		},
		{
			ID:          "vibe",
			Name:        "Mistral Vibe",
			Description: "OpenAI-compatible `apx` provider & models in ~/.vibe/config.toml",
			ConfigPath:  filepath.Join(home, ".vibe", "config.toml"),
			AutoApply:   true,
			Detected:    hasBin("vibe") || exists(filepath.Join(home, ".vibe")),
		},
		{
			ID:          "qwen",
			Name:        "Qwen Code",
			Description: "OpenAI-compatible `apx` models in ~/.qwen/settings.json",
			ConfigPath:  filepath.Join(home, ".qwen", "settings.json"),
			AutoApply:   true,
			Detected:    hasBin("qwen") || exists(filepath.Join(home, ".qwen")),
		},
		{
			ID:          "kimi",
			Name:        "Kimi CLI",
			Description: "`[providers.apx]` block in ~/.kimi/config.toml",
			ConfigPath:  filepath.Join(home, ".kimi", "config.toml"),
			AutoApply:   true,
			Detected:    hasBin("kimi") || exists(filepath.Join(home, ".kimi")),
		},
		{
			ID:          "openhands",
			Name:        "OpenHands",
			Description: "OpenAI-compatible gateway in ~/.openhands/settings.json",
			ConfigPath:  filepath.Join(home, ".openhands", "settings.json"),
			AutoApply:   true,
			Detected:    hasBin("openhands") || exists(filepath.Join(home, ".openhands")),
		},
		{
			ID:          "vibekanban",
			Name:        "Vibe Kanban",
			Description: "Custom ACP agent (`apx acp`) JSON snippet for Settings -> Agents",
			ConfigPath:  "",
			AutoApply:   false,
			Detected:    hasBin("vibe-kanban") || exists(filepath.Join(home, ".config", "vibe-kanban")),
		},
		{
			ID:          "warp",
			Name:        "Warp",
			Description: "Custom ACP agent (`apx acp`) & OpenAI-compatible gateway for Warp",
			ConfigPath:  "",
			AutoApply:   false,
			Detected:    hasBin("warp") || hasBin("warp-terminal") || exists(filepath.Join(home, ".config", "warp-terminal")),
		},
		{
			ID:          "conductor",
			Name:        "Conductor / Emdash / Superset",
			Description: "Native ACP (`apx acp`) & OpenAI-compatible setup for multi-agent orchestrators",
			ConfigPath:  "",
			AutoApply:   false,
			Detected:    hasBin("conductor") || hasBin("emdash") || hasBin("superset"),
		},
		{
			ID:          "copilot",
			Name:        "GitHub Copilot CLI",
			Description: "OpenAI-compatible endpoint & ACP setup for GitHub Copilot CLI",
			ConfigPath:  "",
			AutoApply:   false,
			Detected:    hasBin("copilot") || exists(filepath.Join(home, ".copilot")),
		},
		{
			ID:          "gemini",
			Name:        "Gemini CLI",
			Description: "OpenAI/Anthropic gateway exports & ACP setup for Gemini CLI",
			ConfigPath:  "",
			AutoApply:   false,
			Detected:    hasBin("gemini") || exists(filepath.Join(home, ".gemini")),
		},
		{
			ID:          "amp",
			Name:        "Amp",
			Description: "ACP & OpenAI-compatible gateway settings for Sourcegraph Amp",
			ConfigPath:  "",
			AutoApply:   false,
			Detected:    hasBin("amp") || exists(filepath.Join(home, ".config", "amp")),
		},
		{
			ID:          "cursor",
			Name:        "Cursor",
			Description: "OpenAI Base URL override + API key for Cursor Settings",
			ConfigPath:  "",
			AutoApply:   false,
			Detected:    hasBin("cursor") || hasBin("cursor-agent") || exists(vscodeUserDir("Cursor")),
		},
		{
			ID:          "windsurf",
			Name:        "Windsurf",
			Description: "OpenAI-compatible endpoint + API key for Windsurf Settings",
			ConfigPath:  "",
			AutoApply:   false,
			Detected:    hasBin("windsurf") || exists(vscodeUserDir("Windsurf")),
		},
		{
			ID:          "cline",
			Name:        "Cline / Roo / Kilo",
			Description: "OpenAI-compatible provider settings for Cline, Roo Code & Kilo Code",
			ConfigPath:  "",
			AutoApply:   false,
			Detected:    hasBin("cline"),
		},
		{
			ID:          "emacs",
			Name:        "Emacs (agent-shell)",
			Description: "Custom ACP agent (`apx acp`) for agent-shell",
			ConfigPath:  "",
			AutoApply:   false,
			Detected:    hasBin("emacs"),
		},
		{
			ID:          "obsidian",
			Name:        "Obsidian (Agent Client)",
			Description: "Custom ACP agent (`apx acp`) for the Agent Client plugin",
			ConfigPath:  "",
			AutoApply:   false,
			Detected:    hasBin("obsidian") || exists(filepath.Join(home, ".config", "obsidian")),
		},
		{
			ID:          "agy",
			Name:        "Shell / Env",
			Description: "Shell exports (OPENAI_BASE_URL / ANTHROPIC_BASE_URL) & `apx acp`",
			ConfigPath:  "",
			AutoApply:   false,
			Detected:    true,
		},
	}

	for i := range targets {
		if targets[i].AutoApply && targets[i].ConfigPath != "" {
			targets[i].Connected = IsConnectedAtPath(targets[i].ID, targets[i].ConfigPath)
		}
	}
	return targets
}

// targetAliases allows convenient shorthand names (e.g. "code" -> "vscode", "rider" -> "jetbrains", "nvim" -> "neovim").
var targetAliases = map[string]string{
	"code":          "vscode",
	"code-insiders": "vscode-insiders",
	"insiders":      "vscode-insiders",
	"codium":        "vscodium",
	"jb":            "jetbrains",
	"intellij":      "jetbrains",
	"idea":          "jetbrains",
	"rider":         "jetbrains",
	"pycharm":       "jetbrains",
	"webstorm":      "jetbrains",
	"goland":        "jetbrains",
	"rustrover":     "jetbrains",
	"clion":         "jetbrains",
	"nvim":          "neovim",
	"roo":           "cline",
	"roocode":       "cline",
	"kilo":          "cline",
	"t3":            "t3code",
	"getbb":         "bb",
	"get-bb":        "bb",
	"getpaseo":      "paseo",
	"factory":       "droid",
	"factory-droid": "droid",
	"kiro-cli":      "kiro",
	"clawdbot":      "openclaw",
	"moltbot":       "openclaw",
	"mistral-vibe":  "vibe",
	"qwen-code":     "qwen",
	"kimi-cli":      "kimi",
	"kimi-code":     "kimi",
	"allhands":      "openhands",
	"vibe-kanban":   "vibekanban",
	"warp-terminal": "warp",
	"emdash":        "conductor",
	"superset":      "conductor",
	"copilot-cli":   "copilot",
	"gemini-cli":    "gemini",
	"ampcode":       "amp",
	"zed-delta":     "delta",
	"shell":         "agy",
	"agent-shell":   "emacs",
	"agent-client":  "obsidian",
}

func FindTarget(id string) (Target, bool) {
	id = strings.ToLower(strings.TrimSpace(id))
	if alias, ok := targetAliases[id]; ok {
		id = alias
	}
	for _, t := range ListTargets() {
		if t.ID == id {
			return t, true
		}
	}
	return Target{}, false
}

// IsConnectedAtPath reports whether apx is currently registered in the given target config file.
func IsConnectedAtPath(targetID, path string) bool {
	raw, err := os.ReadFile(path)
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return false
	}
	adapter, ok := targetAdapters[targetID]
	if !ok || adapter.isConnected == nil {
		return false
	}
	return adapter.isConnected(raw)
}

// Apply registers apx into the target client's config file (if apply==true and supported)
// and always returns a clean, concise human-readable snippet.
func Apply(targetID string, cfg *config.Config, models []router.ModelEntry, apply bool) (*Result, error) {
	t, ok := FindTarget(targetID)
	if !ok {
		return nil, fmt.Errorf("unknown client %q", targetID)
	}
	return ApplyAtPath(t, t.ConfigPath, cfg, models, apply)
}

// ApplyAtPath is like Apply with an explicit config path.
func ApplyAtPath(t Target, path string, cfg *config.Config, models []router.ModelEntry, apply bool) (*Result, error) {
	adapter, ok := targetAdapters[t.ID]
	if !ok {
		adapter = targetAdapters["agy"]
	}

	baseURL := cfg.BaseURL()
	anthURL := strings.TrimSuffix(baseURL, "/v1")
	key := cfg.Server.LocalKey
	apxBin := apxBinaryPath()

	modelIDs := make([]string, 0, len(models))
	labels := make(map[string]string, len(models))
	entriesByID := make(map[string]router.ModelEntry, len(models))
	excludedSelf := 0
	for _, m := range models {
		if m.IsImage() || m.IsEmbedding() {
			continue
		}
		// Loop prevention: never register a client's own backend models back into that same client.
		if !adapter.skipSelfLoopGuard && m.Backend != "" && m.Backend == t.ID {
			excludedSelf++
			continue
		}
		modelIDs = append(modelIDs, m.ID)
		labels[m.ID] = router.Label(m)
		entriesByID[m.ID] = m
	}
	enabledCount := len(modelIDs)
	effectiveModels := modelIDs
	if len(effectiveModels) == 0 {
		effectiveModels = []string{"default"}
		labels["default"] = "default"
	}
	loopNote := ""
	if excludedSelf > 0 {
		loopNote = fmt.Sprintf(" (loop guard: excluded %d self '%s' model(s))", excludedSelf, t.ID)
	}

	ctx := applyContext{
		target:          t,
		path:            path,
		cfg:             cfg,
		apply:           apply,
		baseURL:         baseURL,
		anthURL:         anthURL,
		key:             key,
		apxBin:          apxBin,
		effectiveModels: effectiveModels,
		labels:          labels,
		entriesByID:     entriesByID,
		enabledCount:    enabledCount,
		loopNote:        loopNote,
	}

	res := &Result{Target: t, Path: path}
	if err := adapter.apply(ctx, res); err != nil {
		return nil, err
	}
	return res, nil
}

// Disconnect cleanly removes apx's registration from a target client without touching other settings.
func Disconnect(targetID string) (*Result, error) {
	t, ok := FindTarget(targetID)
	if !ok {
		return nil, fmt.Errorf("unknown client %q", targetID)
	}
	return DisconnectAtPath(t, t.ConfigPath)
}

// DisconnectAll cleanly removes apx from every auto-configured IDE & CLI where it is currently registered.
func DisconnectAll() ([]Result, []error) {
	var results []Result
	var errs []error
	for _, t := range ListTargets() {
		if !t.AutoApply || t.ConfigPath == "" || !t.Connected {
			continue
		}
		res, err := DisconnectAtPath(t, t.ConfigPath)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", t.ID, err))
			continue
		}
		if res != nil {
			results = append(results, *res)
		}
	}
	return results, errs
}

// DisconnectAtPath removes apx's registration from the specified config path.
func DisconnectAtPath(t Target, path string) (*Result, error) {
	res := &Result{Target: t, Path: path}
	if !t.AutoApply || path == "" {
		res.Message = fmt.Sprintf("%s is configured manually in its GUI — remove the apx Base URL there.", t.Name)
		return res, nil
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		res.Message = fmt.Sprintf("%s is not connected (%s not found)", t.Name, path)
		return res, nil
	}

	if adapter, ok := targetAdapters[t.ID]; ok && adapter.disconnect != nil {
		removed, bak, err := adapter.disconnect(path)
		if err != nil {
			return nil, err
		}
		res.Removed = removed
		res.Backup = bak
	}

	if res.Removed {
		res.Message = fmt.Sprintf("Disconnected apx from %s (%s)", t.Name, path)
	} else {
		res.Message = fmt.Sprintf("No apx entry found in %s (%s)", t.Name, path)
	}
	return res, nil
}
