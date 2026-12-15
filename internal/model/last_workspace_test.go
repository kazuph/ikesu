package model

import (
	"testing"

	"github.com/kazuph/ikesu/internal/layout"
)

// Closing the final workspace, its final tab or its final pane is refused
// by the model: the workspace set never becomes empty and no close quits
// (SPEC「ペインの終了とホームの再作成」; only CmdQuit ends the app). The
// screen and API first add a home workspace, which ClosesLastWorkspace
// tells them to do.
func TestClosingTheLastWorkspaceIsRefused(t *testing.T) {
	t.Parallel()
	only := func() (*AppState, PaneID) {
		s := newState()
		return s, s.Workspaces[0].Tabs[0].Layout.PaneIDs()[0]
	}
	for name, cmd := range map[string]func(PaneID) Command{
		"close pane":  func(p PaneID) Command { return CmdClosePane{Pane: p} },
		"pane exited": func(p PaneID) Command { return CmdPaneExited{Pane: p} },
		"close tab":   func(PaneID) Command { return CmdCloseTab{Workspace: 0, Tab: 0} },
		"close space": func(PaneID) Command { return CmdCloseWorkspace{Index: 0} },
	} {
		s, pane := only()
		effs := s.Apply(cmd(pane))
		if _, ok := findEffect[EffQuit](effs); ok {
			t.Fatalf("%s: effects = %v, must not quit", name, effs)
		}
		if _, ok := findEffect[EffKillPane](effs); ok {
			t.Fatalf("%s: effects = %v, must not kill the only pane", name, effs)
		}
		if len(s.Workspaces) != 1 || !s.Workspaces[0].Tabs[0].Layout.HasPane(pane) {
			t.Fatalf("%s: state changed: %d workspaces", name, len(s.Workspaces))
		}
	}
}

// With a second workspace present the same commands close the first one.
func TestClosingAWorkspaceBesideAnotherStillWorks(t *testing.T) {
	t.Parallel()
	s := newState()
	pane := s.Workspaces[0].Tabs[0].Layout.PaneIDs()[0]
	if s.ClosesLastWorkspace(CmdClosePane{Pane: pane}) != true {
		t.Fatal("closing the only pane must be reported as closing the last workspace")
	}
	s.Apply(CmdNewWorkspace{Cwd: "/home"})
	if s.ClosesLastWorkspace(CmdClosePane{Pane: pane}) {
		t.Fatal("a second workspace makes the close ordinary")
	}
	effs := s.Apply(CmdClosePane{Pane: pane})
	if _, ok := findEffect[EffKillPane](effs); !ok || len(s.Workspaces) != 1 || s.Workspaces[0].Cwd != "/home" {
		t.Fatalf("effects = %v, workspaces = %d", effs, len(s.Workspaces))
	}
	s.Apply(CmdSplitFocused{Dir: layout.Vertical})
	if s.ClosesLastWorkspace(CmdClosePane{Pane: s.Workspaces[0].Tabs[0].Layout.Focused()}) {
		t.Fatal("a pane beside another pane is not the last")
	}
}

// Every close command that would remove the final workspace is reported, so
// the screen and API open home first instead of having the close refused.
func TestClosesLastWorkspaceCoversEveryClose(t *testing.T) {
	t.Parallel()
	s := newState()
	pane := s.Workspaces[0].Tabs[0].Layout.PaneIDs()[0]
	for _, cmd := range []Command{
		CmdClosePane{Pane: pane}, CmdPaneExited{Pane: pane},
		CmdCloseTab{Workspace: 0, Tab: 0}, CmdCloseWorkspace{Index: 0},
	} {
		if !s.ClosesLastWorkspace(cmd) {
			t.Fatalf("%T on the final workspace not reported", cmd)
		}
	}
	s.Apply(CmdNewTab{Workspace: 0})
	if s.ClosesLastWorkspace(CmdCloseTab{Workspace: 0, Tab: 0}) {
		t.Fatal("a tab beside another tab is not the last")
	}
}
