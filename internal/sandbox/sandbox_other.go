//go:build !linux

package sandbox

import (
	"errors"
	"runtime"
)

func available(string) error {
	return errors.New("the sandbox works on Linux only, not on " + runtime.GOOS)
}

func networkAvailable() error { return available("") }

func helperPath() (string, error) {
	return "", errors.New("the sandbox works on Linux only")
}

func bwrapScoped() bool { return false }

func processGone(int) bool { return false }

// MaybeRunHelper does nothing outside Linux.
func MaybeRunHelper() {}
