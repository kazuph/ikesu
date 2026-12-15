// Package coverage checks docs/formal/COVERAGE.json, the verification
// coverage ledger. Every entry point of ikesu is listed with the property it
// must keep, the evidence for it and its verification class:
//
//	proven      a Lean theorem (checked by Audit.lean) covers the property
//	bounded     a finite exhaustive check (TLC model or exhaustive Go test)
//	tested      example, property or fuzz tests only
//	unverified  no automated evidence; the residual risk is written down
//
// The checker fails closed: evidence that cannot be found, a class without
// the evidence it requires, a package or API method that no entry covers, a
// TLA+ model with no counterexample configuration (vacuity guard) and a run
// configuration whose CI job does not exist are all errors.
package coverage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Path is the ledger's location in the repository.
const Path = "docs/formal/COVERAGE.json"

// Schema is the ledger format version.
const Schema = 1

// Class is a verification class. Rank orders classes from weakest to
// strongest; a lower rank in the head than in the base is a regression.
type Class string

const (
	Unverified Class = "unverified"
	Tested     Class = "tested"
	Bounded    Class = "bounded"
	Proven     Class = "proven"
)

// Rank returns the strength of c, or -1 for an unknown class.
func (c Class) Rank() int {
	return slices.Index([]Class{Unverified, Tested, Bounded, Proven}, c)
}

// Evidence names one check. Kinds and the form of Ref:
//
//	lean       theorem name, e.g. IkesuLayout.step_wf (must be in Audit.lean output)
//	tla        path of a .cfg under docs/formal with an "\* Expected:" line
//	go-test    pkgdir.TestName (a func in a _test.go file of pkgdir)
//	go-fuzz    pkgdir.FuzzName
//	exhaustive pkgdir.TestName (a go test that enumerates a finite domain)
//	runtime    pkgdir.Func or pkgdir.(*T).Method / pkgdir.T.Method (non-test code)
//	file-test  path:needle (a test file outside Go that contains needle)
//	ci         job name defined in .github/workflows
type Evidence struct {
	Kind string `json:"kind"`
	Ref  string `json:"ref"`
	Note string `json:"note,omitempty"`
}

// Entry is one row of the ledger.
type Entry struct {
	ID           string     `json:"id"`
	Area         string     `json:"area"`
	Packages     []string   `json:"packages"`
	Entry        []string   `json:"entry"`
	API          []string   `json:"api,omitempty"`
	StateChange  string     `json:"state_change"`
	Properties   []string   `json:"properties"`
	Class        Class      `json:"class"`
	Evidence     []Evidence `json:"evidence"`
	Assumptions  []string   `json:"assumptions,omitempty"`
	Limits       []string   `json:"limits,omitempty"`
	Alternatives []string   `json:"alternatives,omitempty"`
	ResidualRisk string     `json:"residual_risk"`
	Configs      []string   `json:"configs,omitempty"`
}

// Exclusion records a package that no entry covers, with the reason.
type Exclusion struct {
	Package string `json:"package"`
	Reason  string `json:"reason"`
}

// Ledger is the whole COVERAGE.json.
type Ledger struct {
	Schema     int                 `json:"schema"`
	Configs    map[string][]string `json:"configs"` // run configuration → CI jobs (or "script:<path>") that run it
	Entries    []Entry             `json:"entries"`
	Exclusions []Exclusion         `json:"exclusions,omitempty"`
}

// Parse decodes a ledger, rejecting unknown fields.
func Parse(data []byte) (Ledger, error) {
	var l Ledger
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		return l, fmt.Errorf("coverage ledger: %w", err)
	}
	if l.Schema != Schema {
		return l, fmt.Errorf("coverage ledger: schema %d, want %d", l.Schema, Schema)
	}
	return l, nil
}

// Repo is what the checker needs to know about the repository.
type Repo struct {
	FS fs.FS
	// LeanTheorems are the theorem names printed by Audit.lean. When nil the
	// Lean sources are searched for "theorem <name>" instead.
	LeanTheorems map[string]bool
}

