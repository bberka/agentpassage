//go:build windows

package procutil

import (
	"os/exec"
	"syscall"
)

// createNoWindow is the Windows CREATE_NO_WINDOW process creation flag.
const createNoWindow = 0x08000000

// HideWindow configures cmd so spawning a background console-subsystem child
// process on Windows does not flash a visible console window. When cmd points
// to a standard Windows .cmd/.bat wrapper shim (such as an npm launcher), it
// also unwraps the shim to invoke the underlying executable directly so no
// intermediate cmd.exe process is spawned.
func HideWindow(cmd *exec.Cmd) *exec.Cmd {
	if cmd == nil {
		return nil
	}
	unwrapCmdShim(cmd)
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= createNoWindow
	return cmd
}

func unwrapCmdShim(cmd *exec.Cmd) {
	if cmd.Err != nil || cmd.Path == "" {
		return
	}
	exe, prefixArgs, ok := ResolveShim(cmd.Path)
	if !ok {
		return
	}
	var rest []string
	if len(cmd.Args) > 1 {
		rest = cmd.Args[1:]
	}
	args := make([]string, 0, 1+len(prefixArgs)+len(rest))
	args = append(args, exe)
	args = append(args, prefixArgs...)
	args = append(args, rest...)
	cmd.Path = exe
	cmd.Args = args
}
