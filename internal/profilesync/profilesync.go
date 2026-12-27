// Package profilesync keeps shared agent rules, settings, and skills synced
// across isolated apx profiles (claude, codex, opencode, agy) and host harness
// entry points without touching auth or secret files.
package profilesync

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
)

// Status describes the outcome of syncing a single path or skills directory.
type Status string

const (
	StatusOK       Status = "ok"
	StatusLinked   Status = "linked"
	StatusBackedUp Status = "backed_up"
	StatusPruned   Status = "pruned"
	StatusDrift    Status = "drift"
	StatusSkipped  Status = "skipped"
)

// Action records one check or mutation performed by SyncAll or SyncProfile.
type Action struct {
	Scope  string `json:"scope"`
	Path   string `json:"path"`
	Target string `json:"target,omitempty"`
	Backup string `json:"backup,omitempty"`
	Status Status `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// Result summarizes a sync or --check run.
type Result struct {
	Actions []Action `json:"actions"`
	Drift   int      `json:"drift"`
}

// Options configures SyncAll and SyncProfile.
type Options struct {
	DataDir      string
	Home         string
	Check        bool
	ProfilesOnly bool
	CodexSkills  bool
	SkillsOff    []string
	Now          func() time.Time
}

var supportedBackends = []string{"claude", "codex", "opencode", "agy"}

// protectedFiles are auth/secret filenames that profilesync must never modify,
// back up, overwrite, or delete.
var protectedFiles = map[string]bool{
	"auth.json":         true,
	"auth.json.lock":    true,
	"auth.lock":         true,
	".claude.json":      true,
	"secrets.json":      true,
	"credentials.json":  true,
	".credentials.json": true,
	"oauth_creds.json":  true,
}

func isProtectedPath(p string) bool {
	return protectedFiles[strings.ToLower(filepath.Base(p))]
}

func (o Options) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// SyncAll syncs host harness entry points (unless ProfilesOnly is set) and all
// supported profiles under DataDir/profiles/.
func SyncAll(opts Options) (*Result, error) {
	if opts.Home == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("resolve home directory: %w", err)
		}
		opts.Home = home
	}

	res := &Result{}

	if !opts.ProfilesOnly {
		if err := syncHostEntryPoints(opts, res); err != nil {
			return res, err
		}
	}

	if opts.DataDir == "" {
		return res, nil
	}

	profilesRoot := filepath.Join(opts.DataDir, "profiles")
	for _, backend := range supportedBackends {
		backendDir := filepath.Join(profilesRoot, backend)
		entries, err := os.ReadDir(backendDir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return res, fmt.Errorf("read %s profiles: %w", backend, err)
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			pdir := filepath.Join(backendDir, e.Name())
			scope := backend + "/" + e.Name()
			if err := syncProfileInto(opts, backend, pdir, scope, res); err != nil {
				return res, err
			}
		}
	}

	return res, nil
}

// SyncProfile syncs a single isolated profile directory for backend.
func SyncProfile(opts Options, backend, profileDir string) (*Result, error) {
	if opts.Home == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("resolve home directory: %w", err)
		}
		opts.Home = home
	}
	res := &Result{}
	scope := backend + "/" + filepath.Base(profileDir)
	if err := syncProfileInto(opts, backend, profileDir, scope, res); err != nil {
		return res, err
	}
	return res, nil
}

func syncHostEntryPoints(opts Options, res *Result) error {
	agentsMD := filepath.Join(opts.Home, ".agents", "AGENTS.md")
	if !fileExists(agentsMD) {
		return nil
	}
	hostLinks := []string{
		filepath.Join(opts.Home, ".claude", "CLAUDE.md"),
		filepath.Join(opts.Home, ".codex", "AGENTS.md"),
		filepath.Join(opts.Home, ".config", "opencode", "AGENTS.md"),
	}
	for _, link := range hostLinks {
		if !dirExists(filepath.Dir(link)) {
			continue
		}
		if err := syncFileLink(opts, res, "host", link, agentsMD); err != nil {
			return err
		}
	}
	return nil
}

func syncProfileInto(opts Options, backend, profileDir, scope string, res *Result) error {
	agentsMD := filepath.Join(opts.Home, ".agents", "AGENTS.md")
	agentsSkills := filepath.Join(opts.Home, ".agents", "skills")

	switch backend {
	case "claude":
		if fileExists(agentsMD) {
			if err := syncFileLink(opts, res, scope, filepath.Join(profileDir, "CLAUDE.md"), agentsMD); err != nil {
				return err
			}
		}
		claudeSettings := filepath.Join(opts.Home, ".claude", "settings.json")
		if fileExists(claudeSettings) {
			if err := syncFileLink(opts, res, scope, filepath.Join(profileDir, "settings.json"), claudeSettings); err != nil {
				return err
			}
		}
		if dirExists(agentsSkills) {
			if err := syncClaudeSkills(opts, res, scope, filepath.Join(profileDir, "skills"), agentsSkills); err != nil {
				return err
			}
		}

	case "codex":
		if fileExists(agentsMD) {
			if err := syncFileLink(opts, res, scope, filepath.Join(profileDir, "AGENTS.md"), agentsMD); err != nil {
				return err
			}
		}
		sources := []string{filepath.Join(opts.Home, ".codex", "skills")}
		if opts.CodexSkills {
			sources = append(sources, agentsSkills)
		}
		dest := filepath.Join(profileDir, "skills")
		if anyDirExists(sources) || dirExists(dest) {
			if err := syncSkillEntries(opts, res, scope, dest, sources); err != nil {
				return err
			}
		}

	case "opencode":
		if fileExists(agentsMD) {
			link := filepath.Join(profileDir, ".config", "opencode", "AGENTS.md")
			if err := syncFileLink(opts, res, scope, link, agentsMD); err != nil {
				return err
			}
		}

	case "agy":
		sources := []string{
			filepath.Join(opts.Home, ".gemini", "config", "skills"),
			agentsSkills,
		}
		dest := filepath.Join(profileDir, ".gemini", "config", "skills")
		if anyDirExists(sources) || dirExists(dest) {
			if err := syncSkillEntries(opts, res, scope, dest, sources); err != nil {
				return err
			}
		}
	}

	return nil
}

var createFileSymlink = os.Symlink

func replaceWithSymlink(linkPath, targetPath string) error {
	tmp, err := os.CreateTemp(filepath.Dir(linkPath), filepath.Base(linkPath)+".swap-*")
	if err != nil {
		return fmt.Errorf("create temp backup for %s: %w", linkPath, err)
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	_ = os.Remove(tmpPath)

	if err := os.Rename(linkPath, tmpPath); err != nil {
		return fmt.Errorf("move %s aside: %w", linkPath, err)
	}
	if err := createFileSymlink(targetPath, linkPath); err != nil {
		if rerr := os.Rename(tmpPath, linkPath); rerr != nil {
			return fmt.Errorf("symlink %s -> %s: %w (and restore failed: %v)", linkPath, targetPath, err, rerr)
		}
		return fmt.Errorf("symlink %s -> %s: %w", linkPath, targetPath, err)
	}
	_ = os.Remove(tmpPath)
	return nil
}

func syncFileLink(opts Options, res *Result, scope, linkPath, targetPath string) error {
	if isProtectedPath(linkPath) {
		return fmt.Errorf("refusing to modify protected file %s", linkPath)
	}

	parent := filepath.Dir(linkPath)
	if !dirExists(parent) {
		if opts.Check {
			res.add(Action{
				Scope:  scope,
				Path:   linkPath,
				Target: targetPath,
				Status: StatusDrift,
				Detail: "missing parent directory",
			})
			return nil
		}
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return fmt.Errorf("create dir %s: %w", parent, err)
		}
	}

	info, err := os.Lstat(linkPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("stat %s: %w", linkPath, err)
	}

	if err == nil {
		if resolved, ok := readLinkResolved(linkPath); ok {
			if samePath(resolved, targetPath) {
				res.add(Action{Scope: scope, Path: linkPath, Target: targetPath, Status: StatusOK})
				return nil
			}
			if opts.Check {
				res.add(Action{
					Scope:  scope,
					Path:   linkPath,
					Target: targetPath,
					Status: StatusDrift,
					Detail: fmt.Sprintf("symlink points to %s", resolved),
				})
				return nil
			}
			if err := replaceWithSymlink(linkPath, targetPath); err != nil {
				return err
			}
			res.add(Action{Scope: scope, Path: linkPath, Target: targetPath, Status: StatusLinked, Detail: "updated symlink"})
			return nil
		}

		if info.IsDir() {
			res.add(Action{Scope: scope, Path: linkPath, Target: targetPath, Status: StatusSkipped, Detail: "path is a directory"})
			return nil
		}

		same, cmpErr := filesEqual(linkPath, targetPath)
		if cmpErr != nil {
			return fmt.Errorf("compare %s with %s: %w", linkPath, targetPath, cmpErr)
		}
		if opts.Check {
			detail := "regular file, same content"
			if !same {
				detail = "regular file, diverged content"
			}
			res.add(Action{Scope: scope, Path: linkPath, Target: targetPath, Status: StatusDrift, Detail: detail})
			return nil
		}

		if !same {
			backupPath := uniqueBackupPath(linkPath, opts.now())
			if err := os.Rename(linkPath, backupPath); err != nil {
				return fmt.Errorf("backup %s to %s: %w", linkPath, backupPath, err)
			}
			if err := createFileSymlink(targetPath, linkPath); err != nil {
				// Restore original file on symlink failure.
				_ = os.Rename(backupPath, linkPath)
				return fmt.Errorf("symlink %s -> %s: %w", linkPath, targetPath, err)
			}
			res.add(Action{
				Scope:  scope,
				Path:   linkPath,
				Target: targetPath,
				Backup: backupPath,
				Status: StatusBackedUp,
				Detail: "diverged file backed up",
			})
			return nil
		}

		if err := replaceWithSymlink(linkPath, targetPath); err != nil {
			return err
		}
		res.add(Action{Scope: scope, Path: linkPath, Target: targetPath, Status: StatusLinked})
		return nil
	}

	// Missing
	if opts.Check {
		res.add(Action{Scope: scope, Path: linkPath, Target: targetPath, Status: StatusDrift, Detail: "missing"})
		return nil
	}
	if err := os.Symlink(targetPath, linkPath); err != nil {
		return fmt.Errorf("symlink %s -> %s: %w", linkPath, targetPath, err)
	}
	res.add(Action{Scope: scope, Path: linkPath, Target: targetPath, Status: StatusLinked})
	return nil
}

// syncClaudeSkills links {profile}/skills directly to ~/.agents/skills when
// missing or empty, preserves an existing link/junction to ~/.agents/skills,
// and falls back to per-skill syncing if {profile}/skills is already a
// non-empty real directory.
func syncClaudeSkills(opts Options, res *Result, scope, linkPath, targetDir string) error {
	if resolved, ok := readLinkResolved(linkPath); ok {
		if samePath(resolved, targetDir) {
			res.add(Action{Scope: scope, Path: linkPath, Target: targetDir, Status: StatusOK})
			return nil
		}
		if opts.Check {
			res.add(Action{
				Scope:  scope,
				Path:   linkPath,
				Target: targetDir,
				Status: StatusDrift,
				Detail: fmt.Sprintf("directory link points to %s", resolved),
			})
			return nil
		}
		if err := os.Remove(linkPath); err != nil {
			return fmt.Errorf("remove old skills link %s: %w", linkPath, err)
		}
		if err := createDirLink(targetDir, linkPath); err != nil {
			return fmt.Errorf("link %s -> %s: %w", linkPath, targetDir, err)
		}
		res.add(Action{Scope: scope, Path: linkPath, Target: targetDir, Status: StatusLinked, Detail: "updated link"})
		return nil
	}

	info, err := os.Lstat(linkPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("stat %s: %w", linkPath, err)
	}

	if err == nil {
		if !info.IsDir() {
			res.add(Action{Scope: scope, Path: linkPath, Target: targetDir, Status: StatusSkipped, Detail: "existing non-directory"})
			return nil
		}
		entries, err := os.ReadDir(linkPath)
		if err != nil {
			return fmt.Errorf("read %s: %w", linkPath, err)
		}
		if len(entries) > 0 {
			sources := []string{
				filepath.Join(opts.Home, ".claude", "skills"),
				targetDir,
			}
			return syncSkillEntries(opts, res, scope, linkPath, sources)
		}
		if opts.Check {
			res.add(Action{Scope: scope, Path: linkPath, Target: targetDir, Status: StatusDrift, Detail: "empty directory, not linked"})
			return nil
		}
		if err := os.Remove(linkPath); err != nil {
			return fmt.Errorf("remove empty dir %s: %w", linkPath, err)
		}
	}

	if opts.Check {
		res.add(Action{Scope: scope, Path: linkPath, Target: targetDir, Status: StatusDrift, Detail: "missing"})
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(linkPath), 0o700); err != nil {
		return fmt.Errorf("create parent dir for %s: %w", linkPath, err)
	}
	if err := createDirLink(targetDir, linkPath); err != nil {
		return fmt.Errorf("link %s -> %s: %w", linkPath, targetDir, err)
	}
	res.add(Action{Scope: scope, Path: linkPath, Target: targetDir, Status: StatusLinked})
	return nil
}

// syncSkillEntries maintains per-skill symlinks inside destDir from sources
// (first source wins), prunes dangling or disabled symlinks pointing into
// sources, and preserves non-managed entries such as Codex's .system directory.
func syncSkillEntries(opts Options, res *Result, scope, destDir string, sources []string) error {
	// If destDir itself is already a link to one of sources, leave it untouched.
	if resolved, ok := readLinkResolved(destDir); ok && containsPath(sources, resolved) {
		res.add(Action{Scope: scope, Path: destDir, Target: resolved, Status: StatusOK})
		return nil
	}

	changed := false
	okCount := 0

	// 1. Prune dangling or disabled symlinks pointing into managed sources.
	if entries, err := os.ReadDir(destDir); err == nil {
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, e := range entries {
			link := filepath.Join(destDir, e.Name())
			if isProtectedPath(link) {
				continue
			}
			target, ok := readLinkResolved(link)
			if !ok || !containsPath(sources, filepath.Dir(target)) {
				continue
			}
			skillExists := fileExists(filepath.Join(target, "SKILL.md"))
			disabled := slices.Contains(opts.SkillsOff, filepath.Base(target))
			if skillExists && !disabled {
				continue
			}
			changed = true
			if opts.Check {
				detail := "dangling skill symlink"
				if skillExists && disabled {
					detail = "disabled skill symlink"
				}
				res.add(Action{Scope: scope, Path: link, Target: target, Status: StatusDrift, Detail: detail})
				continue
			}
			if err := os.Remove(link); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("prune %s: %w", link, err)
			}
			res.add(Action{Scope: scope, Path: link, Target: target, Status: StatusPruned, Detail: "removed stale skill link"})
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read %s: %w", destDir, err)
	}

	// 2. Discover active skills across sources (first source wins).
	targets, err := discoverSkillTargets(sources, opts.SkillsOff)
	if err != nil {
		return err
	}

	// 3. Link missing skills without replacing existing entries (e.g. .system).
	for _, target := range targets {
		name := filepath.Base(target)
		link := filepath.Join(destDir, name)
		if isProtectedPath(link) {
			continue
		}
		if _, err := os.Lstat(link); err == nil {
			if resolved, ok := readLinkResolved(link); ok && samePath(resolved, target) {
				okCount++
			}
			continue
		}
		changed = true
		if opts.Check {
			res.add(Action{Scope: scope, Path: link, Target: target, Status: StatusDrift, Detail: "missing skill link"})
			continue
		}
		if err := os.MkdirAll(destDir, 0o700); err != nil {
			return fmt.Errorf("create %s: %w", destDir, err)
		}
		if err := createDirLink(target, link); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("link skill %s -> %s: %w", link, target, err)
		}
		res.add(Action{Scope: scope, Path: link, Target: target, Status: StatusLinked})
	}

	if !changed && (okCount > 0 || dirExists(destDir)) {
		detail := fmt.Sprintf("%d skills linked", okCount)
		res.add(Action{Scope: scope, Path: destDir, Status: StatusOK, Detail: detail})
	}
	return nil
}

func discoverSkillTargets(sources, off []string) ([]string, error) {
	seen := make(map[string]bool)
	var out []string
	for _, source := range sources {
		entries, err := os.ReadDir(source)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return out, fmt.Errorf("read skills source %s: %w", source, err)
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, ".") || seen[name] || slices.Contains(off, name) {
				continue
			}
			target := filepath.Join(source, name)
			if !fileExists(filepath.Join(target, "SKILL.md")) {
				continue
			}
			seen[name] = true
			out = append(out, target)
		}
	}
	return out, nil
}

func (r *Result) add(a Action) {
	r.Actions = append(r.Actions, a)
	if a.Status == StatusDrift {
		r.Drift++
	}
}

func uniqueBackupPath(path string, now time.Time) string {
	base := path + ".bak-" + now.Format("20060102-150405")
	if _, err := os.Lstat(base); errors.Is(err, fs.ErrNotExist) {
		return base
	}
	for i := 1; i < 1000; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if _, err := os.Lstat(cand); errors.Is(err, fs.ErrNotExist) {
			return cand
		}
	}
	return base
}

func filesEqual(a, b string) (bool, error) {
	ha, err := sha256File(a)
	if err != nil {
		return false, err
	}
	hb, err := sha256File(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(ha, hb), nil
}

func sha256File(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

func readLinkResolved(p string) (string, bool) {
	target, err := os.Readlink(p)
	if err != nil {
		return "", false
	}
	target = normalizePath(target)
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(p), target)
	}
	return normalizePath(target), true
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func dirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func anyDirExists(paths []string) bool {
	for _, p := range paths {
		if dirExists(p) {
			return true
		}
	}
	return false
}

func containsPath(paths []string, target string) bool {
	for _, p := range paths {
		if samePath(p, target) {
			return true
		}
	}
	return false
}

func normalizePath(p string) string {
	p = strings.TrimPrefix(p, `\\?\`)
	return filepath.Clean(p)
}

func samePath(a, b string) bool {
	na, nb := normalizePath(a), normalizePath(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(na, nb)
	}
	return na == nb
}
