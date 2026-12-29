package hostmcp

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// Definition is a portable, serializable MCP server configuration. Values in
// Env, Headers and BearerTokenEnv can be secrets, so callers must never print
// or log a Definition.
type Definition struct {
	Name           string            `json:"name"`
	Type           string            `json:"type,omitempty"`
	Command        string            `json:"command,omitempty"`
	Args           []string          `json:"args,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	URL            string            `json:"url,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	BearerTokenEnv string            `json:"bearer_token_env_var,omitempty"`
	Fingerprint    string            `json:"fingerprint,omitempty"`
	Summary        string            `json:"summary,omitempty"`
}

// WritableAgents are the agents whose MCP config file apx can write.
var WritableAgents = []string{"claude", "codex", "opencode", "agy", "grok", "cursor", "gemini"}

// IsWritableAgent reports whether WriteConfig and TargetRelPath support agent.
func IsWritableAgent(agent string) bool {
	for _, a := range WritableAgents {
		if a == agent {
			return true
		}
	}
	return false
}

// TargetRelPath returns the slash-separated path below home where agent reads
// its persistent MCP configuration.
func TargetRelPath(agent string) string {
	switch agent {
	case "claude":
		return ".claude.json"
	case "codex":
		return ".codex/config.toml"
	case "opencode":
		return ".config/opencode/opencode.json"
	case "agy":
		return ".gemini/config/mcp_config.json"
	case "grok":
		return ".grok/config.toml"
	case "cursor":
		return ".cursor/mcp.json"
	case "gemini":
		return ".gemini/settings.json"
	}
	return ""
}

// TargetPath returns the absolute path below home where agent reads its
// persistent MCP configuration.
func TargetPath(home, agent string) string {
	rel := TargetRelPath(agent)
	if home == "" || rel == "" {
		return ""
	}
	return filepath.Join(home, filepath.FromSlash(rel))
}

// LoadDefinitions returns the persistent MCP servers configured for agent as
// portable definitions, sorted by name. Environment references in OpenCode
// configs stay as written. Errors never include config content.
func LoadDefinitions(home, agent, cwd string) ([]Definition, error) {
	var defs map[string]Definition
	var err error
	switch agent {
	case "opencode":
		defs, err = loadOpenCodeDefinitions(filepath.Join(home, ".config", "opencode"))
	case "codex":
		defs, err = loadTOMLDefinitions(filepath.Join(home, ".codex", "config.toml"), false)
	case "grok":
		defs, err = loadTOMLDefinitions(filepath.Join(home, ".grok", "config.toml"), true)
	case "claude":
		defs, err = loadJSONDefinitions(filepath.Join(home, ".claude.json"), "mcpServers", agent)
	case "agy":
		defs, err = loadJSONDefinitions(filepath.Join(home, ".gemini", "config", "mcp_config.json"), "mcpServers", agent)
	case "gemini":
		defs, err = loadJSONDefinitions(filepath.Join(home, ".gemini", "settings.json"), "mcpServers", agent)
	case "cursor":
		defs, err = loadJSONDefinitions(filepath.Join(home, ".cursor", "mcp.json"), "mcpServers", agent)
	default:
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(defs))
	for name := range defs {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]Definition, 0, len(names))
	for _, name := range names {
		d := defs[name]
		d.Name = name
		d.Fingerprint = ""
		out = append(out, d)
	}
	return out, nil
}

func serverToDefinition(agent, name string, s server, rawURL string) Definition {
	address := cmp.Or(rawURL, s.URL, s.ServerURL, s.HTTPURL)
	d := Definition{
		Name:           name,
		Type:           s.Type,
		Command:        s.Command,
		Args:           append([]string(nil), s.Args...),
		Env:            maps.Clone(s.Env),
		URL:            address,
		Headers:        maps.Clone(s.Headers),
		BearerTokenEnv: s.BearerTokenEnv,
		Fingerprint:    s.Fingerprint(),
		Summary:        strings.TrimSpace(s.Summary()),
	}
	if address != "" {
		switch {
		case agent == "gemini" && s.HTTPURL == "" && s.URL != "":
			d.Type = "sse"
		case d.Type == "sse":
			d.Type = "sse"
		default:
			d.Type = "http"
		}
	} else {
		d.Type = "stdio"
	}
	return d
}

