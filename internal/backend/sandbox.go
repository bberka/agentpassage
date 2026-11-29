package backend

import (
	"fmt"

	"github.com/bberka/agentpassage/internal/config"
)

// SandboxRefusal is the error for an agent apx will not start, or a session it
// will not open, because the account's sandbox setting cannot be honoured. It
// goes to the caller as is and does not count against the account's health.
func SandboxRefusal(format string, args ...any) error {
	return &BackendError{Kind: ErrKindClient, StatusCode: 400, Message: fmt.Sprintf(format, args...), Plain: true}
}

// SandboxUnsupported refuses an account whose agent has no sandbox support.
func SandboxUnsupported(acct config.AccountConfig) error {
	return SandboxRefusal("sandbox not supported for this agent yet: account %q runs %s, and only Claude ACP accounts can be sandboxed; remove its sandbox setting to use it", acct.Name, acct.Backend)
}
