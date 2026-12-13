package ledger

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestLeanSourceRestrictions(t *testing.T) {
	fsys := fstest.MapFS{
		leanRoot + "Oracle.lean":                  {Data: []byte("import IkesuLayout.Float\n")},
		leanRoot + "IkesuLayout.lean":             {Data: []byte("import IkesuLayout.Proofs.Tree\n")},
		leanRoot + "Audit.lean":                   {Data: []byte("import Lean\n")},
		leanRoot + "IkesuLayout/Proofs/Tree.lean": {},
	}
	if err := CheckLeanSources(fsys); err != nil {
		t.Fatal(err)
	}
	const proof = leanRoot + "IkesuLayout/Proofs/Tree.lean"
	for _, source := range []string{"theorem broken : True := sorry", "import\n Lean.Util.CollectAxioms"} {
		fsys[proof].Data = []byte(source)
		if err := CheckLeanSources(fsys); err == nil || !strings.Contains(err.Error(), proof) {
			t.Fatalf("source restriction accepted %q: %v", source, err)
		}
	}
}

func TestLeanAuditRejectsMissingWrongAndUnapprovedRecords(t *testing.T) {
	s := &Scan{Ledger: Ledger{Lean: []LeanProof{{Theorem: "IkesuLayout.new_wf"}}}}
	const record = "IkesuLayout.new_wf\tIkesuLayout.Spec.NewWF\tpropext\n"
	if err := s.AddLeanAudit(strings.NewReader(record)); err != nil {
		t.Fatal(err)
	}
	for _, wrong := range []string{
		"", record + record,
		strings.Replace(record, "NewWF", "RestoreWF", 1),
		strings.Replace(record, "propext", "sorryAx", 1),
	} {
		if err := s.AddLeanAudit(strings.NewReader(wrong)); err == nil {
			t.Fatalf("audit accepted %q", wrong)
		}
	}
}
