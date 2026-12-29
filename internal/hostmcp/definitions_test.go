package hostmcp

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadDefinitionsKeepsReferencesAndRedactsFingerprint(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, ".config/opencode/opencode.json"), `{
		"mcp": {
			"local": {"type": "local", "command": ["/bin/local", "serve"], "environment": {"API_TOKEN": "{env:DOCS_TOKEN}"}},
			"remote": {"type": "remote", "url": "https://example.test/mcp", "headers": {"Authorization": "Bearer header-secret"}}
		}
	}`)
	defs, err := LoadDefinitions(home, "opencode", "")
	if err != nil {
		t.Fatalf("LoadDefinitions: %v", err)
	}
	if len(defs) != 2 {
		t.Fatalf("definitions = %+v, want 2", defs)
	}
	var foundLocal, foundRemote bool
	for _, d := range defs {
		switch d.Name {
		case "local":
			foundLocal = true
			if d.Command != "/bin/local" || len(d.Args) != 1 || d.Args[0] != "serve" {
				t.Fatalf("local definition = %+v", d)
			}
			if d.Env["API_TOKEN"] != "{env:DOCS_TOKEN}" {
				t.Fatalf("OpenCode env reference was expanded: %+v", d.Env)
			}
		case "remote":
			foundRemote = true
			if d.URL != "https://example.test/mcp" || d.Type != "http" {
				t.Fatalf("remote definition = %+v", d)
			}
		}
	}
	if !foundLocal || !foundRemote {
		t.Fatalf("missing servers: %+v", defs)
	}

	write(t, filepath.Join(home, ".codex/config.toml"), "[mcp_servers.docs]\nurl = \"https://example.test/mcp\"\nhttp_headers = { Authorization = \"Bearer codex-secret\" }\n")
	codex, err := LoadDefinitions(home, "codex", "")
	if err != nil {
		t.Fatalf("LoadDefinitions codex: %v", err)
	}
	if len(codex) != 1 || codex[0].Name != "docs" || codex[0].Headers["Authorization"] != "Bearer codex-secret" {
		t.Fatalf("codex definitions = %+v", codex)
	}
}

func TestWriteConfigAndMergePreserveOtherKeys(t *testing.T) {
	defs := []Definition{
		{Name: "local", Type: "stdio", Command: "/bin/local", Args: []string{"serve"}, Env: map[string]string{"TOKEN": "s3cret"}},
		{Name: "remote", Type: "http", URL: "https://example.test/mcp", Headers: map[string]string{"Authorization": "Bearer x"}},
		{Name: "events", Type: "sse", URL: "https://example.test/sse"},
	}
	for _, agent := range []string{"claude", "codex", "opencode", "agy", "grok", "cursor", "gemini"} {
		add, err := WriteConfig(agent, defs)
		if err != nil {
			t.Fatalf("WriteConfig(%s): %v", agent, err)
		}
		if len(add) == 0 {
			t.Fatalf("WriteConfig(%s) returned no data", agent)
		}
		text := string(add)
		if agent == "agy" && (strings.Contains(text, "events") || strings.Contains(text, `"httpUrl"`)) {
			t.Errorf("agy config has unsupported or wrong transport:\n%s", text)
		}
		if agent == "opencode" && !strings.Contains(text, `"mcp"`) {
			t.Errorf("opencode config missing mcp root:\n%s", text)
		}
	}

	existing := []byte(`{"theme": "dark", "mcpServers": {"mine": {"command": "/bin/mine"}}}`)
	add, err := WriteConfig("cursor", []Definition{{Name: "added", Type: "stdio", Command: "/bin/added"}})
	if err != nil {
		t.Fatal(err)
	}
	merged, err := MergeCLIConfig("cursor", existing, add)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"theme": "dark"`, "mine", "added", "/bin/added"} {
		if !strings.Contains(string(merged), want) {
			t.Errorf("merged cursor config lacks %s:\n%s", want, merged)
		}
	}

	// OpenCode keeps its existing nested layout and unrelated settings.
	existingOC := []byte(`{"theme": "dark", "mcp": {"servers": {"mine": {"type": "local", "command": ["/bin/mine"]}}}}`)
	ocAdd, err := WriteConfig("opencode", []Definition{{Name: "added", Type: "stdio", Command: "/bin/added"}})
	if err != nil {
		t.Fatal(err)
	}
	mergedOC, err := MergeCLIConfig("opencode", existingOC, ocAdd)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"theme": "dark"`, `"mine"`, `"added"`, `"servers"`} {
		if !strings.Contains(string(mergedOC), want) {
			t.Errorf("merged opencode config lacks %s:\n%s", want, mergedOC)
		}
	}
	names, err := ExistingServerNames("opencode", mergedOC)
	if err != nil || !names["mine"] || !names["added"] {
		t.Fatalf("ExistingServerNames = %v, %v", names, err)
	}

	if _, err := MergeCLIConfig("cursor", []byte(`{not json`), add); err == nil || strings.Contains(err.Error(), "not json") {
		t.Fatalf("invalid JSON error = %v", err)
	}
}
