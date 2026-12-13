package procutil

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const maxShimBytes = 16 * 1024

// ResolveShim inspects a Windows .cmd/.bat wrapper script (such as an npm
// cmd-shim) and, when it is a simple node.js or direct .exe launcher without
// custom shell logic or environment mutations, returns the underlying
// executable path and any fixed prefix arguments. Calling the resolved
// executable directly avoids spawning an intermediate cmd.exe process.
func ResolveShim(shimPath string) (exe string, prefixArgs []string, ok bool) {
	return resolveShimWith(shimPath, os.ReadFile, os.Stat, exec.LookPath)
}

func resolveShimWith(
	shimPath string,
	readFile func(string) ([]byte, error),
	stat func(string) (os.FileInfo, error),
	lookPath func(string) (string, error),
) (string, []string, bool) {
	if !isBatchShimPath(shimPath) {
		return "", nil, false
	}
	raw, err := readFile(shimPath)
	if err != nil || len(raw) == 0 || len(raw) > maxShimBytes {
		return "", nil, false
	}
	return parseCmdShim(shimPath, string(raw), stat, lookPath)
}

func isBatchShimPath(p string) bool {
	ext := strings.ToLower(filepath.Ext(p))
	return ext == ".cmd" || ext == ".bat"
}

// parseCmdShim parses standard npm/pnpm cmd-shim wrappers and simple direct
// .exe wrapper batch files. Any script with custom batch logic or environment
// mutations returns ok=false so callers fall back to running the shim itself.
func parseCmdShim(
	shimPath string,
	content string,
	stat func(string) (os.FileInfo, error),
	lookPath func(string) (string, error),
) (string, []string, bool) {
	shimDir := filepath.Dir(shimPath)
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")

	var lastCmd string
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		upper := strings.ToUpper(line)
		// Skip comments and harmless labels/boilerplate.
		if strings.HasPrefix(upper, "REM ") || strings.HasPrefix(line, "::") || strings.HasPrefix(line, ":") {
			continue
		}
		if upper == "@ECHO OFF" || upper == "ECHO OFF" || upper == "SETLOCAL" || upper == "ENDLOCAL" ||
			upper == "GOTO START" || upper == "EXIT /B" || upper == "CALL :FIND_DP0" ||
			((strings.HasPrefix(upper, "IF EXIST ") || strings.HasPrefix(upper, "IF NOT EXIST ")) && strings.HasSuffix(upper, "(")) ||
			upper == ") ELSE (" || upper == ")" {
			continue
		}
		if strings.HasPrefix(upper, "SET ") {
			if !isAllowedShimSet(line[4:]) {
				return "", nil, false
			}
			continue
		}
		// Reject unsafe batch constructs (loops, external CALLs, shell launches).
		if strings.HasPrefix(upper, "FOR ") || strings.HasPrefix(upper, "CALL ") ||
			strings.HasPrefix(upper, "START ") || strings.HasPrefix(upper, "POWERSHELL") {
			return "", nil, false
		}
		if lastCmd != "" {
			// Multiple commands mean custom batch logic; fall back safely.
			return "", nil, false
		}
		lastCmd = line
	}

	if lastCmd == "" || !strings.HasSuffix(strings.TrimSpace(lastCmd), "%*") {
		return "", nil, false
	}

	// Strip standard npm cmd-shim prefix:
	//   endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & "%_prog%"  "%dp0%\..." %*
	cmdPart := strings.TrimSpace(lastCmd)
	if idx := strings.LastIndex(cmdPart, "&"); idx >= 0 {
		prefix := strings.ToLower(strings.TrimSpace(cmdPart[:idx]))
		if !strings.Contains(prefix, "endlocal") || !strings.Contains(prefix, "title %comspec%") {
			return "", nil, false
		}
		cmdPart = strings.TrimSpace(cmdPart[idx+1:])
	}

	// Must end with %* and contain no redirections or pipes.
	if !strings.HasSuffix(cmdPart, "%*") {
		return "", nil, false
	}
	cmdPart = strings.TrimSpace(strings.TrimSuffix(cmdPart, "%*"))
	if strings.ContainsAny(cmdPart, "|<>^") {
		return "", nil, false
	}

	tokens, ok := splitBatchTokens(cmdPart)
	if !ok || len(tokens) == 0 {
		return "", nil, false
	}

	first := tokens[0]
	firstLower := strings.ToLower(first)

	// Case 1: node.js shim ("%_prog%" [node flags...] "%dp0%\script.js")
	if firstLower == "%_prog%" || firstLower == "%node_exe%" || firstLower == "node" || firstLower == "node.exe" ||
		strings.HasSuffix(firstLower, `\node.exe`) || strings.HasSuffix(firstLower, `/node.exe`) {
		if len(tokens) < 2 {
			return "", nil, false
		}
		scriptIdx := -1
		var nodeFlags []string
		for i := 1; i < len(tokens); i++ {
			tok := expandShimDir(tokens[i], shimDir)
			if strings.Contains(tok, "%") {
				return "", nil, false
			}
			if scriptIdx == -1 && strings.HasPrefix(tok, "-") {
				nodeFlags = append(nodeFlags, tok)
				continue
			}
			if scriptIdx == -1 {
				scriptIdx = i
				break
			}
		}
		if scriptIdx == -1 || scriptIdx != len(tokens)-1 {
			return "", nil, false
		}
		scriptPath := filepath.Clean(expandShimDir(tokens[scriptIdx], shimDir))
		if !fileExists(scriptPath, stat) {
			return "", nil, false
		}
		if len(nodeFlags) == 0 {
			if nativeExe, ok := resolveNativeCodexExe(scriptPath, stat); ok {
				return nativeExe, nil, true
			}
		}
		nodePath, ok := resolveShimNode(first, shimDir, stat, lookPath)
		if !ok {
			return "", nil, false
		}
		prefix := append(nodeFlags, scriptPath)
		return nodePath, prefix, true
	}

	// Case 2: direct .exe shim ("%dp0%\node_modules\...\claude.exe" [fixed args...])
	exePath := filepath.Clean(expandShimDir(first, shimDir))
	if strings.Contains(exePath, "%") || !strings.EqualFold(filepath.Ext(exePath), ".exe") {
		return "", nil, false
	}
	if !fileExists(exePath, stat) {
		return "", nil, false
	}
	var fixedArgs []string
	for _, tok := range tokens[1:] {
		expanded := expandShimDir(tok, shimDir)
		if strings.Contains(expanded, "%") {
			return "", nil, false
		}
		fixedArgs = append(fixedArgs, expanded)
	}
	return exePath, fixedArgs, true
}

