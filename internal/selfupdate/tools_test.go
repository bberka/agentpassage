package selfupdate

import (
	"errors"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/descriptors"
)

func TestEnsureLatestTag(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"@openai/codex", "@openai/codex@latest"},
		{"@openai/codex@1.2.3", "@openai/codex@latest"},
		{"@zed-industries/claude-agent-acp", "@zed-industries/claude-agent-acp@latest"},
		{"gemini-cli", "gemini-cli@latest"},
		{"gemini-cli@0.9.0", "gemini-cli@latest"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := ensureLatestTag(tc.in); got != tc.want {
			t.Errorf("ensureLatestTag(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDiscoverToolTargetsDirectCLIs(t *testing.T) {
	fakeBins := map[string]string{
		"agy":          "/usr/local/bin/agy",
		"claude":       "/usr/local/bin/claude",
		"codex":        "/usr/local/bin/codex",
		"opencode":     "/usr/local/bin/opencode",
		"cursor-agent": "/usr/local/bin/cursor-agent",
		"npm":          "/usr/local/bin/npm",
	}
	lookPath := func(name string) (string, error) {
		if p, ok := fakeBins[name]; ok {
			return p, nil
		}
		return "", errors.New("not found")
	}

	targets := DiscoverToolTargets(nil, DiscoverOptions{
		IncludeRegistry: true,
		LookPath:        lookPath,
	})

	byID := make(map[string]ToolTarget, len(targets))
	for _, tgt := range targets {
		byID[tgt.ID] = tgt
	}

	if !byID["registry"].IsRegistry {
		t.Fatal("expected registry target")
	}
	if got := strings.Join(byID["agy"].Command, " "); got != "agy update" {
		t.Errorf("agy command = %q, want %q", got, "agy update")
	}
	if got := strings.Join(byID["claude-cli"].Command, " "); got != "claude update" {
		t.Errorf("claude-cli command = %q, want %q", got, "claude update")
	}
	if got := strings.Join(byID["codex-cli"].Command, " "); got != "npm install -g @openai/codex@latest" {
		t.Errorf("codex-cli command = %q, want %q", got, "npm install -g @openai/codex@latest")
	}
	if got := strings.Join(byID["opencode"].Command, " "); got != "opencode upgrade" {
		t.Errorf("opencode command = %q, want %q", got, "opencode upgrade")
	}
	if got := strings.Join(byID["cursor"].Command, " "); got != "cursor-agent update" {
		t.Errorf("cursor command = %q, want %q", got, "cursor-agent update")
	}
	if _, ok := byID["gemini"]; ok {
		t.Error("did not expect gemini when binary is absent")
	}
}

func TestBuildACPUpdateTarget(t *testing.T) {
	lookPath := func(name string) (string, error) {
		if name == "pnpm" || name == "uv" {
			return "/usr/bin/" + name, nil
		}
		return "", errors.New("not found")
	}

	t.Run("npm fallback to pnpm", func(t *testing.T) {
		d := descriptors.ACPDescriptor{
			ID:             "claude",
			Name:           "Claude Code",
			InstallPackage: "@zed-industries/claude-agent-acp",
		}
		tgt, ok := buildACPUpdateTarget(d, "/usr/bin/claude-agent-acp", lookPath)
		if !ok {
			t.Fatal("expected ok")
		}
		if got := strings.Join(tgt.Command, " "); got != "pnpm add -g @zed-industries/claude-agent-acp@latest" {
			t.Errorf("cmd = %q", got)
		}
	})

	t.Run("uvx tool", func(t *testing.T) {
		d := descriptors.ACPDescriptor{
			ID:         "py-agent",
			Name:       "Py Agent",
			UVXPackage: "py-agent-acp",
		}
		tgt, ok := buildACPUpdateTarget(d, "/usr/bin/py-agent-acp", lookPath)
		if !ok {
			t.Fatal("expected ok")
		}
		if got := strings.Join(tgt.Command, " "); got != "uv tool install --upgrade py-agent-acp" {
			t.Errorf("cmd = %q", got)
		}
	})

	t.Run("binary archive", func(t *testing.T) {
		d := descriptors.ACPDescriptor{
			ID:            "bin-agent",
			Name:          "Bin Agent",
			BinaryArchive: "https://example.com/bin.tar.gz",
		}
		tgt, ok := buildACPUpdateTarget(d, "/data/bin/bin-agent/agent", lookPath)
		if !ok {
			t.Fatal("expected ok")
		}
		if len(tgt.Command) != 0 || tgt.Method != "download latest binary" {
			t.Errorf("unexpected target: %+v", tgt)
		}
	})
}

func TestFilterToolTargets(t *testing.T) {
	all := []ToolTarget{
		{ID: "registry", Name: "ACP Registry", IsRegistry: true},
		{ID: "claude-cli", Name: "Claude Code CLI"},
		{ID: "claude", Name: "Claude Code ACP", Descriptor: &descriptors.ACPDescriptor{ID: "claude", RegistryID: "claude-acp"}},
		{ID: "agy", Name: "Google Antigravity CLI"},
	}

	matched, missing := FilterToolTargets(all, []string{"claude", "nope"})
	if len(matched) != 2 {
		t.Fatalf("matched = %d, want 2 (claude-cli + claude)", len(matched))
	}
	if len(missing) != 1 || missing[0] != "nope" {
		t.Fatalf("missing = %v, want [nope]", missing)
	}
}
