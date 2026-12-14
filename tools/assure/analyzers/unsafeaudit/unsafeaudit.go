// Package unsafeaudit checks justifications for unsafe operations.
package unsafeaudit

import (
	"go/ast"
	"strings"

	"github.com/kazuph/ikesu/tools/assure/internal/audit"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "unsafeaudit",
	Doc:  "require SAFETY comments for unsafe, go:linkname and cgo directives, and report cgo imports",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, file := range pass.Files {
		path := pass.Fset.File(file.Pos()).Name()
		source, err := pass.ReadFile(path)
		if err != nil {
			return nil, err
		}
		comments := audit.IndexComments(pass.Fset, file, source)
		for _, imp := range file.Imports {
			if imp.Path.Value == `"C"` || imp.Path.Value == "`C`" {
				pass.Reportf(imp.Pos(), "cgo import")
			}
		}
		for _, group := range file.Comments {
			for _, comment := range group.List {
				linkname := strings.HasPrefix(comment.Text, "//go:linkname ") || strings.HasPrefix(comment.Text, "//go:linkname\t")
				// go:linkname and the cgo directives reach outside the Go
				// type system. They are allowed only with a SAFETY: reason in
				// the comment block above; the trust ledger records each one,
				// so adding one is an expansion the owner approves.
				if (linkname || strings.HasPrefix(comment.Text, "//go:cgo_")) && comments.Reason(comment.Pos(), comment.End(), "SAFETY:") == "" {
					if linkname {
						pass.Reportf(comment.Pos(), "go:linkname requires a SAFETY: comment")
					} else {
						pass.Reportf(comment.Pos(), "cgo directive requires a SAFETY: comment")
					}
				}
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok || !audit.UnsafeMember(id.Name) {
				return true
			}
			obj := pass.TypesInfo.Uses[id]
			if obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == "unsafe" && comments.Reason(id.Pos(), id.End(), "SAFETY:") == "" {
				pass.Reportf(id.Pos(), "unsafe.%s requires a SAFETY: comment", id.Name)
			}
			return true
		})
	}
	return nil, nil //nolint:nilnil // The analysis driver requires a nil result when ResultType is unset.
}
