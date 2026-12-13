// Package coverageaudit records which source files the vet driver analyzed.
package coverageaudit

import "golang.org/x/tools/go/analysis"

var Analyzer = &analysis.Analyzer{
	Name: "coverageaudit",
	Doc:  "report the physical filename of each analyzed Go file",
	Run: func(pass *analysis.Pass) (any, error) {
		for _, file := range pass.Files {
			pos := pass.Fset.PositionFor(file.Package, false)
			pass.Report(analysis.Diagnostic{Pos: file.Package, Message: pos.Filename})
		}
		return nil, nil //nolint:nilnil // The analysis driver requires a nil result when ResultType is unset.
	},
}
