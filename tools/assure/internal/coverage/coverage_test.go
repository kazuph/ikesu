package coverage

import (
	"strings"
	"testing"
	"testing/fstest"
)

func repoFS() fstest.MapFS {
	return fstest.MapFS{
		"internal/layout/layout.go":                           {Data: []byte("package layout\ntype Layout struct{}\nfunc (l *Layout) Split() {}\nfunc (l *Layout) Close() {}\nfunc New() *Layout { return nil }\n")},
		"internal/layout/layout_test.go":                      {Data: []byte("package layout\nimport \"testing\"\nfunc TestSplit(t *testing.T) {}\nfunc FuzzOps(f *testing.F) {}\n")},
		"internal/api/api.go":                                 {Data: []byte("package api\nconst (\n\tMethodPaneSplit = \"pane.split\"\n\tMethodPaneClose = \"pane.close\"\n)\n")},
		"cmd/ikesu/main.go":                                   {Data: []byte("package main\nfunc main() {}\n")},
		"docs/formal/lean/IkesuLayout/Proofs/Operations.lean": {Data: []byte("theorem step_wf : True := trivial\n")},
		"docs/formal/m/ok.cfg":                                {Data: []byte("\\* Expected: no error\nINVARIANT Safe\n")},
		"docs/formal/m/bug.cfg":                               {Data: []byte("\\* Expected: Safe is VIOLATED\nINVARIANT Safe\n")},
		".github/workflows/ci.yml":                            {Data: []byte("jobs:\n  test:\n    runs-on: x\n  formal:\n    runs-on: x\n")},
	}
}

func goodLedger() Ledger {
	return Ledger{
		Schema:  Schema,
		Configs: map[string][]string{"linux/amd64": {"test", "formal"}},
		Entries: []Entry{
			{ID: "L1", Area: "layout", Packages: []string{"internal/layout", "internal/api"},
				Entry:       []string{"internal/layout.(*Layout).Split", "internal/layout.(*Layout).Close", "internal/layout.New"},
				API:         []string{"pane.split", "pane.close"},
				StateChange: "tree", Properties: []string{"WF"}, Class: Proven,
				Evidence: []Evidence{{Kind: "lean", Ref: "IkesuLayout.step_wf"}, {Kind: "go-test", Ref: "internal/layout.TestSplit"},
					{Kind: "go-fuzz", Ref: "internal/layout.FuzzOps"}, {Kind: "tla", Ref: "docs/formal/m/ok.cfg"}, {Kind: "ci", Ref: "formal"}},
				ResidualRisk: "floats", Configs: []string{"linux/amd64"}},
		},
		Exclusions: []Exclusion{{Package: "cmd/ikesu", Reason: "entry wiring only"}},
	}
}

func TestCheckAcceptsCompleteLedger(t *testing.T) {
	if err := Check(goodLedger(), Repo{FS: repoFS()}); err != nil {
		t.Fatal(err)
	}
}

