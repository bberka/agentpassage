package acpbridge

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/bberka/agentpassage/internal/backend"
)

const (
	maxBootstrapEntries     = 100
	maxBootstrapDocBytes    = 12 * 1024
	maxBootstrapTotalDocCap = 16 * 1024
)

// withWorkspaceBootstrap prepends a compact system message with cwd, top-level
// directory listing, and AGENTS.md / CLAUDE.md when running the built-in tool
// loop inside a workspace and no system message is already present.
func withWorkspaceBootstrap(cwd string, msgs []backend.Message) []backend.Message {
	if strings.TrimSpace(cwd) == "" {
		return msgs
	}
	for _, m := range msgs {
		if strings.EqualFold(m.Role, "system") {
			return msgs
		}
	}
	ctxText := buildWorkspaceBootstrap(cwd)
	if ctxText == "" {
		return msgs
	}
	out := make([]backend.Message, 0, len(msgs)+1)
	out = append(out, backend.Message{Role: "system", Content: ctxText})
	out = append(out, msgs...)
	return out
}

func buildWorkspaceBootstrap(cwd string) string {
	info, err := os.Stat(cwd)
	if err != nil || !info.IsDir() {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Workspace directory: %s (OS: %s/%s)\n", cwd, runtime.GOOS, runtime.GOARCH)

	if entries, err := os.ReadDir(cwd); err == nil && len(entries) > 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			name := e.Name()
			if name == ".git" {
				continue
			}
			if e.IsDir() {
				name += "/"
			}
			names = append(names, name)
		}
		sort.Strings(names)
		truncated := 0
		if len(names) > maxBootstrapEntries {
			truncated = len(names) - maxBootstrapEntries
			names = names[:maxBootstrapEntries]
		}
		b.WriteString("\nTop-level files (ls):\n")
		b.WriteString(strings.Join(names, "\n"))
		if truncated > 0 {
			fmt.Fprintf(&b, "\n...(+%d more entries)", truncated)
		}
		b.WriteString("\n")
	}

	remaining := maxBootstrapTotalDocCap
	for _, docName := range []string{"AGENTS.md", "CLAUDE.md"} {
		if remaining <= 0 {
			break
		}
		p := filepath.Join(cwd, docName)
		raw, err := os.ReadFile(p)
		if err != nil || len(raw) == 0 {
			continue
		}
		text := strings.TrimSpace(string(raw))
		if text == "" {
			continue
		}
		capBytes := min(maxBootstrapDocBytes, remaining)
		if len(text) > capBytes {
			text = text[:capBytes] + "\n...[truncated]"
		}
		remaining -= len(text)
		fmt.Fprintf(&b, "\n--- %s ---\n%s\n", docName, text)
	}

	return strings.TrimSpace(b.String())
}
