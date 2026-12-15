package ledger

import (
	"go/ast"
	"go/parser"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func TestSourceAuditIncludesTaggedFiles(t *testing.T) {
	const file = "internal/example/hidden.go"
	const start = "//go:build custom\n\npackage example\nimport u \"unsafe\"\nfunc f() {\n"
	tests := []struct{ name, body, want string }{
		{"unsafe", "_ = u.Sizeof(1)\n", "unsafe.Sizeof requires a SAFETY:"},
		{"panic", "panic(1)\n", "panic(1) requires a PANIC:"},
		{"previous trailing comment", "_ = 1 // SAFETY: unrelated\n_ = u.Sizeof(1)\n", "unsafe.Sizeof requires a SAFETY:"},
		{"guarded", "// SAFETY: size constant\n_ = u.Sizeof(1)\npanic(1) // PANIC: benchmark failed\n", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := fixtureScan(file, start+tc.body+"}\n")
			err := s.scanGo(file)
			if (tc.want == "" && err != nil) || (tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want))) {
				t.Fatalf("scanGo error = %v, expected %q", err, tc.want)
			}
		})
	}
}

func TestEscapeDirectivesAndLocks(t *testing.T) {
	const file = "internal/example/example.go"
	s := fixtureScan(file, `package example
type state struct {
	// +checklocks:mu
	a int
	b int // +checklocksread:mu
}
func f() { //nolint:unused
	//exhaustive:enforce
	//exhaustive:ignore
	_ = g()
}
func h() {} // nolint:unused
`)
	if err := s.scanGo(file); err != nil {
		t.Fatal(err)
	}
	if got := s.Ledger.EscapeHatches; len(got) != 3 || got[0].Kind != "nolint" || got[1].Kind != "exhaustive-ignore" || got[2].Kind != "nolint" {
		t.Fatalf("escape hatches = %+v", got)
	}
	if got := s.Ledger.Checklocks; len(got) != 2 || got[0].Type != "state" || got[0].Field != "a" || got[1].Field != "b" {
		t.Fatalf("checklocks = %+v", got)
	}
	if got := s.Ledger.DiscardedErrors["all"]; len(got) != 1 || got[0].Text != "g()" {
		t.Fatalf("discarded errors = %+v", got)
	}
}

