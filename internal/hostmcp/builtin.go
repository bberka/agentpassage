package hostmcp

import "maps"

// BuiltInName is the name of apx's own stdio MCP server in the shared MCP list.
const BuiltInName = "apx"

// BuiltInServer returns the server entry for `apx mcp`.
func BuiltInServer() server {
	return server{
		Command: "apx",
		Args:    []string{"mcp"},
	}
}

// BuiltInNamed returns the Named descriptor for `apx mcp`.
func BuiltInNamed() Named {
	s := BuiltInServer()
	return Named{
		Name:        BuiltInName,
		Fingerprint: s.Fingerprint(),
		Summary:     "apx mcp",
	}
}

// WithBuiltIn returns a copy of servers with the built-in `apx mcp` server added,
// unless the user already defined a server with the same name.
func WithBuiltIn(servers map[string]server) map[string]server {
	out := make(map[string]server, len(servers)+1)
	maps.Copy(out, servers)
	if _, exists := out[BuiltInName]; !exists {
		out[BuiltInName] = BuiltInServer()
	}
	return out
}
