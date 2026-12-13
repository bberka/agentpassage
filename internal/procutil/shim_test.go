package procutil

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func TestResolveShimStandardNpmNodeWrapper(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "node_modules", "@zed-industries", "codex-acp", "dist", "index.js")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("// entry\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	nodeExe := filepath.Join(dir, "node.exe")
	if err := os.WriteFile(nodeExe, []byte("exe"), 0o755); err != nil {
		t.Fatal(err)
	}

	shim := filepath.Join(dir, "codex-acp.cmd")
	content := "@ECHO off\r\n" +
		"GOTO start\r\n" +
		":find_dp0\r\n" +
		"SET dp0=%~dp0\r\n" +
		"EXIT /b\r\n" +
		":start\r\n" +
		"SETLOCAL\r\n" +
		"CALL :find_dp0\r\n" +
		"IF EXIST \"%dp0%\\node.exe\" (\r\n" +
		"  SET \"_prog=%dp0%\\node.exe\"\r\n" +
		") ELSE (\r\n" +
		"  SET \"_prog=node\"\r\n" +
		"  SET PATHEXT=%PATHEXT:;.JS;=;%\r\n" +
		")\r\n" +
		"\r\n" +
		"endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & \"%_prog%\"  \"%dp0%\\node_modules\\@zed-industries\\codex-acp\\dist\\index.js\" %*\r\n"
	if err := os.WriteFile(shim, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	exe, prefix, ok := resolveShimWith(shim, os.ReadFile, os.Stat, func(string) (string, error) {
		return filepath.Join(dir, "fallback-node.exe"), nil
	})
	if !ok {
		t.Fatal("ResolveShim returned ok=false, want true")
	}
	if exe != nodeExe {
		t.Errorf("exe = %q, want %q", exe, nodeExe)
	}
	if !reflect.DeepEqual(prefix, []string{script}) {
		t.Errorf("prefix = %v, want [%q]", prefix, script)
	}
}

func TestResolveShimNpmNodeFallbackLookPathAndFlags(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "cli.js")
	if err := os.WriteFile(script, []byte("// cli\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(dir, "tool.cmd")
	content := "@echo off\r\n" +
		"endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & \"%_prog%\" --no-warnings \"%dp0%\\cli.js\" %*\r\n"
	if err := os.WriteFile(shim, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	fakeNode := filepath.Join(dir, "system-node.exe")
	exe, prefix, ok := resolveShimWith(shim, os.ReadFile, os.Stat, func(name string) (string, error) {
		if name == "node.exe" {
			return fakeNode, nil
		}
		return "", os.ErrNotExist
	})
	if !ok {
		t.Fatal("ResolveShim returned ok=false, want true")
	}
	if exe != fakeNode {
		t.Errorf("exe = %q, want %q", exe, fakeNode)
	}
	wantPrefix := []string{"--no-warnings", script}
	if !reflect.DeepEqual(prefix, wantPrefix) {
		t.Errorf("prefix = %v, want %v", prefix, wantPrefix)
	}
}

func TestResolveShimDirectExeWrapper(t *testing.T) {
	dir := t.TempDir()
	targetExe := filepath.Join(dir, "bin", "claude.exe")
	if err := os.MkdirAll(filepath.Dir(targetExe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(targetExe, []byte("exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(dir, "claude.cmd")
	content := "@echo off\r\n\"%~dp0\\bin\\claude.exe\" --no-mcp %*\r\n"
	if err := os.WriteFile(shim, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	exe, prefix, ok := resolveShimWith(shim, os.ReadFile, os.Stat, func(string) (string, error) {
		return "", os.ErrNotExist
	})
	if !ok {
		t.Fatal("ResolveShim returned ok=false, want true")
	}
	if exe != targetExe {
		t.Errorf("exe = %q, want %q", exe, targetExe)
	}
	if !reflect.DeepEqual(prefix, []string{"--no-mcp"}) {
		t.Errorf("prefix = %v, want [--no-mcp]", prefix)
	}
}

func TestResolveShimRejectsUnsafeOrNonShims(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "app.js")
	if err := os.WriteFile(script, []byte("// app\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	nodeExe := filepath.Join(dir, "node.exe")
	if err := os.WriteFile(nodeExe, []byte("exe"), 0o755); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		file    string
		content string
	}{
		{
			name:    "non-batch extension",
			file:    "tool.exe",
			content: "@echo off\r\n\"%_prog%\" \"%dp0%\\app.js\" %*\r\n",
		},
		{
			name:    "custom env mutation",
			file:    "env.cmd",
			content: "@echo off\r\nSET FOO=bar\r\n\"%_prog%\" \"%dp0%\\app.js\" %*\r\n",
		},
		{
			name:    "multiple commands",
			file:    "multi.cmd",
			content: "@echo off\r\necho hi\r\n\"%_prog%\" \"%dp0%\\app.js\" %*\r\n",
		},
		{
			name:    "redirection",
			file:    "redir.cmd",
			content: "@echo off\r\n\"%_prog%\" \"%dp0%\\app.js\" > out.txt %*\r\n",
		},
		{
			name:    "missing target script",
			file:    "missing.cmd",
			content: "@echo off\r\n\"%_prog%\" \"%dp0%\\does-not-exist.js\" %*\r\n",
		},
		{
			name:    "missing passthrough args",
			file:    "noargs.cmd",
			content: "@echo off\r\n\"%_prog%\" \"%dp0%\\app.js\"\r\n",
		},
		{
			name:    "single-line conditional",
			file:    "cond.cmd",
			content: "@echo off\r\nIF EXIST \"%dp0%\\override.exe\" \"%dp0%\\override.exe\" %*\r\n\"%_prog%\" \"%dp0%\\app.js\" %*\r\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.file)
			if err := os.WriteFile(p, []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			if exe, prefix, ok := resolveShimWith(p, os.ReadFile, os.Stat, func(string) (string, error) {
				return nodeExe, nil
			}); ok {
				t.Fatalf("expected ok=false for %s, got exe=%q prefix=%v", tc.name, exe, prefix)
			}
		})
	}
}

func TestResolveShimUnwrapsCodexJsToNativeExe(t *testing.T) {
	platPkg, triple := "codex-win32-x64", "x86_64-pc-windows-msvc"
	if runtime.GOARCH == "arm64" {
		platPkg, triple = "codex-win32-arm64", "aarch64-pc-windows-msvc"
	}

	makeShim := func(t *testing.T, dir string) (string, string) {
		t.Helper()
		script := filepath.Join(dir, "node_modules", "@openai", "codex", "bin", "codex.js")
		if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(script, []byte("// codex launcher\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		shim := filepath.Join(dir, "codex.cmd")
		content := "@ECHO off\r\n" +
			"endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & \"%_prog%\"  \"%dp0%\\node_modules\\@openai\\codex\\bin\\codex.js\" %*\r\n"
		if err := os.WriteFile(shim, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return shim, script
	}

	t.Run("nested platform package", func(t *testing.T) {
		dir := t.TempDir()
		shim, _ := makeShim(t, dir)
		nativeExe := filepath.Join(dir, "node_modules", "@openai", "codex", "node_modules", "@openai", platPkg, "vendor", triple, "bin", "codex.exe")
		if err := os.MkdirAll(filepath.Dir(nativeExe), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(nativeExe, []byte("exe"), 0o755); err != nil {
			t.Fatal(err)
		}

		exe, prefix, ok := resolveShimWith(shim, os.ReadFile, os.Stat, func(string) (string, error) {
			return filepath.Join(dir, "node.exe"), nil
		})
		if !ok {
			t.Fatal("ResolveShim returned ok=false, want true")
		}
		if exe != nativeExe {
			t.Errorf("exe = %q, want %q", exe, nativeExe)
		}
		if len(prefix) != 0 {
			t.Errorf("prefix = %v, want empty", prefix)
		}
	})

	t.Run("hoisted sibling platform package", func(t *testing.T) {
		dir := t.TempDir()
		shim, _ := makeShim(t, dir)
		nativeExe := filepath.Join(dir, "node_modules", "@openai", platPkg, "vendor", triple, "bin", "codex.exe")
		if err := os.MkdirAll(filepath.Dir(nativeExe), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(nativeExe, []byte("exe"), 0o755); err != nil {
			t.Fatal(err)
		}

		exe, prefix, ok := resolveShimWith(shim, os.ReadFile, os.Stat, func(string) (string, error) {
			return filepath.Join(dir, "node.exe"), nil
		})
		if !ok || exe != nativeExe || len(prefix) != 0 {
			t.Fatalf("got (%q, %v, %v), want (%q, nil, true)", exe, prefix, ok, nativeExe)
		}
	})

	t.Run("falls back to node.exe when native binary absent", func(t *testing.T) {
		dir := t.TempDir()
		shim, script := makeShim(t, dir)
		nodeExe := filepath.Join(dir, "node.exe")
		if err := os.WriteFile(nodeExe, []byte("exe"), 0o755); err != nil {
			t.Fatal(err)
		}

		exe, prefix, ok := resolveShimWith(shim, os.ReadFile, os.Stat, func(string) (string, error) {
			return nodeExe, nil
		})
		if !ok || exe != nodeExe || !reflect.DeepEqual(prefix, []string{script}) {
			t.Fatalf("got (%q, %v, %v), want (%q, [%q], true)", exe, prefix, ok, nodeExe, script)
		}
	})
}
