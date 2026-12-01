package acpbackend

import (
	"strconv"
	"strings"

	"github.com/bberka/agentpassage/internal/config"
)

// sandboxKey changes when an account's sandbox settings do, so a running
// process started under other rules is replaced instead of reused.
// use_host_profile is one of them: a sandboxed account may not use the host
// profile, and reusing its process would skip that refusal.
func sandboxKey(acct config.AccountConfig) string {
	if acct.Sandbox == "" && acct.SandboxNetwork == "" {
		return ""
	}
	return strings.Join([]string{
		string(acct.Sandbox),
		strings.Join(acct.SandboxFolders, "\x00"),
		strings.Join(acct.SandboxReadFolders, "\x00"),
		string(acct.SandboxNetwork),
		strconv.FormatBool(acct.UseHostProfile),
	}, "\x01")
}

// workerKey changes when a running agent must be replaced: with the sandbox
// settings, and with the shared paths its rules were built from.
func workerKey(acct config.AccountConfig, shared []string) string {
	if acct.Sandbox == "" && acct.SandboxNetwork == "" {
		return ""
	}
	return sandboxKey(acct) + "\x01" + strings.Join(shared, "\x00")
}