// Check validates l against the repository and returns every problem found.
func Check(l Ledger, r Repo) error {
	var errs []error
	fail := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	idx := newIndex(r.FS)

	for cfg, jobs := range l.Configs {
		if len(jobs) == 0 {
			fail("config %s: no CI job runs it", cfg)
		}
		for _, job := range jobs {
			// "script:<path>" names a runner outside CI (the Mac mini suite);
			// its evidence is weaker and the entry says so in its limits.
			if script, ok := strings.CutPrefix(job, "script:"); ok {
				if _, err := fs.Stat(idx.fsys, script); err != nil {
					fail("config %s: script %s does not exist", cfg, script)
				}
				continue
			}
			if !idx.ciJob(job) {
				fail("config %s: CI job %q is not defined in .github/workflows", cfg, job)
			}
		}
	}
	seen := map[string]bool{}
	coveredPkg := map[string]bool{}
	coveredAPI := map[string]bool{}
	coveredEntry := map[string]bool{}
	for _, e := range l.Entries {
		where := "entry " + e.ID
		if e.ID == "" || seen[e.ID] {
			fail("%s: empty or duplicate id", where)
		}
		seen[e.ID] = true
		if e.Class.Rank() < 0 {
			fail("%s: unknown class %q", where, e.Class)
		}
		if e.Area == "" || len(e.Packages) == 0 || len(e.Properties) == 0 || e.StateChange == "" {
			fail("%s: area, packages, state_change and properties are required", where)
		}
		if strings.TrimSpace(e.ResidualRisk) == "" {
			fail("%s: residual_risk is required (write \"none known\" only with evidence)", where)
		}
		for _, p := range e.Packages {
			if !idx.packageDir(p) {
				fail("%s: package %s does not exist", where, p)
			}
			coveredPkg[p] = true
		}
		for _, sym := range e.Entry {
			if !idx.symbol(sym, false) {
				fail("%s: entry %s not found in non-test code", where, sym)
			}
			coveredEntry[sym] = true
		}
		for _, m := range e.API {
			if !idx.apiMethod(m) {
				fail("%s: API method %q is not defined in internal/api", where, m)
			}
			coveredAPI[m] = true
		}
		kinds := map[string]int{}
		for _, ev := range e.Evidence {
			kinds[ev.Kind]++
			// A configuration expected to fail records a known bug; it is
			// not evidence that the property holds.
			if ev.Kind == "tla" && idx.tlaExpectsViolation(ev.Ref) {
				kinds["tla"]--
				kinds["tla-violated"]++
			}
			if err := idx.evidence(ev, r.LeanTheorems); err != nil {
				fail("%s: %v", where, err)
			}
		}
		switch e.Class {
		case Proven:
			if kinds["lean"] == 0 {
				fail("%s: class proven needs lean evidence", where)
			}
		case Bounded:
			if kinds["tla"]+kinds["exhaustive"] == 0 {
				fail("%s: class bounded needs a passing tla configuration or exhaustive evidence", where)
			}
		case Tested:
			if kinds["go-test"]+kinds["go-fuzz"]+kinds["exhaustive"]+kinds["file-test"] == 0 {
				fail("%s: class tested needs test evidence", where)
			}
		case Unverified:
			// Listed so the gap is visible; it needs no evidence.
		}
		if e.Class != Unverified && len(e.Configs) == 0 {
			fail("%s: configs (where the evidence runs) are required", where)
		}
		for _, c := range e.Configs {
			if _, ok := l.Configs[c]; !ok {
				fail("%s: config %s is not declared in configs", where, c)
			}
		}
	}

	// Gap detection: everything that exists must be covered.
	excluded := map[string]bool{}
	for _, x := range l.Exclusions {
		if strings.TrimSpace(x.Reason) == "" {
			fail("exclusion %s: reason is required", x.Package)
		}
		if coveredPkg[x.Package] {
			fail("exclusion %s: package is also covered by an entry", x.Package)
		}
		excluded[x.Package] = true
	}
	for _, p := range idx.packages() {
		if !coveredPkg[p] && !excluded[p] {
			fail("gap: package %s has no coverage entry and no exclusion", p)
		}
	}
	for _, m := range idx.apiMethods() {
		if !coveredAPI[m] {
			fail("gap: API method %s has no coverage entry", m)
		}
	}
	for _, m := range idx.exportedMethods("internal/layout", "Layout") {
		if !coveredEntry[m] {
			fail("gap: layout entry point %s has no coverage entry", m)
		}
	}
	// Vacuity guard: a TLA+ model whose every configuration passes could
	// check an invariant that holds trivially. Each model directory needs
	// one configuration expected to fail (a known bug or a mutant).
	for dir, results := range idx.tlaModels() {
		if !slices.Contains(results, "VIOLATED") {
			fail("tla %s: no configuration is expected VIOLATED (vacuity guard)", dir)
		}
	}
	// Inputs that could not be read or parsed make the evidence and gap
	// checks unreliable, so they fail the check (fail closed).
	errs = append(errs, idx.errs...)
	return errors.Join(errs...)
}

