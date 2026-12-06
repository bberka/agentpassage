package main

import (
	"archive/tar"
	"compress/gzip"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func put(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func exists(root, rel string) bool { _, err := os.Stat(filepath.Join(root, rel)); return err == nil }

func TestBackupRestoreRoundTrip(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	put(t, src, "config.toml", "a=1")
	put(t, src, "sessions/s.json", "{}")
	put(t, src, "logs/x.log", "log")
	put(t, src, "bin/apx", "bin")
	put(t, src, "config.toml.lock", "")
	put(t, src, "config.toml.pre-x.123", "old")
	put(t, src, "profiles/codex/a/auth.json", "tok")
	put(t, src, "profiles/codex/a/cache/blob", "c")
	put(t, src, "profiles/codex/a/big.bin", string(make([]byte, maxProfileFile+1)))
	file := filepath.Join(t.TempDir(), "b.tar.gz")
	if _, _, err := backupData(src, file, false, map[string]string{"acct": "sekret"}); err != nil {
		t.Fatal(err)
	}
	put(t, dst, "config.toml", "local")
	n, saved, err := restoreData(dst, file)
	if b, _ := os.ReadFile(filepath.Join(dst, "secrets.json")); !strings.Contains(string(b), "sekret") {
		t.Fatal("keyring secret not in backup")
	}
	if !exists(dst, "profiles/codex/a/auth.json") {
		t.Fatal("login in profile not backed up")
	}
	if err != nil || n != 4 {
		t.Fatalf("restore: %d %v", n, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "config.toml")); string(b) != "a=1" {
		t.Fatalf("config not restored: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(saved, "config.toml")); string(b) != "local" {
		t.Fatal("replaced file not kept")
	}
	for _, rel := range []string{"logs/x.log", "bin/apx", "config.toml.lock", "config.toml.pre-x.123", "profiles/codex/a/cache/blob", "profiles/codex/a/big.bin"} {
		if exists(dst, rel) {
			t.Errorf("%s should not be in the backup", rel)
		}
	}
	file2 := filepath.Join(t.TempDir(), "p.tar.gz")
	if _, _, err := backupData(src, file2, true, nil); err != nil {
		t.Fatal(err)
	}
	dst2 := t.TempDir()
	if _, _, err := restoreData(dst2, file2); err != nil || !exists(dst2, "profiles/codex/a/big.bin") || !exists(dst2, "profiles/codex/a/cache/blob") {
		t.Fatalf("--full dropped profile files: %v", err)
	}
}

func TestRestoreRejectsTraversal(t *testing.T) {
	file := filepath.Join(t.TempDir(), "evil.tar.gz")
	f, _ := os.Create(file)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "../evil", Mode: 0o600, Size: 1, Typeflag: tar.TypeReg})
	tw.Write([]byte("x"))
	tw.Close()
	gz.Close()
	f.Close()
	parent := t.TempDir()
	dst := filepath.Join(parent, "data")
	if _, _, err := restoreData(dst, file); err == nil {
		t.Fatal("traversal accepted")
	}
	if exists(parent, "evil") {
		t.Fatal("file escaped data dir")
	}
}

func TestRestoreRefusesSymlinkedFolder(t *testing.T) {
	src, dst, outside := t.TempDir(), t.TempDir(), t.TempDir()
	put(t, src, "profiles/codex/a/auth.json", "tok")
	file := filepath.Join(t.TempDir(), "b.tar.gz")
	if _, _, err := backupData(src, file, false, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dst, "profiles", "codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dst, "profiles", "codex", "a")); err != nil {
		t.Skip("symlinks not available:", err)
	}
	if _, _, err := restoreData(dst, file); err == nil {
		t.Fatal("restore followed a symlinked folder")
	}
	if exists(outside, "auth.json") {
		t.Fatal("file written outside the data directory")
	}
}

func TestBackupReplacesLooseFileWithPrivateMode(t *testing.T) {
	src := t.TempDir()
	put(t, src, "config.toml", "a=1")
	out := filepath.Join(t.TempDir(), "b.tar.gz")
	if err := os.WriteFile(out, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := backupData(src, out, false, nil); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(out); st.Mode().Perm()&0o077 != 0 && filepath.Separator == '/' {
		t.Fatalf("backup mode %v is not private", st.Mode().Perm())
	}
}

func TestBackupFailureKeepsOldFile(t *testing.T) {
	src := t.TempDir()
	put(t, src, "secrets.json", "not json")
	out := filepath.Join(t.TempDir(), "b.tar.gz")
	os.WriteFile(out, []byte("old"), 0o600)
	if _, _, err := backupData(src, out, false, nil); err == nil {
		t.Fatal("bad secrets.json accepted")
	}
	if b, _ := os.ReadFile(out); string(b) != "old" {
		t.Fatal("earlier backup destroyed by a failed run")
	}
}

func TestBackupCountsSymlinks(t *testing.T) {
	src := t.TempDir()
	put(t, src, "config.toml", "a=1")
	if err := os.Symlink("/nowhere", filepath.Join(src, "link")); err != nil {
		t.Skip("symlinks not available:", err)
	}
	_, links, err := backupData(src, filepath.Join(t.TempDir(), "b.tar.gz"), false, nil)
	if err != nil || links != 1 {
		t.Fatalf("links=%d err=%v", links, err)
	}
}

func TestPortServing(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	if !portServing(port) {
		t.Fatal("open port not detected")
	}
	l.Close()
	if portServing(port) {
		t.Fatal("closed port reported as serving")
	}
}
