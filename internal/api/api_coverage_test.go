package api

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// docs/ref/ikesu-api-coverage.md lists every API method: each Method*
// constant of this package and each request method of the herdr schema.
// This test derives the table from code and fails when the document
// disagrees. Regenerate the table with (not IKESU_-prefixed: teststate
// clears IKESU_* variables before tests run)
//
//	UPDATE_API_COVERAGE=1 go test ./internal/api -run TestAPICoverageDocListsEveryMethod
//
// The two hand-written lists (herdr methods ikesu does not implement, and
// ikesu-only methods) must name exactly the methods the code says belong
// there; their one-line descriptions are kept by hand.

const (
	coverageDoc   = "docs/ref/ikesu-api-coverage.md"
	coverageBegin = "<!-- api-coverage:table:begin -->"
	coverageEnd   = "<!-- api-coverage:table:end -->"
)

type coverageRow struct {
	Method      string
	Const       string // "" when the server dispatches a string literal
	InSchema    bool
	Implemented bool
	Documented  []string // "herdr schema" and/or repository paths
	Tests       []string // repository paths of test files naming the method
	MoreTests   int
}

func TestAPICoverageDocListsEveryMethod(t *testing.T) {
	root := filepath.Join("..", "..")
	rows := coverageRows(t, root)
	docPath := filepath.Join(root, coverageDoc)
	doc, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("UPDATE_API_COVERAGE") == "1" {
		fillCoverageEvidence(t, root, rows)
		updated, err := replaceCoverageTable(string(doc), renderCoverageTable(rows))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(docPath, []byte(updated), 0o644); err != nil {
			t.Fatal(err)
		}
		doc = []byte(updated)
	}
	got, err := parseCoverageTable(string(doc))
	if err != nil {
		t.Fatal(err)
	}
	gotBy := map[string]coverageRow{}
	for _, r := range got {
		if _, dup := gotBy[r.Method]; dup {
			t.Errorf("%s: %s listed twice", coverageDoc, r.Method)
		}
		gotBy[r.Method] = r
	}
	var notImplemented, ikesuOnly []string
	for _, want := range rows {
		if want.InSchema && !want.Implemented {
			notImplemented = append(notImplemented, want.Method)
		}
		if !want.InSchema {
			ikesuOnly = append(ikesuOnly, want.Method)
		}
		r, ok := gotBy[want.Method]
		if !ok {
			t.Errorf("%s: method %s is missing from the table", coverageDoc, want.Method)
			continue
		}
		delete(gotBy, want.Method)
		if r.Const != want.Const || r.InSchema != want.InSchema || r.Implemented != want.Implemented {
			t.Errorf("%s: %s row says const=%q schema=%v implemented=%v; code says const=%q schema=%v implemented=%v",
				coverageDoc, want.Method, r.Const, r.InSchema, r.Implemented, want.Const, want.InSchema, want.Implemented)
		}
		checkCoverageEvidence(t, root, want, r)
	}
	for m := range gotBy {
		t.Errorf("%s: %s is listed but is neither a Method constant nor a herdr schema method", coverageDoc, m)
	}
	checkCoverageList(t, string(doc), "not-implemented", notImplemented)
	checkCoverageList(t, string(doc), "ikesu-only", ikesuOnly)
}

// coverageRows builds the authoritative rows from the Method constants,
// the herdr schema and the server sources.
func coverageRows(t *testing.T, root string) []coverageRow {
	t.Helper()
	consts := methodConstants(t)
	schema := schemaMethods(t, filepath.Join(root, "docs", "ref", "herdr-api-schema.json"))
	server := serverSources(t, filepath.Join(root, "internal", "server"))
	byMethod := map[string]*coverageRow{}
	for name, method := range consts {
		byMethod[method] = &coverageRow{Method: method, Const: name}
	}
	for method := range schema {
		if byMethod[method] == nil {
			byMethod[method] = &coverageRow{Method: method}
		}
		byMethod[method].InSchema = true
	}
	rows := make([]coverageRow, 0, len(byMethod))
	for _, r := range byMethod {
		r.Implemented = strings.Contains(server, strconv.Quote(r.Method)) ||
			(r.Const != "" && regexp.MustCompile(`\bapi\.`+r.Const+`\b`).MatchString(server))
		rows = append(rows, *r)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Method < rows[j].Method })
	return rows
}

func methodConstants(t *testing.T) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	out := map[string]string{}
	for _, f := range files {
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if !strings.HasPrefix(name.Name, "Method") || i >= len(vs.Values) {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					v, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatal(err)
					}
					out[name.Name] = v
				}
			}
		}
	}
	if len(out) == 0 {
		t.Fatal("no Method constants found")
	}
	return out
}