func loadJSONDefinitions(path, key, agent string) (map[string]Definition, error) {
	out := make(map[string]Definition)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s MCP config: %w", agent, err)
	}
	var file map[string]json.RawMessage
	if err := json.Unmarshal(plainJSON(data), &file); err != nil {
		return nil, fmt.Errorf("%s MCP config is not valid JSON", agent)
	}
	raw, ok := file[key]
	if !ok {
		return out, nil
	}
	var servers map[string]server
	if err := json.Unmarshal(raw, &servers); err != nil {
		return nil, fmt.Errorf("%s MCP config is not valid JSON", agent)
	}
	for name, s := range servers {
		if s.Disabled || (s.Enabled != nil && !*s.Enabled) {
			continue
		}
		if s.Command == "" && s.URL == "" && s.ServerURL == "" && s.HTTPURL == "" {
			continue
		}
		out[name] = serverToDefinition(agent, name, s, "")
	}
	return out, nil
}

func loadTOMLDefinitions(path string, grok bool) (map[string]Definition, error) {
	out := make(map[string]Definition)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read MCP config: %w", err)
	}
	agent := "codex"
	if grok {
		agent = "grok"
	}
	var file struct {
		Servers map[string]server `toml:"mcp_servers"`
	}
	if _, err := toml.Decode(string(data), &file); err != nil {
		return nil, fmt.Errorf("%s MCP config is not valid TOML", agent)
	}
	for name, s := range file.Servers {
		if s.Disabled || (s.Enabled != nil && !*s.Enabled) {
			continue
		}
		if s.Command == "" && s.URL == "" && s.ServerURL == "" {
			continue
		}
		out[name] = serverToDefinition(agent, name, s, "")
	}
	return out, nil
}

func loadOpenCodeDefinitions(dir string) (map[string]Definition, error) {
	out := make(map[string]Definition)
	for _, name := range []string{"opencode.json", "opencode.jsonc"} {
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read opencode MCP config: %w", err)
		}
		var file struct {
			MCP map[string]json.RawMessage `json:"mcp"`
		}
		if json.Unmarshal(plainJSON(data), &file) != nil {
			return nil, fmt.Errorf("opencode MCP config is not valid JSON")
		}
		entries := maps.Clone(file.MCP)
		if nested, ok := file.MCP["servers"]; ok {
			var servers map[string]json.RawMessage
			if json.Unmarshal(nested, &servers) != nil {
				return nil, fmt.Errorf("opencode MCP config is not valid JSON")
			}
			delete(entries, "servers")
			if entries == nil {
				entries = map[string]json.RawMessage{}
			}
			maps.Copy(entries, servers)
		}
		for id, raw := range entries {
			var s openCodeServer
			if json.Unmarshal(raw, &s) != nil || (len(s.Command) == 0 && s.URL == "") {
				continue
			}
			if s.Disabled || (s.Enabled != nil && !*s.Enabled) {
				delete(out, id)
				continue
			}
			d := Definition{
				Name:    id,
				URL:     s.URL,
				Env:     cloneValues(s.Environment),
				Headers: cloneValues(s.Headers),
			}
			if len(s.Command) > 0 {
				d.Command = s.Command[0]
				d.Args = append([]string(nil), s.Command[1:]...)
				d.Type = "stdio"
			} else {
				d.Type = "http"
				if s.Type == "sse" {
					d.Type = "sse"
				}
			}
			out[id] = d
		}
	}
	return out, nil
}

// SupportsDefinition reports whether agent can use d.
func SupportsDefinition(agent string, d Definition) bool {
	if d.URL == "" {
		return d.Command != ""
	}
	transport := "http"
	if d.Type == "sse" {
		transport = "sse"
	}
	if transport == "sse" && (agent == "agy" || agent == "codex") {
		return false
	}
	return true
}

