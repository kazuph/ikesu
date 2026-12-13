package ledger

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/kazuph/ikesu/tools/assure/internal/audit"
	"go.yaml.in/yaml/v3"
)

type declaration struct {
	name       string
	start, end token.Pos
}

type source struct {
	path     string
	pkg      string
	file     *token.File
	ast      *ast.File
	decls    []declaration
	discards map[token.Pos]Entry
}

func (src *source) declarationAt(pos token.Pos) string {
	for _, decl := range src.decls {
		if pos >= decl.start && pos <= decl.end {
			return decl.name
		}
	}
	return "(package)"
}

func declarationName(decl ast.Decl) string {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		if d.Recv != nil {
			return strings.TrimPrefix(render(d.Recv.List[0].Type), "*") + "." + d.Name.Name
		}
		return d.Name.Name
	case *ast.GenDecl:
		var names []string
		for _, spec := range d.Specs {
			switch s := spec.(type) {
			case *ast.TypeSpec:
				names = append(names, s.Name.Name)
			case *ast.ValueSpec:
				for _, name := range s.Names {
					names = append(names, name.Name)
				}
			}
		}
		if len(names) > 0 {
			return strings.Join(names, ",")
		}
		return d.Tok.String()
	}
	return "(package)"
}

func render(expr ast.Node) string {
	var b bytes.Buffer
	// Nodes are already parsed by go/parser. A fresh fileset drops source
	// formatting while retaining quoted strings and their whitespace.
	if err := format.Node(&b, token.NewFileSet(), expr); err != nil {
		return fmt.Sprintf("%T", expr)
	}
	return b.String()
}

