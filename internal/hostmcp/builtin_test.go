package hostmcp

import (
	"os"
	"strings"
	"testing"
)

func TestBuiltInServerOffUntilApproved(t *testing.T) {
	servers := WithBuiltIn(nil)
	if _, ok := servers[BuiltInName]; !ok {
		t.Fatalf("expected %q in WithBuiltIn(nil)", BuiltInName)
	}

	// Unapproved: Keep drops it.
	denied := Keep(WithBuiltIn(nil), func(name, fp string) bool { return false })
	if len(denied) != 0 {
		t.Fatalf("expected unapproved built-in server to be dropped, got %v", denied)
	}

	// Approved: Merge and CLIConfig include it with args ["mcp"].
	b := BuiltIn()
	approved := Keep(WithBuiltIn(nil), func(name, fp string) bool {
		return name == b.Name && fp == b.Fingerprint
	})
	merged := Merge(nil, approved, Capabilities{})
	if len(merged) != 1 {
		t.Fatalf("expected 1 merged server, got %d", len(merged))
	}
	entry := merged[0].(map[string]any)
	if entry["name"] != BuiltInName {
		t.Fatalf("name = %v, want %q", entry["name"], BuiltInName)
	}
	// It runs this binary, not whichever "apx" is first on PATH.
	if self, _ := os.Executable(); entry["command"] != self {
		t.Fatalf("command = %v, want this binary %q", entry["command"], self)
	}
	args, _ := entry["args"].([]string)
	if len(args) != 1 || args[0] != "mcp" {
		t.Fatalf("args = %v, want [mcp]", args)
	}

	cliJSON, err := CLIConfig("claude", approved)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cliJSON), `"apx"`) || !strings.Contains(string(cliJSON), `"mcp"`) {
		t.Fatalf("unexpected CLIConfig output: %s", cliJSON)
	}
}
