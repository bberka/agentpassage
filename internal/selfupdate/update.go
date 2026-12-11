package selfupdate

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/procutil"
)

const (
	DefaultRepo       = "bberka/agentpassage"
	DefaultBranch     = "main"
	defaultAPIBaseURL = "https://api.github.com"
	defaultGitBaseURL = "https://github.com"
	commitLdflagPkg   = "github.com/bberka/agentpassage/internal/gateway.Commit"
)

// CommitInfo describes the latest commit on the target branch.
type CommitInfo struct {
	SHA      string
	ShortSHA string
	Subject  string
	Date     string
}

// SameCommit reports whether current and remote refer to the same git commit.
// Empty or too-short hashes return false so unknown builds can still update.
func SameCommit(current, remote string) bool {
	c := strings.ToLower(strings.TrimSpace(current))
	r := strings.ToLower(strings.TrimSpace(remote))
	if len(c) < 7 || len(r) < 7 {
		return false
	}
	return strings.HasPrefix(r, c) || strings.HasPrefix(c, r)
}

// ShortSHA returns up to 7 characters of a commit hash.
func ShortSHA(sha string) string {
	sha = strings.TrimSpace(sha)
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// CheckLatest fetches the latest commit on repo@branch. It queries the GitHub
// commits API first so it can include the commit subject, and falls back to
// `git ls-remote` if the API request fails (for example due to rate limiting).
func CheckLatest(ctx context.Context, client *http.Client, apiBaseURL, repo, branch string) (CommitInfo, error) {
	if repo == "" {
		repo = DefaultRepo
	}
	if branch == "" {
		branch = DefaultBranch
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	useDefaultAPI := apiBaseURL == ""
	if useDefaultAPI {
		apiBaseURL = defaultAPIBaseURL
	}

	info, apiErr := checkLatestGitHubAPI(ctx, client, strings.TrimRight(apiBaseURL, "/"), repo, branch)
	if apiErr == nil {
		return info, nil
	}

	// Only fall back to git ls-remote when talking to real GitHub.
	if useDefaultAPI {
		if gitInfo, gitErr := checkLatestGitLSRemote(ctx, defaultGitBaseURL+"/"+repo+".git", branch); gitErr == nil {
			return gitInfo, nil
		}
	}
	return CommitInfo{}, apiErr
}

func checkLatestGitHubAPI(ctx context.Context, client *http.Client, apiBaseURL, repo, branch string) (CommitInfo, error) {
	url := fmt.Sprintf("%s/repos/%s/commits/%s", apiBaseURL, repo, branch)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return CommitInfo{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "apx-selfupdate")

	resp, err := client.Do(req)
	if err != nil {
		return CommitInfo{}, fmt.Errorf("check latest commit: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		msg := strings.TrimSpace(string(body))
		if msg != "" {
			return CommitInfo{}, fmt.Errorf("GitHub API returned %d: %s", resp.StatusCode, msg)
		}
		return CommitInfo{}, fmt.Errorf("GitHub API returned %d", resp.StatusCode)
	}

	var payload struct {
		SHA    string `json:"sha"`
		Commit struct {
			Message   string `json:"message"`
			Committer struct {
				Date string `json:"date"`
			} `json:"committer"`
		} `json:"commit"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return CommitInfo{}, fmt.Errorf("decode GitHub commit response: %w", err)
	}
	sha := strings.TrimSpace(payload.SHA)
	if sha == "" {
		return CommitInfo{}, errors.New("GitHub API returned an empty commit SHA")
	}
	subject := strings.TrimSpace(payload.Commit.Message)
	if idx := strings.IndexByte(subject, '\n'); idx >= 0 {
		subject = strings.TrimSpace(subject[:idx])
	}
	return CommitInfo{
		SHA:      sha,
		ShortSHA: ShortSHA(sha),
		Subject:  subject,
		Date:     strings.TrimSpace(payload.Commit.Committer.Date),
	}, nil
}

func checkLatestGitLSRemote(ctx context.Context, repoURL, branch string) (CommitInfo, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return CommitInfo{}, err
	}
	cmd := procutil.HideWindow(exec.CommandContext(ctx, "git", "ls-remote", repoURL, "refs/heads/"+branch))
	out, err := cmd.Output()
	if err != nil {
		return CommitInfo{}, fmt.Errorf("git ls-remote failed: %w", err)
	}
	fields := strings.Fields(strings.TrimSpace(string(out)))
	if len(fields) == 0 || len(fields[0]) < 7 {
		return CommitInfo{}, fmt.Errorf("branch %q not found on remote", branch)
	}
	sha := fields[0]
	return CommitInfo{
		SHA:      sha,
		ShortSHA: ShortSHA(sha),
	}, nil
}

// FetchSource downloads repo@branch into destDir using git clone when git is
// available, or the GitHub tarball archive otherwise. It returns the short
// commit hash when known.
func FetchSource(ctx context.Context, client *http.Client, repo, branch, destDir string) (string, error) {
	if repo == "" {
		repo = DefaultRepo
	}
	if branch == "" {
		branch = DefaultBranch
	}
	if _, err := exec.LookPath("git"); err == nil {
		repoURL := fmt.Sprintf("%s/%s.git", defaultGitBaseURL, repo)
		cmd := procutil.HideWindow(exec.CommandContext(ctx, "git", "clone", "--depth", "1", "--branch", branch, repoURL, destDir))
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("git clone failed: %s (%w)", strings.TrimSpace(string(out)), err)
		}
		revOut, err := procutil.HideWindow(exec.CommandContext(ctx, "git", "-C", destDir, "rev-parse", "--short", "HEAD")).Output()
		if err != nil {
			return "", nil
		}
		return strings.TrimSpace(string(revOut)), nil
	}

	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute}
	}
	tarURL := fmt.Sprintf("%s/%s/archive/refs/heads/%s.tar.gz", defaultGitBaseURL, repo, branch)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tarURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "apx-selfupdate")

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("download source archive: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download source archive: HTTP %d", resp.StatusCode)
	}
	if err := ExtractTarGz(resp.Body, destDir); err != nil {
		return "", fmt.Errorf("extract source archive: %w", err)
	}
	return "", nil
}

// ExtractTarGz extracts a gzipped tar archive into destDir, stripping the
// top-level directory component (matching GitHub's archive layout) and
// rejecting any path traversal entries.
func ExtractTarGz(r io.Reader, destDir string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer gz.Close()

	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(absDest, 0o755); err != nil {
		return err
	}

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}

		// Strip the single top-level directory from GitHub tarballs.
		clean := filepath.ToSlash(strings.TrimPrefix(hdr.Name, "./"))
		_, after, ok := strings.Cut(clean, "/")
		if !ok {
			continue
		}
		rel := strings.TrimPrefix(after, "/")
		if rel == "" {
			continue
		}

		target := filepath.Join(absDest, filepath.FromSlash(rel))
		relCheck, err := filepath.Rel(absDest, target)
		if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
			return fmt.Errorf("invalid archive path %q", hdr.Name)
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(hdr.Mode) & 0o777
			if mode == 0 {
				mode = 0o644
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(f, tr)
			closeErr := f.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
		}
	}
	return nil
}

// BuildBinary compiles ./cmd/apx inside srcDir into outPath with the commit
// hash embedded via -ldflags.
func BuildBinary(ctx context.Context, srcDir, outPath, commit string) error {
	if _, err := exec.LookPath("go"); err != nil {
		return errors.New("go (1.24+) is required to build apx from source; install from https://go.dev/dl/")
	}
	ldflags := "-s -w"
	if commit != "" {
		ldflags += " -X " + commitLdflagPkg + "=" + commit
	}
	cmd := procutil.HideWindow(exec.CommandContext(ctx, "go", "build", "-trimpath", "-buildvcs=false", "-ldflags="+ldflags, "-o", outPath, "./cmd/apx"))
	cmd.Dir = srcDir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build failed: %s (%w)", strings.TrimSpace(string(out)), err)
	}
	return nil
}

// VerifyBinary checks that the newly built binary runs and can load the
// current configuration before installing it over the live binary.
func VerifyBinary(ctx context.Context, binPath string) (string, error) {
	vOut, err := procutil.HideWindow(exec.CommandContext(ctx, binPath, "version")).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("new binary failed `apx version`: %s (%w)", strings.TrimSpace(string(vOut)), err)
	}
	if lOut, err := procutil.HideWindow(exec.CommandContext(ctx, binPath, "list", "--json")).CombinedOutput(); err != nil {
		return "", fmt.Errorf("new binary failed to load config (`apx list`): %s (%w)", strings.TrimSpace(string(lOut)), err)
	}
	return strings.TrimSpace(string(vOut)), nil
}

// ReplaceBinary installs newBinPath over targetPath safely across platforms.
// It stages the file in targetPath's directory first so the final rename is on
// the same filesystem. On Windows, the running binary is renamed to a .old
// backup before moving the new binary into place.
func ReplaceBinary(newBinPath, targetPath string) error {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("prepare install directory: %w", err)
	}

	staged, err := stageFileInDir(newBinPath, dir, filepath.Base(targetPath)+".new-*")
	if err != nil {
		return fmt.Errorf("stage new binary: %w", err)
	}
	defer func() {
		if staged != "" {
			_ = os.Remove(staged)
		}
	}()

	if runtime.GOOS != "windows" {
		if err := os.Chmod(staged, 0o755); err != nil {
			return fmt.Errorf("chmod staged binary: %w", err)
		}
		if err := os.Rename(staged, targetPath); err != nil {
			return fmt.Errorf("replace %s: %w", targetPath, err)
		}
		staged = ""
		return nil
	}

	return replaceWindowsBinary(staged, targetPath, &staged)
}

func replaceWindowsBinary(staged, targetPath string, stagedPtr *string) error {
	_, statErr := os.Stat(targetPath)
	if errors.Is(statErr, os.ErrNotExist) {
		if err := os.Rename(staged, targetPath); err != nil {
			return fmt.Errorf("install %s: %w", targetPath, err)
		}
		*stagedPtr = ""
		return nil
	}
	if statErr != nil {
		return statErr
	}

	backup := targetPath + ".old"
	if err := os.Remove(backup); err != nil && !errors.Is(err, os.ErrNotExist) {
		// Previous .old may still be locked by an older process; pick a unique name.
		backup = fmt.Sprintf("%s.old.%d", targetPath, os.Getpid())
		_ = os.Remove(backup)
	}

	if err := os.Rename(targetPath, backup); err != nil {
		return fmt.Errorf("move current binary aside (%s -> %s): %w", targetPath, backup, err)
	}
	if err := os.Rename(staged, targetPath); err != nil {
		// Roll back so the installation is not left without a binary.
		_ = os.Rename(backup, targetPath)
		return fmt.Errorf("install new binary to %s: %w", targetPath, err)
	}
	*stagedPtr = ""
	// Best-effort cleanup; expected to fail if the current process is running from it.
	_ = os.Remove(backup)
	return nil
}

func stageFileInDir(srcPath, dir, pattern string) (string, error) {
	src, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	defer src.Close()

	dst, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	dstPath := dst.Name()
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		_ = os.Remove(dstPath)
		return "", err
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(dstPath)
		return "", err
	}
	return dstPath, nil
}
