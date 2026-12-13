// Package discardaudit identifies error results discarded in multiple assignments.
package discardaudit

import (
	"go/ast"
	"go/types"

	"github.com/kazuph/ikesu/tools/assure/internal/audit"

	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "discardaudit",
	Doc:  "inventory error results discarded in multiple assignments",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	errorType := types.Universe.Lookup("error").Type()
	for _, file := range pass.Files {
		ast.Inspect(file, func(n ast.Node) bool {
			var names []*ast.Ident
			var values []ast.Expr
			switch n := n.(type) {
			case *ast.AssignStmt:
				names, values = audit.Identifiers(n.Lhs), n.Rhs
			case *ast.ValueSpec:
				names, values = n.Names, n.Values
			}
			if len(names) < 2 {
				return true
			}
			for i, id := range names {
				if id == nil || id.Name != "_" {
					continue
				}
				var rhs ast.Expr
				var typ types.Type
				if len(values) == len(names) {
					rhs = values[i]
					typ = pass.TypesInfo.TypeOf(rhs)
				} else if len(values) == 1 {
					rhs = values[0]
					if tuple, ok := pass.TypesInfo.TypeOf(rhs).(*types.Tuple); ok && i < tuple.Len() {
						typ = tuple.At(i).Type()
					}
				}
				if typ != nil && !types.Identical(typ, types.Typ[types.UntypedNil]) && types.AssignableTo(typ, errorType) {
					pass.Reportf(id.Pos(), "discarded error result")
				}
			}
			return true
		})
	}
	return nil, nil //nolint:nilnil // The analysis driver requires a nil result when ResultType is unset.
}
