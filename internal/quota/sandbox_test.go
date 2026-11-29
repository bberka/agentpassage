package quota

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/sandbox"
)

func TestMain(m *testing.M) {
	sandbox.MaybeRunHelper() // the sandboxed usage check starts through this binary
	os.Exit(m.Run())
}

// The usage check starts the agent's own program. For a sandboxed account of
// an agent that cannot be sandboxed, it must not.
func TestUsageCheckDoesNotStartAnAgentThatCannotBeSandboxed(t *testing.T) {
	bin := t.TempDir()
	marker := filepath.Join(bin, "agent-ran")
	for _, name := range []string{"codex", "agy", "grok"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	f := New(t.TempDir(), nil, nil, nil)
	for _, agent := range []string{"codex", "agy", "grok"} {
		q := f.RefreshOne(context.Background(), config.AccountConfig{
			ID: agent + "-boxed", Name: "boxed", Kind: config.KindACP, Backend: agent, Enabled: true,
			Sandbox: "landlock", SandboxFolders: []string{bin},
		})
		if q.Error != "sandbox not supported for this agent yet" {
			t.Errorf("%s: error = %q", agent, q.Error)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a usage check started an agent outside its sandbox")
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
