package ledger

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func leanFixture() fstest.MapFS {
	return fstest.MapFS{
		leanRoot + "Oracle.lean":                  {Data: []byte("import IkesuLayout.Float\n")},
		leanRoot + "IkesuLayout.lean":             {Data: []byte("import IkesuLayout.Proofs.Tree\n")},
		leanRoot + "Audit.lean":                   {Data: []byte("import Lean\n")},
		leanRoot + "IkesuLayout/Proofs/Tree.lean": {Data: []byte("@[simp] theorem okay : True := True.intro\n")},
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

func TestLeanExecutionAndExtensionForms(t *testing.T) {
	const proof = leanRoot + "IkesuLayout/Proofs/Tree.lean"
	fsys := leanFixture()
	for _, tc := range []struct {
		form, source string
	}{
		{"run_tac", "example : True := by run_tac pure ()"},
		{"by_elab", "def x : Nat := by_elab pure (Lean.mkNatLit 1)"},
		{"include_str", "def x := include_str \"payload.txt\""},
		{"eval_prec", "def x := eval_prec max"},
		{"eval_prio", "def x := eval_prio default"},
		{"elab_rules", "elab_rules : tactic | _ => pure ()"},
		{"elab", "elab \"newtactic\" : tactic => pure ()"},
		{"syntax", "syntax \"newtactic\" : tactic"},
		{"macro", "macro \"newtactic\" : tactic => `(tactic| skip)"},
		{"infix", "infix:50 \" ⊙ \" => Nat.add"},
		{"infixl", "infixl:50 \" ⊙ \" => Nat.add"},
		{"infixr", "infixr:50 \" ⊙ \" => Nat.add"},
		{"prefix", "prefix:50 \"⊙\" => Nat.succ"},
		{"postfix", "postfix:50 \"⊙\" => Nat.succ"},
		{"binder_predicate", "binder_predicate p x => x = 0"},
		{"register_parser_alias", "def x := register_parser_alias custom"},
		{"register_tactic_tag", "register_tactic_tag custom \"custom\""},
		{"tactic_extension", "tactic_extension custom"},
		{"attribute", "attribute [tactic custom] myProc"},
		{"docs_to_verso", "docs_to_verso hidden"},
		{"register_builtin_option", "register_builtin_option test.x : Bool := { defValue := false, descr := \"x\" }"},
		{"simproc", "simproc x (Nat.succ _) := fun _ => pure .continue"},
		{"dsimproc", "dsimproc x (Nat.succ _) := fun _ => pure .continue"},
		{"simproc_decl", "simproc_decl x (Nat.succ _) := fun _ => pure .continue"},
		{"dsimproc_decl", "dsimproc_decl x (Nat.succ _) := fun _ => pure .continue"},
		{"builtin_simproc", "builtin_simproc x (Nat.succ _) := fun _ => pure .continue"},
		{"builtin_dsimproc", "builtin_dsimproc x (Nat.succ _) := fun _ => pure .continue"},
		{"builtin_simproc_decl", "builtin_simproc_decl x (Nat.succ _) := fun _ => pure .continue"},
		{"builtin_dsimproc_decl", "builtin_dsimproc_decl x (Nat.succ _) := fun _ => pure .continue"},
		{"simproc_pattern", "simproc_pattern% (Nat.succ _) => x"},
		{"builtin_simproc_pattern", "builtin_simproc_pattern% (Nat.succ _) => x"},
		{"grind_propagator", "grind_propagator ↑ custom (e) := pure ()"},
		{"builtin_grind_propagator", "builtin_grind_propagator custom ↑ f := fun _ => pure ()"},
	} {
		t.Run(tc.form, func(t *testing.T) {
			fsys[proof].Data = []byte(tc.source)
			if _, err := LeanSourceInventory(fsys); err == nil ||
				!strings.Contains(err.Error(), "forbidden Lean source text \""+tc.form+"\"") {
				t.Fatalf("source restriction did not reject %q for %s: %v", tc.source, tc.form, err)
			}
		})
	}
	for _, source := range []string{
		"@[tactic custom] def payload := 1", "@[builtin_tactic custom] def payload := 1",
		"@[command_elab custom] def payload := 1", "@[term_elab custom] def payload := 1",
		"@[doElem_elab custom] def payload := 1", "@[try_tactic] def payload := 1",
		"@[simp, tactic custom] def payload := 1",
	} {
		fsys[proof].Data = []byte(source)
		if _, err := LeanSourceInventory(fsys); err == nil ||
			!strings.Contains(err.Error(), "Lean annotation is outside the allowlist") {
			t.Errorf("source restriction did not reject annotation in %q: %v", source, err)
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
		delta := Compare(Ledger{Specs: map[string]Digest{leanSpec: base}}, Ledger{Specs: map[string]Digest{leanSpec: head}}, nil, never)
		if head.SHA256 == base.SHA256 || len(delta.Recorded) == 0 {
			t.Errorf("change to %s was not recorded", file)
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

// A theorem the base auditor does not know is kept and recorded (the assure
// job proves it against the kernel);
// the theorems it knows still have to match the regenerated hashes.
func TestDeclaredLeanUnknownToTheBaseIsRecorded(t *testing.T) {
	known := LeanProof{Theorem: "IkesuLayout.new_wf", Axioms: []string{}, Toolchain: "lean4", FileSHA256: "f", StatementSHA256: "s"}
	added := LeanProof{Theorem: "IkesuLayout.rotate_leaves", Axioms: []string{"propext"}, Toolchain: "lean4", FileSHA256: "g", StatementSHA256: "t"}
	inventory := func() *Scan { return &Scan{Ledger: Ledger{Lean: []LeanProof{known}}} }
	s := inventory()
	declaredKnown := known
	declaredKnown.Axioms = []string{"propext"}
	if err := s.AddDeclaredLean([]LeanProof{added, declaredKnown}); err != nil {
		t.Fatal(err)
	}
	if len(s.Ledger.Lean) != 2 || s.Ledger.Lean[0].Axioms[0] != "propext" || s.Ledger.Lean[1].Theorem != added.Theorem {
		t.Fatalf("declared Lean not bound: %+v", s.Ledger.Lean)
	}
	changes := Compare(Ledger{Lean: []LeanProof{known}}, s.Ledger, nil, never)
	if !slices.Contains(changes.Recorded, "Lean 定理の追加: IkesuLayout.rotate_leaves") || len(changes.Weakening) != 0 {
		t.Fatalf("an added theorem is recorded, not a weakening: %+v", changes)
	}
	restated := s.Ledger
	restated.Lean = []LeanProof{{Theorem: known.Theorem, Axioms: []string{}, StatementSHA256: "other"}}
	if got := Compare(Ledger{Lean: []LeanProof{known}}, restated, nil, never); len(got.Weakening) != 1 || !strings.Contains(got.Weakening[0], "命題の変更") {
		t.Fatalf("a restated theorem weakens the proofs: %+v", got)
	}
	if got := Compare(Ledger{Lean: []LeanProof{known}}, Ledger{}, nil, never); len(got.Weakening) != 1 || !strings.Contains(got.Weakening[0], "削除") {
		t.Fatalf("a removed theorem weakens the proofs: %+v", got)
	}
	wrongHash := known
	wrongHash.FileSHA256 = "other"
	otherToolchain := added
	otherToolchain.Toolchain = "lean5"
	badAxiom := added
	badAxiom.Axioms = []string{"sorryAx"}
	outside := added
	outside.Theorem = "Other.rotate_leaves"
	for name, declared := range map[string][]LeanProof{
		"known missing":   {added},
		"known changed":   {wrongHash, added},
		"duplicate":       {known, added, added},
		"other toolchain": {known, otherToolchain},
		"bad axiom":       {known, badAxiom},
		"outside":         {known, outside},
		"nil axioms":      {{Theorem: known.Theorem, Toolchain: "lean4", FileSHA256: "f", StatementSHA256: "s"}},
	} {
		if err := inventory().AddDeclaredLean(declared); err == nil {
			t.Fatalf("%s: accepted %+v", name, declared)
		}
	}
}
