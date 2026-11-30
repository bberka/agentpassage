package hostmcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func merged(t *testing.T, home, agent, cwd string, sent []any, caps Capabilities) string {
	t.Helper()
	servers, err := Load(home, agent, cwd)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(Merge(sent, servers, caps))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestLoadAndMerge(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	t.Setenv("DOCS_TOKEN", "abc")
	write(t, filepath.Join(home, ".claude.json"), `{
		"mcpServers": {"browse": {"command": "/bin/browse", "args": ["mcp"]}, "taken": {"command": "/bin/mine"}},
		"projects": {"/work": {"mcpServers": {"local": {"command": "/bin/local"}}},
		             "/other": {"mcpServers": {"elsewhere": {"command": "/bin/no"}}}}}`)
	write(t, filepath.Join(home, ".codex/config.toml"), `
[mcp_servers.off]
command = "/bin/off"
enabled = false
[mcp_servers.docs]
url = "https://example.test/mcp"
bearer_token_env_var = "DOCS_TOKEN"
`)

	got := merged(t, home, "claude", "/work", []any{map[string]any{"name": "taken", "command": "/bin/host"}}, Capabilities{})
	for _, want := range []string{`"name":"browse"`, `"args":["mcp"]`, `"name":"local"`, `"/bin/host"`, `{"name":"HOME","value":"` + home + `"}`} {
		if !strings.Contains(got, want) {
			t.Errorf("claude servers lack %s: %s", want, got)
		}
	}
	for _, unwanted := range []string{"/bin/mine", "elsewhere"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("claude servers include %s: %s", unwanted, got)
		}
	}

	if got := merged(t, home, "codex", "/work", nil, Capabilities{}); got != "null" {
		t.Errorf("disabled and unsupported servers were sent: %s", got)
	}
	got = merged(t, home, "codex", "/work", nil, Capabilities{HTTP: true})
	want := `[{"headers":[{"name":"Authorization","value":"Bearer abc"}],"name":"docs","type":"http","url":"https://example.test/mcp"}]`
	if got != want {
		t.Errorf("codex servers = %s, want %s", got, want)
	}
}

func TestLoadErrorHidesFileContent(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, ".grok/config.toml"), `token = "s3cret`)
	if _, err := Load(home, "grok", ""); err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("error = %v", err)
	}
}

// An agent in a sandbox gets the user's servers without `apx mcp`, which
// needs the apx folder, and without the session bus address, which the
// sandbox keeps the agent away from.
func TestSandboxedServersLoseTheBuiltInAndTheSessionBus(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/run/user/1000/bus")
	servers := WithBuiltIn(map[string]server{
		"files":  {Command: "no-such-program-apx-test", Args: []string{"/srv/files"}},
		"remote": {URL: "https://mcp.example.com/mcp"},
	})
	env := func(merged []any, name string) map[string]string {
		for _, raw := range merged {
			if s := raw.(map[string]any); s["name"] == name {
				out := map[string]string{}
				for _, kv := range s["env"].([]map[string]string) {
					out[kv["name"]] = kv["value"]
				}
				return out
			}
		}
		return nil
	}
	caps := Capabilities{HTTP: true}
	plain := Merge(nil, servers, caps)
	if env(plain, "files")["DBUS_SESSION_BUS_ADDRESS"] == "" || env(plain, BuiltInName) == nil || len(plain) != 3 {
		t.Fatalf("without a sandbox the servers changed: %v", plain)
	}
	boxed := Merge(nil, Sandboxed(servers), caps)
	if len(boxed) != 2 || env(boxed, BuiltInName) != nil {
		t.Errorf("sandboxed servers = %v, want the two user servers without %s", boxed, BuiltInName)
	}
	got := env(boxed, "files")
	if _, has := got["DBUS_SESSION_BUS_ADDRESS"]; has || got["HOME"] == "" {
		t.Errorf("sandboxed server environment = %v, want the home folder and no session bus", got)
	}
	// What the sandbox has to let the agent read: local programs only.
	commands := Commands(servers)
	if len(commands) != 1 || !slices.Equal(commands[0], []string{"no-such-program-apx-test", "/srv/files"}) {
		t.Errorf("Commands = %v, want the one local server", commands)
	}
}
