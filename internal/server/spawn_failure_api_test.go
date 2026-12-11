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

	resp := apiReq(t, dir, api.MethodPaneSplit, api.PaneSplitParams{Direction: "right", Cwd: &missing})
	if resp.Err == nil || resp.Err.Code != "spawn_failed" {
		t.Fatalf("pane.split: %+v", resp.Err)
	}
	resp = apiReq(t, dir, api.MethodWorkspaceCreate, api.WorkspaceCreateParams{Cwd: &missing})
	if resp.Err == nil || resp.Err.Code != "spawn_failed" {
		t.Fatalf("workspace.create: %+v", resp.Err)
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
