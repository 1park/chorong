// Package testsynctest defines a go/analysis analyzer that flags wall-clock
// time.Sleep and idle <-time.After calls in *_test.go files outside
// testing/synctest bubbles.
package testsynctest

import (
	"go/ast"
	"go/token"
	"go/types"

	"github.com/chorong-sh/chorong/tools/lint/internal/testtime"
	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
)

// Analyzer flags wall-clock time.Sleep and idle <-time.After calls in
// *_test.go files outside testing/synctest.Test bubbles.
var Analyzer = &analysis.Analyzer{
	Name:     "testsynctest",
	Doc:      "flag wall-clock time.Sleep and idle <-time.After calls in *_test.go outside testing/synctest bubbles",
	Requires: []*analysis.Analyzer{inspect.Analyzer},
	Run:      run,
}

func run(pass *analysis.Pass) (any, error) {
	return nil, testtime.CheckTestCalls(pass, pass.Analyzer.Name, checkCall)
}

func checkCall(info *types.Info, call *ast.CallExpr, stack []ast.Node) (token.Pos, string, bool) {
	if testtime.IsPkgFunc(info, call, "time", "Sleep") {
		return call.Pos(), "avoid wall-clock time.Sleep in tests; use testing/synctest (synctest.Test), channel synchronization, or //nolint:testsynctest with a reason for OS/network/process integration tests", true
	}
	if testtime.IsIdleTimeAfter(info, stack, call) {
		return call.Pos(), "avoid idle <-time.After in tests; use testing/synctest (synctest.Test), channel synchronization, or //nolint:testsynctest with a reason for OS/network/process integration tests", true
	}
	return token.NoPos, "", false
}
