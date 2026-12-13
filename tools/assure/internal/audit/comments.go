// Package audit shares the comment rules used by vet and the ledger.
package audit

import (
	"go/ast"
	"go/token"
	"strings"
)

// Comments indexes line comments, keeping physical line positions for matching.
type Comments struct {
	file   *token.File
	byLine map[int][]*ast.Comment
	source []byte
}

func IndexComments(fset *token.FileSet, file *ast.File, source []byte) Comments {
	index := Comments{fset.File(file.Pos()), make(map[int][]*ast.Comment), source}
	for _, group := range file.Comments {
		for _, comment := range group.List {
			if strings.HasPrefix(comment.Text, "//") {
				line := index.file.PositionFor(comment.Pos(), false).Line
				index.byLine[line] = append(index.byLine[line], comment)
			}
		}
	}
	return index
}

// Reason accepts a trailing comment or a comment within the contiguous block
// of line comments preceding the use.
func (c Comments) Reason(pos, end token.Pos, prefix string) string {
	line := c.file.PositionFor(pos, false).Line
	for _, comment := range c.byLine[line] {
		if comment.Pos() >= end && hasReason(comment, prefix) {
			return Text(comment)
		}
	}
	for line--; len(c.byLine[line]) != 0; line-- {
		comment := c.byLine[line][0]
		before := c.source[c.file.Offset(c.file.LineStart(line)):c.file.Offset(comment.Pos())]
		if strings.TrimSpace(string(before)) != "" {
			break
		}
		if hasReason(comment, prefix) {
			return Text(comment)
		}
	}
	return ""
}

func hasReason(comment *ast.Comment, prefix string) bool {
	body, ok := strings.CutPrefix(Text(comment), prefix)
	return ok && strings.TrimSpace(body) != ""
}

func Text(c *ast.Comment) string {
	return strings.TrimSpace(strings.TrimPrefix(c.Text, "//"))
}

func UnsafeMember(name string) bool {
	switch name {
	case "Pointer", "Sizeof", "Slice", "String", "StringData", "SliceData", "Add", "Offsetof", "Alignof":
		return true
	}
	return false
}

// Identifiers preserves assignment indexes and leaves non-identifier slots nil.
func Identifiers(exprs []ast.Expr) []*ast.Ident {
	names := make([]*ast.Ident, len(exprs))
	for i, expr := range exprs {
		names[i], _ = expr.(*ast.Ident)
	}
	return names
}
