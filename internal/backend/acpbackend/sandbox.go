package acpbackend

import (
	"strconv"
	"strings"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/sandbox"
)

// sandboxAgents are the agents checked to start and open a session inside the
// sandbox. Others need paths nobody has mapped yet.
var sandboxAgents = map[string]bool{"claude": true, "codex": true}

// sandboxKey changes when an account's sandbox settings do, so a running
// process started under other rules is replaced instead of reused.
// use_host_profile is one of them: a sandboxed account may not use the host
// profile, and reusing its process would skip that refusal.
func sandboxKey(acct config.AccountConfig) string {
	if acct.Sandbox == "" {
		return ""
	}
	return strings.Join([]string{
		string(acct.Sandbox),
		strings.Join(acct.SandboxFolders, "\x00"),
		strings.Join(acct.SandboxReadFolders, "\x00"),
		strconv.FormatBool(acct.UseHostProfile),
	}, "\x01")
}

// sandboxCommand returns the command and extra environment that start the
// account's agent. Without a sandbox setting that is argv itself. With one,
// the agent can write its profile and the account's folders, read the system
// folders, its own runtime and the account's read-only folders, and nothing
// else. An error means the agent must not be started.
func sandboxCommand(acct config.AccountConfig, dataDir, profileDir string, argv []string) ([]string, []string, error) {
	if acct.Sandbox == "" {
		return argv, nil, nil
	}
	if !sandboxAgents[acct.Backend] {
		return nil, nil, backend.SandboxUnsupported(acct)
	}
	if acct.UseHostProfile || profileDir == "" {
		return nil, nil, backend.SandboxRefusal("account %q cannot be sandboxed while it uses your own agent profile; turn off use_host_profile or remove its sandbox setting", acct.Name)
	}
	wrapped, env, err := sandbox.AgentCommand(string(acct.Sandbox), dataDir, profileDir, acct.SandboxFolders, acct.SandboxReadFolders, argv)
	if err != nil {
		return nil, nil, backend.SandboxRefusal("account %q: %v", acct.Name, err)
	}
	return wrapped, env, nil
}

// sandboxFolder checks a session's working folder against the account's
// allowed folders. The agent process serves every session of the account, so
// its rules are fixed when it starts and cannot follow a new folder.
func sandboxFolder(acct config.AccountConfig, cwd string) error {
	if acct.Sandbox == "" {
		return nil
	}
	folders := sandbox.ExpandPaths(acct.SandboxFolders)
	if len(folders) == 0 {
		return backend.SandboxRefusal("account %q is sandboxed but has no sandbox_folders; list the folders it may work in", acct.Name)
	}
	if !sandbox.Inside(cwd, folders) {
		return backend.SandboxRefusal("folder %s is outside the sandbox_folders of account %q; add it there or use another account", cwd, acct.Name)
	}
	return nil
}
