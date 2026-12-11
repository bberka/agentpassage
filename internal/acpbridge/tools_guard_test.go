package acpbridge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
)

// guardFixture isolates HOME/USERPROFILE and the data dir in temp dirs so the
// tests never touch the real user or apx data directories.
type guardFixture struct {
	home    string
	dataDir string
	cwd     string
}

func newGuardFixture(t *testing.T) guardFixture {
	t.Helper()
	root := t.TempDir()
	f := guardFixture{
		home:    filepath.Join(root, "home"),
		dataDir: filepath.Join(root, "apxdata"),
		cwd:     filepath.Join(root, "workspace"),
	}
	for _, d := range []string{f.home, f.dataDir, f.cwd} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", f.home)
	t.Setenv("USERPROFILE", f.home)
	return f
}

func (f guardFixture) runtime(permMode string) *toolRuntime {
	return &toolRuntime{
		sessionID:   "s",
		cwd:         f.cwd,
		dataDir:     f.dataDir,
		permMode:    permMode,
		allowAlways: map[string]bool{},
		notify:      func(string, any) {},
	}
}

func writeFileT(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestResolvePathDeniesDataDir(t *testing.T) {
	f := newGuardFixture(t)
	rt := f.runtime(config.PermAsk)
	secret := filepath.Join(f.dataDir, "secrets.json")
	if _, err := rt.resolvePath(secret); err == nil {
		t.Fatal("expected data dir file to be denied")
	}
	if _, err := rt.resolvePath(f.dataDir); err == nil {
		t.Fatal("expected data dir itself to be denied")
	}
	// A not-yet-existing file inside the data dir is also denied.
	if _, err := rt.resolvePath(filepath.Join(f.dataDir, "new", "x.toml")); err == nil {
		t.Fatal("expected new file under data dir to be denied")
	}
}

func TestResolvePathDeniesCredentialDirs(t *testing.T) {
	f := newGuardFixture(t)
	rt := f.runtime(config.PermAsk)
	dirs := []string{
		".ssh", ".claude", ".codex", ".gemini", ".grok", ".pi",
		filepath.Join(".local", "share", "opencode"), ".aws", ".gnupg",
	}
	for _, d := range dirs {
		target := filepath.Join(f.home, d, "key")
		if _, err := rt.resolvePath(target); err == nil {
			t.Errorf("expected %s to be denied", target)
		}
	}
}

func TestResolvePathAllowsWorkspaceAndSimilarNames(t *testing.T) {
	f := newGuardFixture(t)
	rt := f.runtime(config.PermAsk)
	ok := []string{
		filepath.Join(f.cwd, "main.go"),
		"notes.txt",
		// A sibling whose name only shares a prefix with a protected dir.
		filepath.Join(f.home, ".sshfoo", "x"),
		filepath.Join(f.home, "projects", "app.go"),
	}
	for _, p := range ok {
		if _, err := rt.resolvePath(p); err != nil {
			t.Errorf("expected %s to be allowed, got %v", p, err)
		}
	}
	// The data dir name as a prefix of another directory is not protected.
	sibling := f.dataDir + "-other"
	if _, err := rt.resolvePath(filepath.Join(sibling, "f")); err != nil {
		t.Errorf("sibling of data dir should be allowed: %v", err)
	}
}

func TestResolvePathDeniesSymlinkEscape(t *testing.T) {
	f := newGuardFixture(t)
	rt := f.runtime(config.PermAsk)

	// Symlink inside the workspace pointing at the data dir.
	link := filepath.Join(f.cwd, "link-to-data")
	if err := os.Symlink(f.dataDir, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := rt.resolvePath(filepath.Join(link, "secrets.json")); err == nil {
		t.Fatal("expected symlink into data dir to be denied")
	}

	// Symlink to a credential directory.
	sshDir := filepath.Join(f.home, ".ssh")
	writeFileT(t, filepath.Join(sshDir, "id_rsa"), "PRIVATE")
	sshLink := filepath.Join(f.cwd, "ssh-link")
	if err := os.Symlink(sshDir, sshLink); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.resolvePath(filepath.Join(sshLink, "id_rsa")); err == nil {
		t.Fatal("expected symlink into ~/.ssh to be denied")
	}

	// A file symlink pointing at a protected file.
	fileLink := filepath.Join(f.cwd, "key-link")
	if err := os.Symlink(filepath.Join(sshDir, "id_rsa"), fileLink); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.resolvePath(fileLink); err == nil {
		t.Fatal("expected file symlink to protected file to be denied")
	}
}

func TestReadFileDeniesSensitiveAcrossModes(t *testing.T) {
	f := newGuardFixture(t)
	secret := filepath.Join(f.dataDir, "secrets.json")
	writeFileT(t, secret, `{"key":"x"}`)
	for _, mode := range []string{config.PermAsk, config.PermAutoApprove, config.PermDeny, ""} {
		rt := f.runtime(mode)
		if _, err := rt.readFile(t.Context(), secret, 0, 0); err == nil {
			t.Errorf("mode %q: expected read of data dir file to fail", mode)
		}
	}
}

func TestReadFileAllowedInWorkspaceForAskAndAuto(t *testing.T) {
	f := newGuardFixture(t)
	writeFileT(t, filepath.Join(f.cwd, "a.txt"), "hello")
	for _, mode := range []string{config.PermAsk, config.PermAutoApprove} {
		rt := f.runtime(mode)
		out, err := rt.readFile(t.Context(), "a.txt", 0, 0)
		if err != nil {
			t.Fatalf("mode %q: workspace read failed: %v", mode, err)
		}
		if out != "hello" {
			t.Fatalf("mode %q: got %q", mode, out)
		}
	}
}

func TestAuthorizeReadSearchHonorsDeny(t *testing.T) {
	f := newGuardFixture(t)
	tc := backend.ToolCall{ID: "1", Name: "read_file"}

	deny := f.runtime(config.PermDeny)
	if deny.authorize(t.Context(), tc, "read", "read") {
		t.Error("read should be denied when permMode is deny")
	}
	if deny.authorize(t.Context(), backend.ToolCall{ID: "2", Name: "search_files"}, "search", "search") {
		t.Error("search should be denied when permMode is deny")
	}

	for _, mode := range []string{config.PermAsk, config.PermAutoApprove, ""} {
		rt := f.runtime(mode)
		if !rt.authorize(t.Context(), tc, "read", "read") {
			t.Errorf("mode %q: read should stay allowed", mode)
		}
		if !rt.authorize(t.Context(), tc, "search", "search") {
			t.Errorf("mode %q: search should stay allowed", mode)
		}
	}
}

func TestExecuteDeniedReadDoesNotRun(t *testing.T) {
	f := newGuardFixture(t)
	writeFileT(t, filepath.Join(f.cwd, "a.txt"), "hello")
	rt := f.runtime(config.PermDeny)
	out := rt.execute(t.Context(), backend.ToolCall{
		ID: "1", Name: "read_file", Arguments: `{"path":"a.txt"}`,
	})
	if out != "Permission denied." {
		t.Fatalf("expected denial, got %q", out)
	}
}

func TestListDirDeniesSensitive(t *testing.T) {
	f := newGuardFixture(t)
	writeFileT(t, filepath.Join(f.dataDir, "secrets.json"), "{}")
	rt := f.runtime(config.PermAsk)
	if _, err := rt.listDir(f.dataDir); err == nil {
		t.Fatal("list_dir on data dir should be denied")
	}
	if _, err := rt.listDir(filepath.Join(f.home, ".ssh")); err == nil {
		t.Fatal("list_dir on ~/.ssh should be denied")
	}
}

func TestSearchFilesSkipsSensitiveContent(t *testing.T) {
	f := newGuardFixture(t)
	writeFileT(t, filepath.Join(f.cwd, "code.go"), "needle in workspace\n")
	writeFileT(t, filepath.Join(f.dataDir, "secrets.json"), "needle secret\n")
	writeFileT(t, filepath.Join(f.home, ".ssh", "id_rsa"), "needle private\n")

	rt := f.runtime(config.PermAsk)

	// Searching the workspace must not surface data dir or ~/.ssh content.
	out, err := rt.searchFiles("needle", f.cwd)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "code.go") {
		t.Fatalf("workspace match missing: %q", out)
	}
	if strings.Contains(out, "secret") || strings.Contains(out, "private") {
		t.Fatalf("sensitive content leaked: %q", out)
	}

	// Searching from a parent that contains the protected dirs must skip them.
	out, err = rt.searchFiles("needle", f.home)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "private") || strings.Contains(out, "secret") {
		t.Fatalf("sensitive content leaked from home walk: %q", out)
	}

	// Direct search of a protected root is refused.
	if _, err := rt.searchFiles("needle", f.dataDir); err == nil {
		t.Fatal("search rooted at data dir should be denied")
	}
}

func TestSearchFilesSkipsSymlinkToSensitiveFile(t *testing.T) {
	f := newGuardFixture(t)
	writeFileT(t, filepath.Join(f.home, ".ssh", "id_rsa"), "needle private\n")
	if err := os.Symlink(filepath.Join(f.home, ".ssh", "id_rsa"), filepath.Join(f.cwd, "k")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	rt := f.runtime(config.PermAsk)
	out, err := rt.searchFiles("needle", f.cwd)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "private") {
		t.Fatalf("symlinked sensitive file leaked: %q", out)
	}
}

func TestResolvePathWithoutDataDirStillProtectsHome(t *testing.T) {
	f := newGuardFixture(t)
	rt := f.runtime(config.PermAsk)
	rt.dataDir = ""
	if _, err := rt.resolvePath(filepath.Join(f.home, ".aws", "credentials")); err == nil {
		t.Fatal("credential dirs must be denied even without a data dir")
	}
	if _, err := rt.resolvePath(filepath.Join(f.cwd, "ok.txt")); err != nil {
		t.Fatalf("workspace path should be allowed: %v", err)
	}
}
