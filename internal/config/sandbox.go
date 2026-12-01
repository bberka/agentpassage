package config

import (
	"fmt"

	"github.com/bberka/agentpassage/internal/sandbox"
)

// SandboxMode is an account's sandbox setting: "" (off), "landlock" or
// "bwrap". Any other value fails the config load, so a typo cannot leave an
// account unprotected without anyone noticing.
type SandboxMode string

func (m *SandboxMode) UnmarshalText(text []byte) error {
	s := string(text)
	if !sandbox.ValidMode(s) {
		return fmt.Errorf("unknown sandbox %q (use %q, %q, or leave it out)", s, sandbox.ModeLandlock, sandbox.ModeBwrap)
	}
	*m = SandboxMode(s)
	return nil
}

// SandboxNetwork is an account's sandbox_network setting: "" (the host's
// network), "proxy" or "none". Any other value fails the config load, for
// the reason an unknown sandbox does.
type SandboxNetwork string

func (n *SandboxNetwork) UnmarshalText(text []byte) error {
	s := string(text)
	if !sandbox.ValidNetwork(s) {
		return fmt.Errorf("unknown sandbox_network %q (use %q, %q, or leave it out)", s, sandbox.NetworkProxy, sandbox.NetworkNone)
	}
	*n = SandboxNetwork(s)
	return nil
}
