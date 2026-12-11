package hostmcp

import "maps"

// BuiltInName is the name of apx's own MCP server, `apx mcp`, in the shared
// MCP list.
const BuiltInName = "apx"

func builtIn() server { return server{Command: "apx", Args: []string{"mcp"}} }

func isBuiltIn(name string, s server) bool {
	return name == BuiltInName && s.Fingerprint() == builtIn().Fingerprint()
}

// BuiltIn describes `apx mcp` for the shared MCP list. Nothing approves it but
// the user: it is in no agent's config, so the first-run approval of existing
// servers doesn't cover it.
func BuiltIn() Named {
	s := builtIn()
	return Named{Name: BuiltInName, Fingerprint: s.Fingerprint(), Summary: "apx mcp"}
}

// WithBuiltIn returns servers plus `apx mcp`, unless the user's own config
// already has a server under that name. Keep still drops it until approved.
func WithBuiltIn(servers map[string]server) map[string]server {
	return WithBuiltInHTTP(servers, "", "")
}

// WithBuiltInHTTP is like WithBuiltIn, but lets Merge emit the gateway's HTTP
// /mcp endpoint when url is non-empty and the agent accepts HTTP MCP. Existing
// approval fingerprints remain unchanged, and agents without HTTP MCP fall back
// to stdio `apx mcp`.
func WithBuiltInHTTP(servers map[string]server, url, bearerToken string) map[string]server {
	out := make(map[string]server, len(servers)+1)
	maps.Copy(out, servers)
	if _, taken := out[BuiltInName]; !taken {
		s := builtIn()
		s.builtInURL = url
		s.builtInBearer = bearerToken
		out[BuiltInName] = s
	}
	return out
}
