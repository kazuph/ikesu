package worktree

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Regression for BUG-2: removing a linked worktree must not delete another
// registered worktree nested in an ignored path below it, even when the
// outer checkout is clean (git itself would remove both).
func TestRemoveRefusesWorktreeContainingAnotherWorktree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	t.Parallel()
	r := repository(t)
	if err := os.WriteFile(filepath.Join(r, ".git", "info", "exclude"), []byte(".nested/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	outer := filepath.Join(t.TempDir(), "outer")
	if err := Create(r, outer, "feat/outer", ""); err != nil {
		t.Fatal(err)
	}
	inner := filepath.Join(outer, ".nested", "inner")
	if err := Create(r, inner, "feat/inner", ""); err != nil {
		t.Fatal(err)
	}
	unsaved := filepath.Join(inner, "unsaved")
	if err := os.WriteFile(unsaved, []byte("keep me"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, force := range []bool{false, true} {
		err := Remove(r, outer, force)
		if err == nil || !strings.Contains(err.Error(), "contains another worktree") {
			t.Fatalf("force=%v: removal of a worktree containing another worktree: %v", force, err)
		}
		if b, err := os.ReadFile(unsaved); err != nil || string(b) != "keep me" {
			t.Fatalf("force=%v: nested worktree data lost: %q %v", force, b, err)
		}
	}
	// Removing the nested one first keeps the normal path working.
	if err := Remove(r, inner, true); err != nil {
		t.Fatal(err)
	}
	if err := Remove(r, outer, false); err != nil {
		t.Fatal(err)
	}
}
