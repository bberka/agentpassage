package selfupdate

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/procutil"
)

// ToolKind categorizes an updatable component discovered by apx.
type ToolKind string

const (
	ToolKindRegistry ToolKind = "registry"
	ToolKindCLI      ToolKind = "cli"
	ToolKindACP      ToolKind = "acp"
)

// ToolTarget describes a single updatable CLI, ACP adapter, or registry entry.
type ToolTarget struct {
	ID         string
	Name       string
	Kind       ToolKind
	BinaryPath string
	Method     string
	Command    []string
	Descriptor *descriptors.ACPDescriptor
	Managed    bool
	IsRegistry bool
}

// DiscoverOptions controls how DiscoverToolTargets scans the host.
type DiscoverOptions struct {
	// IncludeRegistry prepends the official ACP Registry sync target.
	IncludeRegistry bool
	// LookPath overrides exec.LookPath for testing.
	LookPath func(string) (string, error)
}

type directCLISpec struct {
	id         string
	name       string
	binary     string
	npmPkg     string
	directCmd  []string
	acpAliasID string // ACP descriptor ID that shares this exact same binary (avoid duplicate updates)
}

var builtInDirectCLIs = []directCLISpec{
	{
		id:         "agy",
		name:       "Google Antigravity CLI",
		binary:     "agy",
		directCmd:  []string{"agy", "update"},
		acpAliasID: "agy",
	},
	{
		id:        "claude-cli",
		name:      "Claude Code CLI",
		binary:    "claude",
		directCmd: []string{"claude", "update"},
	},
	{
		id:     "codex-cli",
		name:   "OpenAI Codex CLI",
		binary: "codex",
		npmPkg: "@openai/codex",
	},
	{
		id:         "opencode",
		name:       "OpenCode CLI",
		binary:     "opencode",
		directCmd:  []string{"opencode", "upgrade"},
		acpAliasID: "opencode",
	},
	{
		id:         "gemini",
		name:       "Gemini CLI",
		binary:     "gemini",
		npmPkg:     "@google/gemini-cli",
		acpAliasID: "gemini",
	},
	{
		id:         "cursor",
		name:       "Cursor Agent CLI",
		binary:     "cursor-agent",
		directCmd:  []string{"cursor-agent", "update"},
		acpAliasID: "cursor",
	},
	{
		id:         "hermes",
		name:       "Hermes Agent CLI",
		binary:     "hermes",
		directCmd:  []string{"hermes", "update"},
		acpAliasID: "hermes",
	},
}

// DiscoverToolTargets finds all installed CLIs and ACP adapters that apx knows
// how to update.
func DiscoverToolTargets(reg *descriptors.Registry, opts DiscoverOptions) []ToolTarget {
	lookPath := opts.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	var targets []ToolTarget
	if opts.IncludeRegistry {
		targets = append(targets, ToolTarget{
			ID:         "registry",
			Name:       "ACP Agent Registry",
			Kind:       ToolKindRegistry,
			Method:     "sync official registry.json",
			IsRegistry: true,
		})
	}

	coveredACPIDs := make(map[string]bool)
	coveredBins := make(map[string]bool)

	for _, spec := range builtInDirectCLIs {
		binPath, err := lookPath(spec.binary)
		if err != nil || binPath == "" {
			continue
		}
		argv := resolveDirectUpdateCmd(spec, lookPath)
		if len(argv) == 0 {
			continue
		}
		targets = append(targets, ToolTarget{
			ID:         spec.id,
			Name:       spec.name,
			Kind:       ToolKindCLI,
			BinaryPath: binPath,
			Method:     strings.Join(argv, " "),
			Command:    argv,
		})
		if spec.acpAliasID != "" {
			coveredACPIDs[spec.acpAliasID] = true
		}
		coveredBins[normPath(binPath)] = true
	}

	if reg == nil {
		return targets
	}

	for _, det := range reg.DetectInstalled() {
		if !det.Found {
			continue
		}
		d := det.Descriptor
		if coveredACPIDs[d.ID] {
			continue
		}
		if det.BinaryPath != "" && coveredBins[normPath(det.BinaryPath)] {
			continue
		}

		target, ok := buildACPUpdateTarget(d, det.BinaryPath, lookPath)
		if !ok {
			continue
		}
		targets = append(targets, target)
		if det.BinaryPath != "" {
			coveredBins[normPath(det.BinaryPath)] = true
		}
	}

	return targets
}

// FilterToolTargets selects targets matching any of the requested IDs.
// Empty ids returns all targets unchanged. Unknown IDs are returned in missing.
func FilterToolTargets(all []ToolTarget, ids []string) (matched []ToolTarget, missing []string) {
	if len(ids) == 0 {
		return all, nil
	}
	want := make([]string, 0, len(ids))
	for _, raw := range ids {
		s := strings.ToLower(strings.TrimSpace(raw))
		if s != "" {
			want = append(want, s)
		}
	}
	if len(want) == 0 {
		return all, nil
	}

	used := make(map[string]bool, len(want))
	seen := make(map[string]bool, len(all))
	for _, t := range all {
		for _, w := range want {
			if targetMatchesID(t, w) {
				used[w] = true
				if !seen[t.ID] {
					seen[t.ID] = true
					matched = append(matched, t)
				}
			}
		}
	}
	for _, w := range want {
		if !used[w] {
			missing = append(missing, w)
		}
	}
	return matched, missing
}