func ReadSources(root string, fsys fs.FS) (*Scan, error) {
	mod, err := readMod(fsys)
	if err != nil {
		return nil, err
	}
	s := &Scan{
		Ledger: Ledger{
			Schema: Schema, Promise: Promise, Scope: Scope,
			EscapeHatches: []Entry{}, Checklocks: []Lock{},
			DiscardedErrors: map[string][]Entry{"all": {}},
			Ratchet:         make(map[string][]Finding),
			Checks:          []Bound{}, Specs: make(map[string]Digest),
		},
		files: make(map[string]*source), fsys: fsys, root: root, module: mod.Module.Mod.Path,
	}
	for _, dir := range []string{"cmd", "internal", "tests", "tools"} {
		err := fs.WalkDir(fsys, dir, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() && (entry.Name() == "testdata" || entry.Name() == "third_party" || strings.HasPrefix(entry.Name(), ".")) {
				return fs.SkipDir
			}
			if !entry.IsDir() && strings.HasSuffix(name, ".go") {
				if !entry.Type().IsRegular() {
					return fmt.Errorf("non-regular source file: %s", name)
				}
				return s.scanGo(name)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if err := s.scanConfig(); err != nil {
		return nil, err
	}
	if err := s.scanProofs(); err != nil {
		return nil, err
	}
	s.Ledger.TCB, err = hashTCB(fsys, mod)
	if err != nil {
		return nil, err
	}
	assumptions, err := fs.ReadFile(fsys, "docs/formal/ASSUMPTIONS.md")
	if err != nil {
		return nil, err
	}
	s.Ledger.Assumptions = sha(assumptions)
	sortJSON(s.Ledger.EscapeHatches)
	sortJSON(s.Ledger.Checklocks)
	sortJSON(s.Ledger.DiscardedErrors["all"])
	return s, nil
}

func (s *Scan) scanGo(name string) error {
	raw, err := fs.ReadFile(s.fsys, name)
	if err != nil {
		return err
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, raw, parser.ParseComments)
	if err != nil {
		return err
	}
	src := &source{name, packagePath(s.module, name), fset.File(file.Pos()), file, nil, make(map[token.Pos]Entry)}
	s.files[name] = src
	for _, decl := range file.Decls {
		start := decl.Pos()
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Doc != nil {
				start = d.Doc.Pos()
			}
		case *ast.GenDecl:
			if d.Doc != nil {
				start = d.Doc.Pos()
			}
		}
		src.decls = append(src.decls, declaration{declarationName(decl), start, decl.End()})
	}
	counts := make(map[[2]string]int)
	record := func(kind string, pos token.Pos, text string) Entry {
		decl := src.declarationAt(pos)
		key := [2]string{kind, decl}
		counts[key]++
		return Entry{kind, name, decl, counts[key], text}
	}
	escape := func(kind string, pos token.Pos, text string) {
		s.Ledger.EscapeHatches = append(s.Ledger.EscapeHatches, record(kind, pos, text))
	}
	unsafeAlias := ""
	for _, imp := range file.Imports {
		pkg, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return err
		}
		switch pkg {
		case "unsafe":
			unsafeAlias = "unsafe"
			if imp.Name != nil {
				unsafeAlias = imp.Name.Name
			}
			escape("unsafe-import", imp.Pos(), render(imp))
		case "C":
			escape("cgo", imp.Pos(), render(imp))
		}
	}
	for _, group := range file.Comments {
		for _, comment := range group.List {
			kind, text := escapeComment(comment)
			if kind != "" {
				escape(kind, comment.Pos(), text)
			}
		}
	}
	s.scanLocks(src)
	comments := audit.IndexComments(fset, file, raw)
	var missing error
	reason := func(kind, prefix string, id *ast.Ident, operation string) {
		note := comments.Reason(id.Pos(), id.End(), prefix)
		if note == "" && missing == nil {
			missing = fmt.Errorf("%s:%d: %s requires a %s comment", name, src.file.Line(id.Pos()), operation, prefix)
		}
		escape(kind, id.Pos(), operation+" "+note)
	}
	ast.PreorderStack(file, nil, func(n ast.Node, ancestors []ast.Node) bool {
		switch node := n.(type) {
		case *ast.SelectorExpr:
			if pkg, ok := node.X.(*ast.Ident); ok && pkg.Obj == nil && pkg.Name == unsafeAlias && audit.UnsafeMember(node.Sel.Name) {
				reason("unsafe-use", "SAFETY:", node.Sel, "unsafe."+node.Sel.Name)
			}
		case *ast.Ident:
			if unsafeAlias == "." && node.Obj == nil && audit.UnsafeMember(node.Name) && len(ancestors) > 0 {
				if selector, ok := ancestors[len(ancestors)-1].(*ast.SelectorExpr); !ok || selector.Sel != node {
					reason("unsafe-use", "SAFETY:", node, "unsafe."+node.Name)
				}
			}
		case *ast.CallExpr:
			if id, ok := ast.Unparen(node.Fun).(*ast.Ident); ok && id.Obj == nil && id.Name == "panic" && !strings.HasSuffix(name, "_test.go") {
				reason("panic", "PANIC:", id, render(node))
			}
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok || id.Name != "_" {
					continue
				}
				if len(node.Lhs) == 1 {
					if len(node.Rhs) == 1 {
						if _, ok := ast.Unparen(node.Rhs[0]).(*ast.CallExpr); ok {
							entry := record("discarded-error", id.Pos(), render(node.Rhs[0]))
							s.Ledger.DiscardedErrors["all"] = append(s.Ledger.DiscardedErrors["all"], entry)
						}
					}
				} else if len(node.Rhs) == 1 {
					src.discards[id.Pos()] = record("discarded-result", id.Pos(), fmt.Sprintf("result %d of %s", i+1, render(node.Rhs[0])))
				} else if i < len(node.Rhs) {
					src.discards[id.Pos()] = record("discarded-result", id.Pos(), render(node.Rhs[i]))
				}
			}
		}
		return true
	})
	return missing
}

