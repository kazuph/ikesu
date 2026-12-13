// Package panicaudit checks justifications for explicit production panics.
package panicaudit

import (
	"go/ast"
	"go/types"
	"strings"

	"github.com/kazuph/ikesu/tools/assure/internal/audit"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "panicaudit",
	Doc:  "require a PANIC comment on calls to the built-in panic outside tests",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, file := range pass.Files {
		path := pass.Fset.File(file.Pos()).Name()
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		source, err := pass.ReadFile(path)
		if err != nil {
			return nil, err
		}
		comments := audit.IndexComments(pass.Fset, file, source)
		ast.Inspect(file, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := ast.Unparen(call.Fun).(*ast.Ident); ok && pass.TypesInfo.Uses[id] == types.Universe.Lookup("panic") && comments.Reason(id.Pos(), id.End(), "PANIC:") == "" {
					pass.Reportf(id.Pos(), "panic requires a PANIC: comment")
				}
			}
			return true
		})
	}
	return nil, nil //nolint:nilnil // The analysis driver requires a nil result when ResultType is unset.
}