func targetMatchesID(t ToolTarget, want string) bool {
	id := strings.ToLower(t.ID)
	if id == want {
		return true
	}
	// Allow "claude" to match both "claude" (ACP) and "claude-cli", and "codex" to match "codex" + "codex-cli".
	if id == want+"-cli" {
		return true
	}
	if t.Descriptor != nil {
		if strings.ToLower(t.Descriptor.ID) == want || strings.ToLower(t.Descriptor.RegistryID) == want {
			return true
		}
	}
	return false
}

func resolveDirectUpdateCmd(spec directCLISpec, lookPath func(string) (string, error)) []string {
	if len(spec.directCmd) > 0 {
		return append([]string(nil), spec.directCmd...)
	}
	if spec.npmPkg != "" {
		return resolveNodePkgUpdateCmd(spec.npmPkg, lookPath)
	}
	return nil
}

func resolveNodePkgUpdateCmd(pkg string, lookPath func(string) (string, error)) []string {
	pkgLatest := ensureLatestTag(pkg)
	if _, err := lookPath("npm"); err == nil {
		return []string{"npm", "install", "-g", pkgLatest}
	}
	if _, err := lookPath("pnpm"); err == nil {
		return []string{"pnpm", "add", "-g", pkgLatest}
	}
	if _, err := lookPath("bun"); err == nil {
		return []string{"bun", "add", "-g", pkgLatest}
	}
	return nil
}

func ensureLatestTag(pkg string) string {
	pkg = strings.TrimSpace(pkg)
	if pkg == "" {
		return ""
	}
	// Scoped packages like @scope/name may already have @version at the end.
	if strings.HasPrefix(pkg, "@") {
		if idx := strings.LastIndex(pkg, "@"); idx > 0 {
			return pkg[:idx] + "@latest"
		}
		return pkg + "@latest"
	}
	if idx := strings.Index(pkg, "@"); idx > 0 {
		return pkg[:idx] + "@latest"
	}
	return pkg + "@latest"
}

func buildACPUpdateTarget(d descriptors.ACPDescriptor, binPath string, lookPath func(string) (string, error)) (ToolTarget, bool) {
	descCopy := d
	base := ToolTarget{
		ID:         d.ID,
		Name:       d.Name,
		Kind:       ToolKindACP,
		BinaryPath: binPath,
		Descriptor: &descCopy,
	}

	if d.ManagedCodex() {
		base.Managed = true
		base.Method = "apx managed codex-acp"
		return base, true
	}

	if len(d.InstallCmd) > 0 {
		base.Command = append([]string(nil), d.InstallCmd...)
		base.Method = strings.Join(base.Command, " ")
		return base, true
	}

	if d.BinaryArchive != "" {
		base.Method = "download latest binary"
		return base, true
	}

	if d.InstallPackage != "" {
		argv := resolveNodePkgUpdateCmd(d.InstallPackage, lookPath)
		if len(argv) == 0 {
			return ToolTarget{}, false
		}
		base.Command = argv
		base.Method = strings.Join(argv, " ")
		return base, true
	}

	if d.UVXPackage != "" {
		if _, err := lookPath("uv"); err != nil {
			return ToolTarget{}, false
		}
		base.Command = []string{"uv", "tool", "install", "--upgrade", d.UVXPackage}
		base.Method = strings.Join(base.Command, " ")
		return base, true
	}

	return ToolTarget{}, false
}

func normPath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}
	return strings.ToLower(filepath.Clean(p))
}

// RunToolUpdate executes the update for a single ToolTarget, streaming any
// progress lines to logFn (which may be nil).
func RunToolUpdate(ctx context.Context, dataDir string, target ToolTarget, logFn func(line string)) error {
	emit := func(line string) {
		if logFn != nil && line != "" {
			logFn(line)
		}
	}

	if target.IsRegistry {
		n, err := descriptors.SyncRegistry(ctx, dataDir)
		if err != nil {
			return fmt.Errorf("sync ACP registry: %w", err)
		}
		emit(fmt.Sprintf("Synced %d agents from official ACP registry", n))
		return nil
	}

	if target.Managed {
		if err := descriptors.InstallCodex(ctx, dataDir); err != nil {
			return err
		}
		emit("Managed Codex adapter is up to date")
		return nil
	}

	if len(target.Command) == 0 && target.Descriptor != nil && target.Descriptor.BinaryArchive != "" {
		binPath, err := descriptors.InstallBinary(ctx, dataDir, *target.Descriptor, emit)
		if err != nil {
			return err
		}
		emit("Installed binary to " + binPath)
		return nil
	}

	if len(target.Command) == 0 {
		return fmt.Errorf("no update command available for %s", target.Name)
	}

	cmd := procutil.HideWindow(exec.CommandContext(ctx, target.Command[0], target.Command[1:]...))
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		return fmt.Errorf("start %s: %w", target.Command[0], err)
	}

	scanDone := make(chan struct{})
	go func() {
		defer close(scanDone)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 16*1024), 512*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line != "" {
				emit(line)
			}
		}
	}()

	waitErr := cmd.Wait()
	_ = pw.Close()
	<-scanDone
	_ = pr.Close()

	if waitErr != nil {
		return fmt.Errorf("%s failed: %w", strings.Join(target.Command, " "), waitErr)
	}
	return nil
}
