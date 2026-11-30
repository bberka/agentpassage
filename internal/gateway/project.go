package gateway

import (
	"os"
	"path/filepath"
	"strings"
)

// projectFromCwd names a project from the working directory an agent was
// started in. It walks up to the nearest .git so a turn made from a
// subdirectory still counts for its repository. A worktree's .git file points
// back at the main repository, so every worktree of one repo shares its name.
func projectFromCwd(cwd string) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return ""
	}
	dir, err := filepath.Abs(cwd)
	if err != nil {
		dir = filepath.Clean(cwd)
	}
	for {
		gitPath := filepath.Join(dir, ".git")
		if info, err := os.Stat(gitPath); err == nil {
			if info.IsDir() {
				return filepath.Base(dir)
			}
			if name := repoNameFromGitFile(gitPath); name != "" {
				return name
			}
			return filepath.Base(dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	base := filepath.Base(filepath.Clean(cwd))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return ""
	}
	return base
}

// repoNameFromGitFile reads a worktree .git file (`gitdir: /repo/.git/worktrees/name`)
// and returns the main repository's directory name.
func repoNameFromGitFile(gitPath string) string {
	raw, err := os.ReadFile(gitPath)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(raw))
	const prefix = "gitdir:"
	if !strings.HasPrefix(line, prefix) {
		return ""
	}
	gitdir := strings.TrimSpace(strings.TrimPrefix(line, prefix))
	if gitdir == "" {
		return ""
	}
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(filepath.Dir(gitPath), gitdir)
	}
	gitdir = filepath.Clean(gitdir)
	for dir := gitdir; ; dir = filepath.Dir(dir) {
		if filepath.Base(dir) == ".git" {
			return filepath.Base(filepath.Dir(dir))
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
	}
}
