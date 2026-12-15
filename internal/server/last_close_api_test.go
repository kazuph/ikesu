package server

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/session"
	"github.com/kazuph/ikesu/internal/teststate"
)

// waitHomeReplacedFinalSpace waits until the only space s1 was replaced by a
// fresh home space, checks the server is still serving, and that the saved
// session reflects the close (SPEC「ペインの終了とホームの再作成」).
func waitHomeReplacedFinalSpace(t *testing.T, dir string, done chan int) {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case <-done:
			t.Fatal("server exited after closing the final space")
		default:
		}
		var list api.WorkspaceListResult
		apiOK(t, dir, api.MethodWorkspaceList, api.EmptyParams{}, &list)
		f, err := session.Load(session.Path(dir))
		if err != nil {
			t.Fatal(err)
		}
		if len(list.Workspaces) == 1 && list.Workspaces[0].WorkspaceID != "s1" &&
			f != nil && len(f.Workspaces) == 1 && f.Workspaces[0].ID != 1 && f.Workspaces[0].Cwd == home {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("final space not replaced by home: list=%+v saved=%+v", list.Workspaces, f)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// BUG-1: pane.close on the only pane behaves like the screen's close: the
// server keeps running with a home space, instead of exiting and leaving
// the closed pane in session.json.
func TestPaneCloseOfOnlyPaneReplacesWithHome(t *testing.T) {
	teststate.Lock(t)
	dir, done := startTestServer(t)
	dialClient(t, dir)
	defer stopServer(t, dir, done)

	apiOK(t, dir, api.MethodPaneClose, api.PaneTarget{PaneID: firstPaneID(t, dir)}, nil)
	waitHomeReplacedFinalSpace(t, dir, done)
}

// BUG-2: tab.close on the only tab replaces the space with home instead of
// stopping the server.
func TestTabCloseOfOnlyTabReplacesWithHome(t *testing.T) {
	teststate.Lock(t)
	dir, done := startTestServer(t)
	dialClient(t, dir)
	defer stopServer(t, dir, done)

	apiOK(t, dir, api.MethodTabClose, api.TabTarget{TabID: "s1:t1"}, nil)
	waitHomeReplacedFinalSpace(t, dir, done)
}

// BUG-3: layout.apply replacing the only tab is transactional. A leaf that
// cannot start leaves the original tab and its shell untouched and the
// server running; a layout that starts replaces the tab inside the same
// space.
func TestLayoutApplyReplacingOnlyTabIsTransactional(t *testing.T) {
	teststate.Lock(t)
	dir, done := startTestServer(t)
	dialClient(t, dir)
	defer stopServer(t, dir, done)

	original := firstPaneID(t, dir)
	good := t.TempDir()
	tab := "s1:t1"
	resp := apiReq(t, dir, api.MethodLayoutApply, api.LayoutApplyParams{TabID: &tab,
		Root: &api.LayoutNode{Type: "split", Direction: "right", Ratio: 0.5,
			First:  &api.LayoutNode{Type: "pane", Cwd: &good},
			Second: &api.LayoutNode{Type: "pane", Cwd: &good, Command: []string{filepath.Join(good, "missing-command")}},
		}})
	if resp.Err == nil || resp.Err.Code != "spawn_failed" {
		t.Fatalf("layout.apply: %+v", resp.Err)
	}
	var panes api.PaneListResult
	apiOK(t, dir, api.MethodPaneList, api.PaneListParams{}, &panes)
	if len(panes.Panes) != 1 || panes.Panes[0].PaneID != original {
		t.Fatalf("original tab not kept: %+v", panes.Panes)
	}
	if s := apiReq(t, dir, api.MethodPaneGet, api.PaneTarget{PaneID: original}); s.Err != nil {
		t.Fatalf("original pane gone: %+v", s.Err)
	}

	var applied api.LayoutApplyResult
	apiOK(t, dir, api.MethodLayoutApply, api.LayoutApplyParams{TabID: &tab,
		Root: &api.LayoutNode{Type: "split", Direction: "right", Ratio: 0.5,
			First:  &api.LayoutNode{Type: "pane", Cwd: &good},
			Second: &api.LayoutNode{Type: "pane", Cwd: &good},
		}}, &applied)
	var list api.WorkspaceListResult
	apiOK(t, dir, api.MethodWorkspaceList, api.EmptyParams{}, &list)
	if applied.Layout.WorkspaceID != "s1" || len(list.Workspaces) != 1 || list.Workspaces[0].WorkspaceID != "s1" ||
		list.Workspaces[0].TabCount != 1 || list.Workspaces[0].PaneCount != 2 {
		t.Fatalf("replace: applied=%+v spaces=%+v", applied.Layout, list.Workspaces)
	}
	select {
	case <-done:
		t.Fatal("server exited")
	default:
	}
}
