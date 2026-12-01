package backend

import (
	"fmt"
	"os"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/hostmcp"
	"github.com/bberka/agentpassage/internal/sandbox"
	"github.com/bberka/agentpassage/internal/sharing"
	"github.com/bberka/agentpassage/internal/skills"
)

// SandboxRefusal is the error for an agent apx will not start, or a session it
// will not open, because the account's sandbox setting cannot be honoured. It
// goes to the caller as is and does not count against the account's health.
func SandboxRefusal(format string, args ...any) error {
	return &BackendError{Kind: ErrKindClient, StatusCode: 400, Message: fmt.Sprintf(format, args...), Plain: true}
}

// SandboxStart is where one start of a sandboxed agent runs.
type SandboxStart struct {
	DataDir    string
	ProfileDir string
	// Dir is where the agent starts. Empty means its profile.
	Dir string
	// Shared are the paths from SandboxShared.
	Shared []string
}

// SandboxCommand returns the command and extra environment that start the
// account's agent. Without a sandbox setting that is argv itself. With one,
// the agent can write its profile and the account's folders, read the system
// folders, its own runtime, the account's read-only folders and what apx
// shares with it, and nothing else. An error means the agent must not be
// started.
func SandboxCommand(acct config.AccountConfig, start SandboxStart, argv []string) ([]string, []string, error) {
	if err := SandboxCheck(acct, argv); err != nil {
		return nil, nil, err
	}
	if acct.Sandbox == "" {
		return argv, nil, nil
	}
	if start.ProfileDir == "" {
		return nil, nil, SandboxRefusal("account %q has no profile folder of its own to keep its sandboxed agent in", acct.Name)
	}
	wrapped, env, err := sandbox.AgentCommand(sandbox.Agent{
		Mode:        string(acct.Sandbox),
		DataDir:     start.DataDir,
		ProfileDir:  start.ProfileDir,
		Folders:     acct.SandboxFolders,
		ReadFolders: acct.SandboxReadFolders,
		Shared:      start.Shared,
		Dir:         start.Dir,
		Network:     string(acct.SandboxNetwork),
	}, argv)
	if err != nil {
		return nil, nil, SandboxRefusal("account %q: %v", acct.Name, err)
	}
	return wrapped, env, nil
}

// SandboxCheck refuses a sandboxed account whose agent, started with argv,
// cannot be kept in a sandbox, and an account whose sandbox_network has no
// sandbox that can enforce it. Leave argv out to ask before the command is
// known.
func SandboxCheck(acct config.AccountConfig, argv []string) error {
	if acct.SandboxNetwork != "" && acct.Sandbox != sandbox.ModeBwrap {
		// Run without the limit, the agent would reach what its owner
		// believes is closed.
		return SandboxRefusal("account %q has sandbox_network = %q, which only the bwrap sandbox can enforce; set its sandbox to \"bwrap\" or remove sandbox_network. The agent was not started", acct.Name, acct.SandboxNetwork)
	}
	if acct.Sandbox == "" {
		return nil
	}
	if why := sandbox.Unsupported(acct.Backend, argv); why != "" {
		return SandboxRefusal("sandbox not supported for this agent yet: account %q runs %s, and %s; remove its sandbox setting to use it", acct.Name, acct.Backend, why)
	}
	if acct.UseHostProfile {
		return SandboxRefusal("account %q cannot be sandboxed while it uses your own agent profile; turn off use_host_profile or remove its sandbox setting", acct.Name)
	}
	return nil
}

// SandboxFolder checks the folder an agent is asked to work in against the
// account's allowed folders. The rules are fixed when the agent starts, so
// it cannot follow a session into a folder that is not listed.
func SandboxFolder(acct config.AccountConfig, cwd string) error {
	if acct.Sandbox == "" {
		return nil
	}
	folders := sandbox.ExpandPaths(acct.SandboxFolders)
	if len(folders) == 0 {
		return SandboxRefusal("account %q is sandboxed but has no sandbox_folders; list the folders it may work in", acct.Name)
	}
	if !sandbox.Inside(cwd, folders) {
		return SandboxRefusal("folder %s is outside the sandbox_folders of account %q; add it there or use another account", cwd, acct.Name)
	}
	return nil
}

// SandboxShared lists what a sandboxed account may read because the user
// shares it with every account: the folders of the skills that are switched
// on, and the files of the approved MCP servers that run as local programs.
// cwd adds the servers Claude keeps for that project. left are the paths
// that were found but would undo the sandbox, which the agent goes without.
// An account without a sandbox has nothing to list.
func SandboxShared(acct config.AccountConfig, dataDir, cwd string) (shared, left []string) {
	if acct.Sandbox == "" || acct.UseHostProfile {
		return nil, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, nil
	}
	// Unreadable choices approve no server.
	choices, _ := sharing.Load(dataDir)
	paths := skills.SharedFolders(acct.Backend, home, choices.SkillsOff)
	if servers, err := hostmcp.Load(home, acct.Backend, cwd); err == nil {
		for _, command := range hostmcp.Commands(hostmcp.Keep(servers, choices.Allows)) {
			paths = append(paths, sandbox.ServerPaths(command[0], command[1:])...)
		}
	}
	return sandbox.Shareable(dataDir, acct.SandboxFolders, paths)
}
