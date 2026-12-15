package main

import (
	"strings"
	"testing"
)

const coverageFixture = `{
  "schema": 1,
  "configs": {"linux": ["test"]},
  "entries": [{
    "id": "X1", "area": "x", "packages": ["internal/x"], "entry": ["internal/x.Run"],
    "state_change": "none", "properties": ["runs"], "class": "tested",
    "evidence": [{"kind": "go-test", "ref": "internal/x.TestRun"}],
    "residual_risk": "none known", "configs": ["linux"]
  }]
}
`

const leanSpecFixtureText = "import IkesuLayout.Model\n\nnamespace IkesuLayout\nnamespace Spec\n\ndef NewWF : Prop := WF 1\n\nend Spec\nend IkesuLayout\n"
const leanModelFixtureText = "import Init\n\nnamespace IkesuLayout\n\ndef WF (n : Nat) : Prop := n = n\n\nend IkesuLayout\n"

// deltaFixture is the smallest repository the delta command audits: an
// assure tree, a trust ledger, a coverage ledger and a Lean specification.
func deltaFixture(t *testing.T) *repoFixture {
	return newRepo(t, map[string]string{
		"go.mod":                                  "module example\n\ngo 1.27\n",
		"tools/assure/marker":                     "",
		"docs/formal/TRUST_LEDGER.json":           "{\"schema\": 2}\n",
		"docs/formal/COVERAGE.json":               coverageFixture,
		".github/workflows/ci.yml":                "jobs:\n  test:\n    runs-on: x\n    steps:\n      - run: go test ./...\n",
		"internal/x/x.go":                         "package x\n\nfunc Run() {}\n",
		"internal/x/x_test.go":                    "package x\n\nimport \"testing\"\n\nfunc TestRun(t *testing.T) { Run() }\n",
		"docs/formal/lean/lean-toolchain":         "leanprover/lean4:v4.29.1\n",
		"docs/formal/lean/lakefile.toml":          "",
		"docs/formal/lean/lake-manifest.json":     "",
		"docs/formal/lean/IkesuLayout.lean":       "import IkesuLayout.Spec\n",
		"docs/formal/lean/Audit.lean":             "import Lean\n",
		"docs/formal/lean/Oracle.lean":            "import IkesuLayout.Model\n",
		"docs/formal/lean/IkesuLayout/Spec.lean":  leanSpecFixtureText,
		"docs/formal/lean/IkesuLayout/Model.lean": leanModelFixtureText,
	})
}

// The delta audit checks results, not only declarations: removing evidence
// that the coverage ledger names, or changing a definition a Lean statement
// uses, fails it even when both ledgers are unchanged.
func TestDeltaJudgesTheHeadTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*repoFixture)
		want string // empty: passes
	}{
		{"unchanged", func(*repoFixture) {}, ""},
		{"new test file", func(r *repoFixture) {
			r.write("internal/x/more_test.go", "package x\n\nimport \"testing\"\n\nfunc TestMore(t *testing.T) {}\n")
		}, ""},
		{"named test deleted", func(r *repoFixture) { r.remove("internal/x/x_test.go") }, "internal/x.TestRun"},
		{"named entry renamed", func(r *repoFixture) { r.replace("internal/x/x.go", "func Run()", "func Start()") }, "internal/x.Run"},
		{"Lean definition weakened after a blank line", func(r *repoFixture) {
			r.replace("docs/formal/lean/IkesuLayout/Model.lean", "n = n\n", "n = n\n\n  ∨ True\n")
		}, "Lean"},
		{"Lean definition added", func(r *repoFixture) {
			r.replace("docs/formal/lean/IkesuLayout/Model.lean", "end IkesuLayout\n", "def Fresh : Prop := True\n\nend IkesuLayout\n")
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := deltaFixture(t)
			tc.edit(repo)
			err := delta(options{root: repo.root, base: "HEAD", head: "HEAD"}, repo.open())
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("delta failed: %v", err)
			case tc.want != "" && err == nil:
				t.Fatalf("delta passed, want a weakening about %q", tc.want)
			}
		})
	}
}

// The base coverage ledger and the head checks are both read: the named
// evidence must exist in the head tree.
func TestCoverageRegressionsRunTheStaticCheck(t *testing.T) {
	t.Parallel()
	repo := deltaFixture(t)
	repo.remove("internal/x/x_test.go")
	got, err := coverageRegressions(options{root: repo.root}, repo.git("rev-parse", "HEAD"), repo.open())
	if err != nil {
		t.Fatal(err)
	}
	if joined := strings.Join(got, "\n"); !strings.Contains(joined, "internal/x.TestRun") {
		t.Fatalf("deleted evidence not reported: %q", joined)
	}
}