func schemaMethods(t *testing.T, path string) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Schemas struct {
			Request any `json:"request"`
		} `json:"schemas"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if props, ok := x["properties"].(map[string]any); ok {
				if m, ok := props["method"].(map[string]any); ok {
					if c, ok := m["const"].(string); ok {
						out[c] = true
					}
				}
			}
			for _, child := range x {
				walk(child)
			}
		case []any:
			for _, child := range x {
				walk(child)
			}
		}
	}
	walk(doc.Schemas.Request)
	if len(out) == 0 {
		t.Fatal("no request methods found in the herdr schema")
	}
	return out
}

func serverSources(t *testing.T, dir string) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(data)
		b.WriteByte('\n')
	}
	return b.String()
}

// methodMention matches the method name not embedded in a longer dotted
// name (pane.get does not match pane.get_foo or xpane.get).
func methodMention(method string) *regexp.Regexp {
	return regexp.MustCompile(`(^|[^\w.])` + regexp.QuoteMeta(method) + `($|[^\w.-])`)
}

// mentionMatcher reports whether a text names the method or its constant.
func mentionMatcher(r coverageRow) func(string) bool {
	quoted, name := strconv.Quote(r.Method), methodMention(r.Method)
	var constant *regexp.Regexp
	if r.Const != "" {
		constant = regexp.MustCompile(`\b` + r.Const + `\b`)
	}
	// strings.Contains filters first: the regexps are slow over every test file.
	return func(text string) bool {
		if strings.Contains(text, r.Method) && (strings.Contains(text, quoted) || name.MatchString(text)) {
			return true
		}
		return constant != nil && strings.Contains(text, r.Const) && constant.MatchString(text)
	}
}

// specDocs are the documents searched for the Documented column.
func specDocs(t *testing.T, root string) []string {
	t.Helper()
	docs := []string{"SPEC.md"}
	refs, err := filepath.Glob(filepath.Join(root, "docs", "ref", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range refs {
		rel, _ := filepath.Rel(root, p)
		if filepath.ToSlash(rel) != coverageDoc {
			docs = append(docs, filepath.ToSlash(rel))
		}
	}
	sort.Strings(docs)
	return docs
}

// fillCoverageEvidence fills Documented and Tests by searching the
// repository. Only the regeneration path walks every test file.
func fillCoverageEvidence(t *testing.T, root string, rows []coverageRow) {
	t.Helper()
	docText := map[string]string{}
	for _, d := range specDocs(t, root) {
		data, err := os.ReadFile(filepath.Join(root, d))
		if err != nil {
			t.Fatal(err)
		}
		docText[d] = string(data)
	}
	testText := map[string]string{}
	skip := map[string]bool{".git": true, ".artifacts": true, ".claude": true, ".worktree": true, "node_modules": true}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skip[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, "_test.go") || strings.HasSuffix(p, "api_coverage_test.go") {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		testText[filepath.ToSlash(rel)] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	testPaths := make([]string, 0, len(testText))
	for p := range testText {
		testPaths = append(testPaths, p)
	}
	sort.Strings(testPaths)
	for i := range rows {
		r := &rows[i]
		r.Documented = nil
		if r.InSchema {
			r.Documented = append(r.Documented, "herdr schema")
		}
		for _, d := range specDocs(t, root) {
			if methodMention(r.Method).MatchString(docText[d]) {
				r.Documented = append(r.Documented, d)
			}
		}
		var hits []string
		mentions := mentionMatcher(*r)
		for _, p := range testPaths {
			if mentions(testText[p]) {
				hits = append(hits, p)
			}
		}
		// Prefer server tests: they exercise the method over the socket.
		sort.SliceStable(hits, func(i, j int) bool {
			return strings.HasPrefix(hits[i], "internal/server/") && !strings.HasPrefix(hits[j], "internal/server/")
		})
		r.Tests, r.MoreTests = hits, 0
		if len(hits) > 2 {
			r.Tests, r.MoreTests = hits[:2], len(hits)-2
		}
	}
}

func checkCoverageEvidence(t *testing.T, root string, want, got coverageRow) {
	t.Helper()
	sawSchema := false
	for _, d := range got.Documented {
		if d == "herdr schema" {
			sawSchema = true
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, d))
		if err != nil || !methodMention(want.Method).MatchString(string(data)) {
			t.Errorf("%s: %s cites %s as documentation, but it does not name the method", coverageDoc, want.Method, d)
		}
	}
	if sawSchema != want.InSchema {
		t.Errorf("%s: %s Documented column herdr schema=%v, schema says %v", coverageDoc, want.Method, sawSchema, want.InSchema)
	}
	for _, p := range got.Tests {
		data, err := os.ReadFile(filepath.Join(root, p))
		if err != nil || !mentionMatcher(want)(string(data)) {
			t.Errorf("%s: %s cites test %s, but it does not name the method", coverageDoc, want.Method, p)
		}
	}
}

func renderCoverageTable(rows []coverageRow) string {
	var b strings.Builder
	b.WriteString("| Method | Go constant | herdr schema | Implemented | Documented | Tests |\n")
	b.WriteString("|---|---|---|---|---|---|\n")
	yn := func(v bool) string {
		if v {
			return "yes"
		}
		return "no"
	}
	list := func(items []string, more int) string {
		if len(items) == 0 {
			return "—"
		}
		quoted := make([]string, len(items))
		for i, s := range items {
			if s == "herdr schema" {
				quoted[i] = s
			} else {
				quoted[i] = "`" + s + "`"
			}
		}
		s := strings.Join(quoted, ", ")
		if more > 0 {
			s += fmt.Sprintf(" (+%d)", more)
		}
		return s
	}
	for _, r := range rows {
		c := "—"
		if r.Const != "" {
			c = "`" + r.Const + "`"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s | %s |\n", r.Method, c, yn(r.InSchema), yn(r.Implemented),
			list(r.Documented, 0), list(r.Tests, r.MoreTests))
	}
	return b.String()
}

func replaceCoverageTable(doc, table string) (string, error) {
	i, j := strings.Index(doc, coverageBegin), strings.Index(doc, coverageEnd)
	if i < 0 || j < i {
		return "", fmt.Errorf("%s: table markers missing", coverageDoc)
	}
	return doc[:i+len(coverageBegin)] + "\n" + table + doc[j:], nil
}

var (
	coverageCell = regexp.MustCompile("^`([^`]+)`$")
	coverageMore = regexp.MustCompile(`^\(\+(\d+)\)$`)
)

func parseCoverageTable(doc string) ([]coverageRow, error) {
	i, j := strings.Index(doc, coverageBegin), strings.Index(doc, coverageEnd)
	if i < 0 || j < i {
		return nil, fmt.Errorf("%s: table markers missing", coverageDoc)
	}
	var rows []coverageRow
	for _, line := range strings.Split(doc[i+len(coverageBegin):j], "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		if len(cells) != 6 {
			return nil, fmt.Errorf("%s: bad row %q", coverageDoc, line)
		}
		for k := range cells {
			cells[k] = strings.TrimSpace(cells[k])
		}
		m := coverageCell.FindStringSubmatch(cells[0])
		if m == nil {
			return nil, fmt.Errorf("%s: bad method cell %q", coverageDoc, cells[0])
		}
		r := coverageRow{Method: m[1], InSchema: cells[2] == "yes", Implemented: cells[3] == "yes"}
		if c := coverageCell.FindStringSubmatch(cells[1]); c != nil {
			r.Const = c[1]
		}
		for _, item := range splitCoverageList(cells[4]) {
			if item == "herdr schema" {
				r.Documented = append(r.Documented, item)
			} else if c := coverageCell.FindStringSubmatch(item); c != nil {
				r.Documented = append(r.Documented, c[1])
			}
		}
		for _, item := range splitCoverageList(cells[5]) {
			if c := coverageCell.FindStringSubmatch(item); c != nil {
				r.Tests = append(r.Tests, c[1])
			}
		}
		rows = append(rows, r)
	}
	return rows, nil
}