// Regressions lists entries that the head removed or moved to a weaker
// class, evidence or properties the head dropped, run configurations it
// dropped and covered packages it moved to the exclusions. Callers fail the
// audit on each.
func Regressions(base, head Ledger) []string {
	byID := map[string]Entry{}
	for _, e := range head.Entries {
		byID[e.ID] = e
	}
	var out []string
	for _, b := range base.Entries {
		h, ok := byID[b.ID]
		if !ok {
			out = append(out, "検証区分の削除: "+b.ID)
			continue
		}
		if h.Class.Rank() < b.Class.Rank() {
			out = append(out, fmt.Sprintf("検証区分の後退: %s %s → %s", b.ID, b.Class, h.Class))
		}
		have := map[Evidence]bool{}
		for _, ev := range h.Evidence {
			have[Evidence{Kind: ev.Kind, Ref: ev.Ref}] = true
		}
		for _, ev := range b.Evidence {
			if !have[Evidence{Kind: ev.Kind, Ref: ev.Ref}] {
				out = append(out, fmt.Sprintf("証跡の削除: %s %s %s", b.ID, ev.Kind, ev.Ref))
			}
		}
		// A property the entry no longer promises is no longer checked
		// against its evidence.
		for _, p := range b.Properties {
			if !slices.Contains(h.Properties, p) {
				out = append(out, fmt.Sprintf("性質の削除: %s %s", b.ID, p))
			}
		}
	}
	// A package that an entry covered in the base and that the head lists as
	// excluded has lost its coverage entry. A new package excluded from the
	// start was never covered, so it is not a regression.
	covered := map[string]bool{}
	for _, e := range base.Entries {
		for _, p := range e.Packages {
			covered[p] = true
		}
	}
	for _, x := range head.Exclusions {
		if covered[x.Package] {
			out = append(out, "パッケージの除外への移動: "+x.Package)
		}
	}
	for cfg, jobs := range base.Configs {
		for _, job := range jobs {
			if !slices.Contains(head.Configs[cfg], job) {
				out = append(out, fmt.Sprintf("実行構成の削除: %s %s", cfg, job))
			}
		}
	}
	sort.Strings(out)
	return out
}

// --- repository index ---

type index struct {
	fsys  fs.FS
	files map[string]*ast.File // path → parsed Go file (comments dropped)
	dirs  map[string][]string  // package dir → .go files
	ci    string
	errs  []error // unreadable or unparsable inputs; Check fails on any
}

