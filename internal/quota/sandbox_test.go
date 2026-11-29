package quota

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

// The usage check starts the agent's own program. For a sandboxed account of
// an agent that cannot be sandboxed, it must not.
func TestUsageCheckDoesNotStartAnAgentThatCannotBeSandboxed(t *testing.T) {
	bin := t.TempDir()
	marker := filepath.Join(bin, "agent-ran")
	for _, name := range []string{"codex", "agy", "grok"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	f := New(t.TempDir(), nil, nil, nil)
	for _, agent := range []string{"codex", "agy", "grok"} {
		q := f.RefreshOne(context.Background(), config.AccountConfig{
			ID: agent + "-boxed", Name: "boxed", Kind: config.KindACP, Backend: agent, Enabled: true,
			Sandbox: "landlock", SandboxFolders: []string{bin},
		})
		if q.Error != "sandbox not supported for this agent yet" {
			t.Errorf("%s: error = %q", agent, q.Error)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a usage check started an agent outside its sandbox")
	}
}
