package backend

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/sandbox"
)

// MaxReplayPromptBytes caps the single-prompt history replay rendered when a
// fresh upstream agent session takes over a conversation (after failover,
// restart, or session expiry). Upstream ACP/CLI agents (e.g. AGY, Codex,
// Claude) truncate oversized single prompts from the tail (`<truncated N bytes>`),
// which would otherwise cut off the user's newest message at the end.
const (
	MaxReplayPromptBytes = 32 * 1024
	maxReplaySystemBytes = 8 * 1024
	maxContinuationBytes = 12 * 1024
)

func formatMessageBlock(m Message) string {
	switch m.Role {
	case "system":
		return "[System]\n" + m.Content + "\n\n"
	case "assistant":
		return "[Assistant]\n" + m.Content + "\n\n"
	default:
		return "[User]\n" + m.Content + "\n\n"
	}
}

// utf8Tail returns up to maxBytes from the end of s without splitting a UTF-8 rune.
func utf8Tail(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

// utf8Head returns up to maxBytes from the start of s without splitting a UTF-8 rune.
func utf8Head(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

// FormatPrompt renders a conversation as one text prompt for an agent.
func FormatPrompt(messages []Message, reusedSession bool) string {
	if len(messages) == 0 {
		return ""
	}
	if reusedSession {
		// The session already has the earlier turns; send the latest user message.
		for _, message := range slices.Backward(messages) {
			if message.Role == "user" {
				return message.Content
			}
		}
		return messages[len(messages)-1].Content
	}
	if len(messages) == 1 {
		return messages[0].Content
	}

	// Fast path: full history fits comfortably within the single-prompt budget.
	total := 0
	blocks := make([]string, len(messages))
	for i, m := range messages {
		blocks[i] = formatMessageBlock(m)
		total += len(blocks[i])
	}
	if total <= MaxReplayPromptBytes {
		var sb strings.Builder
		sb.Grow(total)
		for _, blk := range blocks {
			sb.WriteString(blk)
		}
		return strings.TrimSpace(sb.String())
	}

	// History exceeds MaxReplayPromptBytes: always preserve system instructions
	// (capped) and the newest message in full, then fill remaining budget from
	// newest to oldest so upstream tail-truncation never drops the latest turn.
	var sysBuf strings.Builder
	var conv []Message
	for _, m := range messages {
		if m.Role == "system" {
			sysBuf.WriteString(formatMessageBlock(m))
		} else {
			conv = append(conv, m)
		}
	}
	sysSection := sysBuf.String()
	if len(sysSection) > maxReplaySystemBytes {
		sysSection = utf8Head(sysSection, maxReplaySystemBytes) + "\n...[system context truncated]\n\n"
	}
	if len(conv) == 0 {
		return strings.TrimSpace(sysSection)
	}

	lastBlock := formatMessageBlock(conv[len(conv)-1])
	earlier := conv[:len(conv)-1]

	const bannerReserve = 128
	budget := MaxReplayPromptBytes - len(sysSection) - len(lastBlock) - bannerReserve
	var keptRev []string
	omitted := 0
	for i := len(earlier) - 1; i >= 0; i-- {
		blk := formatMessageBlock(earlier[i])
		if len(blk) <= budget {
			keptRev = append(keptRev, blk)
			budget -= len(blk)
			continue
		}
		// If even the immediately preceding message is larger than the remaining
		// budget, keep its tail so the agent still sees what the user is replying to.
		if len(keptRev) == 0 && budget > 256 {
			m := earlier[i]
			header := "[User]\n"
			if m.Role == "assistant" {
				header = "[Assistant]\n"
			}
			const ellipsis = "...[earlier part omitted]...\n"
			tailBudget := budget - len(header) - len(ellipsis) - 2
			if tailBudget > 128 {
				keptRev = append(keptRev, header+ellipsis+utf8Tail(m.Content, tailBudget)+"\n\n")
				omitted = i
				break
			}
		}
		omitted = i + 1
		break
	}
	slices.Reverse(keptRev)

	var sb strings.Builder
	sb.WriteString(sysSection)
	if omitted > 0 {
		fmt.Fprintf(&sb, "[Earlier conversation truncated: %d older message(s) omitted to fit prompt limit]\n\n", omitted)
	}
	for _, blk := range keptRev {
		sb.WriteString(blk)
	}
	sb.WriteString(lastBlock)
	return strings.TrimSpace(sb.String())
}

// MidTurnContinuePrompt instructs the next account to pick up a turn that
// stopped mid-way due to a quota or rate limit.
const MidTurnContinuePrompt = "The previous response stopped mid-way because the account reached its usage limit. Continue from where it left off without repeating completed work."

// AppendContinuation appends a mid-turn continuation handoff to a rendered
// prompt when partialReply is non-empty.
func AppendContinuation(prompt, partialReply string) string {
	if strings.TrimSpace(partialReply) == "" {
		return prompt
	}
	if len(partialReply) > maxContinuationBytes {
		partialReply = "...[earlier part of partial reply omitted]...\n" + utf8Tail(partialReply, maxContinuationBytes)
	}
	var sb strings.Builder
	if prompt != "" {
		sb.WriteString(prompt)
		sb.WriteString("\n\n")
	}
	sb.WriteString("[Assistant]\n")
	sb.WriteString(partialReply)
	sb.WriteString("\n\n[User]\n")
	sb.WriteString(MidTurnContinuePrompt)
	return sb.String()
}

// SanitizeChildEnv builds a child agent's environment. It drops inherited
// variables that point back at the apx gateway (the same CLI can be both a
// connected client and an upstream backend, which would loop), applies extraEnv
// over baseEnv, and tags the process with APX_IN_CHILD. A sandboxed account
// inherits only the variables sandbox.Env allows.
func SanitizeChildEnv(baseEnv, extraEnv []string, acct config.AccountConfig) []string {
	if acct.Sandbox != "" {
		baseEnv = sandbox.Env(baseEnv)
	}
	overrides := make(map[string]string, len(extraEnv)+4)
	for _, kv := range extraEnv {
		if k, v, ok := strings.Cut(kv, "="); ok {
			overrides[k] = v
		}
	}
	if acct.Sandbox == "" {
		preserveHostCLIConfig(baseEnv, overrides)
		preserveHostToolCaches(baseEnv, overrides)
		preserveGHKeyringShim(baseEnv, overrides)
	}
	// Stop agy.exe from spawning a detached `--bg-updater` child without
	// CREATE_NO_WINDOW (which flashes visible console/Windows Terminal windows
	// on Windows), even when UseHostProfile is true or CustomCommand is set.
	if acct.Backend == "agy" && !hasEnvKeyFold(overrides, "AGY_CLI_DISABLE_AUTO_UPDATE") {
		overrides["AGY_CLI_DISABLE_AUTO_UPDATE"] = "true"
	}
	overrides["APX_IN_CHILD"] = "1"
	overrides["APX_CHILD_BACKEND"] = acct.Backend
	overrides["APX_CHILD_ACCOUNT"] = acct.ID

	out := make([]string, 0, len(baseEnv)+len(overrides))
	for _, kv := range baseEnv {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if _, replaced := overrides[k]; replaced {
			continue
		}
		if acct.Backend == "agy" && strings.EqualFold(k, "AGY_CLI_DISABLE_AUTO_UPDATE") {
			continue
		}
		switch k {
		case "OPENAI_BASE_URL", "ANTHROPIC_BASE_URL":
			lower := strings.ToLower(v)
			if strings.Contains(lower, "127.0.0.1") || strings.Contains(lower, "localhost") || strings.Contains(lower, "[::1]") {
				continue
			}
		case "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "APX_API_KEY", "ACPX_API_KEY":
			trimmed := strings.TrimSpace(v)
			if strings.HasPrefix(trimmed, "apx_") || strings.HasPrefix(trimmed, "acpx_") {
				continue
			}
		}
		out = append(out, kv)
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}

// preserveHostCLIConfig keeps GitHub CLI auth and global Git config reachable
// when apx isolates an unsandboxed account via HOME, USERPROFILE or
// XDG_CONFIG_HOME. Any GH_CONFIG_DIR or GIT_CONFIG_GLOBAL already set in baseEnv
// or overrides is left untouched.
func preserveHostCLIConfig(baseEnv []string, overrides map[string]string) {
	_, overridesHome := overrides["HOME"]
	_, overridesProfile := overrides["USERPROFILE"]
	_, overridesXDG := overrides["XDG_CONFIG_HOME"]
	if !overridesHome && !overridesProfile && !overridesXDG {
		return
	}
	var hostHome, hostProfile, hostXDG string
	var hasGH, hasGit bool
	_, hasGH = overrides["GH_CONFIG_DIR"]
	_, hasGit = overrides["GIT_CONFIG_GLOBAL"]
	for _, kv := range baseEnv {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch k {
		case "GH_CONFIG_DIR":
			if strings.TrimSpace(v) != "" {
				hasGH = true
			}
		case "GIT_CONFIG_GLOBAL":
			if strings.TrimSpace(v) != "" {
				hasGit = true
			}
		case "XDG_CONFIG_HOME":
			hostXDG = strings.TrimSpace(v)
		case "HOME":
			hostHome = strings.TrimSpace(v)
		case "USERPROFILE":
			hostProfile = strings.TrimSpace(v)
		}
	}
	// Windows has no HOME: the account's own home is the host's USERPROFILE.
	home := hostHome
	if home == "" {
		home = hostProfile
	}
	if !hasGH {
		// Windows keeps gh's config under %AppData%, which apx leaves alone, so gh
		// still finds the host login when only USERPROFILE moved.
		switch {
		case hostXDG != "":
			overrides["GH_CONFIG_DIR"] = filepath.Join(hostXDG, "gh")
		case hostHome != "":
			overrides["GH_CONFIG_DIR"] = filepath.Join(hostHome, ".config", "gh")
		}
	}
	if !hasGit {
		candidates := make([]string, 0, 3)
		if home != "" {
			candidates = append(candidates, filepath.Join(home, ".gitconfig"))
		}
		if hostXDG != "" {
			candidates = append(candidates, filepath.Join(hostXDG, "git", "config"))
		}
		if home != "" {
			candidates = append(candidates, filepath.Join(home, ".config", "git", "config"))
		}
		for _, p := range candidates {
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				overrides["GIT_CONFIG_GLOBAL"] = p
				break
			}
		}
	}
}

// preserveHostToolCaches redirects package-manager, compiler, and runtime
// caches to the host's systemwide locations when apx isolates an unsandboxed
// account via HOME or USERPROFILE, avoiding multi-GB duplication across
// profiles. Explicit values already present in baseEnv or overrides are kept.
func preserveHostToolCaches(baseEnv []string, overrides map[string]string) {
	_, overridesHome := overrides["HOME"]
	_, overridesProfile := overrides["USERPROFILE"]
	if !overridesHome && !overridesProfile {
		return
	}
	baseVals := make(map[string]string, len(baseEnv))
	var hostHome, hostProfile, hostXDG, localAppData, appData string
	for _, kv := range baseEnv {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			continue
		}
		baseVals[strings.ToUpper(k)] = trimmed
		switch k {
		case "HOME":
			hostHome = trimmed
		case "USERPROFILE":
			hostProfile = trimmed
		case "XDG_CACHE_HOME":
			hostXDG = trimmed
		case "LOCALAPPDATA":
			localAppData = trimmed
		case "APPDATA":
			appData = trimmed
		}
	}
	home := hostHome
	if home == "" {
		home = hostProfile
	}
	if home == "" {
		return
	}
	setIfUnset := func(key, val string) {
		if val == "" || hasEnvKeyFold(overrides, key) {
			return
		}
		if _, exists := baseVals[strings.ToUpper(key)]; exists {
			return
		}
		overrides[key] = val
	}
	getBase := func(key, fallback string) string {
		if v, ok := baseVals[strings.ToUpper(key)]; ok {
			return v
		}
		return fallback
	}

	isWin := runtime.GOOS == "windows"
	isMac := runtime.GOOS == "darwin"

	xdgCache := hostXDG
	if xdgCache == "" {
		xdgCache = filepath.Join(home, ".cache")
	}
	if isWin && localAppData == "" {
		localAppData = filepath.Join(home, "AppData", "Local")
	}
	if isWin && appData == "" {
		appData = filepath.Join(home, "AppData", "Roaming")
	}

	// XDG cache root (leaves XDG_CONFIG_HOME and XDG_DATA_HOME isolated for logins).
	setIfUnset("XDG_CACHE_HOME", xdgCache)

	// Go.
	gopath := getBase("GOPATH", filepath.Join(home, "go"))
	setIfUnset("GOPATH", gopath)
	setIfUnset("GOMODCACHE", filepath.Join(gopath, "pkg", "mod"))
	switch {
	case isWin:
		setIfUnset("GOCACHE", filepath.Join(localAppData, "go-build"))
	case isMac:
		setIfUnset("GOCACHE", filepath.Join(home, "Library", "Caches", "go-build"))
	default:
		setIfUnset("GOCACHE", filepath.Join(xdgCache, "go-build"))
	}

	// Rust / Cargo.
	setIfUnset("CARGO_HOME", filepath.Join(home, ".cargo"))
	setIfUnset("RUSTUP_HOME", filepath.Join(home, ".rustup"))

	// Node / npm / pnpm / yarn / bun / deno / Playwright.
	if isWin {
		setIfUnset("npm_config_cache", filepath.Join(localAppData, "npm-cache"))
		setIfUnset("PNPM_HOME", filepath.Join(localAppData, "pnpm"))
		setIfUnset("PNPM_STORE_DIR", filepath.Join(localAppData, "pnpm", "store"))
		setIfUnset("YARN_CACHE_FOLDER", filepath.Join(localAppData, "Yarn", "Cache"))
		setIfUnset("DENO_DIR", filepath.Join(localAppData, "deno"))
		setIfUnset("PLAYWRIGHT_BROWSERS_PATH", filepath.Join(localAppData, "ms-playwright"))
	} else if isMac {
		setIfUnset("npm_config_cache", filepath.Join(home, ".npm"))
		setIfUnset("PNPM_HOME", filepath.Join(home, "Library", "pnpm"))
		setIfUnset("PNPM_STORE_DIR", filepath.Join(home, "Library", "pnpm", "store"))
		setIfUnset("YARN_CACHE_FOLDER", filepath.Join(home, "Library", "Caches", "Yarn"))
		setIfUnset("DENO_DIR", filepath.Join(home, "Library", "Caches", "deno"))
		setIfUnset("PLAYWRIGHT_BROWSERS_PATH", filepath.Join(home, "Library", "Caches", "ms-playwright"))
	} else {
		setIfUnset("npm_config_cache", filepath.Join(home, ".npm"))
		setIfUnset("PNPM_HOME", filepath.Join(home, ".local", "share", "pnpm"))
		setIfUnset("PNPM_STORE_DIR", filepath.Join(home, ".local", "share", "pnpm", "store"))
		setIfUnset("YARN_CACHE_FOLDER", filepath.Join(xdgCache, "yarn"))
		setIfUnset("DENO_DIR", filepath.Join(xdgCache, "deno"))
		setIfUnset("PLAYWRIGHT_BROWSERS_PATH", filepath.Join(xdgCache, "ms-playwright"))
	}
	setIfUnset("BUN_INSTALL_CACHE_DIR", filepath.Join(home, ".bun", "install", "cache"))
	setIfUnset("VP_HOME", filepath.Join(home, ".vite-plus"))

	// Python / pip / uv / HuggingFace.
	if isWin {
		setIfUnset("PIP_CACHE_DIR", filepath.Join(localAppData, "pip", "Cache"))
		setIfUnset("UV_CACHE_DIR", filepath.Join(localAppData, "uv", "cache"))
		setIfUnset("UV_PYTHON_INSTALL_DIR", filepath.Join(appData, "uv", "python"))
		setIfUnset("UV_TOOL_DIR", filepath.Join(appData, "uv", "tools"))
	} else if isMac {
		setIfUnset("PIP_CACHE_DIR", filepath.Join(home, "Library", "Caches", "pip"))
		setIfUnset("UV_CACHE_DIR", filepath.Join(home, "Library", "Caches", "uv"))
		setIfUnset("UV_PYTHON_INSTALL_DIR", filepath.Join(home, ".local", "share", "uv", "python"))
		setIfUnset("UV_TOOL_DIR", filepath.Join(home, ".local", "share", "uv", "tools"))
	} else {
		setIfUnset("PIP_CACHE_DIR", filepath.Join(xdgCache, "pip"))
		setIfUnset("UV_CACHE_DIR", filepath.Join(xdgCache, "uv"))
		setIfUnset("UV_PYTHON_INSTALL_DIR", filepath.Join(home, ".local", "share", "uv", "python"))
		setIfUnset("UV_TOOL_DIR", filepath.Join(home, ".local", "share", "uv", "tools"))
	}
	setIfUnset("HF_HOME", filepath.Join(xdgCache, "huggingface"))

	// JVM / Gradle & .NET / NuGet.
	setIfUnset("GRADLE_USER_HOME", filepath.Join(home, ".gradle"))
	setIfUnset("NUGET_PACKAGES", filepath.Join(home, ".nuget", "packages"))
	if isWin {
		setIfUnset("NUGET_HTTP_CACHE_PATH", filepath.Join(localAppData, "NuGet", "v3-cache"))
	} else {
		setIfUnset("NUGET_HTTP_CACHE_PATH", filepath.Join(home, ".local", "share", "NuGet", "v3-cache"))
	}
}

// preserveGHKeyringShim writes tiny gh and git wrappers under <cache>/apx/bin
// and prepends it to PATH when profile isolation disables D-Bus
// (DBUS_SESSION_BUS_ADDRESS=disabled:). The agent itself still sees disabled
// D-Bus so its own logins stay isolated, while gh (and git calling
// `!/usr/bin/gh auth git-credential`) can reach the host's Secret Service
// keyring without exposing GH_TOKEN in the environment.
func preserveGHKeyringShim(baseEnv []string, overrides map[string]string) {
	if runtime.GOOS == "windows" {
		return
	}
	if strings.TrimSpace(overrides["DBUS_SESSION_BUS_ADDRESS"]) != "disabled:" {
		return
	}

	var hostHome, hostCache, hostDBus, xdgRuntime, basePath string
	for _, kv := range baseEnv {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch k {
		case "HOME":
			hostHome = strings.TrimSpace(v)
		case "XDG_CACHE_HOME":
			hostCache = strings.TrimSpace(v)
		case "DBUS_SESSION_BUS_ADDRESS":
			if trimmed := strings.TrimSpace(v); trimmed != "" && trimmed != "disabled:" {
				hostDBus = trimmed
			}
		case "XDG_RUNTIME_DIR":
			xdgRuntime = strings.TrimSpace(v)
		case "PATH":
			basePath = v
		}
	}
	if hostDBus == "" && xdgRuntime != "" {
		bus := filepath.Join(xdgRuntime, "bus")
		if _, err := os.Stat(bus); err == nil {
			hostDBus = "unix:path=" + bus
		}
	}
	if hostDBus == "" {
		return
	}

	var shimDir string
	switch {
	case hostCache != "":
		if info, err := os.Stat(hostCache); err == nil && info.IsDir() {
			shimDir = filepath.Join(hostCache, "apx", "bin")
		}
	case hostHome != "":
		if info, err := os.Stat(hostHome); err == nil && info.IsDir() {
			shimDir = filepath.Join(hostHome, ".cache", "apx", "bin")
		}
	}
	if shimDir == "" {
		return
	}

	curPath := basePath
	if p, ok := overrides["PATH"]; ok {
		curPath = p
	}
	wrote := false
	for _, bin := range []string{"gh", "git"} {
		realBin := findBinaryInPath(bin, curPath, shimDir)
		if realBin == "" {
			continue
		}
		if err := os.MkdirAll(shimDir, 0o700); err != nil {
			return
		}
		shimPath := filepath.Join(shimDir, bin)
		script := "#!/bin/sh\nexport DBUS_SESSION_BUS_ADDRESS=" + shellSingleQuote(hostDBus) +
			"\nexec " + shellSingleQuote(realBin) + " \"$@\"\n"
		if existing, err := os.ReadFile(shimPath); err != nil || string(existing) != script {
			if err := os.WriteFile(shimPath, []byte(script), 0o755); err != nil {
				continue
			}
		}
		wrote = true
	}
	if wrote {
		overrides["PATH"] = prependPath(curPath, shimDir)
	}
}

func findBinaryInPath(name, pathEnv, skipDir string) string {
	cleanSkip := filepath.Clean(skipDir)
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			continue
		}
		cleanDir := filepath.Clean(dir)
		if cleanDir == cleanSkip || (filepath.Base(cleanDir) == "bin" && filepath.Base(filepath.Dir(cleanDir)) == "apx") {
			continue
		}
		cand := filepath.Join(dir, name)
		if info, err := os.Stat(cand); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return cand
		}
	}
	return ""
}

func prependPath(pathEnv, dir string) string {
	if pathEnv == "" {
		return dir
	}
	cleanDir := filepath.Clean(dir)
	for _, entry := range filepath.SplitList(pathEnv) {
		if filepath.Clean(entry) == cleanDir {
			return pathEnv
		}
	}
	return dir + string(os.PathListSeparator) + pathEnv
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func hasEnvKeyFold(m map[string]string, target string) bool {
	for k := range m {
		if strings.EqualFold(k, target) {
			return true
		}
	}
	return false
}
