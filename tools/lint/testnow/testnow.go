// Package testnow defines a go/analysis analyzer that flags unpinned
// time.Now() calls in *_test.go files outside testing/synctest bubbles.
package testnow

import (
	"go/ast"
	"go/token"
	"go/types"

	"github.com/chorong-sh/chorong/tools/lint/internal/testtime"
	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
)

// Analyzer flags unpinned time.Now() calls in *_test.go files outside
// testing/synctest.Test bubbles.
var Analyzer = &analysis.Analyzer{
	Name:     "testnow",
	Doc:      "flag unpinned time.Now() calls in *_test.go outside testing/synctest bubbles",
	Requires: []*analysis.Analyzer{inspect.Analyzer},
	Run:      run,
}

func run(pass *analysis.Pass) (any, error) {
	return nil, testtime.CheckTestCalls(pass, pass.Analyzer.Name, checkCall)
}

func checkCall(info *types.Info, call *ast.CallExpr, _ []ast.Node) (token.Pos, string, bool) {
	if testtime.IsPkgFunc(info, call, "time", "Now") {
		return call.Pos(), "avoid unpinned time.Now() in tests; pass a fixed timestamp, inject a clock, run inside synctest.Test, or add //nolint:testnow with a reason", true
	}
	return token.NoPos, "", false
}
