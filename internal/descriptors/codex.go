package descriptors

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/bberka/agentpassage/internal/procutil"
)

const legacyWarning = "Legacy Codex adapter may hide models. Run apx install codex."
const codexPackage = "@agentclientprotocol/codex-acp"
const codexVersion = "2.14.0"

// Manage only the registry adapter. User descriptors own their install commands.
func (d ACPDescriptor) ManagedCodex() bool {
	return d.RegistryID == "codex-acp" && d.ID == "codex" && d.SourcePath == "" && d.InstallPackage == codexPackage && len(d.InstallCmd) == 0
}

func codexDir(dataDir string) string {
	return filepath.Join(dataDir, "bin", "codex", codexVersion)
}

func codexLauncher(dir string) (string, error) {
	return exec.LookPath(filepath.Join(dir, "node_modules", ".bin", "codex-acp"))
}

func (r *Registry) managedLauncher(d ACPDescriptor) string {
	if r.dataDir != "" && d.ManagedCodex() {
		p, err := codexLauncher(codexDir(r.dataDir))
		if err == nil {
			return p
		}
	}
	return ""
}

// Inspect the selected npm shim or symlink. Both packages can coexist on PATH.
func legacyCodex(path string) bool {
	const legacy = "@zed-industries/codex-acp/"
	if target, err := filepath.EvalSymlinks(path); err == nil && strings.Contains(filepath.ToSlash(target), legacy) {
		return true
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 8192))
	return err == nil && strings.Contains(strings.ReplaceAll(string(b), `\`, "/"), legacy)
}

func (r *Registry) AdapterWarning(id string) string {
	d, ok := r.GetACP(id)
	if !ok || !d.ManagedCodex() {
		return ""
	}
	if p, found := r.FindLocalBinary(d); found && legacyCodex(p) {
		return legacyWarning
	}
	return ""
}

// Publish the private adapter only after npm succeeds and creates its launcher.
func InstallCodex(ctx context.Context, dataDir string) error {
	if dataDir == "" {
		return fmt.Errorf("missing apx data directory")
	}
	dest := codexDir(dataDir)
	if _, err := codexLauncher(dest); err == nil {
		return nil
	}
	parent := filepath.Dir(dest)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(parent, "install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	cmd := procutil.HideWindow(exec.CommandContext(ctx, "npm", "install", "--prefix", stage, "--global=false", "--no-save", "--no-audit", "--no-fund", codexPackage+"@"+codexVersion))
	cmd.Dir = stage
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("install private Codex adapter with npm: %w", err)
	}
	if _, err := codexLauncher(stage); err != nil {
		return fmt.Errorf("missing Codex launcher: %w", err)
	}
	return os.Rename(stage, dest)
}
