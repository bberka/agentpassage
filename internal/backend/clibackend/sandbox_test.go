package clibackend

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/sandbox"
)

func TestMain(m *testing.M) {
	sandbox.MaybeRunHelper() // sandboxed test agents start through this binary
	os.Exit(m.Run())
}

func write(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

// boxedCLI is a sandboxed Grok CLI account, whose output is plain text, that
// runs script instead of the agent.
func boxedCLI(mode, work, script string, args ...string) config.AccountConfig {
	return config.AccountConfig{
		ID:             "grok-boxed",
		Name:           "boxed",
		Kind:           config.KindCLI,
		Backend:        "grok",
		Enabled:        true,
		CustomCommand:  append([]string{"sh", "-c", script, "sh"}, args...),
		Sandbox:        config.SandboxMode(mode),
		SandboxFolders: []string{work},
	}
}

func runCLI(mgr *Manager, acct config.AccountConfig, cwd string) (string, error) {
	var out strings.Builder
	err := mgr.Stream(context.Background(), acct, backend.ChatRequest{
		Model:         acct.Backend + "/default",
		UpstreamModel: "default",
		Messages:      []backend.Message{{Role: "user", Content: "ping"}},
		Cwd:           cwd,
	}, func(ch backend.StreamChunk) error {
		out.WriteString(ch.Delta + "\n")
		return nil
	})
	return out.String(), err
}

// A sandboxed command-line account runs its agent inside the sandbox: it
// works in the folder the run asked for, reads the skills shared with it,
// and reaches neither a file outside its folders nor the parent's sockets.
//
//	home/.ssh/id                     never readable
//	home/.agents/skills/review/      shared: readable through the profile link
//	work/                            the run's folder: writable
func TestSandboxedCLIRunIsKeptToItsFolders(t *testing.T) {
	for _, mode := range []string{sandbox.ModeLandlock, sandbox.ModeBwrap} {
		t.Run(mode, func(t *testing.T) {
			if err := sandbox.Available(mode); err != nil {
				t.Skipf("%s cannot run here: %v", mode, err)
			}
			home, data, work := sandbox.Resolve(t.TempDir()), t.TempDir(), sandbox.Resolve(t.TempDir())
			t.Setenv("HOME", home)
			t.Setenv("SSH_AUTH_SOCK", "from-the-parent")
			secret := filepath.Join(home, ".ssh", "id")
			write(t, secret, "SSH-KEY", 0o600)
			write(t, filepath.Join(home, ".agents", "skills", "review", "SKILL.md"), "---\nname: review\n---\nREVIEW-SKILL\n", 0o600)
			reg, _ := descriptors.LoadRegistry(data)
			mgr := NewManager(data, reg, nil)
			script := `
cat "$1"
cat "$HOME/.grok/skills/review/SKILL.md"
echo x >> "$HOME/.grok/skills/review/SKILL.md" && echo CHANGED_SKILL
echo made-inside > out.txt && echo WROTE_WORK
echo "cwd=$(pwd)"
echo "sock=$SSH_AUTH_SOCK"
true`
			out, err := runCLI(mgr, boxedCLI(mode, work, script, secret), work)
			if err != nil {
				t.Fatalf("sandboxed run: %v\n%s", err, out)
			}
			for _, want := range []string{"REVIEW-SKILL", "WROTE_WORK", "cwd=" + work + "\n", "sock=\n"} {
				if !strings.Contains(out, want) {
					t.Errorf("output lacks %q:\n%s", want, out)
				}
			}
			for _, leak := range []string{"SSH-KEY", "CHANGED_SKILL", "from-the-parent"} {
				if strings.Contains(out, leak) {
					t.Errorf("sandbox let through %s:\n%s", leak, out)
				}
			}
			if got, _ := os.ReadFile(filepath.Join(work, "out.txt")); strings.TrimSpace(string(got)) != "made-inside" {
				t.Errorf("file written in the run's folder = %q", got)
			}
		})
	}
}

// A sandboxed command-line account that cannot be protected never runs: an
// agent with no sandbox support, the host profile, a folder outside
// sandbox_folders, or a machine where the sandbox cannot be enforced.
func TestSandboxedCLIAccountIsRefusedWhenItCannotBeProtected(t *testing.T) {
	old := sandbox.Available
	t.Cleanup(func() { sandbox.Available = old })
	sandbox.Available = func(string) error { return nil }
	t.Setenv("HOME", t.TempDir())
	data, work, outside := t.TempDir(), t.TempDir(), t.TempDir()
	reg, _ := descriptors.LoadRegistry(data)
	mgr := NewManager(data, reg, nil)
	marker := filepath.Join(work, "agent-ran")
	account := func(change func(*config.AccountConfig)) config.AccountConfig {
		acct := boxedCLI(sandbox.ModeLandlock, work, "touch "+marker)
		change(&acct)
		return acct
	}
	for name, tc := range map[string]struct {
		acct config.AccountConfig
		cwd  string
		want string
	}{
		"opencode":     {account(func(a *config.AccountConfig) { a.Backend = "opencode" }), work, "background service"},
		"custom":       {account(func(a *config.AccountConfig) { a.Backend = "custom-cli" }), work, "sandbox not supported for this agent yet"},
		"host profile": {account(func(a *config.AccountConfig) { a.UseHostProfile = true }), work, "use_host_profile"},
		"other folder": {account(func(*config.AccountConfig) {}), outside, "outside the sandbox_folders"},
		"no folders":   {account(func(a *config.AccountConfig) { a.SandboxFolders = nil }), work, "has no sandbox_folders"},
	} {
		if _, err := runCLI(mgr, tc.acct, tc.cwd); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to mention %q", name, err, tc.want)
		}
	}
	opencode := account(func(a *config.AccountConfig) { a.Backend = "opencode" })
	if _, err := mgr.TestAccount(context.Background(), opencode); err == nil || !strings.Contains(err.Error(), "sandbox not supported for this agent yet") {
		t.Errorf("TestAccount for opencode: err = %v", err)
	}

	sandbox.Available = func(string) error { return errors.New("this kernel has no Landlock") }
	acct := account(func(*config.AccountConfig) {})
	if _, err := runCLI(mgr, acct, work); err == nil || !strings.Contains(err.Error(), "was not started") {
		t.Errorf("unavailable sandbox: err = %v", err)
	}
	if _, err := mgr.TestAccount(context.Background(), acct); err == nil || !strings.Contains(err.Error(), "was not started") {
		t.Errorf("TestAccount with an unavailable sandbox: err = %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the CLI agent ran although its sandbox was refused")
	}
}

