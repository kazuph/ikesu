package tui

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kazuph/ikesu/internal/layout"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/session"
	"github.com/kazuph/ikesu/internal/teststate"
)

func sameDir(t *testing.T, got, want string) bool {
	t.Helper()
	g, err1 := filepath.EvalSymlinks(got)
	w, err2 := filepath.EvalSymlinks(want)
	return err1 == nil && err2 == nil && g == w
}

// A shell can stay in a directory that was deleted after it entered it.
// Splitting that pane must open the new shell in the nearest directory that
// still exists, not leave a blank pane with nothing running in it.
func TestSplitFromDeletedCwdOpensInNearestExistingDirectory(t *testing.T) {
	teststate.Lock(t)
	a := specRuntimeApp(t)
	parent := t.TempDir()
	gone := filepath.Join(parent, "gone")
	if err := os.Mkdir(gone, 0700); err != nil {
		t.Fatal(err)
	}
	if err := a.exec(model.CmdNewWorkspace{Cwd: gone, Name: "gone"}); err != nil || a.lastSpawnError != nil {
		t.Fatalf("workspace: %v %v", err, a.lastSpawnError)
	}
	source := a.focusedPane()
	if a.sup.Get(source) == nil {
		t.Fatal("source shell did not start")
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	a.lastSpawnError = nil
	_ = a.exec(model.CmdSplitFocused{Dir: layout.Vertical})
	split := a.focusedPane()
	if split == source || a.lastSpawnError != nil {
		t.Fatalf("split failed: %v", a.lastSpawnError)
	}
	p := a.sup.Get(split)
	if p == nil {
		t.Fatal("split pane has no shell")
	}
	if cwd := p.Snapshot().Cwd; !sameDir(t, cwd, parent) {
		t.Fatalf("split cwd = %q, want %q", cwd, parent)
	}
}

// When a pane's process cannot start for any reason, the pane is closed on
// the next tick and the reason is shown, instead of a blank pane that never
// changes.
func TestFailedSpawnPaneIsClosedAndReported(t *testing.T) {
	teststate.Lock(t)
	a := specRuntimeApp(t)
	if err := a.StartInitialPane(); err != nil {
		t.Fatal(err)
	}
	source := a.focusedPane()
	teststate.Setenv(t, "SHELL", filepath.Join(t.TempDir(), "missing-shell"))
	_ = a.exec(model.CmdSplitFocused{Dir: layout.Vertical})
	failed := a.focusedPane()
	if failed == source || a.lastSpawnError == nil || a.sup.Get(failed) != nil {
		t.Fatalf("expected a failed spawn: pane %d err %v", failed, a.lastSpawnError)
	}
	a.onTick()
	if wi, _ := a.st.FindPane(failed); wi >= 0 {
		t.Fatal("blank pane stayed open")
	}
	if wi, _ := a.st.FindPane(source); wi < 0 || a.sup.Get(source) == nil {
		t.Fatal("source pane was closed")
	}
	if a.toast == nil || a.toast.kind != "error" || a.toast.body != a.lastSpawnError.Error() {
		t.Fatalf("failure not shown: %+v", a.toast)
	}
}

// A space whose shell never started was never used, so closing it is not
// kept in the closed-space history.
func TestFailedSpaceIsNotKeptAsClosedSpace(t *testing.T) {
	teststate.Lock(t)
	a := specRuntimeApp(t)
	if err := a.StartInitialPane(); err != nil {
		t.Fatal(err)
	}
	recorded := 0
	a.spaceClosedHook = func(session.Workspace, string, string) { recorded++ }
	before := len(a.st.Workspaces)
	teststate.Setenv(t, "SHELL", filepath.Join(t.TempDir(), "missing-shell"))
	_ = a.exec(model.CmdNewWorkspace{Cwd: t.TempDir(), Name: "broken"})
	if a.lastSpawnError == nil || len(a.st.Workspaces) != before+1 {
		t.Fatal("expected a failed space")
	}
	a.onTick()
	if len(a.st.Workspaces) != before || recorded != 0 {
		t.Fatalf("spaces = %d (want %d), closed records = %d", len(a.st.Workspaces), before, recorded)
	}
}

// When the failed pane is the last one and no home shell can replace it,
// the pane stays with the reason shown in it, and it is not retried.
func TestLastFailedPaneKeepsReasonWhenNothingCanReplaceIt(t *testing.T) {
	teststate.Lock(t)
	a := specRuntimeApp(t)
	teststate.Setenv(t, "SHELL", filepath.Join(t.TempDir(), "missing-shell"))
	teststate.Setenv(t, "HOME", filepath.Join(t.TempDir(), "missing-home"))
	_ = a.exec(model.CmdNewWorkspace{Cwd: t.TempDir(), Name: "broken"})
	failed := a.focusedPane()
	if a.lastSpawnError == nil || a.sup.Get(failed) != nil {
		t.Fatal("expected a failed space")
	}
	a.execWithoutClosedRecord(model.CmdCloseWorkspace{Index: 0})
	if len(a.st.Workspaces) != 1 {
		t.Fatalf("spaces = %d, want only the failed one", len(a.st.Workspaces))
	}
	a.onTick()
	if wi, _ := a.st.FindPane(failed); wi < 0 {
		t.Fatal("the last pane was removed without a replacement")
	}
	if a.restoreWarnings[failed] == "" {
		t.Fatal("reason not shown in the pane")
	}
	if len(a.spawnFailed) != 0 {
		t.Fatal("failed pane would be retried every tick")
	}
}