func escapeComment(c *ast.Comment) (string, string) {
	text := audit.Text(c)
	switch {
	case strings.HasPrefix(c.Text, "//nolint"):
		return "nolint", text
	case strings.Contains(text, "#nosec"), strings.HasPrefix(text, "nosec"):
		return "nosec", text
	case strings.HasPrefix(c.Text, "//lint:ignore"):
		return "lint-ignore", text
	case strings.HasPrefix(c.Text, "//go:linkname ") || strings.HasPrefix(c.Text, "//go:linkname\t"):
		return "linkname", text
	case strings.HasPrefix(c.Text, "//exhaustive:") && strings.Fields(text)[0] != "exhaustive:enforce":
		return "exhaustive-ignore", text
	}
	return "", ""
}

var lockPattern = regexp.MustCompile(`\+checklocks[[:alnum:]_]*(?::[^\s]+)?`)

func (s *Scan) scanLocks(src *source) {
	attached := make(map[*ast.Comment]bool)
	add := func(c *ast.Comment, typeName, field string) {
		for _, token := range lockPattern.FindAllString(audit.Text(c), -1) {
			kind, lock, _ := strings.Cut(token, ":")
			s.Ledger.Checklocks = append(s.Ledger.Checklocks, Lock{src.path, src.pkg, typeName, field, strings.TrimPrefix(kind, "+"), lock})
		}
	}
	ast.Inspect(src.ast, func(node ast.Node) bool {
		spec, ok := node.(*ast.TypeSpec)
		if !ok {
			return true
		}
		structure, ok := spec.Type.(*ast.StructType)
		if !ok {
			return true
		}
		for _, field := range structure.Fields.List {
			var names []string
			for _, name := range field.Names {
				names = append(names, name.Name)
			}
			if len(names) == 0 {
				names = append(names, render(field.Type))
			}
			for _, group := range []*ast.CommentGroup{field.Doc, field.Comment} {
				if group == nil {
					continue
				}
				for _, comment := range group.List {
					attached[comment] = true
					for _, name := range names {
						add(comment, spec.Name.Name, name)
					}
				}
			}
		}
		return true
	})
	for _, group := range src.ast.Comments {
		for _, c := range group.List {
			if !attached[c] {
				add(c, src.declarationAt(c.Pos()), "")
			}
		}
	}
}

func (s *Scan) scanConfig() error {
	const filename = ".golangci.yml"
	raw, err := fs.ReadFile(s.fsys, filename)
	if err != nil {
		return err
	}
	var config struct {
		Linters struct {
			Exclusions struct{ Rules []map[string]any }
			Settings   struct {
				Errcheck struct {
					Exclude []string `yaml:"exclude-functions"`
				}
			}
		}
	}
	if err := yaml.Unmarshal(raw, &config); err != nil {
		return fmt.Errorf("%s: %w", filename, err)
	}
	var rules []string
	for _, rule := range config.Linters.Exclusions.Rules {
		data, err := yaml.Marshal(rule)
		if err != nil {
			return err
		}
		rules = append(rules, strings.TrimSpace(string(data)))
	}
	slices.Sort(rules)
	for i, text := range rules {
		s.Ledger.EscapeHatches = append(s.Ledger.EscapeHatches, Entry{"golangci-exclusion", filename, "linters.exclusions.rules", i + 1, text})
	}
	functions := config.Linters.Settings.Errcheck.Exclude
	slices.Sort(functions)
	for i, text := range functions {
		s.Ledger.EscapeHatches = append(s.Ledger.EscapeHatches, Entry{"golangci-exclusion", filename, "linters.settings.errcheck.exclude-functions", i + 1, text})
	}
	return nil
}

func (s *Scan) specHashes(specFiles []string) error {
	for _, name := range specFiles {
		dir := path.Dir(name)
		pkg := packagePath(s.module, name)
		if _, ok := s.Ledger.Specs[pkg]; ok {
			continue
		}
		var files []string
		for filename := range s.files {
			if path.Dir(filename) == dir && strings.HasSuffix(filename, "_test.go") {
				files = append(files, filename)
			}
		}
		hash, err := hashFiles(s.fsys, files)
		if err != nil {
			return err
		}
		s.Ledger.Specs[pkg] = hash
	}
	return nil
}
