//go:build windows

package procutil

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
)

func TestHideWindowSetsWindowsFlags(t *testing.T) {
	cmd := exec.Command("cmd.exe", "/c", "echo ok")
	got := HideWindow(cmd)
	if got != cmd {
		t.Fatalf("HideWindow returned different cmd pointer")
	}
	if cmd.SysProcAttr == nil {
		t.Fatal("SysProcAttr is nil")
	}
	if !cmd.SysProcAttr.HideWindow {
		t.Error("HideWindow = false, want true")
	}
	if cmd.SysProcAttr.CreationFlags&createNoWindow == 0 {
		t.Errorf("CreationFlags = %#x, missing CREATE_NO_WINDOW (%#x)", cmd.SysProcAttr.CreationFlags, createNoWindow)
	}
}

func TestHideWindowPreservesExistingSysProcAttr(t *testing.T) {
	const existingFlag = 0x00000200 // CREATE_NEW_PROCESS_GROUP
	cmd := exec.Command("cmd.exe", "/c", "echo ok")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: existingFlag}

	HideWindow(cmd)

	if cmd.SysProcAttr.CreationFlags&existingFlag == 0 {
		t.Errorf("existing flag %#x was cleared: got %#x", existingFlag, cmd.SysProcAttr.CreationFlags)
	}
	if cmd.SysProcAttr.CreationFlags&createNoWindow == 0 {
		t.Errorf("CREATE_NO_WINDOW not set: got %#x", cmd.SysProcAttr.CreationFlags)
	}
	if !cmd.SysProcAttr.HideWindow {
		t.Error("HideWindow = false, want true")
	}
}

func TestHideWindowUnwrapsNpmCmdShim(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "node_modules", "pkg", "cli.js")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("// cli\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	nodeExe := filepath.Join(dir, "node.exe")
	if err := os.WriteFile(nodeExe, []byte("exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(dir, "codex-acp.cmd")
	content := "@ECHO off\r\n" +
		"endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & \"%_prog%\"  \"%dp0%\\node_modules\\pkg\\cli.js\" %*\r\n"
	if err := os.WriteFile(shim, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := HideWindow(exec.Command(shim, "--stdio", "--flag"))
	if cmd.Path != nodeExe {
		t.Fatalf("cmd.Path = %q, want %q", cmd.Path, nodeExe)
	}
	wantArgs := []string{nodeExe, script, "--stdio", "--flag"}
	if !reflect.DeepEqual(cmd.Args, wantArgs) {
		t.Fatalf("cmd.Args = %v, want %v", cmd.Args, wantArgs)
	}
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.HideWindow || cmd.SysProcAttr.CreationFlags&createNoWindow == 0 {
		t.Fatalf("expected hidden window flags on unwrapped cmd, got %+v", cmd.SysProcAttr)
	}
}

func TestHideWindowKeepsCustomCmdShimAsFallback(t *testing.T) {
	dir := t.TempDir()
	shim := filepath.Join(dir, "custom.cmd")
	content := "@echo off\r\nSET CUSTOM=1\r\necho hello %*\r\n"
	if err := os.WriteFile(shim, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := HideWindow(exec.Command(shim, "arg1"))
	if cmd.Path != shim {
		t.Fatalf("cmd.Path = %q, want %q (fallback)", cmd.Path, shim)
	}
	wantArgs := []string{shim, "arg1"}
	if !reflect.DeepEqual(cmd.Args, wantArgs) {
		t.Fatalf("cmd.Args = %v, want %v", cmd.Args, wantArgs)
	}
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.HideWindow || cmd.SysProcAttr.CreationFlags&createNoWindow == 0 {
		t.Fatalf("expected hidden window flags on fallback cmd, got %+v", cmd.SysProcAttr)
	}
}
