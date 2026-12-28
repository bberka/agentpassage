package backup

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestLeanBackupKeepsOpenCodeAuthAndSkipsOtherLocalData(t *testing.T) {
	cases := []struct {
		rel   string
		isDir bool
		full  bool
		want  bool
	}{
		{"profiles/opencode/main/.local", true, false, false},
		{"profiles/opencode/main/.local/share", true, false, false},
		{"profiles/opencode/main/.local/share/opencode", true, false, false},
		{"profiles/opencode/main/.local/share/opencode/auth.json", false, false, false},
		{"profiles/opencode/main/.local/share/opencode/storage.json", false, false, true},
		{"profiles/opencode/main/.local/bin/tool", false, false, true},
		{"profiles/opencode/main/.local/share/other/auth.json", false, false, true},
		{"profiles/opencode/main/.local", false, false, true},
		{"profiles/opencode/main/.cache/blob", false, false, true},
		{"profiles/opencode/main/.local/share/opencode/auth.json", false, true, false},
	}
	for _, tc := range cases {
		if got := Skipped(tc.rel, tc.isDir, 100, tc.full); got != tc.want {
			t.Errorf("Skipped(%q, dir=%v, full=%v) = %v, want %v", tc.rel, tc.isDir, tc.full, got, tc.want)
		}
	}
}

func TestCreateKeepsOpenCodeAuthFile(t *testing.T) {
	src := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(src, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("profiles/opencode/main/.local/share/opencode/auth.json", `{"token":"oc"}`)
	write("profiles/opencode/main/.local/share/opencode/storage.json", `{"cache":true}`)
	write("profiles/opencode/main/.local/bin/tool", "binary")
	write("profiles/opencode/main/.cache/data", "cache")

	out := filepath.Join(t.TempDir(), "backup.tar.gz")
	if _, _, err := Create(src, out, false, nil); err != nil {
		t.Fatalf("Create: %v", err)
	}

	f, err := os.Open(out)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	seen := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar.Next: %v", err)
		}
		seen[hdr.Name] = true
	}
	const auth = "profiles/opencode/main/.local/share/opencode/auth.json"
	if !seen[auth] {
		t.Fatal("OpenCode auth.json missing from lean backup")
	}
	for _, skipped := range []string{
		"profiles/opencode/main/.local/share/opencode/storage.json",
		"profiles/opencode/main/.local/bin/tool",
		"profiles/opencode/main/.cache/data",
	} {
		if seen[skipped] {
			t.Errorf("%s should be left out of lean backup", skipped)
		}
	}
}
