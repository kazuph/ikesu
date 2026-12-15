package model

import (
	"testing"

	"github.com/kazuph/ikesu/internal/layout"
)

func twoLeafSpec() *ApplyNode {
	return &ApplyNode{Dir: layout.Vertical, Ratio: 0.5,
		First: &ApplyNode{Leaf: &ApplyLeaf{}}, Second: &ApplyNode{Leaf: &ApplyLeaf{}}}
}

// BUG-3: replacing the only tab of the only workspace keeps that workspace
// (same id, name, selection in range) and never quits; the old pane is
// killed and the new panes are spawned.
func TestApplyLayoutReplacingTheOnlyTabKeepsItsWorkspace(t *testing.T) {
	t.Parallel()
	s := newState()
	ws := s.Workspaces[0]
	ws.Name, ws.CustomName = "kept", true
	old := ws.Tabs[0].Layout.PaneIDs()[0]
	out := &ApplyOutcome{}
	effs := s.Apply(CmdApplyLayout{Workspace: 0, Tab: 0, Root: twoLeafSpec(), Out: out})
	if _, ok := findEffect[EffQuit](effs); ok {
		t.Fatalf("effects = %v, must not quit", effs)
	}
	if len(s.Workspaces) != 1 || s.Workspaces[0] != ws || ws.Name != "kept" || len(ws.Tabs) != 1 {
		t.Fatalf("workspace not kept: %d workspaces, name %q, %d tabs", len(s.Workspaces), s.Workspaces[0].Name, len(s.Workspaces[0].Tabs))
	}
	if s.Active != 0 || ws.ActiveTab != 0 || out.WsIdx != 0 || out.TabIdx != 0 {
		t.Fatalf("selection out of range: active=%d tab=%d out=%+v", s.Active, ws.ActiveTab, out)
	}
	kill, ok := findEffect[EffKillPane](effs)
	if !ok || kill.Pane != old || len(out.PaneIDs) != 2 || ws.Tabs[0].Layout.HasPane(old) {
		t.Fatalf("effects = %v, out = %+v", effs, out)
	}
	if err := ws.Tabs[0].Layout.Validate(); err != nil {
		t.Fatal(err)
	}
}

// A spec that cannot be built changes nothing: the tab it would replace
// keeps its panes, and no kill effect is lost.
func TestApplyLayoutWithUnbuildableSpecKeepsTheTab(t *testing.T) {
	t.Parallel()
	s := newState()
	s.Apply(CmdNewTab{Workspace: 0})
	before := s.Workspaces[0].Tabs[0].Layout.PaneIDs()
	broken := &ApplyNode{Dir: layout.Vertical, Ratio: 0.5, First: &ApplyNode{Leaf: &ApplyLeaf{}}}
	if effs := s.Apply(CmdApplyLayout{Workspace: 0, Tab: 0, Root: broken}); len(effs) != 0 {
		t.Fatalf("effects = %v, want none", effs)
	}
	if len(s.Workspaces[0].Tabs) != 2 || !s.Workspaces[0].Tabs[0].Layout.HasPane(before[0]) {
		t.Fatalf("replaced tab lost: %d tabs", len(s.Workspaces[0].Tabs))
	}
}
