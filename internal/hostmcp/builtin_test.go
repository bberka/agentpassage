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

func TestBuiltInHTTPUseAndApprovalFingerprintPreserved(t *testing.T) {
	b := BuiltIn()
	servers := WithBuiltInHTTP(nil, "http://127.0.0.1:8787/mcp", "apx_test_secret")

	// Existing approval fingerprint must still match.
	approved := Keep(servers, func(name, fp string) bool {
		return name == b.Name && fp == b.Fingerprint
	})
	if len(approved) != 1 {
		t.Fatalf("expected existing built-in approval to match HTTP variant, got %v", approved)
	}

	// Sandboxed sessions still drop the built-in server.
	if boxed := Sandboxed(approved); len(boxed) != 0 {
		t.Fatalf("expected Sandboxed to drop built-in HTTP server, got %v", boxed)
	}

	// Agent supporting HTTP gets streamable HTTP without spawning `apx mcp`.
	httpMerged := Merge(nil, approved, Capabilities{HTTP: true})
	if len(httpMerged) != 1 {
		t.Fatalf("expected 1 merged server, got %d", len(httpMerged))
	}
	entry := httpMerged[0].(map[string]any)
	if entry["type"] != "http" || entry["url"] != "http://127.0.0.1:8787/mcp" {
		t.Fatalf("expected HTTP MCP entry, got %#v", entry)
	}
	headers, _ := entry["headers"].([]map[string]string)
	if len(headers) != 1 || headers[0]["name"] != "Authorization" || headers[0]["value"] != "Bearer apx_test_secret" {
		t.Fatalf("unexpected headers: %#v", headers)
	}

	// Agent without HTTP capability falls back to stdio `apx mcp`.
	stdioMerged := Merge(nil, approved, Capabilities{HTTP: false})
	if len(stdioMerged) != 1 {
		t.Fatalf("expected 1 stdio fallback server, got %d", len(stdioMerged))
	}
	stdioEntry := stdioMerged[0].(map[string]any)
	if _, hasURL := stdioEntry["url"]; hasURL {
		t.Fatalf("expected stdio fallback when HTTP unsupported, got %#v", stdioEntry)
	}
	if args, _ := stdioEntry["args"].([]string); len(args) != 1 || args[0] != "mcp" {
		t.Fatalf("expected args [mcp], got %#v", stdioEntry["args"])
	}

	// CLI configs include the HTTP URL for claude, codex, opencode, and agy.
	for _, agent := range []string{"claude", "codex", "opencode", "agy"} {
		out, err := CLIConfig(agent, approved)
		if err != nil {
			t.Fatalf("CLIConfig(%s): %v", agent, err)
		}
		if !strings.Contains(string(out), "http://127.0.0.1:8787/mcp") {
			t.Errorf("CLIConfig(%s) missing HTTP MCP URL:\n%s", agent, out)
		}
	}
}