func TestVetJSONFailsClosed(t *testing.T) {
	const pkg = `"example/internal/example"`
	for _, tc := range []struct{ raw, want string }{
		{"", "empty input"}, {"broken", "vet JSON"}, {"null", "expected a package object"},
		{`{` + pkg + `:{ "nilaway": {"error":"crashed"} }}`, "analyzer error"},
		{`{` + pkg + `:{ "unsafeaudit": [{"posn":"a.go:1:1","message":"missing SAFETY"}] }}`, "missing SAFETY"},
		{`{` + pkg + `:{ "panicaudit": [{"posn":"a.go:1:1","message":"missing PANIC"}] }}`, "missing PANIC"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			s := fixtureScan("", "")
			err := s.AddVet(Targets[0], strings.NewReader(tc.raw))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("AddVet error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestTypedDiscardAndStableFingerprint(t *testing.T) {
	const file = "internal/example/example.go"
	finger := func(prefix string, line int) Finding {
		s := fixtureScan(file, prefix+"package example\nfunc f() {\n v, _ := g()\n _ = v\n}\n")
		if err := s.scanGo(file); err != nil {
			t.Fatal(err)
		}
		n := string(rune('0' + line))
		raw := `{"example/internal/example":{"coverageaudit":[{"message":"internal/example/example.go"}],"discardaudit":[{"posn":"internal/example/example.go:` + n + `:5","message":"discarded error result"}],
		"nilaway":[{"posn":"internal/example/example.go:` + n + `:5","message":"flow from internal/example/example.go:` + n + `:2 on line ` + n + `"}]}}
		{"@assure-complete":{}}
		`
		if err := s.AddVet("linux/amd64", strings.NewReader(raw)); err != nil {
			t.Fatal(err)
		}
		if got := s.Ledger.DiscardedErrors["linux/amd64"]; len(got) != 1 || got[0].Text != "result 2 of g()" {
			t.Fatalf("typed discard = %+v", got)
		}
		return s.Ledger.Ratchet["linux/amd64"][0]
	}
	if first, next := finger("", 3), finger("\n", 4); first != next {
		t.Fatalf("fingerprints differ: %+v != %+v", first, next)
	}
}

func TestProofReceipts(t *testing.T) {
	const filename = "internal/example/example_spec_test.go"
	s := fixtureScan(filename, `package example
import p "github.com/kazuph/ikesu/internal/assure/proof"
import "testing"
func TestExample(t *testing.T) { _ = p.Bound{Name:"one", Claim:"fixed", Depth:1, Domain:map[string]string{"state":"two"}, WantCases:1, WantPerAction:map[string]uint64{"move":1}} }
`)
	if err := s.scanGo(filename); err != nil {
		t.Fatal(err)
	}
	if err := s.scanProofs(); err != nil {
		t.Fatal(err)
	}
	const ok = `{"package":"example/internal/example","test":"TestExample","name":"one","bound_sha256":"9df8802d4dadb1f799e8ba79fe9d31c9172f8611360969dbd478c736bcfe7600","ok":true,"states":2,"transitions":1,"assumed":0,"per_action":{"move":1}}`
	const events = `{"Action":"pass","Package":"example/internal/example","Test":"TestExample"}
{"Action":"pass","Package":"example/internal/example"}`
	for _, tc := range []struct {
		name, receipts, tests string
		success               bool
	}{
		{"match", ok, events, true}, {"missing", "", events, false},
		{"duplicate", ok + "\n" + ok, events, false}, {"unexecuted", ok, "", false},
		{"different bound", strings.Replace(ok, "9df8802d4dadb1f799e8ba79fe9d31c9172f8611360969dbd478c736bcfe7600", strings.Repeat("0", 64), 1), events, false},
		{"wrong test with both passing", strings.Replace(ok, `"TestExample"`, `"TestOther"`, 1),
			events + "\n" + `{"Action":"pass","Package":"example/internal/example","Test":"TestOther"}`, false},
		{"wrong count", strings.Replace(ok, `"transitions":1`, `"transitions":2`, 1), events, false},
		{"failed", strings.Replace(ok, `"ok":true`, `"ok":false`, 1), events, false},
		{"unknown", strings.Replace(ok, `"one"`, `"two"`, 1), events, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := s.VerifyProofs(strings.NewReader(tc.receipts), strings.NewReader(tc.tests))
			if (err == nil) != tc.success {
				t.Fatalf("VerifyProofs returned %v, success expected %t", err, tc.success)
			}
		})
	}
	expr, err := parser.ParseExpr(`p.Bound{Name:"one", Claim:"fixed", Depth:limit}`)
	if err != nil {
		t.Fatal(err)
	}
	literal, isComposite := expr.(*ast.CompositeLit)
	if !isComposite {
		t.Fatalf("expected a Bound literal, got %T", expr)
	}
	if _, err := parseBound(literal); err == nil {
		t.Fatal("accepted a non-literal bound")
	}
	noDomain, err := parser.ParseExpr(`p.Bound{Name:"one", Claim:"fixed", Depth:1, WantCases:1, WantPerAction:map[string]uint64{"move":1}}`)
	if err != nil {
		t.Fatal(err)
	}
	literal, isComposite = noDomain.(*ast.CompositeLit)
	if !isComposite {
		t.Fatalf("expected a Bound literal, got %T", noDomain)
	}
	if _, err := parseBound(literal); err == nil || !strings.Contains(err.Error(), "Domain") {
		t.Fatalf("missing Domain: %v", err)
	}
}

func TestDeltaChecksProtectionAndImprovement(t *testing.T) {
	old := Ledger{EscapeHatches: []Entry{{Kind: "nolint", Path: "a.go", Ordinal: 1}, {Kind: "nolint", Path: "a.go", Ordinal: 2, Text: "second"}},
		Checklocks: []Lock{{Path: "a.go", Type: "state", Field: "a", Kind: "checklocks", Lock: "mu"}}}
	next := Ledger{EscapeHatches: []Entry{{Kind: "nolint", Path: "a.go", Ordinal: 1, Text: "second"}},
		Checklocks: []Lock{{Path: "a.go", Type: "state", Field: "b", Kind: "checklocks", Lock: "mu"}}}
	got := Compare(old, next, nil, never)
	if len(got.Weakening) != 1 || len(got.Improvement) != 2 || !strings.Contains(got.Weakening[0], "state.a") {
		t.Fatalf("delta = %+v", got)
	}
	// Silencing a check weakens it; an explained unsafe use or a discarded
	// error is recorded and passes.
	more := next
	more.EscapeHatches = append(slices.Clone(next.EscapeHatches),
		Entry{Kind: "nolint", Path: "b.go", Text: "errcheck"}, Entry{Kind: "unsafe-use", Path: "b.go", Text: "SAFETY: x"})
	more.DiscardedErrors = map[string][]Entry{"all": {{Kind: "discarded-error", Path: "b.go"}}}
	got = Compare(next, more, nil, never)
	if len(got.Weakening) != 1 || !strings.Contains(got.Weakening[0], "nolint") || len(got.Recorded) != 2 {
		t.Fatalf("silencing vs recorded = %+v", got)
	}
}

func fixtureScan(name, content string) *Scan {
	return &Scan{
		fsys: fstest.MapFS{name: {Data: []byte(content)}}, root: "/repo", module: "example",
		files:  make(map[string]*source),
		Ledger: Ledger{DiscardedErrors: make(map[string][]Entry), Ratchet: make(map[string][]Finding), Specs: make(map[string]Digest)},
	}
}

func TestUnsafeAliasesInTaggedFiles(t *testing.T) {
	for _, imports := range []string{
		"\"unsafe\"; second \"unsafe\"; . \"unsafe\"",
		". \"unsafe\"; second \"unsafe\"; \"unsafe\"",
	} {
		for _, call := range []string{"unsafe.Sizeof", "second.Sizeof", "Sizeof"} {
			const file = "internal/example/tagged.go"
			s := fixtureScan(file, "//go:build custom\n\npackage example\nimport ("+imports+")\nvar _ = "+call+"(1)\n")
			if err := s.scanGo(file); err == nil || !strings.Contains(err.Error(), "unsafe.Sizeof requires a SAFETY:") {
				t.Errorf("imports %q, use %q: %v", imports, call, err)
			}
		}
	}
}

func TestUnsafeArgumentChangeExpandsTrust(t *testing.T) {
	const file = "internal/example/example.go"
	scan := func(arg string) Ledger {
		s := fixtureScan(file, "package example\nimport \"unsafe\"\n// SAFETY: reads only the byte size.\nvar n = unsafe.Sizeof("+arg+")\n")
		if err := s.scanGo(file); err != nil {
			t.Fatal(err)
		}
		return s.Ledger
	}
	changes := Compare(scan("int(1)"), scan("int64(1)"), nil, never)
	if len(changes.Recorded) != 1 || !strings.Contains(changes.Recorded[0], "unsafe.Sizeof(int64(1))") {
		t.Fatalf("changed unsafe call with unchanged explanation: %+v", changes)
	}
}

func TestPhysicalCommentLinesAndRequiredReason(t *testing.T) {
	const file = "internal/example/example.go"
	const header = "package example\nimport \"unsafe\"\nfunc f() {\n"
	for _, body := range []string{
		"// SAFETY:\n_ = unsafe.Sizeof(1)",
		"panic(1) // PANIC:",
		"// SAFETY: physical separation below\n//line hidden.go:40\n\n_ = unsafe.Sizeof(1)",
	} {
		s := fixtureScan(file, header+body+"\n}\n")
		if err := s.scanGo(file); err == nil || !strings.HasPrefix(err.Error(), file+":") {
			t.Errorf("accepted missing reason or used remapped path: %q: %v", body, err)
		}
	}
	s := fixtureScan(file, header+"//line hidden.go:40\n// SAFETY: fixed byte size.\n_ = unsafe.Sizeof(1)\n}\n")
	if err := s.scanGo(file); err != nil {
		t.Fatal(err)
	}
}

func TestValueSpecDiscardsAndGeneratedSuppressions(t *testing.T) {
	const file = "internal/example/generated.go"
	s := fixtureScan(file, `// Code generated by fixture. DO NOT EDIT.
//lint:file-ignore U1000 generated fixtures
package example
var _ = f()
var value, _ = g()
`)
	if err := s.scanGo(file); err != nil {
		t.Fatal(err)
	}
	if got := s.Ledger.DiscardedErrors["all"]; len(got) != 1 || got[0].Text != "f()" {
		t.Fatalf("single value spec = %+v", got)
	}
	raw := `{"example/internal/example":{"coverageaudit":[{"message":"internal/example/generated.go"}],"discardaudit":[{"posn":"internal/example/generated.go:5:12","message":"discarded error result"}]}}
{"@assure-complete":{}}`
	if err := s.AddVet("linux/amd64", strings.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	if got := s.Ledger.DiscardedErrors["linux/amd64"]; len(got) != 1 || got[0].Text != "result 2 of g()" {
		t.Fatalf("multi-value spec = %+v", got)
	}
	got := s.Ledger.EscapeHatches
	if len(got) != 2 || got[0].Kind != "lint-ignore" || got[1].Text != "generated file marker" {
		t.Fatalf("suppression inventory = %+v", got)
	}
}

func TestVetCoverageRejectsTruncationAndShrinkage(t *testing.T) {
	const file = "internal/example/a.go"
	const object = `{"example/internal/example":{"coverageaudit":[{"message":"internal/example/a.go"}]}}`
	const footer = `{"@assure-complete":{}}`
	for _, raw := range []string{object, object[:len(object)-1], object + footer + object, `{"example/internal/example":{}}` + footer} {
		s := fixtureScan(file, "package example\n")
		if err := s.scanGo(file); err != nil {
			t.Fatal(err)
		}
		if err := s.AddVet("linux/amd64", strings.NewReader(raw)); err == nil {
			t.Errorf("accepted incomplete or invalid vet stream %s", raw)
		}
	}
	base := Ledger{VetCoverage: map[string]map[string][]string{
		"linux/amd64": {"example/internal/example": {file, "internal/example/tagged.go"}, "example/tools/now-nested": {"tools/now-nested/main.go"}},
	}}
	head := Ledger{VetCoverage: map[string]map[string][]string{
		"linux/amd64": {"example/internal/example": {file}},
	}}
	// tagged.go still exists but is no longer vetted (hidden by a build tag,
	// say); tools/now-nested/main.go was deleted with its package.
	present := func(name string) bool { return name == "internal/example/tagged.go" }
	got := Compare(base, head, nil, present)
	if len(got.Weakening) != 1 || !strings.Contains(got.Weakening[0], "internal/example/tagged.go") ||
		len(got.Recorded) != 1 || !strings.Contains(got.Recorded[0], "tools/now-nested/main.go") {
		t.Fatalf("coverage shrinkage = %+v", got)
	}
}

func TestProofBoundRequiresAnOwningTest(t *testing.T) {
	const header = `package example
import "testing"
import p "github.com/kazuph/ikesu/internal/assure/proof"
`
	const bound = `p.Bound{Name:"one", Claim:"fixed", Depth:1,
		Domain:map[string]string{"state":"two"}, WantCases:1, WantPerAction:map[string]uint64{"move":1}}`
	for _, tc := range []struct {
		name, filename, source, want string
	}{
		{"package variable", "example_spec_test.go", header + "var bound = " + bound, "within a Test function"},
		{"helper", "example_spec_test.go", header + "func helper(t *testing.T) { _ = " + bound + " }", "within a Test function"},
		{"test-like helper", "example_spec_test.go", header + "func TestHelper() { _ = " + bound + " }", "within a Test function"},
		{"outside spec file", "example_test.go", header + "func TestExample(t *testing.T) { _ = " + bound + " }", "*_spec_test.go"},
		{"duplicate alias", "example_spec_test.go", header + "import _ \"" + proofImport + "\"\nfunc TestExample(t *testing.T) { _ = " + bound + " }", "multiple imports"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fixtureScan(tc.filename, tc.source)
			if err := s.scanGo(tc.filename); err != nil {
				t.Fatal(err)
			}
			if err := s.scanProofs(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("scanProofs returned %v, want %s", err, tc.want)
			}
		})
	}
}

func TestUnsafeAuditWithTrailingBlankImport(t *testing.T) {
	const file = "internal/example/tagged.go"
	s := fixtureScan(file, `//go:build custom

package example

import (
	u "unsafe"
	_ "unsafe"
)
var n = u.Sizeof(1)
`)
	err := s.scanGo(file)
	if err == nil || !strings.Contains(err.Error(), "unsafe.Sizeof requires a SAFETY:") {
		t.Fatalf("trailing blank import masked the use of u: %v", err)
	}
}
