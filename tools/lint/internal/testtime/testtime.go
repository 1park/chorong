// Package testtime provides shared AST and type-checking helpers for nogo
// analyzers that inspect time usage in Go test files.
package testtime

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"
	"golang.org/x/tools/go/types/typeutil"
)

// CallChecker inspects a call expression inside a *_test.go file outside a
// synctest.Test bubble. If it returns report == true, a diagnostic is emitted
// at pos with msg unless suppressed by a matching //nolint directive.
type CallChecker func(info *types.Info, call *ast.CallExpr, stack []ast.Node) (pos token.Pos, msg string, report bool)

// CheckTestCalls walks every *_test.go file in pass, skipping calls inside a
// testing/synctest.Test bubble and diagnostics suppressed by //nolint, and
// delegates call inspection to check.
func CheckTestCalls(pass *analysis.Pass, analyzerName string, check CallChecker) error {
	ins, ok := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
	if !ok {
		return nil
	}

	suppressions := make(map[*ast.File]SuppressionSet)
	nodeTypes := []ast.Node{
		(*ast.File)(nil),
		(*ast.CallExpr)(nil),
	}

	var curFile *ast.File
	ins.WithStack(nodeTypes, func(n ast.Node, push bool, stack []ast.Node) bool {
		if !push {
			return true
		}
		if file, ok := n.(*ast.File); ok {
			if !IsTestFile(pass, file) {
				return false
			}
			curFile = file
			return true
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || curFile == nil {
			return true
		}
		if InSynctestBubble(pass.TypesInfo, stack) {
			return true
		}
		pos, msg, report := check(pass.TypesInfo, call, stack)
		if !report {
			return true
		}
		sup, ok := suppressions[curFile]
		if !ok {
			sup = BuildSuppressionSet(pass.Fset, curFile, analyzerName)
			suppressions[curFile] = sup
		}
		if sup.Contains(pass.Fset, pos) {
			return true
		}
		pass.Reportf(pos, "%s", msg)
		return true
	})
	return nil
}

// IsPkgFunc reports whether call statically invokes pkgPath.name.
func IsPkgFunc(info *types.Info, call *ast.CallExpr, pkgPath, name string) bool {
	fn := typeutil.StaticCallee(info, call)
	return fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == pkgPath && fn.Name() == name
}

// InSynctestBubble reports whether the node at the top of stack is lexically
// inside the callback passed to testing/synctest.Test(t, func(*testing.T) { ... }).
func InSynctestBubble(info *types.Info, stack []ast.Node) bool {
	for i := 0; i+1 < len(stack); i++ {
		call, ok := stack[i].(*ast.CallExpr)
		if !ok || len(call.Args) < 2 {
			continue
		}
		if !IsPkgFunc(info, call, "testing/synctest", "Test") {
			continue
		}
		fnArg := ast.Unparen(call.Args[1])
		if _, isLit := fnArg.(*ast.FuncLit); isLit && fnArg == stack[i+1] {
			return true
		}
	}
	return false
}

// IsIdleTimeAfter reports whether call is time.After(...) directly received
// as an idle sleep (not a timeout branch in a multi-case select statement).
func IsIdleTimeAfter(info *types.Info, stack []ast.Node, call *ast.CallExpr) bool {
	if !IsPkgFunc(info, call, "time", "After") {
		return false
	}
	if len(stack) < 2 {
		return false
	}
	unary, ok := stack[len(stack)-2].(*ast.UnaryExpr)
	if !ok || unary.Op != token.ARROW || unary.X != call {
		return false
	}
	// Allow `case <-time.After(...):` when paired with at least one other branch
	// in a select statement, since that is a deadline guard rather than an idle sleep.
	for i := len(stack) - 3; i >= 1; i-- {
		clause, ok := stack[i].(*ast.CommClause)
		if !ok {
			continue
		}
		// Only exempt if the receive is part of the CommClause's header event,
		// not inside the CommClause's body statements.
		if i-2 >= 0 {
			if sel, ok := stack[i-2].(*ast.SelectStmt); ok && sel.Body != nil && len(sel.Body.List) > 1 {
				if clause.Comm == stack[i+1] {
					return false
				}
			}
		}
		break
	}
	return true
}

// IsTestFile reports whether file is a *_test.go file.
func IsTestFile(pass *analysis.Pass, file *ast.File) bool {
	tf := pass.Fset.File(file.Pos())
	if tf == nil {
		return false
	}
	return strings.HasSuffix(tf.Name(), "_test.go")
}

type lineRange struct {
	from int
	to   int
}

// SuppressionSet tracks line ranges suppressed by //nolint directives for a
// specific analyzer in one file.
type SuppressionSet struct {
	ranges []lineRange
}

// Contains reports whether pos falls on a suppressed line.
func (s SuppressionSet) Contains(fset *token.FileSet, pos token.Pos) bool {
	if !pos.IsValid() {
		return false
	}
	line := fset.Position(pos).Line
	for _, r := range s.ranges {
		if line >= r.from && line <= r.to {
			return true
		}
	}
	return false
}

// BuildSuppressionSet collects all //nolint directives targeting analyzerName
// in file.
func BuildSuppressionSet(fset *token.FileSet, file *ast.File, analyzerName string) SuppressionSet {
	var ranges []lineRange
	commentMap := ast.NewCommentMap(fset, file, file.Comments)
	for node, groups := range commentMap {
		if anyGroupSuppresses(groups, analyzerName) {
			ranges = append(ranges, lineRange{
				from: fset.Position(node.Pos()).Line,
				to:   fset.Position(node.End()).Line,
			})
		}
	}
	// Also record exact comment lines so inline //nolint directives on control
	// headers (such as `if ... { //nolint:...`) still apply reliably.
	for _, group := range file.Comments {
		for _, comm := range group.List {
			if commentSuppresses(comm.Text, analyzerName) {
				line := fset.Position(comm.Slash).Line
				ranges = append(ranges, lineRange{from: line, to: line})
			}
		}
	}
	return SuppressionSet{ranges: ranges}
}

func anyGroupSuppresses(groups []*ast.CommentGroup, analyzerName string) bool {
	for _, group := range groups {
		for _, comm := range group.List {
			if commentSuppresses(comm.Text, analyzerName) {
				return true
			}
		}
	}
	return false
}

// commentSuppresses mirrors rules_go nogo's parseNolint directive matching.
func commentSuppresses(text, analyzerName string) bool {
	text = strings.TrimLeft(text, "/ ")
	if !strings.HasPrefix(text, "nolint") {
		return false
	}
	if len(text) > len("nolint") {
		next := text[len("nolint")]
		if next != ':' && next != ' ' && next != '\t' && next != '/' {
			return false
		}
	}
	before, _, _ := strings.Cut(text, "//")
	before = strings.TrimSpace(before)
	_, rhs, hasColon := strings.Cut(before, ":")
	if !hasColon {
		return true
	}
	for linter := range strings.SplitSeq(rhs, ",") {
		linter = strings.TrimSpace(linter)
		if strings.EqualFold(linter, "all") || linter == analyzerName {
			return true
		}
	}
	return false
}
