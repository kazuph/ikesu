package ledger

import (
	"strings"
	"testing"
	"testing/fstest"
)

func leanFixture() fstest.MapFS {
	return fstest.MapFS{
		leanRoot + "Oracle.lean":                  {Data: []byte("import IkesuLayout.Float\n")},
		leanRoot + "IkesuLayout.lean":             {Data: []byte("import IkesuLayout.Proofs.Tree\n")},
		leanRoot + "Audit.lean":                   {Data: []byte("import Lean\n")},
		leanRoot + "IkesuLayout/Proofs/Tree.lean": {},
		leanRoot + "lean-toolchain":               {},
		leanRoot + "lakefile.toml":                {},
		leanRoot + "lake-manifest.json":           {},
	}
}

func TestLeanSourceRestrictions(t *testing.T) {
	fsys := leanFixture()
	if _, err := LeanSourceInventory(fsys); err != nil {
		t.Fatal(err)
	}
	const proof = leanRoot + "IkesuLayout/Proofs/Tree.lean"
	for _, source := range []string{
		"theorem broken : True := sorry",
		"#eval 1", "#exit", "#print True",
		"run_cmd pure ()", "run_elab pure ()", "run_meta pure ()",
		"macro_rules", "initialize pure ()", "builtin_initialize pure ()", "@[init] def hidden := 1",
		"import\n Lean.Util.CollectAxioms", "import Std", "import Init.Data.List",
		"import IkesuLayout.Proofs.Tree Lean", "public import Lean", "import /- hidden -/ Lean",
	} {
		fsys[proof].Data = []byte(source)
		if _, err := LeanSourceInventory(fsys); err == nil || !strings.Contains(err.Error(), proof) {
			t.Fatalf("source restriction accepted %q: %v", source, err)
		}
	}
}

func TestAllLeanInputsChangeTrustInventory(t *testing.T) {
	fsys := leanFixture()
	// An additional helper outside IkesuLayout is still a Lean source.
	fsys[leanRoot+"Helpers/Extra.lean"] = &fstest.MapFile{Data: []byte("import Init\n")}
	fsys[leanRoot+".lake/build/ignored.lean"] = &fstest.MapFile{Data: []byte("#eval 0\n")}
	base, err := LeanSourceInventory(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if len(base.Files) != len(fsys)-1 {
		t.Fatalf("unexpected inventory: %v", base.Files)
	}
	for _, file := range base.Files {
		f := fsys[file]
		original := f.Data
		f.Data = append(append([]byte(nil), original...), '\n')
		head, err := LeanSourceInventory(fsys)
		f.Data = original
		if err != nil {
			t.Fatal(err)
		}
		delta := Compare(Ledger{Specs: map[string]Digest{leanSpec: base}}, Ledger{Specs: map[string]Digest{leanSpec: head}}, nil)
		if head.SHA256 == base.SHA256 || len(delta.Expansion) == 0 {
			t.Errorf("change to %s did not expand trust", file)
		}
	}
}

func TestLeanAuditRejectsMissingWrongAndUnapprovedRecords(t *testing.T) {
	s := &Scan{Ledger: Ledger{
		Lean:  []LeanProof{{Theorem: "IkesuLayout.new_wf"}},
		Specs: map[string]Digest{leanSpec: {SHA256: "fixture"}},
	}}
	const header = "source-sha256\tfixture\n"
	const record = "IkesuLayout.new_wf\tIkesuLayout.Spec.NewWF\tpropext\n"
	if err := s.AddLeanAudit(strings.NewReader(header + record)); err != nil {
		t.Fatal(err)
	}
	for _, wrong := range []string{
		"", record, "source-sha256\twrong\n" + record, header, header + record + record,
		header + strings.Replace(record, "NewWF", "RestoreWF", 1),
		header + strings.Replace(record, "propext", "sorryAx", 1),
	} {
		if err := s.AddLeanAudit(strings.NewReader(wrong)); err == nil {
			t.Fatalf("audit accepted %q", wrong)
		}
	}
}