// Testing an account runs the agent's own program too, so it runs in the
// account's sandbox.
func TestSandboxedCLIAccountTestRunsInsideTheSandbox(t *testing.T) {
	if err := sandbox.Available(sandbox.ModeLandlock); err != nil {
		t.Skipf("landlock cannot run here: %v", err)
	}
	home, data, bin, work := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	secret := filepath.Join(home, ".ssh", "id")
	write(t, secret, "SSH-KEY", 0o600)
	// A stand-in grok that records what it could read in its profile.
	write(t, filepath.Join(bin, "grok"), "#!/bin/sh\ncat "+secret+" > \"$HOME/read\" 2>/dev/null\necho ran > \"$HOME/ran\"\n", 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	reg, _ := descriptors.LoadRegistry(data)
	mgr := NewManager(data, reg, nil)
	acct := boxedCLI(sandbox.ModeLandlock, work, "true")
	acct.CustomCommand = nil
	if _, err := mgr.TestAccount(context.Background(), acct); err != nil {
		t.Fatalf("TestAccount: %v", err)
	}
	profile, err := config.ProfileDir(data, acct.Backend, acct.Name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(profile, "ran")); err != nil {
		t.Fatalf("the stand-in agent did not run: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(profile, "read")); len(got) != 0 {
		t.Errorf("the account test read a file outside the sandbox: %q", got)
	}
}

// Signing in runs outside the sandbox, as ACP sign-in does: it needs the
// browser, so it keeps the variables a sandboxed agent would lose.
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
