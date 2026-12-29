package hostmcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"

	"github.com/BurntSushi/toml"
)

// cliCapabilities are the remote transports the agent accepts.
func cliCapabilities(agent string) Capabilities {
	switch agent {
	case "agy":
		// Antigravity accepts only streamable HTTP remotes.
		return Capabilities{HTTP: true}
	case "codex":
		return Capabilities{HTTP: true}
	default:
		return Capabilities{HTTP: true, SSE: true}
	}
}

// CLIConfig writes servers in the format agent's CLI accepts for a single run:
// a "claude" --mcp-config file, a "codex" profile file, the content of
// OPENCODE_CONFIG_CONTENT for "opencode", or a file the other agents read from
// their isolated profile ("agy", "grok", "cursor", "gemini"). It returns nil
// for any other agent, and when there is no server the agent can use.
func CLIConfig(agent string, servers map[string]server) ([]byte, error) {
	switch agent {
	case "claude", "codex", "opencode", "agy", "grok", "cursor", "gemini":
	default:
		return nil, nil
	}
	entries := make(map[string]any)
	for _, raw := range Merge(nil, servers, cliCapabilities(agent)) {
		s := raw.(map[string]any)
		name := s["name"].(string)
		entry := map[string]any{}
		if url, remote := s["url"]; remote {
			headers := values(s["headers"])
			switch agent {
			case "claude":
				entry["type"], entry["url"], entry["headers"] = s["type"], url, headers
			case "codex":
				entry["url"], entry["http_headers"] = url, headers
			case "opencode":
				entry["type"], entry["url"], entry["headers"] = "remote", url, headers
			case "agy":
				// Antigravity calls the streamable HTTP address serverUrl.
				entry["serverUrl"], entry["headers"] = url, headers
			case "gemini":
				// Gemini uses httpUrl for streamable HTTP and url for SSE.
				key := "httpUrl"
				if s["type"] == "sse" {
					key = "url"
				}
				entry[key], entry["headers"] = url, headers
			case "cursor":
				entry["url"], entry["headers"] = url, headers
			case "grok":
				entry["url"], entry["headers"], entry["enabled"] = url, headers, true
			}
		} else if agent == "opencode" {
			entry["type"] = "local"
			entry["command"] = append([]string{s["command"].(string)}, s["args"].([]string)...)
			entry["environment"] = values(s["env"])
		} else {
			entry["command"], entry["args"], entry["env"] = s["command"], s["args"], values(s["env"])
			switch agent {
			case "cursor":
				entry["type"] = "stdio"
			case "grok":
				entry["enabled"] = true
			}
		}
		entries[name] = entry
	}
	if len(entries) == 0 {
		return nil, nil
	}
	switch agent {
	case "codex", "grok":
		var buf bytes.Buffer
		err := toml.NewEncoder(&buf).Encode(map[string]any{"mcp_servers": entries})
		return buf.Bytes(), err
	case "opencode":
		return json.Marshal(map[string]any{"mcp": entries})
	case "gemini", "cursor":
		return json.MarshalIndent(map[string]any{"mcpServers": entries}, "", "  ")
	}
	return json.Marshal(map[string]any{"mcpServers": entries})
}

// MergeCLIConfig adds the servers in add to an existing config file's content,
// keeping its other keys. Both inputs use the format CLIConfig writes for
// agent. A server in add replaces one with the same name.
func MergeCLIConfig(agent string, existing, add []byte) ([]byte, error) {
	if len(bytes.TrimSpace(existing)) == 0 {
		return add, nil
	}
	var base, extra map[string]any
	if agent == "codex" || agent == "grok" {
		if _, err := toml.Decode(string(existing), &base); err != nil {
			return nil, fmt.Errorf("config is not valid TOML")
		}
		if _, err := toml.Decode(string(add), &extra); err != nil {
			return nil, fmt.Errorf("config is not valid TOML")
		}
	} else {
		if err := json.Unmarshal(plainJSON(existing), &base); err != nil {
			return nil, fmt.Errorf("config is not valid JSON")
		}
		if err := json.Unmarshal(add, &extra); err != nil {
			return nil, fmt.Errorf("config is not valid JSON")
		}
	}
	if base == nil {
		base = make(map[string]any)
	}
	if agent == "opencode" {
		// OpenCode reads servers directly under "mcp" and in the legacy
		// "mcp.servers" layout. Keep whichever layout the existing file uses.
		if baseMCP, ok := base["mcp"].(map[string]any); ok {
			if baseNested, ok := baseMCP["servers"].(map[string]any); ok {
				if extraMCP, ok := extra["mcp"].(map[string]any); ok {
					maps.Copy(baseNested, extraMCP)
					delete(extra, "mcp")
				}
			}
		}
	}
	for key, value := range extra {
		if more, ok := value.(map[string]any); ok {
			if have, ok := base[key].(map[string]any); ok {
				maps.Copy(have, more)
				continue
			}
		}
		base[key] = value
	}
	if agent == "codex" || agent == "grok" {
		var buf bytes.Buffer
		err := toml.NewEncoder(&buf).Encode(base)
		if err != nil {
			return nil, fmt.Errorf("encode TOML config")
		}
		return buf.Bytes(), nil
	}
	return json.MarshalIndent(base, "", "  ")
}

// values turns ACP name and value pairs back into a map.
func values(v any) map[string]string {
	out := make(map[string]string)
	for _, p := range v.([]map[string]string) {
		out[p["name"]] = p["value"]
	}
	return out
}
