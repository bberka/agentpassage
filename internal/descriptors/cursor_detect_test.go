package descriptors

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// writeFakeBin puts an executable called name in dir. On Windows the name gets .exe, which PATHEXT matches.
func writeFakeBin(t *testing.T, dir, name string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// Grok installs a binary called `agent`. It must not count as Cursor.
func TestCursorIsNotDetectedFromAgentBinary(t *testing.T) {
	bin := t.TempDir()
	writeFakeBin(t, bin, "agent")
	t.Setenv("PATH", bin)

	reg, _ := LoadRegistry(t.TempDir())
	cli, ok := reg.GetCLI("cursor")
	if !ok {
		t.Fatal("cursor CLI preset missing")
	}
	if cli.Binary != "cursor-agent" {
		t.Fatalf("cursor CLI binary = %q, want cursor-agent", cli.Binary)
	}
	if _, found := cli.FoundOnPath(); found {
		t.Fatal("cursor CLI found via a bare `agent` binary")
	}
	for _, d := range reg.DetectInstalled() {
		if d.Descriptor.ID == "cursor" && d.Found {
			t.Fatalf("cursor ACP detected via a bare `agent` binary: %s", d.BinaryPath)
		}
	}
}

// With cursor-agent on PATH, that is the binary apx finds and runs.
func TestCursorIsDetectedFromCursorAgentBinary(t *testing.T) {
	bin := t.TempDir()
	writeFakeBin(t, bin, "agent")
	want := writeFakeBin(t, bin, "cursor-agent")
	t.Setenv("PATH", bin)

	reg, _ := LoadRegistry(t.TempDir())
	cli, _ := reg.GetCLI("cursor")
	got, found := cli.FoundOnPath()
	if !found || got != want {
		t.Fatalf("cursor CLI FoundOnPath = %q, %v; want %q", got, found, want)
	}
	var acp *DetectedCLI
	for _, d := range reg.DetectInstalled() {
		if d.Descriptor.ID == "cursor" {
			acp = &d
		}
	}
	if acp == nil || !acp.Found || acp.BinaryPath != want {
		t.Fatalf("cursor ACP detection = %+v; want binary %q", acp, want)
	}
}
