package backend

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/sandbox"
)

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
	var sb strings.Builder
	for _, m := range messages {
		switch m.Role {
		case "system":
			sb.WriteString("[System]\n" + m.Content + "\n\n")
		case "assistant":
			sb.WriteString("[Assistant]\n" + m.Content + "\n\n")
		default:
			sb.WriteString("[User]\n" + m.Content + "\n\n")
		}
	}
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
		preserveGHKeyringShim(baseEnv, overrides)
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
