package selfupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSameCommit(t *testing.T) {
	tests := []struct {
		current string
		remote  string
		want    bool
	}{
		{"ee537c4", "ee537c4891234567890abcdef1234567890abcde", true},
		{"EE537C4", "ee537c4891234567890abcdef1234567890abcde", true},
		{"ee537c4891234567890", "ee537c4", true},
		{"e267ab1", "ee537c4891234567890abcdef1234567890abcde", false},
		{"", "ee537c4891234567890abcdef1234567890abcde", false},
		{"ee537c", "ee537c4891234567890abcdef1234567890abcde", false},
	}
	for _, tc := range tests {
		if got := SameCommit(tc.current, tc.remote); got != tc.want {
			t.Errorf("SameCommit(%q, %q) = %v, want %v", tc.current, tc.remote, got, tc.want)
		}
	}
}

func TestCheckLatestGitHubAPI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/bberka/agentpassage/commits/main" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"sha": "ee537c4891234567890abcdef1234567890abcde",
			"commit": {
				"message": "Add apx update command\n\nDetailed body line",
				"committer": {"date": "2026-12-09T12:00:00Z"}
			}
		}`))
	}))
	defer srv.Close()

	info, err := CheckLatest(context.Background(), srv.Client(), srv.URL, "bberka/agentpassage", "main")
	if err != nil {
		t.Fatalf("CheckLatest: %v", err)
	}
	if info.ShortSHA != "ee537c4" {
		t.Errorf("ShortSHA = %q, want ee537c4", info.ShortSHA)
	}
	if info.Subject != "Add apx update command" {
		t.Errorf("Subject = %q, want %q", info.Subject, "Add apx update command")
	}

	if _, err := CheckLatest(context.Background(), srv.Client(), srv.URL, "bberka/agentpassage", "missing"); err == nil {
		t.Fatal("expected error for 404 branch")
	}
}

func TestExtractTarGz(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	addFile := func(name, content string) {
		t.Helper()
		hdr := &tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(content)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}

	addFile("agentpassage-main/go.mod", "module example.com/apx\n")
	addFile("agentpassage-main/cmd/apx/main.go", "package main\n")
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(t.TempDir(), "src")
	if err := ExtractTarGz(&buf, dest); err != nil {
		t.Fatalf("ExtractTarGz: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "cmd", "apx", "main.go"))
	if err != nil {
		t.Fatalf("read extracted file: %v", err)
	}
	if string(got) != "package main\n" {
		t.Errorf("extracted content = %q, want %q", string(got), "package main\n")
	}
}

func TestExtractTarGzRejectsTraversal(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	hdr := &tar.Header{
		Name:     "repo-main/../../escape.txt",
		Mode:     0o644,
		Size:     4,
		Typeflag: tar.TypeReg,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("evil")); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = gz.Close()

	err := ExtractTarGz(&buf, filepath.Join(t.TempDir(), "src"))
	if err == nil || !strings.Contains(err.Error(), "invalid archive path") {
		t.Fatalf("expected invalid archive path error, got %v", err)
	}
}

func TestReplaceBinary(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "apx")
	if err := os.WriteFile(target, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	newBin := filepath.Join(t.TempDir(), "apx-new")
	if err := os.WriteFile(newBin, []byte("new-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := ReplaceBinary(newBin, target); err != nil {
		t.Fatalf("ReplaceBinary: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new-binary" {
		t.Errorf("target content = %q, want new-binary", string(got))
	}
}

func TestClassifyCommand(t *testing.T) {
	tests := []struct {
		cmd  string
		want string
	}{
		{`apx`, "tui"},
		{`"C:\Users\berg\go\bin\apx.exe"`, "tui"},
		{`"C:\Users\berg\go\bin\apx.exe" serve`, "serve"},
		{`/usr/local/bin/apx acp`, "acp"},
		{`apx mcp`, "mcp"},
		{`apx --port 8788`, "tui"},
		{`apx --port 8788 serve`, "serve"},
	}
	for _, tc := range tests {
		if got := ClassifyCommand(tc.cmd); got != tc.want {
			t.Errorf("ClassifyCommand(%q) = %q, want %q", tc.cmd, got, tc.want)
		}
	}
}

func TestParseDarwinPS(t *testing.T) {
	replacedAt := time.Date(2026, 12, 9, 15, 0, 0, 0, time.Local)
	psOut := strings.Join([]string{
		"101 Wed Dec  9 14:30:00 2026 /Users/berg/.local/bin/apx acp",
		"102 Wed Dec  9 14:45:00 2026 /Users/berg/.local/bin/apx serve",
		"103 Wed Dec  9 15:01:00 2026 /Users/berg/.local/bin/apx serve",
		"104 Wed Dec  9 14:00:00 2026 /usr/bin/python3 app.py",
		"105 Wed Dec  9 14:59:00 2026 /Users/berg/.local/bin/apx update",
	}, "\n")

	procs := parseDarwinPS(psOut, "/Users/berg/.local/bin/apx", replacedAt, 105)
	if len(procs) != 2 {
		t.Fatalf("got %d processes, want 2: %+v", len(procs), procs)
	}
	if procs[0].PID != 101 || procs[0].Kind != "acp" {
		t.Errorf("procs[0] = %+v, want PID 101 acp", procs[0])
	}
	if procs[1].PID != 102 || procs[1].Kind != "serve" {
		t.Errorf("procs[1] = %+v, want PID 102 serve", procs[1])
	}
}

func TestParseWindowsProcesses(t *testing.T) {
	replacedAt := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)

	// Single object JSON (PowerShell emits an object when only 1 item matches).
	single := `{"ProcessId":201,"ExecutablePath":"C:\\Users\\berg\\go\\bin\\apx.exe.old","CommandLine":"\"C:\\Users\\berg\\go\\bin\\apx.exe\" acp","CreationDate":"2026-12-09T14:00:00Z"}`
	procs, err := parseWindowsProcesses([]byte(single), `C:\Users\berg\go\bin\apx.exe`, replacedAt, 999)
	if err != nil {
		t.Fatalf("parseWindowsProcesses single: %v", err)
	}
	if len(procs) != 1 || procs[0].PID != 201 || procs[0].Kind != "acp" {
		t.Fatalf("single result = %+v, want PID 201 acp", procs)
	}

	// Array JSON with old, new (post-replace), and self PID.
	array := `[
		{"ProcessId":301,"ExecutablePath":"C:\\Users\\berg\\go\\bin\\apx.exe.old","CommandLine":"apx.exe acp","CreationDate":"2026-12-09T14:10:00Z"},
		{"ProcessId":302,"ExecutablePath":"C:\\Users\\berg\\go\\bin\\apx.exe","CommandLine":"apx.exe serve","CreationDate":"2026-12-09T15:00:05Z"},
		{"ProcessId":303,"ExecutablePath":"C:\\Users\\berg\\go\\bin\\apx.exe.old","CommandLine":"apx.exe update","CreationDate":"2026-12-09T14:59:59Z"}
	]`
	procs, err = parseWindowsProcesses([]byte(array), `C:\Users\berg\go\bin\apx.exe`, replacedAt, 303)
	if err != nil {
		t.Fatalf("parseWindowsProcesses array: %v", err)
	}
	if len(procs) != 1 || procs[0].PID != 301 {
		t.Fatalf("array result = %+v, want only PID 301", procs)
	}
}