// WriteConfig writes the given definitions in the persistent config format
// agent reads. It returns nil when no definition can be used by agent.
func WriteConfig(agent string, defs []Definition) ([]byte, error) {
	if !IsWritableAgent(agent) {
		return nil, nil
	}
	entries := make(map[string]any)
	for _, d := range defs {
		if d.Name == "" || !SupportsDefinition(agent, d) {
			continue
		}
		entry := map[string]any{}
		if d.URL != "" {
			headers := cloneValues(d.Headers)
			switch agent {
			case "claude":
				transport := "http"
				if d.Type == "sse" {
					transport = "sse"
				}
				entry["type"], entry["url"] = transport, d.URL
				if len(headers) > 0 {
					entry["headers"] = headers
				}
			case "codex":
				entry["url"] = d.URL
				if len(headers) > 0 {
					entry["http_headers"] = headers
				}
			case "opencode":
				entry["type"], entry["url"] = "remote", d.URL
				if len(headers) > 0 {
					entry["headers"] = headers
				}
			case "agy":
				entry["serverUrl"] = d.URL
				if len(headers) > 0 {
					entry["headers"] = headers
				}
			case "gemini":
				key := "httpUrl"
				if d.Type == "sse" {
					key = "url"
				}
				entry[key] = d.URL
				if len(headers) > 0 {
					entry["headers"] = headers
				}
			case "cursor":
				entry["url"] = d.URL
				if len(headers) > 0 {
					entry["headers"] = headers
				}
			case "grok":
				entry["url"] = d.URL
				if len(headers) > 0 {
					entry["headers"] = headers
				}
				entry["enabled"] = true
			}
			if d.BearerTokenEnv != "" && (agent == "codex" || agent == "grok") {
				entry["bearer_token_env_var"] = d.BearerTokenEnv
			}
		} else if agent == "opencode" {
			entry["type"] = "local"
			entry["command"] = append([]string{d.Command}, d.Args...)
			if len(d.Env) > 0 {
				entry["environment"] = cloneValues(d.Env)
			}
		} else {
			entry["command"] = d.Command
			if len(d.Args) > 0 {
				entry["args"] = append([]string(nil), d.Args...)
			}
			if len(d.Env) > 0 {
				entry["env"] = cloneValues(d.Env)
			}
			switch agent {
			case "cursor":
				entry["type"] = "stdio"
			case "grok":
				entry["enabled"] = true
			}
			if d.BearerTokenEnv != "" && (agent == "codex" || agent == "grok") {
				entry["bearer_token_env_var"] = d.BearerTokenEnv
			}
		}
		entries[d.Name] = entry
	}
	if len(entries) == 0 {
		return nil, nil
	}
	switch agent {
	case "codex", "grok":
		var buf bytes.Buffer
		if err := toml.NewEncoder(&buf).Encode(map[string]any{"mcp_servers": entries}); err != nil {
			return nil, fmt.Errorf("encode %s MCP config", agent)
		}
		return buf.Bytes(), nil
	case "opencode":
		return json.MarshalIndent(map[string]any{"mcp": entries}, "", "  ")
	case "claude", "agy", "gemini", "cursor":
		return json.MarshalIndent(map[string]any{"mcpServers": entries}, "", "  ")
	}
	return nil, nil
}

func cloneValues(v map[string]string) map[string]string {
	out := make(map[string]string, len(v))
	for k, val := range v {
		out[k] = val
	}
	return out
}

// ExistingServerNames returns the server names present in an existing config
// file for agent. Errors never include config content.
func ExistingServerNames(agent string, data []byte) (map[string]bool, error) {
	out := make(map[string]bool)
	if len(bytes.TrimSpace(data)) == 0 {
		return out, nil
	}
	if agent == "codex" || agent == "grok" {
		var file map[string]any
		if _, err := toml.Decode(string(data), &file); err != nil {
			return nil, fmt.Errorf("config is not valid TOML")
		}
		if servers, ok := file["mcp_servers"].(map[string]any); ok {
			for name := range servers {
				out[name] = true
			}
		}
		return out, nil
	}
	var file map[string]any
	if err := json.Unmarshal(plainJSON(data), &file); err != nil {
		return nil, fmt.Errorf("config is not valid JSON")
	}
	if agent == "opencode" {
		if mcp, ok := file["mcp"].(map[string]any); ok {
			for name, value := range mcp {
				if name == "servers" {
					if servers, ok := value.(map[string]any); ok {
						for nested := range servers {
							out[nested] = true
						}
						continue
					}
				}
				if _, ok := value.(map[string]any); ok {
					out[name] = true
				}
			}
		}
		return out, nil
	}
	if servers, ok := file["mcpServers"].(map[string]any); ok {
		for name := range servers {
			out[name] = true
		}
	}
	return out, nil
}