func splitCoverageList(cell string) []string {
	if cell == "—" || cell == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(cell, ",") {
		for _, f := range strings.Fields(part) {
			if !coverageMore.MatchString(f) {
				out = append(out, f)
			}
		}
	}
	// Re-join "herdr" "schema" split by Fields.
	var joined []string
	for k := 0; k < len(out); k++ {
		if out[k] == "herdr" && k+1 < len(out) && out[k+1] == "schema" {
			joined = append(joined, "herdr schema")
			k++
			continue
		}
		joined = append(joined, out[k])
	}
	return joined
}

// checkCoverageList compares a hand-written "- `method`: description"
// list between <!-- api-coverage:NAME:begin/end --> markers.
func checkCoverageList(t *testing.T, doc, name string, want []string) {
	t.Helper()
	begin, end := "<!-- api-coverage:"+name+":begin -->", "<!-- api-coverage:"+name+":end -->"
	i, j := strings.Index(doc, begin), strings.Index(doc, end)
	if i < 0 || j < i {
		t.Errorf("%s: list markers for %s missing", coverageDoc, name)
		return
	}
	item := regexp.MustCompile("^- `([^`]+)`: \\S")
	var got []string
	for _, line := range strings.Split(doc[i+len(begin):j], "\n") {
		if m := item.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			got = append(got, m[1])
		} else if strings.HasPrefix(strings.TrimSpace(line), "- ") {
			t.Errorf("%s: %s list item without a description: %q", coverageDoc, name, line)
		}
	}
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("%s: %s list =\n  %v\nwant (from code)\n  %v", coverageDoc, name, got, want)
	}
}