func isAllowedShimSet(expr string) bool {
	s := strings.TrimSpace(expr)
	s = strings.Trim(s, `"`)
	eq := strings.IndexByte(s, '=')
	if eq <= 0 {
		return false
	}
	name := strings.ToUpper(strings.TrimSpace(s[:eq]))
	switch name {
	case "DP0", "_PROG", "PATHEXT", "NODE_EXE":
		return true
	default:
		return false
	}
}

func expandShimDir(s, shimDir string) string {
	// Normalize both %dp0%\foo and %~dp0\foo (plus %dp0%foo / %~dp0foo).
	repl := strings.NewReplacer(
		`%dp0%\`, shimDir+string(filepath.Separator),
		`%DP0%\`, shimDir+string(filepath.Separator),
		`%~dp0\`, shimDir+string(filepath.Separator),
		`%~DP0\`, shimDir+string(filepath.Separator),
		`%dp0%/`, shimDir+string(filepath.Separator),
		`%~dp0/`, shimDir+string(filepath.Separator),
		`%dp0%`, shimDir+string(filepath.Separator),
		`%DP0%`, shimDir+string(filepath.Separator),
		`%~dp0`, shimDir+string(filepath.Separator),
		`%~DP0`, shimDir+string(filepath.Separator),
	)
	return filepath.FromSlash(strings.ReplaceAll(repl.Replace(s), `\`, `/`))
}

func resolveShimNode(first, shimDir string, stat func(string) (os.FileInfo, error), lookPath func(string) (string, error)) (string, bool) {
	localNode := filepath.Join(shimDir, "node.exe")
	if fileExists(localNode, stat) {
		return localNode, true
	}
	expanded := filepath.Clean(expandShimDir(first, shimDir))
	if !strings.Contains(expanded, "%") && strings.EqualFold(filepath.Ext(expanded), ".exe") && fileExists(expanded, stat) {
		return expanded, true
	}
	for _, candidate := range []string{"node.exe", "node"} {
		if p, err := lookPath(candidate); err == nil && p != "" {
			return p, true
		}
	}
	return "", false
}

func fileExists(path string, stat func(string) (os.FileInfo, error)) bool {
	info, err := stat(path)
	return err == nil && !info.IsDir()
}

// resolveNativeCodexExe unwraps @openai/codex's Node launcher script
// (bin/codex.js) directly to its vendored Windows native codex.exe binary.
// Running codex.exe directly avoids both cmd.exe and the intermediate node.exe
// wrapper that spawns codex.exe without windowsHide.
func resolveNativeCodexExe(scriptPath string, stat func(string) (os.FileInfo, error)) (string, bool) {
	norm := strings.ToLower(filepath.ToSlash(scriptPath))
	if !strings.HasSuffix(norm, "/@openai/codex/bin/codex.js") {
		return "", false
	}
	pkgRoot := filepath.Dir(filepath.Dir(scriptPath))
	platPkg, triple := "codex-win32-x64", "x86_64-pc-windows-msvc"
	if runtime.GOARCH == "arm64" {
		platPkg, triple = "codex-win32-arm64", "aarch64-pc-windows-msvc"
	}
	candidates := []string{
		filepath.Join(pkgRoot, "node_modules", "@openai", platPkg, "vendor", triple, "bin", "codex.exe"),
		filepath.Join(pkgRoot, "vendor", triple, "bin", "codex.exe"),
		filepath.Join(filepath.Dir(pkgRoot), platPkg, "vendor", triple, "bin", "codex.exe"),
	}
	for _, c := range candidates {
		if fileExists(c, stat) {
			return c, true
		}
	}
	return "", false
}

// splitBatchTokens splits a batch command line into arguments, respecting
// double-quoted tokens. Unclosed quotes return ok=false.
func splitBatchTokens(s string) ([]string, bool) {
	var tokens []string
	var cur strings.Builder
	inQuote := false
	hasToken := false

	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch ch {
		case '"':
			inQuote = !inQuote
			hasToken = true
		case ' ', '\t':
			if inQuote {
				cur.WriteByte(ch)
			} else if hasToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				hasToken = false
			}
		default:
			cur.WriteByte(ch)
			hasToken = true
		}
	}
	if inQuote {
		return nil, false
	}
	if hasToken {
		tokens = append(tokens, cur.String())
	}
	return tokens, true
}
