package acpbackend

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

func TestCodexCLIEnv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("CODEX_PATH", "")
	var acct config.AccountConfig
	if got := codexCLIEnv(acct, nil); len(got) != 0 {
		t.Fatal("lost bundled fallback")
	}
	name := "codex"
	if runtime.GOOS == "windows" {
		name += ".cmd"
	}
	if err := os.WriteFile(filepath.Join(dir, name), nil, 0755); err != nil {
		t.Fatal(err)
	}
	if got := codexCLIEnv(acct, []string{"CODEX_HOME=isolated"}); len(got) != 2 || got[0] != "CODEX_HOME=isolated" || got[1] != "CODEX_PATH="+filepath.Join(dir, name) {
		t.Fatal(got)
	}
	if got := codexCLIEnv(acct, []string{"CODEX_PATH=custom"}); len(got) != 1 || got[0] != "CODEX_PATH=custom" {
		t.Fatal(got)
	}
	for _, a := range []config.AccountConfig{{Sandbox: "strict"}, {CustomCommand: []string{"custom"}}} {
		if got := codexCLIEnv(a, nil); len(got) != 0 {
			t.Fatal(got)
		}
	}
	t.Setenv("CODEX_PATH", "custom")
	if got := codexCLIEnv(acct, nil); len(got) != 0 {
		t.Fatal(got)
	}
}
