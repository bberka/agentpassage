package hostmcp

import (
	"strings"
	"testing"
)

func TestCLIConfigProfileFormats(t *testing.T) {
	servers := map[string]server{
		"local":  {Command: "/bin/local", Args: []string{"serve"}, Env: map[string]string{"TOKEN": "s3cret"}},
		"remote": {URL: "https://example.test/mcp", Headers: map[string]string{"Authorization": "Bearer x"}},
		"events": {Type: "sse", URL: "https://example.test/sse"},
	}
	for _, tc := range []struct {
		agent     string
		want      []string
		notWanted []string
	}{
		{
			agent:     "agy",
			want:      []string{`"command":"/bin/local"`, `"args":["serve"]`, `"serverUrl":"https://example.test/mcp"`, `"Authorization":"Bearer x"`},
			notWanted: []string{`"events"`, `"httpUrl"`},
		},
		{
			agent: "gemini",
			want:  []string{`"command": "/bin/local"`, `"httpUrl": "https://example.test/mcp"`, `"url": "https://example.test/sse"`},
		},
		{
			agent: "cursor",
			want:  []string{`"type": "stdio"`, `"url": "https://example.test/mcp"`, `"url": "https://example.test/sse"`},
		},
		{
			agent: "grok",
			want:  []string{"[mcp_servers.local]", `command = "/bin/local"`, `url = "https://example.test/mcp"`, "enabled = true"},
		},
	} {
		got, err := CLIConfig(tc.agent, servers)
		if err != nil {
			t.Fatalf("%s: %v", tc.agent, err)
		}
		text := string(got)
		for _, want := range tc.want {
			if !strings.Contains(text, want) {
				t.Errorf("%s config lacks %s:\n%s", tc.agent, want, text)
			}
		}
		for _, unwanted := range tc.notWanted {
			if strings.Contains(text, unwanted) {
				t.Errorf("%s config has %s:\n%s", tc.agent, unwanted, text)
			}
		}
	}
}

func TestMergeCLIConfigKeepsOtherKeys(t *testing.T) {
	data, err := CLIConfig("cursor", map[string]server{
		"added": {Command: "/bin/added"},
	})
	if err != nil {
		t.Fatal(err)
	}
	merged, err := MergeCLIConfig("cursor", []byte(`{"theme": "dark", "mcpServers": {"mine": {"command": "/bin/mine"}}}`), data)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"theme": "dark"`, `"mine"`, `"added"`, `"/bin/added"`} {
		if !strings.Contains(string(merged), want) {
			t.Errorf("merged cursor config lacks %s:\n%s", want, merged)
		}
	}

	tomlData, err := CLIConfig("grok", map[string]server{
		"added": {Command: "/bin/added"},
	})
	if err != nil {
		t.Fatal(err)
	}
	merged, err = MergeCLIConfig("grok", []byte("model = \"grok\"\n\n[mcp_servers.mine]\ncommand = \"/bin/mine\"\n"), tomlData)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`model = "grok"`, "[mcp_servers.mine]", "[mcp_servers.added]", `command = "/bin/added"`} {
		if !strings.Contains(string(merged), want) {
			t.Errorf("merged grok config lacks %s:\n%s", want, merged)
		}
	}

	// Codex keeps its unrelated TOML keys too.
	codexData, err := CLIConfig("codex", map[string]server{
		"added": {Command: "/bin/added"},
	})
	if err != nil {
		t.Fatal(err)
	}
	merged, err = MergeCLIConfig("codex", []byte("model = \"gpt\"\n\n[mcp_servers.mine]\ncommand = \"/bin/mine\"\n"), codexData)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`model = "gpt"`, "[mcp_servers.mine]", "[mcp_servers.added]", `command = "/bin/added"`} {
		if !strings.Contains(string(merged), want) {
			t.Errorf("merged codex config lacks %s:\n%s", want, merged)
		}
	}
}
