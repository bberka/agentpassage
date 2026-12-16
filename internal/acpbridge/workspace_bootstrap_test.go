package acpbridge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/skills"
)

func TestWithWorkspaceBootstrapLoadsAgentsMDAndLS(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("# Repo Rules\nUse Go stdlib."), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "internal"), 0o700); err != nil {
		t.Fatal(err)
	}

	found := []skills.Skill{
		{Name: "pr", Description: "Open a pull request", Path: "/skills/pr/SKILL.md"},
		{Name: "tdd", Description: "Test-driven development", Path: "/skills/tdd/SKILL.md"},
	}
	msgs := withWorkspaceBootstrap(dir, found, []backend.Message{
		{Role: "user", Content: "Inspect the repo"},
	})
	if len(msgs) != 2 || msgs[0].Role != "system" {
		t.Fatalf("expected prepended system message, got %+v", msgs)
	}
	sys := msgs[0].Content
	for _, want := range []string{"AGENTS.md", "Use Go stdlib.", "main.go", "internal/", "$pr", "Open a pull request", "/skills/pr/SKILL.md", "$tdd"} {
		if !strings.Contains(sys, want) {
			t.Errorf("workspace bootstrap missing %q:\n%s", want, sys)
		}
	}

	// If a system message already exists, do not duplicate.
	again := withWorkspaceBootstrap(dir, found, msgs)
	if len(again) != len(msgs) {
		t.Fatalf("expected existing system message to prevent duplication, got len %d", len(again))
	}
}
