package ledger

import (
	"go/ast"
	"go/parser"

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
`)
	if err := s.scanGo(file); err != nil {
		t.Fatal(err)
	}
	if got := s.Ledger.EscapeHatches; len(got) != 2 || got[0].Kind != "nolint" || got[1].Kind != "exhaustive-ignore" {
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
		raw := `{}
		{"example/internal/example":{"discardaudit":[{"posn":"internal/example/example.go:` + n + `:5","message":"discarded error result"}],
		"nilaway":[{"posn":"internal/example/example.go:` + n + `:5","message":"flow from internal/example/example.go:` + n + `:2 on line ` + n + `"}]}}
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
func TestExample() { _ = p.Bound{Name:"one", Claim:"fixed", Depth:1, WantCases:1, WantPerAction:map[string]uint64{"move":1}} }
`)
	if err := s.scanGo(filename); err != nil {
		t.Fatal(err)
	}
	if err := s.scanProofs(); err != nil {
		t.Fatal(err)
	}
	const ok = `{"package":"example/internal/example","test":"TestExample","name":"one","ok":true,"states":2,"transitions":1,"assumed":0,"per_action":{"move":1}}`
	const events = `{"Action":"pass","Package":"example/internal/example","Test":"TestExample"}
{"Action":"pass","Package":"example/internal/example"}`
	for _, tc := range []struct {
		name, receipts, tests string
		success               bool
	}{
		{"match", ok, events, true}, {"missing", "", events, false},
		{"duplicate", ok + "\n" + ok, events, false}, {"unexecuted", ok, "", false},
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
	if _, err := parseBound(expr.(*ast.CompositeLit)); err == nil {
		t.Fatal("accepted a non-literal bound")
	}
}

func TestDeltaChecksProtectionAndImprovement(t *testing.T) {
	old := Ledger{EscapeHatches: []Entry{{Kind: "nolint", Path: "a.go", Ordinal: 1}, {Kind: "nolint", Path: "a.go", Ordinal: 2, Text: "second"}},
		Checklocks: []Lock{{Path: "a.go", Type: "state", Field: "a", Kind: "checklocks", Lock: "mu"}}}
	next := Ledger{EscapeHatches: []Entry{{Kind: "nolint", Path: "a.go", Ordinal: 1, Text: "second"}},
		Checklocks: []Lock{{Path: "a.go", Type: "state", Field: "b", Kind: "checklocks", Lock: "mu"}}}
	got := Compare(old, next, nil)
	if len(got.Expansion) != 1 || len(got.Improvement) != 2 || !strings.Contains(got.Expansion[0], "state.a") {
		t.Fatalf("delta = %+v", got)
	}
}

func fixtureScan(name, content string) *Scan {
	return &Scan{
		fsys: fstest.MapFS{name: {Data: []byte(content)}}, root: "/repo", module: "example",
		files:  make(map[string]*source),
		Ledger: Ledger{DiscardedErrors: make(map[string][]Entry), Ratchet: make(map[string][]Finding), Specs: make(map[string]Digest)},
	}
}
