// Package hostexec defines a go/analysis analyzer that prevents unguarded
// live-host supervisor, daemon, or keychain exec calls.
package hostexec

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"

	"github.com/chorong-sh/chorong/tools/lint/internal/testtime"
	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"
)

const testguardPkgPath = "github.com/chorong-sh/chorong/pkg/testguard"

// guardedHostCommands are host-level supervisors, daemons, and user keychains
// that must never run live during tests.
var guardedHostCommands = map[string]bool{
	"launchctl":         true,
	"systemctl":         true,
	"agentbusd":         true,
	"/usr/bin/security": true,
}

// Analyzer flags direct os/exec.Command or os/exec.CommandContext calls to
// live host supervisors, daemons, or keychains unless guarded by
// pkg/testguard.ForbidInTest (and forbids them outright in *_test.go files).
var Analyzer = &analysis.Analyzer{
	Name:     "hostexec",
	Doc:      "require pkg/testguard.ForbidInTest before live host supervisor/daemon/keychain exec calls and forbid them in *_test.go",
	Requires: []*analysis.Analyzer{inspect.Analyzer},
	Run:      run,
}

func run(pass *analysis.Pass) (any, error) {
	ins, ok := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
	if !ok {
		return nil, nil
	}

	suppressions := make(map[*ast.File]testtime.SuppressionSet)
	nodeTypes := []ast.Node{
		(*ast.File)(nil),
		(*ast.CallExpr)(nil),
	}

	var curFile *ast.File
	var curIsTest bool
	ins.WithStack(nodeTypes, func(n ast.Node, push bool, stack []ast.Node) bool {
		if !push {
			return true
		}
		if file, ok := n.(*ast.File); ok {
			curFile = file
			curIsTest = testtime.IsTestFile(pass, file)
			return true
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || curFile == nil {
			return true
		}
		cmdName, ok := execCommandName(pass.TypesInfo, call)
		if !ok || !guardedHostCommands[cmdName] {
			return true
		}
		if !curIsTest && hasPrecedingTestGuard(pass.TypesInfo, stack, call.Pos()) {
			return true
		}
		sup, ok := suppressions[curFile]
		if !ok {
			sup = testtime.BuildSuppressionSet(pass.Fset, curFile, pass.Analyzer.Name)
			suppressions[curFile] = sup
		}
		if sup.Contains(pass.Fset, call.Pos()) {
			return true
		}
		if curIsTest {
			pass.Reportf(call.Pos(), "avoid executing live host command %q in tests; inject a fake runner/hook or //nolint:hostexec with a reason", cmdName)
		} else {
			pass.Reportf(call.Pos(), "unguarded live host command %q; call testguard.ForbidInTest first, route through pkg/service, or add //nolint:hostexec with a reason", cmdName)
		}
		return true
	})
	return nil, nil
}

func execCommandName(info *types.Info, call *ast.CallExpr) (string, bool) {
	var argIdx int
	switch {
	case testtime.IsPkgFunc(info, call, "os/exec", "Command"):
		argIdx = 0
	case testtime.IsPkgFunc(info, call, "os/exec", "CommandContext"):
		argIdx = 1
	default:
		return "", false
	}
	if len(call.Args) <= argIdx {
		return "", false
	}
	tv, ok := info.Types[call.Args[argIdx]]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(tv.Value), true
}

// hasPrecedingTestGuard reports whether the innermost enclosing function body
// contains a testguard.ForbidInTest call before pos.
func hasPrecedingTestGuard(info *types.Info, stack []ast.Node, pos token.Pos) bool {
	body := enclosingFuncBody(stack)
	if body == nil {
		return false
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found || n == nil {
			return false
		}
		// Do not descend into nested function literals; a guard inside a
		// nested closure does not execute before the outer call.
		if _, isLit := n.(*ast.FuncLit); isLit {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || call.Pos() >= pos {
			return true
		}
		if testtime.IsPkgFunc(info, call, testguardPkgPath, "ForbidInTest") {
			found = true
			return false
		}
		return true
	})
	return found
}

func enclosingFuncBody(stack []ast.Node) *ast.BlockStmt {
	for i := len(stack) - 2; i >= 0; i-- {
		switch fn := stack[i].(type) {
		case *ast.FuncDecl:
			return fn.Body
		case *ast.FuncLit:
			return fn.Body
		}
	}
	return nil
}