func newIndex(fsys fs.FS) *index {
	idx := &index{fsys: fsys, files: map[string]*ast.File{}, dirs: map[string][]string{}}
	for _, top := range []string{"cmd", "internal", "apps"} {
		if _, err := fs.Stat(fsys, top); errors.Is(err, fs.ErrNotExist) {
			continue // a repository without this directory has no packages there
		}
		err := fs.WalkDir(fsys, top, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				switch d.Name() {
				case "testdata", "node_modules", ".lake", "build", ".gradle":
					return fs.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(p, ".go") {
				idx.dirs[path.Dir(p)] = append(idx.dirs[path.Dir(p)], p)
			}
			return nil
		})
		if err != nil {
			idx.errs = append(idx.errs, err)
		}
	}
	var ci strings.Builder
	entries, err := fs.ReadDir(fsys, ".github/workflows")
	if err != nil {
		idx.errs = append(idx.errs, err)
	}
	for _, e := range entries {
		data, err := fs.ReadFile(fsys, ".github/workflows/"+e.Name())
		if err != nil {
			idx.errs = append(idx.errs, err)
		}
		ci.Write(data)
		ci.WriteByte('\n')
	}
	idx.ci = ci.String()
	return idx
}

func (idx *index) parse(p string) *ast.File {
	if f, ok := idx.files[p]; ok {
		return f
	}
	data, err := fs.ReadFile(idx.fsys, p)
	var f *ast.File
	if err == nil {
		f, err = parser.ParseFile(token.NewFileSet(), p, data, parser.SkipObjectResolution)
	}
	if err != nil {
		idx.errs = append(idx.errs, err)
		f = nil
	}
	idx.files[p] = f
	return f
}

func (idx *index) packageDir(dir string) bool {
	for _, f := range idx.dirs[dir] {
		if !strings.HasSuffix(f, "_test.go") {
			return true
		}
	}
	return false
}

func (idx *index) packages() []string {
	var out []string
	for dir := range idx.dirs {
		if idx.packageDir(dir) {
			out = append(out, dir)
		}
	}
	sort.Strings(out)
	return out
}

var symbolForm = regexp.MustCompile(`^([a-zA-Z0-9_./-]+)\.(?:\(\*?([A-Za-z_][A-Za-z0-9_]*)\)\.|([A-Za-z_][A-Za-z0-9_]*)\.)?([A-Za-z_][A-Za-z0-9_]*)$`)

// symbol reports whether pkgdir.Func, pkgdir.(*T).M, pkgdir.(T).M or
// pkgdir.T.M is declared in pkgdir, in test files (test) or non-test files.
func (idx *index) symbol(sym string, test bool) bool {
	m := symbolForm.FindStringSubmatch(sym)
	if m == nil {
		return false
	}
	dir, recv, name := m[1], m[2]+m[3], m[4]
	for _, p := range idx.dirs[dir] {
		if strings.HasSuffix(p, "_test.go") != test {
			continue
		}
		f := idx.parse(p)
		if f == nil {
			continue
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != name {
				continue
			}
			if receiverName(fn) == recv {
				return true
			}
		}
	}
	return false
}

func receiverName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	t := fn.Recv.List[0].Type
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	if idx, ok := t.(*ast.IndexExpr); ok {
		t = idx.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func (idx *index) exportedMethods(dir, recv string) []string {
	var out []string
	for _, p := range idx.dirs[dir] {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f := idx.parse(p)
		if f == nil {
			continue
		}
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.IsExported() && receiverName(fn) == recv {
				out = append(out, fmt.Sprintf("%s.(*%s).%s", dir, recv, fn.Name.Name))
			}
		}
	}
	sort.Strings(out)
	return out
}

func (idx *index) apiMethods() []string {
	var out []string
	for _, p := range idx.dirs["internal/api"] {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f := idx.parse(p)
		if f == nil {
			continue
		}
		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if !strings.HasPrefix(name.Name, "Method") || i >= len(vs.Values) {
						continue
					}
					if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						out = append(out, strings.Trim(lit.Value, "\"`"))
					}
				}
			}
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

func (idx *index) apiMethod(m string) bool { return slices.Contains(idx.apiMethods(), m) }

func (idx *index) ciJob(job string) bool {
	return regexp.MustCompile(`(?m)^  ` + regexp.QuoteMeta(job) + `:\s*$`).MatchString(idx.ci)
}

// expectedLine matches scripts/tlc.sh: "no error" or "<Property> is VIOLATED".
var expectedLine = regexp.MustCompile(`(?m)^\\\* Expected: *(no error|[A-Za-z0-9_]+ is (VIOLATED))`)

