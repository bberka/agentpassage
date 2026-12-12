package descriptors

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestCodexAdapterRepair(t *testing.T) {
	home := t.TempDir()
	reg, _ := LoadRegistry(home)
	shim := func(dir, body string) string {
		t.Helper()
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		name := "codex-acp"
		if runtime.GOOS == "windows" {
			name += ".cmd"
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	path := t.TempDir()
	t.Setenv("PATH", path)
	shim(path, "node node_modules/@agentclientprotocol/codex-acp/dist/index.js")
	if reg.AdapterWarning("codex") != "" {
		t.Fatal("modern launcher flagged")
	}
	shim(path, `node node_modules\@zed-industries\codex-acp\bin\codex-acp.js`)
	if reg.AdapterWarning("codex") == "" {
		t.Fatal("missed legacy launcher")
	}
	if err := InstallCodex(context.Background(), home); err == nil {
		t.Fatal("install without npm succeeded")
	}
	if reg.AdapterWarning("codex") == "" {
		t.Fatal("failed install hid legacy launcher")
	}
	private := shim(filepath.Join(codexDir(home), "node_modules", ".bin"), "modern")
	for _, id := range []string{"codex", "codex-acp"} {
		d, _ := reg.GetACP(id)
		if reg.AdapterWarning(id) != "" || d.Command[0] != private || d.ExpandCommand(home, nil)[0] != private {
			t.Fatalf("%s did not use private launcher: %v", id, d.Command)
		}
		if got := d.ExpandCommand(home, []string{"override"}); got[0] != "override" {
			t.Fatal(got)
		}
	}
}
