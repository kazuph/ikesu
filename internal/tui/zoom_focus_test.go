package tui

import (
	"testing"

	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/layout"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/teststate"
)

const cmdZ = "\x1b[122;9u"

func zoomFocusApp(t *testing.T) (*App, int) {
	t.Helper()
	teststate.Lock(t)
	a := specRuntimeApp(t)
	cfg, err := config.Decode([]byte("[keys]\nprefix=\"ctrl+t\"\nzoom_focus_cycle=\"cmd+z\"\ntoggle_right_sidebar_visible=\"cmd+shift+]\"\n"))
	if err != nil || len(cfg.Warnings) != 0 {
		t.Fatal(cfg.Warnings, err)
	}
	a.SetSidebarConfig(cfg, false)
	a.SetPaneKeybinds(cfg)
	a.exec(model.CmdSplitFocused{Dir: layout.Vertical})
	return a, a.focusedPane()
}

func zoomedPane(a *App) model.PaneID {
	return a.st.ActiveWorkspace().TabRef().Zoomed
}

// ⌘Z goes round zoom → focus (both sidebars hidden) → back as it was.
func TestZoomFocusCycleGoesRound(t *testing.T) {
	a, pane := zoomFocusApp(t)
	a.st.RightSidebarMode = "compact"
	specFeed(a, cmdZ)
	if zoomedPane(a) != model.PaneID(pane) || !a.st.SidebarVisible || a.st.RightSidebarMode != "compact" {
		t.Fatalf("first press: zoomed %d visible %v right %q", zoomedPane(a), a.st.SidebarVisible, a.st.RightSidebarMode)
	}
	specFeed(a, cmdZ)
	if zoomedPane(a) != model.PaneID(pane) || a.st.SidebarVisible || !a.st.SidebarHidden || a.st.RightSidebarMode != "hidden" {
		t.Fatalf("second press: zoomed %d visible %v hidden %v right %q", zoomedPane(a), a.st.SidebarVisible, a.st.SidebarHidden, a.st.RightSidebarMode)
	}
	if area := a.st.SidebarArea(); area.W != 0 {
		t.Fatalf("focus mode still gives the left sidebar %d columns", area.W)
	}
	if area := a.st.RightSidebarArea(); area.W > 0 {
		t.Fatalf("focus mode still gives the right sidebar %d columns", area.W)
	}
	specFeed(a, cmdZ)
	if zoomedPane(a) != 0 || !a.st.SidebarVisible || a.st.SidebarHidden || a.st.RightSidebarMode != "compact" {
		t.Fatalf("third press: zoomed %d visible %v hidden %v right %q", zoomedPane(a), a.st.SidebarVisible, a.st.SidebarHidden, a.st.RightSidebarMode)
	}
}

// A zoom ended by hand in the focus mode does not leave the sidebars
// hidden: the next ⌘Z zooms again with them back.
func TestZoomFocusCycleAfterManualUnzoom(t *testing.T) {
	a, pane := zoomFocusApp(t)
	specFeed(a, cmdZ)
	specFeed(a, cmdZ)
	a.exec(model.CmdZoomPane{Pane: pane, Mode: "off"})
	specFeed(a, cmdZ)
	if zoomedPane(a) != model.PaneID(pane) || !a.st.SidebarVisible || a.st.RightSidebarMode == "hidden" {
		t.Fatalf("after manual unzoom: zoomed %d visible %v right %q", zoomedPane(a), a.st.SidebarVisible, a.st.RightSidebarMode)
	}
	// A pane zoomed by hand goes on to the focus mode.
	a.exec(model.CmdZoomPane{Pane: pane, Mode: "off"})
	a.exec(model.CmdZoomPane{Pane: pane, Mode: "on"})
	specFeed(a, cmdZ)
	if a.st.SidebarVisible || a.st.RightSidebarMode != "hidden" {
		t.Fatal("a hand zoom did not go on to the focus mode")
	}
}

// ⌘⇧] opens and closes the right sidebar, opening in the mode it had.
func TestRightSidebarOpensAndCloses(t *testing.T) {
	a, _ := zoomFocusApp(t)
	const cmdShiftBracket = "\x1b[93;10u"
	a.st.RightSidebarMode = "compact"
	specFeed(a, cmdShiftBracket)
	if a.st.RightSidebarMode != "hidden" {
		t.Fatalf("close: %q", a.st.RightSidebarMode)
	}
	specFeed(a, cmdShiftBracket)
	if a.st.RightSidebarMode != "compact" {
		t.Fatalf("open: %q, want the compact it had", a.st.RightSidebarMode)
	}
	a.st.RightSidebarMode = ""
	specFeed(a, cmdShiftBracket)
	specFeed(a, cmdShiftBracket)
	if a.st.RightSidebarMode != "" {
		t.Fatalf("open after full: %q", a.st.RightSidebarMode)
	}
}

// A display client runs the same actions by name on its viewer.
func TestViewActionsRunByName(t *testing.T) {
	for _, tc := range []struct {
		name  string
		index int
		ok    bool
	}{
		{"zoom_focus_cycle", 0, true}, {"switch_workspace", 8, true}, {"switch_workspace", 9, false},
		{"switch_workspace", -1, false}, {"zoom_focus_cycle", 1, false}, {"detach", 0, false}, {"close_pane", 0, false},
	} {
		if got := ViewActionAllowed(tc.name, tc.index); got != tc.ok {
			t.Errorf("%s %d = %v, want %v", tc.name, tc.index, got, tc.ok)
		}
	}
}
