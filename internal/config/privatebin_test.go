package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestPrependPrivateBinMakesToolsFindable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("APX_HOME", home)
	system := t.TempDir()
	t.Setenv("PATH", system)

	PrependPrivateBin() // no bin folder yet: PATH stays as it was
	if os.Getenv("PATH") != system {
		t.Fatalf("PATH changed without a private bin: %q", os.Getenv("PATH"))
	}

	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	name := "fake-private-tool"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(bin, name), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	PrependPrivateBin()
	PrependPrivateBin() // idempotent
	if got := os.Getenv("PATH"); !strings.HasPrefix(got, bin+string(os.PathListSeparator)) || strings.Count(got, bin) != 1 {
		t.Fatalf("PATH = %q, want %q first, once", got, bin)
	}
	if _, err := exec.LookPath("fake-private-tool"); err != nil {
		t.Fatalf("private tool not found: %v", err)
	}
}
