package procutil_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// interactiveExecAllowlist documents the only non-test exec.Command /
// exec.CommandContext sites allowed to bypass procutil.HideWindow.
// Entries are keyed by repo-relative slash path + ":" + enclosing function name.
var interactiveExecAllowlist = map[string]string{
	"cmd/apx/cli_extra.go:runRemoteStart":                "interactive apx expose tunnel attached to user terminal",
	"cmd/apx/main.go:cmdInstall":                         "interactive apx install attached to user terminal",
	"internal/backend/acpbackend/client.go:LoginCommand": "interactive agent login attached to user terminal",
	"internal/backend/clibackend/client.go:LoginCommand": "interactive CLI login attached to user terminal",
	"internal/sandbox/sandbox_linux.go:available":        "Linux-only (//go:build linux) bwrap capability probe",
	"internal/sandbox/sandbox_linux.go:networkAvailable": "Linux-only (//go:build linux) bwrap network probe",
	"internal/sandbox/sandbox_linux.go:bwrapScoped":      "Linux-only (//go:build linux) bwrap scope probe",
}

// TestAllBackgroundExecCommandsUseProcutil enforces that every non-interactive
// exec.Command / exec.CommandContext call in cmd/ and internal/ is routed
// through procutil.HideWindow so Windows background spawns cannot flash console
// windows.
func TestAllBackgroundExecCommandsUseProcutil(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	repoRoot := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", ".."))

	fset := token.NewFileSet()
	var violations []string

	for _, rootDir := range []string{"cmd", "internal"} {
		absRoot := filepath.Join(repoRoot, rootDir)
		err := filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			relPath, err := filepath.Rel(repoRoot, path)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(relPath)

			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				t.Errorf("parse %s: %v", relSlash, err)
				return nil
			}

			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				funcName := fn.Name.Name
				if _, exempt := interactiveExecAllowlist[relSlash+":"+funcName]; exempt {
					continue
				}
				checkFuncExecCalls(fset, relSlash, funcName, fn.Body, &violations)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", rootDir, err)
		}
	}

	if len(violations) > 0 {
		t.Fatalf("found exec.Command calls not wrapped in procutil.HideWindow:\n  %s", strings.Join(violations, "\n  "))
	}
}

func checkFuncExecCalls(fset *token.FileSet, relSlash, funcName string, body *ast.BlockStmt, violations *[]string) {
	// Collect variable names passed to procutil.HideWindow(v) within this function.
	hiddenVars := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || !isProcutilHideWindow(call) || len(call.Args) != 1 {
			return true
		}
		if ident, ok := call.Args[0].(*ast.Ident); ok {
			hiddenVars[ident.Name] = true
		}
		return true
	})

	// Walk with parent stack so we can recognize procutil.HideWindow(exec.Command(...))
	// and v := exec.Command(...) where v is passed to procutil.HideWindow(v).
	var stack []ast.Node
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok && isExecCommand(call) {
			if !isCoveredByHideWindow(call, stack, hiddenVars) {
				pos := fset.Position(call.Pos())
				*violations = append(*violations, relSlash+":"+itoa(pos.Line)+" ("+funcName+")")
			}
		}
		stack = append(stack, n)
		return true
	})
}

func isCoveredByHideWindow(call *ast.CallExpr, ancestors []ast.Node, hiddenVars map[string]bool) bool {
	if len(ancestors) == 0 {
		return false
	}
	parent := ancestors[len(ancestors)-1]
	// Case 1: direct wrap procutil.HideWindow(exec.Command(...))
	if pCall, ok := parent.(*ast.CallExpr); ok && isProcutilHideWindow(pCall) {
		return true
	}
	// Case 2: assigned to a variable that is later passed to procutil.HideWindow(v)
	if assign, ok := parent.(*ast.AssignStmt); ok && len(assign.Lhs) == len(assign.Rhs) {
		for i, rhs := range assign.Rhs {
			if rhs == call {
				if ident, ok := assign.Lhs[i].(*ast.Ident); ok && hiddenVars[ident.Name] {
					return true
				}
			}
		}
	}
	return false
}

func isExecCommand(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	ident, ok := sel.X.(*ast.Ident)
	if !ok || ident.Name != "exec" {
		return false
	}
	return sel.Sel.Name == "Command" || sel.Sel.Name == "CommandContext"
}

func isProcutilHideWindow(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	ident, ok := sel.X.(*ast.Ident)
	if !ok || ident.Name != "procutil" {
		return false
	}
	return sel.Sel.Name == "HideWindow"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
