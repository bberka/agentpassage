package quota

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/sandbox"
)

func TestMain(m *testing.M) {
	sandbox.MaybeRunHelper() // the sandboxed usage check starts through this binary
	os.Exit(m.Run())
}

// standIns puts programs named like the agents first on PATH. Each records in
// its profile that it ran and what it could read of the file given, then
// exits without answering, so the check itself fails.
func standIns(t *testing.T, secret string) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\nd=\"${CODEX_HOME:-${CLAUDE_CONFIG_DIR:-$HOME}}\"\necho ran > \"$d/ran\"\ncat " + secret + " > \"$d/read\" 2>/dev/null\nenv > \"$d/env.txt\"\n"
	for _, name := range []string{"codex", "agy", "grok", "claude-agent-acp"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// The usage check starts the agent's own program on the account's profile,
// so for a sandboxed account it runs in the account's sandbox, under either
// mechanism: the program runs, and reads neither a file under the home folder
// nor the parent's environment.
func TestUsageCheckRunsTheAgentInsideItsSandbox(t *testing.T) {
	for _, mode := range []string{sandbox.ModeLandlock, sandbox.ModeBwrap} {
		t.Run(mode, func(t *testing.T) {
			if err := sandbox.Available(mode); err != nil {
				t.Skipf("%s cannot run here: %v", mode, err)
			}
			home, data, work := t.TempDir(), t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("SSH_AUTH_SOCK", "from-the-parent")
			secret := filepath.Join(home, "secret")
			if err := os.WriteFile(secret, []byte("SSH-KEY"), 0o600); err != nil {
				t.Fatal(err)
			}
			standIns(t, secret)
			old := agyUsageTimeout
			agyUsageTimeout = 5 * time.Second
			t.Cleanup(func() { agyUsageTimeout = old })
			f := New(data, nil, nil, nil)
			for _, agent := range []string{"codex", "agy", "grok", "claude"} {
				acct := config.AccountConfig{
					ID: agent + "-boxed", Name: "boxed", Kind: config.KindCLI, Backend: agent, Enabled: true,
					Sandbox: config.SandboxMode(mode), SandboxFolders: []string{work},
				}
				profile, err := config.EnsureProfileDir(data, agent, acct.Name)
				if err != nil {
					t.Fatal(err)
				}
				f.RefreshOne(context.Background(), acct)
				if _, err := os.Stat(filepath.Join(profile, "ran")); err != nil {
					t.Errorf("%s: the usage check did not run the agent's program: %v", agent, err)
					continue
				}
				if got, _ := os.ReadFile(filepath.Join(profile, "read")); len(got) != 0 {
					t.Errorf("%s: the usage check read a file outside the sandbox: %q", agent, got)
				}
				if env, _ := os.ReadFile(filepath.Join(profile, "env.txt")); strings.Contains(string(env), "from-the-parent") {
					t.Errorf("%s: the usage check inherited the parent's environment", agent)
				}
			}
		})
	}
}

// A usage check must not start the agent's program when the account's
// sandbox cannot be used: an agent without sandbox support, the host profile,
// or a machine where the sandbox cannot be enforced.
func TestUsageCheckDoesNotStartAnAgentItCannotSandbox(t *testing.T) {
	home, data, work := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	// A host profile account would use the real folders these name.
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	standIns(t, filepath.Join(home, "secret"))
	ran := func(agent string) bool {
		for _, dir := range []string{home, filepath.Join(data, "profiles", agent, "boxed")} {
			if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
				return true
			}
		}
		return false
	}
	old := sandbox.Available
	t.Cleanup(func() { sandbox.Available = old })
	f := New(data, nil, nil, nil)
	check := func(agent string, hostProfile bool) AccountQuota {
		return f.RefreshOne(context.Background(), config.AccountConfig{
			ID: agent + "-boxed", Name: "boxed", Kind: config.KindACP, Backend: agent, Enabled: true,
			Sandbox: "landlock", SandboxFolders: []string{work}, UseHostProfile: hostProfile,
		})
	}

	sandbox.Available = func(string) error { return nil }
	if q := check("opencode", false); q.Error != "sandbox not supported for this agent yet" {
		t.Errorf("opencode: error = %q", q.Error)
	}
	for _, agent := range []string{"codex", "agy", "grok", "claude"} {
		// Grok reports its billing error instead: the program is only its fallback.
		if q := check(agent, true); !strings.Contains(q.Error, "use_host_profile") && agent != "grok" {
			t.Errorf("%s with the host profile: error = %q", agent, q.Error)
		}
		if ran(agent) {
			t.Errorf("%s: a usage check on the host profile started the agent although the account is sandboxed", agent)
		}
	}

	sandbox.Available = func(string) error { return errors.New("this kernel has no Landlock") }
	for _, agent := range []string{"codex", "agy", "grok", "claude"} {
		if q := check(agent, false); q.Error == "" {
			t.Errorf("%s: the usage check reported no error although the sandbox is unavailable", agent)
		}
		if ran(agent) {
			t.Errorf("%s: a usage check started the agent without its sandbox", agent)
		}
	}
}

// The usage check starts the Claude adapter too, so a sandboxed account's
// check must not hand it the parent's environment either.
func TestSandboxedUsageCheckDropsTheInheritedEnvironment(t *testing.T) {
	if err := sandbox.Available(sandbox.ModeLandlock); err != nil {
		t.Skipf("landlock cannot run here: %v", err)
	}
	bin, data, work := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", t.TempDir())
	// A stand-in adapter that records its environment in the profile and exits.
	script := "#!/bin/sh\nenv > \"$CLAUDE_CONFIG_DIR/env.txt\"\n"
	if err := os.WriteFile(filepath.Join(bin, "claude-agent-acp"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SSH_AUTH_SOCK", "from-the-parent")
	t.Setenv("GITHUB_TOKEN", "from-the-parent")

	for _, mode := range []config.SandboxMode{"", "landlock"} {
		acct := config.AccountConfig{ID: "claude-work", Name: "work", Kind: config.KindACP, Backend: "claude", Enabled: true, Sandbox: mode}
		if mode != "" {
			acct.SandboxFolders = []string{work}
		}
		profile, err := config.EnsureProfileDir(data, acct.Backend, acct.Name)
		if err != nil {
			t.Fatal(err)
		}
		recorded := filepath.Join(profile, "env.txt")
		_ = os.Remove(recorded)
		_, _ = fetchClaudeQuota(context.Background(), acct, data) // fails: the stand-in answers nothing
		raw, err := os.ReadFile(recorded)
		if err != nil {
			t.Fatalf("sandbox %q: the stand-in adapter did not run: %v", mode, err)
		}
		env := "\n" + string(raw)
		leaked := strings.Contains(env, "\nSSH_AUTH_SOCK=") || strings.Contains(env, "\nGITHUB_TOKEN=")
		if mode == "" && !leaked {
			t.Error("without a sandbox the usage check lost the parent's environment")
		}
		if mode != "" && leaked {
			t.Errorf("the sandboxed usage check inherited the parent's environment:\n%s", raw)
		}
		if !strings.Contains(env, "\nPATH=") {
			t.Errorf("sandbox %q: the usage check lost PATH", mode)
		}
	}
}
