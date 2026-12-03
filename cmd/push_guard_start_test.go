package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// Jobs opened before an update get the pre-push hook when nairid starts, not only at a new job.
// main can't run in a test, so this reads it: after the git checks it writes the hook.
func TestStart_WritesThePushGuardAfterTheGitChecks(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var validated, installed token.Pos
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "main" || fn.Recv != nil {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
				switch selector.Sel.Name {
				case "ValidateGitEnvironment":
					validated = call.Pos()
				case "InstallPushGuard":
					installed = call.Pos()
				}
			}
			return true
		})
	}
	if !validated.IsValid() || !installed.IsValid() || installed < validated {
		t.Errorf("main must call InstallPushGuard after ValidateGitEnvironment (positions %d and %d)", validated, installed)
	}
}
