//go:build !windows

package acpbridge

import (
	"errors"
	"syscall"
)

func harnessProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
