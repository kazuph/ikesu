package server

import (
	"path/filepath"
	"testing"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/teststate"
)

// An API call whose pane cannot start reports the failure and leaves no
// pane behind, instead of answering with an id that disappears later.
func TestAPIReportsPaneThatDidNotStart(t *testing.T) {
	teststate.Lock(t)
	dir, done := startTestServer(t)
	dialClient(t, dir)
	defer stopServer(t, dir, done)

	var before api.PaneListResult
	apiOK(t, dir, api.MethodPaneList, api.PaneListParams{}, &before)
	var spaces api.WorkspaceListResult
	apiOK(t, dir, api.MethodWorkspaceList, api.EmptyParams{}, &spaces)
	missing := filepath.Join(t.TempDir(), "missing")

	ws1 := "s1"
	resp := apiReq(t, dir, api.MethodPaneSplit, api.PaneSplitParams{WorkspaceID: &ws1, Direction: "right", Cwd: &missing})
	if resp.Err == nil || resp.Err.Code != "spawn_failed" {
		t.Fatalf("pane.split: %+v", resp.Err)
	}
	resp = apiReq(t, dir, api.MethodWorkspaceCreate, api.WorkspaceCreateParams{Cwd: &missing})
	if resp.Err == nil || resp.Err.Code != "spawn_failed" {
		t.Fatalf("workspace.create: %+v", resp.Err)
	}
	// BUG-4: tab.create used to answer tab_created with the id of a pane
	// that disappeared on the next tick.
	resp = apiReq(t, dir, api.MethodTabCreate, api.TabCreateParams{WorkspaceID: &ws1, Cwd: &missing})
	if resp.Err == nil || resp.Err.Code != "spawn_failed" {
		t.Fatalf("tab.create: %+v %s", resp.Err, resp.Result)
	}
	var tabs api.TabListResult
	apiOK(t, dir, api.MethodTabList, api.TabListParams{WorkspaceID: &ws1}, &tabs)
	if len(tabs.Tabs) != 1 {
		t.Fatalf("tabs after failed tab.create = %d, want 1", len(tabs.Tabs))
	}

	// A missing cwd is rejected before the layout replaces anything, and a
	// layout with one leaf that starts and one that cannot keeps none of it.
	good := t.TempDir()
	for _, second := range []*api.LayoutNode{
		{Type: "pane", Cwd: &missing},
		{Type: "pane", Cwd: &good, Command: []string{filepath.Join(good, "missing-command")}},
	} {
		ws1 := "s1"
		resp = apiReq(t, dir, api.MethodLayoutApply, api.LayoutApplyParams{
			WorkspaceID: &ws1,
			Root: &api.LayoutNode{Type: "split", Direction: "right", Ratio: 0.5,
				First:  &api.LayoutNode{Type: "pane", Cwd: &good},
				Second: second,
			},
		})
		if resp.Err == nil || resp.Err.Code != "spawn_failed" {
			t.Fatalf("layout.apply: %+v", resp.Err)
		}
	}

	var after api.PaneListResult
	apiOK(t, dir, api.MethodPaneList, api.PaneListParams{}, &after)
	if len(after.Panes) != len(before.Panes) {
		t.Fatalf("panes = %d, want %d", len(after.Panes), len(before.Panes))
	}
	var spacesAfter api.WorkspaceListResult
	apiOK(t, dir, api.MethodWorkspaceList, api.EmptyParams{}, &spacesAfter)
	if len(spacesAfter.Workspaces) != len(spaces.Workspaces) {
		t.Fatalf("spaces = %d, want %d", len(spacesAfter.Workspaces), len(spaces.Workspaces))
	}
}

// A failed workspace.create with focus leaves the previously selected space
// selected.
func TestFailedWorkspaceCreateKeepsSelection(t *testing.T) {
	teststate.Lock(t)
	dir, done := startTestServer(t)
	dialClient(t, dir)
	defer stopServer(t, dir, done)

	other := t.TempDir()
	apiOK(t, dir, api.MethodWorkspaceCreate, api.WorkspaceCreateParams{Cwd: &other}, nil)
	var list api.WorkspaceListResult
	apiOK(t, dir, api.MethodWorkspaceList, api.EmptyParams{}, &list)
	first := list.Workspaces[0].WorkspaceID
	apiOK(t, dir, api.MethodWorkspaceFocus, api.WorkspaceTarget{WorkspaceID: first}, nil)

	missing := filepath.Join(t.TempDir(), "missing")
	resp := apiReq(t, dir, api.MethodWorkspaceCreate, api.WorkspaceCreateParams{Cwd: &missing, Focus: true})
	if resp.Err == nil || resp.Err.Code != "spawn_failed" {
		t.Fatalf("workspace.create: %+v", resp.Err)
	}
	apiOK(t, dir, api.MethodWorkspaceList, api.EmptyParams{}, &list)
	for _, ws := range list.Workspaces {
		if ws.Focused != (ws.WorkspaceID == first) {
			t.Fatalf("selection moved: %+v", list.Workspaces)
		}
	}
}
