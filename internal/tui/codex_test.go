package tui

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestLegacyCodexRepair(t *testing.T) {
	dir := t.TempDir()
	name := "codex-acp"
	if runtime.GOOS == "windows" {
		name += ".cmd"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("node node_modules/@zed-industries/codex-acp/bin/codex-acp.js"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	app := newMenuApp(t, "1", 0)
	app.openWelcome()

	for i, d := range app.filteredDetected() {
		if d.Descriptor.ID == "codex" {
			app.detectCursor = i
			break
		}
	}
	view := stripANSI(app.View())
	for _, line := range strings.Split(view, "\n") {
		if ansi.StringWidth(line) > 120 {
			t.Fatal("row overflow")
		}
	}
	if !strings.Contains(view, "Legacy Codex") || !strings.Contains(view, "i repair") {
		t.Fatal("missing legacy warning or repair action")
	}
}
