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
				line := index.file.Line(comment.Pos())
				index.byLine[line] = append(index.byLine[line], comment)
			}
		}
	}
	return index
}

// Reason accepts a trailing comment or a comment within the contiguous block
// of line comments preceding the use.
func (c Comments) Reason(pos, end token.Pos, prefix string) string {
	line := c.file.Line(pos)
	for _, comment := range c.byLine[line] {
		if comment.Pos() >= end && strings.HasPrefix(Text(comment), prefix) {
			return Text(comment)
		}
	}
	for line--; len(c.byLine[line]) != 0; line-- {
		comment := c.byLine[line][0]
		before := c.source[c.file.Offset(c.file.LineStart(line)):c.file.Offset(comment.Pos())]
		if strings.TrimSpace(string(before)) != "" {
			break
		}
		if strings.HasPrefix(Text(comment), prefix) {
			return Text(comment)
		}
	}
	return ""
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
