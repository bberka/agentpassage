package clibackend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/filelock"
	"github.com/bberka/agentpassage/internal/hostmcp"
	"github.com/bberka/agentpassage/internal/sharing"
)

// hostMCP gives one CLI run the MCP servers from the user's own agent config. It
// returns the arguments to put after the binary name, the variables to add, and
// a cleanup to call once the run ends. Nothing it writes is read by a later run,
// so API requests, which share the profile, never get these servers. A failure
// is logged and the run goes on without them.
func (m *Manager) hostMCP(ctx context.Context, acct config.AccountConfig, profileDir, cwd string) (args, env []string, cleanup func()) {
	cleanup = func() {}
	warn := func(err error) {
		if m.logs != nil {
			m.logs.Warn("cli", fmt.Sprintf("share MCP servers with %s/%s: %v", acct.Backend, acct.Name, err))
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		warn(err)
		return
	}
	servers, err := hostmcp.Load(home, acct.Backend, cwd)
	if err != nil {
		warn(err)
		return
	}
	mcpURL, mcpBearer := m.builtInMCPTarget()
	servers = hostmcp.WithBuiltInHTTP(servers, mcpURL, mcpBearer)
	// Unreadable choices allow nothing.
	choices, err := sharing.Load(m.dataDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		warn(err)
	}
	servers = hostmcp.Keep(servers, choices.Allows)
	if acct.Sandbox != "" {
		servers = hostmcp.Sandboxed(servers)
	}
	data, err := hostmcp.CLIConfig(acct.Backend, servers)
	if err != nil {
		warn(err)
		return
	}
	if data == nil {
		return
	}
	if acct.Backend == "opencode" {
		return nil, []string{"OPENCODE_CONFIG_CONTENT=" + string(data)}, cleanup
	}
	// These agents have no per-run MCP flag. Their isolated profile is the only
	// place they read MCP config from, so add the servers there for this run and
	// put the file back afterwards.
	if path := profileMCPPath(acct.Backend, profileDir); path != "" {
		cleanup, err = writeProfileMCP(ctx, path, acct.Backend, data)
		if err != nil {
			warn(err)
			cleanup = func() {}
			return
		}
		if acct.Backend == "cursor" {
			// Print mode otherwise leaves configured servers waiting for approval.
			return []string{"--approve-mcps"}, nil, cleanup
		}
		return nil, nil, cleanup
	}
	// A file, because the servers can hold secrets that arguments would expose.
	suffix := ".json"
	if acct.Backend == "codex" {
		suffix = ".config.toml"
	}
	f, err := os.CreateTemp(profileDir, "apx-mcp-*"+suffix)
	if err != nil {
		warn(err)
		return
	}
	remove := func() { _ = os.Remove(f.Name()) }
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		remove()
		warn(err)
		return
	}
	if acct.Backend == "codex" {
		return []string{"-p", strings.TrimSuffix(filepath.Base(f.Name()), suffix)}, nil, remove
	}
	return []string{"--mcp-config", f.Name()}, nil, remove
}

// profileMCPPath is where an agent reads MCP servers from its isolated profile.
// It is empty for agents that take them another way.
func profileMCPPath(backend, profileDir string) string {
	switch backend {
	case "agy":
		return filepath.Join(profileDir, ".gemini", "config", "mcp_config.json")
	case "gemini":
		return filepath.Join(profileDir, ".gemini", "settings.json")
	case "cursor":
		return filepath.Join(profileDir, ".cursor", "mcp.json")
	case "grok":
		return filepath.Join(profileDir, ".grok", "config.toml")
	}
	return ""
}

// profileMCPLockPath is a stable sidecar file for the lock. The config beside it
// is rewritten, so locking the config itself would let a later run take a lock
// on a different inode.
func profileMCPLockPath(path string) string { return path + ".apx-lock" }

// lockProfileMCP waits for the profile's MCP config across goroutines and
// processes. filelock opens a fresh descriptor each time, so two goroutines
// conflict exactly like two processes.
func lockProfileMCP(ctx context.Context, path string) (func(), error) {
	// The config can sit in a subdirectory the agent profile has not made yet.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	for {
		release, err := filelock.Acquire(profileMCPLockPath(path), time.Second)
		if err == nil {
			return release, nil
		}
		if !errors.Is(err, filelock.ErrBusy) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// writeProfileMCP merges data into the config file at path and returns a cleanup
// that restores the file as it was. The lock is held for the whole run, so a
// second host run on the same account waits instead of backing up and restoring
// over this one. A crash would leave the servers in the profile, so the previous
// file is saved first and restored at the start of any later run.
func writeProfileMCP(ctx context.Context, path, backend string, data []byte) (func(), error) {
	release, err := lockProfileMCP(ctx, path)
	if err != nil {
		return nil, err
	}
	old, err := os.ReadFile(path)
	existed := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		release()
		return nil, err
	}
	merged, err := hostmcp.MergeCLIConfig(backend, old, data)
	if err != nil {
		release()
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		release()
		return nil, err
	}
	saved, err := json.Marshal(profileMCPBackup{Existed: existed, Data: old})
	if err != nil {
		release()
		return nil, err
	}
	if err := os.WriteFile(profileMCPPathBackup(path), saved, 0o600); err != nil {
		release()
		return nil, err
	}
	if err := os.WriteFile(path, merged, 0o600); err != nil {
		_ = os.Remove(profileMCPPathBackup(path))
		release()
		return nil, err
	}
	return func() { _ = restoreProfileMCP(path); release() }, nil
}

// profileMCPBackup is the config file a run replaced, or that it did not exist.
// Data is base64 in JSON, so a config that holds secrets stays in a 0600 file.
type profileMCPBackup struct {
	Existed bool   `json:"existed"`
	Data    []byte `json:"data,omitempty"`
}

func profileMCPPathBackup(path string) string { return path + ".apx-backup" }

// recoverProfileMCP puts back a config file that an interrupted run left with
// the shared servers in it.
func recoverProfileMCP(ctx context.Context, backend, profileDir string) error {
	path := profileMCPPath(backend, profileDir)
	if path == "" {
		return nil
	}
	release, err := lockProfileMCP(ctx, path)
	if err != nil {
		return err
	}
	defer release()
	return restoreProfileMCP(path)
}

// restoreProfileMCP undoes a writeProfileMCP and removes its backup.
func restoreProfileMCP(path string) error {
	data, err := os.ReadFile(profileMCPPathBackup(path))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var backup profileMCPBackup
	if err := json.Unmarshal(data, &backup); err != nil {
		return fmt.Errorf("can't read MCP config backup: %w", err)
	}
	if backup.Existed {
		if err := os.WriteFile(path, backup.Data, 0o600); err != nil {
			return err
		}
	} else if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Remove(profileMCPPathBackup(path))
}
