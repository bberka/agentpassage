//go:build !windows

package httpbackend

import (
	"os/exec"
	"syscall"
)

// ownProcessGroup keeps a start command out of apx's process group, so a
// Ctrl+C in apx's terminal reaches it only through Close.
func ownProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// terminate asks the command and what it started in its group to stop.
func terminate(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
}
