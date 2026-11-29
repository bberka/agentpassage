package connect

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// Grok installs `agent`; Cursor is detected only from `cursor-agent` (or the Cursor IDE).
func TestCursorConnectTargetIgnoresAgentBinary(t *testing.T) {
	home := t.TempDir()
	bin := t.TempDir()
	name := "agent"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PATH", bin)

	for _, tg := range ListTargets() {
		if tg.ID == "cursor" && tg.Detected {
			t.Fatal("Cursor detected from a bare `agent` binary")
		}
	}
}
