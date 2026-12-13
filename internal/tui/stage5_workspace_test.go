package tui

import (
	"errors"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/teststate"
	"os"
	"testing"
)

func TestStage5LastWorkspaceCloseRecreatesHome(t *testing.T) {
	teststate.Lock(t)
	for _, ui := range []bool{false, true} {
		a := specRuntimeApp(t)
		if err := a.StartInitialPane(); err != nil {
			t.Fatal(err)
		}
		a.workspaceNames = map[int]string{0: "stale-cwd"}
		old := a.focusedPane()
		ws := a.st.ActiveWorkspace().ID
		if ui {
			a.openCloseWorkspaceDialog(0)
			a.dialogKey(uv.Key{Code: uv.KeyEnter})
		} else {
			a.ExecCmd(model.CmdCloseWorkspace{Index: 0})
		}
		home, _ := os.UserHomeDir()
		if a.quit || len(a.st.Workspaces) != 1 || a.st.ActiveWorkspace().ID <= ws || a.st.ActiveWorkspace().Cwd != home || a.sup.Get(old) != nil || a.sup.Get(a.focusedPane()) == nil || a.workspaceNames[0] != "" {
			t.Fatalf("ui=%v quit=%v workspaces=%+v", ui, a.quit, a.st.Workspaces)
		}
	}
}

func TestStage5HomeSpawnFailureKeepsLastWorkspace(t *testing.T) {
	teststate.Lock(t)
	for _, tc := range []struct {
		name string
		home string
	}{
		{name: "missing directory", home: t.TempDir() + "/missing-home"},
		{name: "unset HOME"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := specRuntimeApp(t)
			if err := a.StartInitialPane(); err != nil {
				t.Fatal(err)
			}
			old := a.focusedPane()
			ws := a.st.ActiveWorkspace().ID
			t.Setenv("HOME", tc.home)
			err := a.ExecCmd(model.CmdCloseWorkspace{Index: 0})
			if err == nil || !errors.Is(err, a.lastSpawnError) {
				t.Fatalf("close returned %v, expected replacement failure %v", err, a.lastSpawnError)
			}
			if a.quit || len(a.st.Workspaces) != 1 || a.st.ActiveWorkspace().ID != ws || a.focusedPane() != old || a.sup.Get(old) == nil || a.toast == nil || !a.toast.shown || a.toast.kind != "error" || a.toast.body != err.Error() {
				t.Fatal("failed home spawn must keep original workspace and terminal")
			}
		})
	}
}