func TestCheckRejects(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*Ledger, fstest.MapFS)
		want string
	}{
		"missing lean theorem": {func(l *Ledger, _ fstest.MapFS) { l.Entries[0].Evidence[0].Ref = "IkesuLayout.nope" }, "lean theorem"},
		"lean not in audit":    {func(l *Ledger, _ fstest.MapFS) {}, "Audit.lean output"},
		"missing test":         {func(l *Ledger, _ fstest.MapFS) { l.Entries[0].Evidence[1].Ref = "internal/layout.TestGone" }, "not found in test files"},
		"fuzz named as test":   {func(l *Ledger, _ fstest.MapFS) { l.Entries[0].Evidence[2].Ref = "internal/layout.TestSplit" }, "go-fuzz evidence"},
		"proven without lean":  {func(l *Ledger, _ fstest.MapFS) { l.Entries[0].Evidence = l.Entries[0].Evidence[1:] }, "needs lean"},
		"bounded on a violated cfg": {func(l *Ledger, _ fstest.MapFS) {
			l.Entries[0].Class = Bounded
			l.Entries[0].Evidence = []Evidence{{Kind: "tla", Ref: "docs/formal/m/bug.cfg"}, {Kind: "go-test", Ref: "internal/layout.TestSplit"}}
		}, "passing tla configuration"},
		"bounded without check": {func(l *Ledger, _ fstest.MapFS) {
			l.Entries[0].Class = Bounded
			l.Entries[0].Evidence = l.Entries[0].Evidence[:2]
		}, "passing tla configuration or exhaustive"},
		"no residual risk": {func(l *Ledger, _ fstest.MapFS) { l.Entries[0].ResidualRisk = " " }, "residual_risk"},
		"unknown class":    {func(l *Ledger, _ fstest.MapFS) { l.Entries[0].Class = "maybe" }, "unknown class"},
		"package gap":      {func(l *Ledger, _ fstest.MapFS) { l.Exclusions = nil }, "gap: package cmd/ikesu"},
		"api gap":          {func(l *Ledger, _ fstest.MapFS) { l.Entries[0].API = l.Entries[0].API[:1] }, "gap: API method pane.close"},
		"layout gap":       {func(l *Ledger, _ fstest.MapFS) { l.Entries[0].Entry = l.Entries[0].Entry[:1] }, "Close has no coverage"},
		"unknown entry": {func(l *Ledger, _ fstest.MapFS) {
			l.Entries[0].Entry = append(l.Entries[0].Entry, "internal/layout.Gone")
		}, "not found in non-test code"},
		"unknown ci job":    {func(l *Ledger, _ fstest.MapFS) { l.Configs["linux/amd64"] = []string{"nope"} }, "not defined"},
		"undeclared config": {func(l *Ledger, _ fstest.MapFS) { l.Entries[0].Configs = []string{"plan9/386"} }, "not declared"},
		"vacuous tla model": {func(_ *Ledger, fs fstest.MapFS) { delete(fs, "docs/formal/m/bug.cfg") }, "vacuity guard"},
		"cfg without expected": {func(_ *Ledger, fs fstest.MapFS) {
			fs["docs/formal/m/ok.cfg"] = &fstest.MapFile{Data: []byte("INVARIANT Safe\n")}
		}, "Expected"},
		"unparsable go file": {func(_ *Ledger, fs fstest.MapFS) {
			fs["internal/layout/broken.go"] = &fstest.MapFile{Data: []byte("package layout\nfunc {")}
		}, "expected"},
		"duplicate id":           {func(l *Ledger, _ fstest.MapFS) { l.Entries = append(l.Entries, l.Entries[0]) }, "duplicate id"},
		"exclusion also covered": {func(l *Ledger, _ fstest.MapFS) { l.Exclusions[0].Package = "internal/layout" }, "also covered"},
	} {
		t.Run(name, func(t *testing.T) {
			l, fsys := goodLedger(), repoFS()
			tc.edit(&l, fsys)
			repo := Repo{FS: fsys}
			if name == "lean not in audit" {
				repo.LeanTheorems = map[string]bool{"IkesuLayout.other": true}
			}
			err := Check(l, repo)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Check = %v, want error containing %q", err, tc.want)
			}
		})
	}
}

func TestParseRejectsUnknownFieldsAndSchema(t *testing.T) {
	if _, err := Parse([]byte(`{"schema":1,"entries":[],"bogus":1}`)); err == nil {
		t.Fatal("unknown field accepted")
	}
	if _, err := Parse([]byte(`{"schema":2,"entries":[]}`)); err == nil {
		t.Fatal("wrong schema accepted")
	}
}

func TestRegressions(t *testing.T) {
	base := goodLedger()
	head := goodLedger()
	if r := Regressions(base, head); len(r) != 0 {
		t.Fatalf("identical ledgers regress: %v", r)
	}
	head.Entries[0].Class = Tested
	head.Entries[0].Evidence = head.Entries[0].Evidence[1:]
	head.Configs["linux/amd64"] = []string{"test"}
	got := strings.Join(Regressions(base, head), "\n")
	for _, want := range []string{"検証区分の後退: L1 proven → tested", "証跡の削除: L1 lean IkesuLayout.step_wf", "実行構成の削除: linux/amd64 formal"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	head.Entries = nil
	if got := Regressions(base, head); len(got) == 0 || !strings.Contains(got[len(got)-1]+got[0], "削除") {
		t.Fatalf("removed entry not reported: %v", got)
	}
	// A stronger class is not a regression.
	head = goodLedger()
	base.Entries[0].Class = Tested
	if r := Regressions(base, head); len(r) != 0 {
		t.Fatalf("upgrade reported as regression: %v", r)
	}
}

// Moving a covered package into the exclusions, or dropping a property an
// entry promised, shrinks what is verified.
func TestRegressionsExclusionsAndProperties(t *testing.T) {
	base := goodLedger()
	base.Entries[0].Properties = []string{"WF", "focus is a leaf"}
	head := goodLedger()
	head.Entries[0].Properties = []string{"WF"}
	head.Entries[0].Packages = []string{"internal/layout"}
	head.Exclusions = append(head.Exclusions, Exclusion{Package: "internal/api", Reason: "not interesting"})
	got := strings.Join(Regressions(base, head), "\n")
	for _, want := range []string{"性質の削除: L1 focus is a leaf", "除外への移動: internal/api"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	// A new package listed as excluded was never covered: not a regression.
	head = goodLedger()
	head.Exclusions = append(head.Exclusions, Exclusion{Package: "internal/fresh", Reason: "new wiring"})
	if r := Regressions(goodLedger(), head); len(r) != 0 {
		t.Fatalf("new exclusion reported as regression: %v", r)
	}
}
