//go:build windows

package procutil

import (
	"os/exec"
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