func (idx *index) tlaModels() map[string][]string {
	out := map[string][]string{}
	err := fs.WalkDir(idx.fsys, "docs/formal", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".cfg") {
			return nil
		}
		data, err := fs.ReadFile(idx.fsys, p)
		if err != nil {
			return err
		}
		if m := expectedLine.FindSubmatch(data); m != nil {
			result := string(m[1])
			if len(m[2]) > 0 {
				result = "VIOLATED"
			}
			out[path.Dir(p)] = append(out[path.Dir(p)], result)
		} else {
			out[path.Dir(p)] = append(out[path.Dir(p)], "missing")
		}
		return nil
	})
	if err != nil {
		idx.errs = append(idx.errs, err)
	}
	return out
}

func (idx *index) tlaExpectsViolation(ref string) bool {
	data, err := fs.ReadFile(idx.fsys, ref)
	if err != nil {
		return false
	}
	m := expectedLine.FindSubmatch(data)
	return m != nil && len(m[2]) > 0
}

var theoremName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.']*$`)

func (idx *index) evidence(ev Evidence, theorems map[string]bool) error {
	switch ev.Kind {
	case "lean":
		if !theoremName.MatchString(ev.Ref) {
			return fmt.Errorf("lean evidence %q is not a theorem name", ev.Ref)
		}
		if theorems != nil {
			if !theorems[ev.Ref] {
				return fmt.Errorf("lean theorem %s is not in the Audit.lean output", ev.Ref)
			}
			return nil
		}
		short := ev.Ref[strings.LastIndex(ev.Ref, ".")+1:]
		found := false
		pattern := regexp.MustCompile(`(?m)^theorem ` + regexp.QuoteMeta(short) + `\b`)
		err := fs.WalkDir(idx.fsys, "docs/formal/lean", func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == ".lake" {
				return fs.SkipDir
			}
			if !strings.HasSuffix(p, ".lean") {
				return nil
			}
			data, err := fs.ReadFile(idx.fsys, p)
			if err != nil {
				return err
			}
			if pattern.Match(data) {
				found = true
				return fs.SkipAll
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("lean evidence %s: %w", ev.Ref, err)
		}
		if !found {
			return fmt.Errorf("lean theorem %s not found in docs/formal/lean", ev.Ref)
		}
	case "tla":
		data, err := fs.ReadFile(idx.fsys, ev.Ref)
		if err != nil || !strings.HasPrefix(ev.Ref, "docs/formal/") || !strings.HasSuffix(ev.Ref, ".cfg") {
			return fmt.Errorf("tla evidence %s is not a readable docs/formal .cfg", ev.Ref)
		}
		if !expectedLine.Match(data) {
			return fmt.Errorf("tla evidence %s has no \\* Expected: line", ev.Ref)
		}
	case "go-test", "go-fuzz", "exhaustive":
		prefix := map[string]string{"go-test": "Test", "go-fuzz": "Fuzz", "exhaustive": "Test"}[ev.Kind]
		name := ev.Ref[strings.LastIndex(ev.Ref, ".")+1:]
		if !strings.HasPrefix(name, prefix) || !idx.symbol(ev.Ref, true) {
			return fmt.Errorf("%s evidence %s not found in test files", ev.Kind, ev.Ref)
		}
	case "runtime":
		if !idx.symbol(ev.Ref, false) {
			return fmt.Errorf("runtime evidence %s not found in non-test code", ev.Ref)
		}
	case "file-test":
		file, needle, ok := strings.Cut(ev.Ref, ":")
		data, err := fs.ReadFile(idx.fsys, file)
		if !ok || err != nil || needle == "" || !bytes.Contains(data, []byte(needle)) {
			return fmt.Errorf("file-test evidence %s not found", ev.Ref)
		}
	case "ci":
		if !idx.ciJob(ev.Ref) {
			return fmt.Errorf("ci evidence: job %q is not defined", ev.Ref)
		}
	default:
		return fmt.Errorf("unknown evidence kind %q", ev.Kind)
	}
	return nil
}
