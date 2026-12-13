// Package discardaudit identifies error results discarded in multiple assignments.
package discardaudit

import (
	"go/ast"
	"go/types"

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
			assign, ok := n.(*ast.AssignStmt)
			if !ok || len(assign.Lhs) < 2 {
				return true
			}
			for i, target := range assign.Lhs {
				id, ok := target.(*ast.Ident)
				if !ok || id.Name != "_" {
					continue
				}
				var rhs ast.Expr
				var typ types.Type
				if len(assign.Rhs) == len(assign.Lhs) {
					rhs = assign.Rhs[i]
					typ = pass.TypesInfo.TypeOf(rhs)
				} else if len(assign.Rhs) == 1 {
					rhs = assign.Rhs[0]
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
	return nil, nil
}
