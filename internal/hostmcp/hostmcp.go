// Package hostmcp reads the MCP servers from the user's own agent configs, so
// apx can give them to agents whose isolated profile hides those files.
package hostmcp

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	"github.com/BurntSushi/toml"
)

// Capabilities are the MCP transports an agent accepts besides stdio.
type Capabilities struct {
	HTTP bool `json:"http"`
	SSE  bool `json:"sse"`
}

// server covers the fields the supported config files use.
type server struct {
	Type           string            `json:"type"`
	Command        string            `json:"command" toml:"command"`
	Args           []string          `json:"args" toml:"args"`
	Env            map[string]string `json:"env" toml:"env"`
	URL            string            `json:"url" toml:"url"`
	ServerURL      string            `json:"serverUrl"`
	Headers        map[string]string `json:"headers" toml:"http_headers"`
	BearerTokenEnv string            `toml:"bearer_token_env_var"`
	Enabled        *bool             `toml:"enabled"`
	Disabled       bool              `json:"disabled"`
	HTTPURL        string            `json:"httpUrl"` // Gemini's streamable HTTP address; its "url" is SSE

	// sandboxed marks a server for an agent in a sandbox: see Sandboxed.
	sandboxed bool

	// builtInURL and builtInBearer let Merge emit the gateway's HTTP /mcp
	// endpoint for the built-in server when the agent accepts HTTP MCP,
	// without changing Fingerprint() or invalidating existing approvals.
	builtInURL    string
	builtInBearer string
}

// hostAgents lists every agent whose MCP config Load can read. An empty agent
// means all of them, which is what an API-key model needs: it has no agent
// config of its own and shares the servers the user approved anywhere.
var hostAgents = []string{
	"claude", "agy", "codex", "grok", "cursor", "gemini", "cline",
	"muse-code", "pi", "opencode", "kilo", "goose", "amp-acp",
}

// Load returns the MCP servers the user configured for agent ("claude",
// "codex", "agy", "grok", "cursor", "gemini", "opencode", "cline",
// "muse-code", "pi", "kilo", "goose" or "amp-acp"), keyed by name. An empty
// agent reads all of them. cwd adds Claude's servers for that project. Errors
// name only the file, because its content can hold secrets.
func Load(home, agent, cwd string) (map[string]server, error) {
	if agent == "" {
		out := make(map[string]server)
		for _, name := range hostAgents {
			// One unreadable host config should not hide the others.
			servers, err := Load(home, name, cwd)
			if err != nil {
				continue
			}
			maps.Copy(out, servers)
		}
		return out, nil
	}
	var path string
	switch agent {
	case "claude":
		path = filepath.Join(home, ".claude.json")
	case "agy":
		path = filepath.Join(home, ".gemini", "config", "mcp_config.json")
	case "codex":
		path = filepath.Join(home, ".codex", "config.toml")
	case "grok":
		path = filepath.Join(home, ".grok", "config.toml")
	case "cursor":
		path = filepath.Join(home, ".cursor", "mcp.json")
	case "gemini":
		path = filepath.Join(home, ".gemini", "settings.json")
	case "cline":
		path = filepath.Join(home, ".cline", "data", "settings", "cline_mcp_settings.json")
	case "muse-code":
		path = filepath.Join(home, ".config", "muse", "settings.json")
	case "pi":
		path = filepath.Join(home, ".pi", "agent", "mcp.json")
	case "opencode":
		return loadOpenCode(filepath.Join(home, ".config", "opencode"), "opencode")
	case "kilo":
		return loadOpenCode(filepath.Join(home, ".config", "kilo"), "opencode", "kilo")
	case "goose":
		return loadGoose(filepath.Join(home, ".config", "goose", "config.yaml"))
	case "amp-acp":
		return loadAmp(filepath.Join(home, ".config", "amp"))
	default:
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var file struct {
		Servers  map[string]server `json:"mcpServers" toml:"mcp_servers"`
		Muse     map[string]server `json:"mcp_servers" toml:"-"`
		Projects map[string]struct {
			Servers map[string]server `json:"mcpServers"`
		} `json:"projects"`
	}
	if filepath.Ext(path) == ".toml" {
		_, err = toml.Decode(string(data), &file)
	} else {
		err = json.Unmarshal(data, &file)
	}
	if err != nil {
		return nil, fmt.Errorf("can't read MCP servers: %s is not valid", path)
	}
	out := make(map[string]server)
	maps.Copy(out, file.Servers)
	if agent == "muse-code" {
		maps.Copy(out, file.Muse)
	}
	maps.Copy(out, file.Projects[cwd].Servers)
	for name, s := range out {
		if agent == "gemini" {
			if s.HTTPURL != "" {
				s.URL = s.HTTPURL
			} else if s.URL != "" {
				s.Type = "sse"
			}
			out[name] = s
		}
		// Cline's remote servers use SSE unless they name streamable HTTP.
		if agent == "cline" && s.URL != "" && s.Type != "streamableHttp" {
			s.Type = "sse"
			out[name] = s
		}
		if s.Disabled || (s.Enabled != nil && !*s.Enabled) {
			delete(out, name)
		}
	}
	return out, nil
}

// Keep drops the servers allow rejects.
func Keep(servers map[string]server, allow func(name, fingerprint string) bool) map[string]server {
	maps.DeleteFunc(servers, func(name string, s server) bool { return !allow(name, s.Fingerprint()) })
	return servers
}

// Merge appends servers to the ACP mcpServers list the host sent, skipping
// names the host already uses and transports the agent doesn't accept.
func Merge(sent []any, servers map[string]server, caps Capabilities) []any {
	taken := make(map[string]bool)
	for _, s := range sent {
		if m, ok := s.(map[string]any); ok {
			name, _ := m["name"].(string)
			taken[name] = true
		}
	}
	out := slices.Clone(sent)
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		if taken[name] {
			continue
		}
		s := servers[name]
		if isBuiltIn(name, s) && s.builtInURL != "" && caps.HTTP {
			var headers map[string]string
			if s.builtInBearer != "" {
				headers = map[string]string{"Authorization": "Bearer " + s.builtInBearer}
			}
			out = append(out, map[string]any{"type": "http", "name": name, "url": s.builtInURL, "headers": pairs(headers)})
			continue
		}
		if url := cmp.Or(s.URL, s.ServerURL); url != "" {
			transport := "http"
			if s.Type == "sse" {
				transport = "sse"
			}
			if (transport == "http" && !caps.HTTP) || (transport == "sse" && !caps.SSE) {
				continue
			}
			headers := maps.Clone(s.Headers)
			if token := os.Getenv(s.BearerTokenEnv); s.BearerTokenEnv != "" && token != "" {
				if headers == nil {
					headers = map[string]string{}
				}
				headers["Authorization"] = "Bearer " + token
			}
			out = append(out, map[string]any{"type": transport, "name": name, "url": url, "headers": pairs(headers)})
			continue
		}
		if s.Command == "" {
			continue
		}
		command := s.Command
		if exe, err := os.Executable(); err == nil && isBuiltIn(name, s) {
			// This binary, not whichever apx comes first on the agent's PATH.
			command = exe
		} else if path, err := exec.LookPath(command); err == nil {
			command = path
		}
		args := s.Args
		if args == nil {
			args = []string{}
		}
		out = append(out, map[string]any{"name": name, "command": command, "args": args, "env": pairs(userEnv(s.Env, s.sandboxed))})
	}
	return out
}

