package clibackend

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
)

// CLI agents have no sandbox support, so a sandboxed CLI account must not run.
func TestSandboxedCLIAccountIsRefused(t *testing.T) {
	dir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dir)
	mgr := NewManager(dir, reg, nil)
	marker := filepath.Join(dir, "agent-ran")
	acct := config.AccountConfig{
		ID:             "claude-test",
		Name:           "test",
		Kind:           config.KindCLI,
		Backend:        "claude",
		Enabled:        true,
		CustomCommand:  []string{"sh", "-c", "touch " + marker},
		Sandbox:        "landlock",
		SandboxFolders: []string{dir},
	}
	err := mgr.Stream(context.Background(), acct, backend.ChatRequest{
		Model:         "claude/default",
		UpstreamModel: "default",
		Messages:      []backend.Message{{Role: "user", Content: "ping"}},
		Cwd:           dir,
	}, func(backend.StreamChunk) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "sandbox not supported for this agent yet") {
		t.Errorf("Stream: err = %v", err)
	}
	if _, err := mgr.TestAccount(context.Background(), acct); err == nil || !strings.Contains(err.Error(), "sandbox not supported for this agent yet") {
		t.Errorf("TestAccount: err = %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the CLI agent ran although its account is sandboxed")
	}
}

// Signing in is the one thing a sandboxed CLI account still does, and it runs
// outside the sandbox as ACP sign-in does: it needs the browser, so it keeps
// the variables a sandboxed agent would lose.
func TestSandboxedCLIAccountSignsInWithTheFullEnvironment(t *testing.T) {
	dir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dir)
	mgr := NewManager(dir, reg, nil)
	t.Setenv("DISPLAY", ":99")
	acct := config.AccountConfig{
		ID:             "claude-test",
		Name:           "test",
		Kind:           config.KindCLI,
		Backend:        "claude",
		CustomLogin:    []string{"agent", "login"},
		Sandbox:        "landlock",
		SandboxFolders: []string{dir},
	}
	cmd, _, err := mgr.LoginCommand(acct)
	if err != nil {
		t.Fatal(err)
	}
	if got := cmd.Args; len(got) != 2 || got[0] != "agent" || got[1] != "login" {
		t.Errorf("login command = %v, want the agent's own, not a sandbox wrapper", got)
	}
	if !slices.Contains(cmd.Env, "DISPLAY=:99") {
		t.Error("the sign-in command lost DISPLAY, so it cannot open the browser")
	}
}
