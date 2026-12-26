package acpbridge

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// errSensitivePath is returned when a workspace tool targets a path that holds
// apx state or host credentials. Those paths are never readable or writable by
// API-key tools, whatever the permission mode.
var errSensitivePath = errors.New("path is protected: apx data and credential directories are not accessible to tools")

// credentialDirs are directories under the user's home that hold agent or
// cloud credentials. They are relative to the home directory.
var credentialDirs = []string{
	".ssh",
	".claude",
	".codex",
	".gemini",
	".grok",
	".pi",
	filepath.Join(".local", "share", "opencode"),
	".aws",
	".gnupg",
}

// protectedRoots returns the absolute, symlink-resolved directories that tools
// must never touch. dataDir may be empty.
func protectedRoots(dataDir string) []string {
	var raw []string
	if dataDir != "" {
		raw = append(raw, dataDir)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		for _, d := range credentialDirs {
			raw = append(raw, filepath.Join(home, d))
		}
	}
	out := make([]string, 0, len(raw)*2)
	for _, p := range raw {
		abs, err := filepath.Abs(p)
		if err != nil {
			continue
		}
		out = append(out, abs)
		if real, err := filepath.EvalSymlinks(abs); err == nil && real != abs {
			out = append(out, real)
		}
	}
	return out
}

// resolveExisting returns the longest existing prefix of an absolute path,
// symlink-resolved, with the remainder re-attached. This lets a path that does
// not exist yet (for example a file about to be written) still be checked
// against the real location of its parent directories.
func resolveExisting(abs string) string {
	cur := abs
	var rest []string
	for {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{real}, rest...)
			return filepath.Join(parts...)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		rest = append([]string{filepath.Base(cur)}, rest...)
		cur = parent
	}
}

// isWithin reports whether path equals root or sits below it.
func isWithin(path, root string) bool {
	if path == root {
		return true
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// pathGuard caches the resolved protected roots for a tool runtime so
// searchFiles does not re-query os.UserHomeDir and EvalSymlinks per file.
type pathGuard struct {
	roots []string
}

func newPathGuard(dataDir string) *pathGuard {
	return &pathGuard{roots: protectedRoots(dataDir)}
}

func (g *pathGuard) check(abs string) error {
	if g == nil || len(g.roots) == 0 {
		return nil
	}
	resolved := resolveExisting(abs)
	for _, root := range g.roots {
		if isWithin(abs, root) || isWithin(resolved, root) {
			return errSensitivePath
		}
	}
	return nil
}

// checkSensitivePath returns errSensitivePath when abs is inside, or is a
// symlink that resolves into, a protected root. abs must be absolute and
// already cleaned.
func checkSensitivePath(abs, dataDir string) error {
	return newPathGuard(dataDir).check(abs)
}