// Sandboxed returns the servers an agent in a sandbox may be given. `apx mcp`
// is left out, because it needs the apx folder the sandbox keeps the agent
// out of, and the others are started without the session bus address.
func Sandboxed(servers map[string]server) map[string]server {
	out := make(map[string]server, len(servers))
	for name, s := range servers {
		if isBuiltIn(name, s) {
			continue
		}
		s.sandboxed = true
		out[name] = s
	}
	return out
}

// Commands lists the command and arguments of each server that runs as a
// local program, sorted by server name. The command is the file apx would
// start, as in Merge.
func Commands(servers map[string]server) [][]string {
	var out [][]string
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		s := servers[name]
		if s.Command == "" || cmp.Or(s.URL, s.ServerURL) != "" || isBuiltIn(name, s) {
			continue
		}
		command := s.Command
		if path, err := exec.LookPath(command); err == nil {
			command = path
		}
		out = append(out, append([]string{command}, s.Args...))
	}
	return out
}

// userEnv restores the user's own home for a server, which would otherwise
// inherit the agent's isolated one and lose its settings and sign-ins. A
// sandboxed server does not get the session bus: the sandbox exists to keep
// the agent, and what it starts, away from it.
func userEnv(configured map[string]string, sandboxed bool) map[string]string {
	env := make(map[string]string)
	if home, err := os.UserHomeDir(); err == nil {
		env["HOME"] = home
		env["XDG_CONFIG_HOME"] = cmp.Or(os.Getenv("XDG_CONFIG_HOME"), filepath.Join(home, ".config"))
	}
	if bus := os.Getenv("DBUS_SESSION_BUS_ADDRESS"); bus != "" && !sandboxed {
		env["DBUS_SESSION_BUS_ADDRESS"] = bus
	}
	maps.Copy(env, configured)
	return env
}

func pairs(m map[string]string) []map[string]string {
	out := make([]map[string]string, 0, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		out = append(out, map[string]string{"name": k, "value": m[k]})
	}
	return out
}
