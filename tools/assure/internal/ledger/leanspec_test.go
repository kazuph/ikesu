package ledger

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestLeanSpecDeclarationChanges(t *testing.T) {
	read := func(fsys fstest.MapFS) func(string) ([]byte, error) {
		return func(name string) ([]byte, error) { return fsys.ReadFile(name) }
	}
	model := leanRoot + "IkesuLayout/Model.lean"
	edit := func(name, old, next string) fstest.MapFS {
		fsys := leanSpecFixture("")
		text := string(fsys[name].Data)
		if !strings.Contains(text, old) {
			t.Fatalf("fixture has no %q", old)
		}
		fsys[name].Data = []byte(strings.Replace(text, old, next, 1))
		return fsys
	}
	base := leanSpecFixture("")
	for _, tc := range []struct {
		name string
		head fstest.MapFS
		weak string // empty: no weakening
	}{
		{"unchanged", leanSpecFixture(""), ""},
		{"comment edited", edit(leanSpecFile, "namespace Spec\n", "namespace Spec\n-- note\n"), ""},
		{"definition appended after a blank line", edit(model, "n = n\n", "n = n\n\n  ∨ True\n"), "変更または削除"},
		{"definition removed", edit(model, "def WF (n : Nat) : Prop := n = n\n", ""), "変更または削除"},
		{"statement changed", edit(leanSpecFile, "def NewWF : Prop := True", "def NewWF : Prop := False"), "変更または削除"},
		{"declarations reordered", edit(leanSpecFile, "def NewWF : Prop := True\n\ndef PanesIds : Prop := True\n", "def PanesIds : Prop := True\n\ndef NewWF : Prop := True\n"), "順序"},
		{"new import", edit(leanSpecFile, "import IkesuLayout.Model\n", "import IkesuLayout.Model\nimport IkesuLayout.Float\n"), "宣言以外"},
		{"new instance", edit(model, "end IkesuLayout\n", "instance : Inhabited Nat := ⟨1⟩\n\nend IkesuLayout\n"), "宣言以外"},
		{"new open", edit(leanSpecFile, "namespace Spec\n", "namespace Spec\nopen Nat\n"), "宣言以外"},
		{"shadowing definition", edit(leanSpecFile, "namespace Spec\n", "namespace Spec\n\ndef WF (n : Nat) : Prop := True\n"), "名前"},
		{"new definition", edit(leanSpecFile, "end Spec\n", "def Fresh : Prop := True\n\nend Spec\n"), ""},
		{"new theorem in the model", edit(model, "end IkesuLayout\n", "@[simp] theorem fresh_lemma : True := trivial\n\nend IkesuLayout\n"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			weak, recorded, err := LeanSpecChanges(read(base), read(tc.head))
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case tc.weak == "" && len(weak) != 0:
				t.Fatalf("unexpected weakening: %v", weak)
			case tc.weak != "" && (len(weak) == 0 || !strings.Contains(strings.Join(weak, "\n"), tc.weak)):
				t.Fatalf("weakening %v, want %q (recorded %v)", weak, tc.weak, recorded)
			}
			if strings.HasPrefix(tc.name, "new ") && tc.weak == "" && len(recorded) == 0 {
				t.Fatalf("an added declaration is recorded: %v", recorded)
			}
		})
	}
	// A deleted specification file is a weakening.
	gone := leanSpecFixture("")
	delete(gone, model)
	if weak, _, err := LeanSpecChanges(read(base), read(gone)); err != nil || len(weak) == 0 {
		t.Fatalf("deleted model: %v %v", weak, err)
	}
}
