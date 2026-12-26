package backend

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/hostmcp"
	"github.com/bberka/agentpassage/internal/sandbox"
	"github.com/bberka/agentpassage/internal/sharing"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// What a sandboxed account may read beyond its own folders is what the user
// shares with every account: skills that are on and MCP servers that are
// approved. A server that was never approved opens nothing.
func TestSandboxSharedListsApprovedSkillsAndServers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sandbox.Shareable uses POSIX path checks (sandboxing is Linux-only)")
	}
	home, data, work := sandbox.Resolve(t.TempDir()), sandbox.Resolve(t.TempDir()), sandbox.Resolve(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	approved := filepath.Join(home, "tools", "approved")
	pending := filepath.Join(home, "tools", "pending")
	writeFile(t, filepath.Join(home, ".claude", "skills", "review", "SKILL.md"), "---\nname: review\n---\n")
	writeFile(t, filepath.Join(home, ".claude", "skills", "muted", "SKILL.md"), "---\nname: muted\n---\n")
	for _, dir := range []string{approved, pending} {
		writeFile(t, filepath.Join(dir, "package.json"), "{}")
		writeFile(t, filepath.Join(dir, "dist", "index.js"), "x")
	}
	cfgRaw, err := json.Marshal(map[string]any{
		"mcpServers": map[string]any{
			"approved": map[string]any{"command": "no-such-program-apx-test", "args": []string{filepath.Join(approved, "dist", "index.js")}},
			"pending":  map[string]any{"command": "no-such-program-apx-test", "args": []string{filepath.Join(pending, "dist", "index.js")}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(home, ".claude.json"), string(cfgRaw))
	servers, err := hostmcp.LoadAll(home, "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	choices := sharing.Choices{MCP: map[string]map[string]bool{}}
	for _, s := range servers {
		if s.Name == "approved" {
			choices.Set(sharing.Item{Kind: sharing.KindMCP, Name: s.Name, Fingerprint: s.Fingerprint}, true)
		}
	}
	choices.Set(sharing.Item{Kind: sharing.KindSkill, Name: "muted"}, false)
	if err := sharing.Save(data, choices); err != nil {
		t.Fatal(err)
	}

	acct := config.AccountConfig{Name: "work", Kind: config.KindACP, Backend: "claude", Sandbox: sandbox.ModeLandlock, SandboxFolders: []string{work}}
	shared, left := SandboxShared(acct, data, "")
	want := []string{
		filepath.Join(home, ".claude", "skills", "review"),
		approved,
		filepath.Join(approved, "dist", "index.js"),
	}
	if !slices.Equal(shared, want) || len(left) != 0 {
		t.Errorf("shared = %v, left out = %v; want %v and nothing left out", shared, left, want)
	}

	acct.Sandbox = ""
	if shared, left := SandboxShared(acct, data, ""); shared != nil || left != nil {
		t.Errorf("an account without a sandbox lists %v, %v", shared, left)
	}
}

// Which accounts are refused, and that the refusal says what to do.
func TestSandboxCheckRefusesWhatCannotBeProtected(t *testing.T) {
	boxed := func(agent string) config.AccountConfig {
		return config.AccountConfig{Name: "work", Backend: agent, Sandbox: sandbox.ModeBwrap}
	}
	for _, agent := range []string{"claude", "codex", "agy", "grok"} {
		if err := SandboxCheck(boxed(agent), []string{agent}); err != nil {
			t.Errorf("%s: refused: %v", agent, err)
		}
	}
	for _, agent := range []string{"opencode", "gemini", "cursor", "custom-cli", "custom-acp"} {
		err := SandboxCheck(boxed(agent), nil)
		if err == nil || !strings.Contains(err.Error(), "sandbox not supported for this agent yet") || !strings.Contains(err.Error(), "remove its sandbox setting") {
			t.Errorf("%s: err = %v, want a refusal that says what to do", agent, err)
		}
		if be, ok := AsBackendError(err); !ok || be.Kind != ErrKindClient {
			t.Errorf("%s: the refusal should reach the caller without a health penalty: %v", agent, err)
		}
	}
	host := boxed("grok")
	host.UseHostProfile = true
	if err := SandboxCheck(host, nil); err == nil || !strings.Contains(err.Error(), "use_host_profile") {
		t.Errorf("host profile: err = %v", err)
	}
	plain := boxed("opencode")
	plain.Sandbox = ""
	if err := SandboxCheck(plain, nil); err != nil {
		t.Errorf("an account without a sandbox was refused: %v", err)
	}
}

// sandbox_network is only as good as the sandbox behind it: without bwrap
// the agent is refused, never started on the open network.
func TestSandboxNetworkNeedsTheBwrapSandbox(t *testing.T) {
	acct := config.AccountConfig{Name: "work", Backend: "claude", Sandbox: sandbox.ModeBwrap, SandboxNetwork: sandbox.NetworkNone}
	if err := SandboxCheck(acct, []string{"claude"}); err != nil {
		t.Errorf("bwrap with sandbox_network: refused: %v", err)
	}
	for _, mode := range []config.SandboxMode{"", sandbox.ModeLandlock} {
		for _, network := range []config.SandboxNetwork{sandbox.NetworkNone, sandbox.NetworkProxy} {
			acct.Sandbox, acct.SandboxNetwork = mode, network
			err := SandboxCheck(acct, nil)
			if err == nil || !strings.Contains(err.Error(), "bwrap") || !strings.Contains(err.Error(), "not started") {
				t.Errorf("sandbox %q, network %q: err = %v, want a refusal that names bwrap", mode, network, err)
			}
			if be, ok := AsBackendError(err); !ok || be.Kind != ErrKindClient {
				t.Errorf("sandbox %q: the refusal should reach the caller without a health penalty: %v", mode, err)
			}
			argv, _, err := SandboxCommand(acct, SandboxStart{DataDir: t.TempDir(), ProfileDir: t.TempDir()}, []string{"claude"})
			if err == nil || argv != nil {
				t.Errorf("sandbox %q, network %q: SandboxCommand gave %v, %v; want no command", mode, network, argv, err)
			}
		}
	}
}
