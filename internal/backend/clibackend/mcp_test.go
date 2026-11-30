package clibackend

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/hostmcp"
	"github.com/bberka/agentpassage/internal/sharing"
)

func TestConcurrentHostRunsRestoreProfileMCP(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake CLI is a shell script")
	}
	home, bin, data := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	write := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	profileDir := filepath.Join(data, "profiles", "agy", "a")
	path := filepath.Join(profileDir, ".gemini", "config", "mcp_config.json")
	original := `{"mcpServers":{"original":{"command":"/bin/original"}}}`
	write(path, original, 0o600)
	write(filepath.Join(home, ".gemini", "config", "mcp_config.json"),
		`{"mcpServers":{"mine":{"command":"/bin/agy-mcp"}}}`, 0o600)

	// Each run captures the profile config while it is in place, then stays
	// alive long enough for the other run to overlap without the lock.
	captures := filepath.Join(home, "captures")
	if err := os.MkdirAll(captures, 0o700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(bin, "agy"), "#!/bin/sh\ncat \""+path+"\" > \""+captures+"/$$.json\"\nsleep 0.1\n", 0o700)

	acct := config.AccountConfig{ID: "agy/a", Kind: config.KindCLI, Backend: "agy", Name: "a"}
	if _, err := sharing.Open(data, home, []config.AccountConfig{acct}); err != nil {
		t.Fatal(err)
	}
	reg, _ := descriptors.LoadRegistry(data)
	m := NewManager(data, reg, nil)
	run := func() error {
		req := backend.ChatRequest{
			Messages:  []backend.Message{{Role: "user", Content: "hi"}},
			HostTools: true,
			Cwd:       home,
		}
		return m.Stream(context.Background(), acct, req, func(backend.StreamChunk) error { return nil })
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = run()
		}(i)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	files, err := filepath.Glob(filepath.Join(captures, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("captured configs = %d, want 2", len(files))
	}
	for _, name := range files {
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"/bin/agy-mcp", "/bin/original"} {
			if !strings.Contains(string(body), want) {
				t.Errorf("run did not see %s in its profile: %s", want, body)
			}
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != original {
		t.Errorf("profile config = %s, want the original %s", got, original)
	}
	if _, err := os.Stat(profileMCPPathBackup(path)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("backup left behind: %v", err)
	}
}

func TestOnlyHostRunsGetTheUsersMCPServers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake CLI is a shell script")
	}
	home, bin, data := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	write := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	agents := []string{"claude", "codex", "opencode", "agy", "grok", "cursor", "gemini"}
	profile := func(agent string) string { return filepath.Join(data, "profiles", agent, "a") }
	// The user's own config for each agent. extra adds a server that was never
	// approved.
	hostConfig := func(agent string, extra bool) {
		t.Helper()
		var path, body string
		switch agent {
		case "claude":
			path = filepath.Join(home, ".claude.json")
			body = `{"mcpServers": {"mine": {"command": "/bin/claude-mcp", "env": {"TOKEN": "s3cret"}}`
			if extra {
				body += `, "added": {"command": "/bin/added-mcp"}`
			}
			body += `}}`
		case "codex", "grok":
			if agent == "codex" {
				path = filepath.Join(home, ".codex/config.toml")
			} else {
				path = filepath.Join(home, ".grok/config.toml")
			}
			body = "[mcp_servers.mine]\ncommand = \"/bin/" + agent + "-mcp\"\n[mcp_servers.mine.env]\nTOKEN = \"s3cret\"\n"
			if extra {
				body += "[mcp_servers.added]\ncommand = \"/bin/added-mcp\"\n"
			}
		case "opencode":
			path = filepath.Join(home, ".config/opencode/opencode.json")
			body = `{"mcp": {"mine": {"command": ["/bin/opencode-mcp"]}`
			if extra {
				body += `, "added": {"command": ["/bin/added-mcp"]}`
			}
			body += `}}`
		case "agy":
			path = filepath.Join(home, ".gemini/config/mcp_config.json")
			body = `{"mcpServers": {"mine": {"command": "/bin/agy-mcp", "env": {"TOKEN": "s3cret"}}`
			if extra {
				body += `, "added": {"command": "/bin/added-mcp"}`
			}
			body += `}}`
		case "cursor":
			path = filepath.Join(home, ".cursor/mcp.json")
			body = `{"mcpServers": {"mine": {"command": "/bin/cursor-mcp", "env": {"TOKEN": "s3cret"}}`
			if extra {
				body += `, "added": {"command": "/bin/added-mcp"}`
			}
			body += `}}`
		case "gemini":
			path = filepath.Join(home, ".gemini/settings.json")
			body = `{"mcpServers": {"mine": {"command": "/bin/gemini-mcp", "env": {"TOKEN": "s3cret"}}`
			if extra {
				body += `, "added": {"command": "/bin/added-mcp"}`
			}
			body += `}}`
		}
		write(path, body, 0o600)
	}
	for _, agent := range agents {
		hostConfig(agent, false)
	}

	// Each fake prints its arguments and whatever MCP config the run was given.
	// The profile paths are hardcoded so use_host_profile runs can't read the
	// user's own config instead.
	reads := map[string]string{
		"claude":   "",
		"codex":    "",
		"opencode": "",
		"agy":      `[ -f "` + filepath.Join(profile("agy"), ".gemini/config/mcp_config.json") + `" ] && cfg="$cfg $(cat "` + filepath.Join(profile("agy"), ".gemini/config/mcp_config.json") + `")"`,
		"grok":     `[ -f "` + filepath.Join(profile("grok"), ".grok/config.toml") + `" ] && cfg="$cfg $(cat "` + filepath.Join(profile("grok"), ".grok/config.toml") + `")"`,
		"cursor":   `[ -f "` + filepath.Join(profile("cursor"), ".cursor/mcp.json") + `" ] && cfg="$cfg $(cat "` + filepath.Join(profile("cursor"), ".cursor/mcp.json") + `")"`,
		"gemini":   `[ -f "` + filepath.Join(profile("gemini"), ".gemini/settings.json") + `" ] && cfg="$cfg $(cat "` + filepath.Join(profile("gemini"), ".gemini/settings.json") + `")"`,
	}
	for _, agent := range agents {
		binary := agent
		if agent == "cursor" {
			binary = "cursor-agent"
		}
		fake := `#!/bin/sh
out="$*"
cfg=""
prev=
for a in "$@"; do
	[ "$prev" = --mcp-config ] && cfg="$cfg $(cat "$a")"
	[ "$prev" = -p ] && [ -n "$CODEX_HOME" ] && [ -f "$CODEX_HOME/$a.config.toml" ] && cfg="$cfg $(cat "$CODEX_HOME/$a.config.toml")"
	prev=$a
done
` + reads[agent] + `
cfg="$cfg $OPENCODE_CONFIG_CONTENT"
printf '%s :: %s' "$out" "$cfg" | tr '\n' ' ' > "` + bin + `/seen"
`
		write(filepath.Join(bin, binary), fake, 0o700)
	}
	// Only the approved servers are shared.
	accounts := make([]config.AccountConfig, 0, len(agents))
	for _, agent := range agents {
		accounts = append(accounts, config.AccountConfig{Kind: config.KindCLI, Backend: agent})
	}
	if _, err := sharing.Open(data, home, accounts); err != nil {
		t.Fatal(err)
	}
	for _, agent := range agents {
		hostConfig(agent, true)
	}

	reg, _ := descriptors.LoadRegistry(data)
	m := NewManager(data, reg, nil)
	run := func(agent string, host, useHostProfile bool) string {
		t.Helper()
		acct := config.AccountConfig{ID: agent + "/a", Backend: agent, Name: "a", UseHostProfile: useHostProfile}
		req := backend.ChatRequest{Messages: []backend.Message{{Role: "user", Content: "hi"}}, HostTools: host, Cwd: home}
		if err := m.Stream(context.Background(), acct, req, func(backend.StreamChunk) error { return nil }); err != nil {
			t.Fatal(err)
		}
		seen, err := os.ReadFile(filepath.Join(bin, "seen"))
		if err != nil {
			t.Fatal(err)
		}
		return string(seen)
	}
	for _, agent := range agents {
		for _, host := range []bool{true, false} {
			seen := run(agent, host, false)
			args, config, _ := strings.Cut(seen, " :: ")
			if got := strings.Contains(config, "/bin/"+agent+"-mcp"); got != host {
				t.Errorf("%s host=%v: MCP server given = %v: %s", agent, host, got, seen)
			}
			if strings.Contains(config, "/bin/added-mcp") {
				t.Errorf("%s got a server that wasn't approved: %s", agent, seen)
			}
			if strings.Contains(args, "s3cret") {
				t.Errorf("%s put a secret in its arguments: %s", agent, args)
			}
			if got := strings.Contains(args, "--approve-mcps"); got != (agent == "cursor" && host) {
				t.Errorf("%s host=%v: --approve-mcps given = %v: %s", agent, host, got, args)
			}
			// An account on the user's own profile reads their config directly;
			// apx must not add anything to it.
			if seen := run(agent, host, true); strings.Contains(seen, "/bin/"+agent+"-mcp") {
				t.Errorf("%s host=%v use_host_profile: apx added an MCP server: %s", agent, host, seen)
			}
		}
	}

	// apx's own server is given once the user turns it on, and only to host runs.
	choices, err := sharing.Load(data)
	if err != nil {
		t.Fatal(err)
	}
	own := hostmcp.BuiltIn()
	choices.Set(sharing.Item{Kind: sharing.KindMCP, Name: own.Name, Fingerprint: own.Fingerprint}, true)
	if err := sharing.Save(data, choices); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range agents {
		for _, host := range []bool{true, false} {
			seen := run(agent, host, false)
			if got := strings.Contains(seen, self) && strings.Contains(seen, "mcp"); got != host {
				t.Errorf("%s host=%v after approval: apx's own MCP server given = %v: %s", agent, host, got, seen)
			}
		}
	}
	for _, pattern := range []string{
		"*/*/apx-mcp-*",
		"*/*/.gemini/config/mcp_config.json",
		"*/*/.gemini/settings.json",
		"*/*/.cursor/mcp.json",
		"*/*/.grok/config.toml",
		"*/*/*.apx-backup",
		"*/*/.gemini/config/*.apx-backup",
		"*/*/.gemini/*.apx-backup",
		"*/*/.cursor/*.apx-backup",
		"*/*/.grok/*.apx-backup",
	} {
		left, _ := filepath.Glob(filepath.Join(data, "profiles", pattern))
		if len(left) != 0 {
			t.Errorf("MCP config left in a profile: %v", left)
		}
	}
}
