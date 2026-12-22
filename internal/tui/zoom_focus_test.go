package tui

import (
	"fmt"
	"testing"

	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/layout"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/teststate"
)

const cmdZ = "\x1b[122;9u"

func zoomFocusApp(t *testing.T) (*App, int) {
	t.Helper()
	teststate.Lock(t)
	a := specRuntimeApp(t)
	cfg, err := config.Decode([]byte("[keys]\nprefix=\"ctrl+t\"\nzoom_focus_cycle=\"cmd+z\"\ntoggle_right_sidebar_visible=\"cmd+shift+]\"\ntoggle_sidebar_visible=\"cmd+shift+[\"\n"))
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

// A display client names the action its own config gives a key; only
// these actions are taken by name.
func TestViewActionsAllowedByName(t *testing.T) {
	for _, tc := range []struct {
		name  string
		index int
		ok    bool
	}{
		{"zoom_focus_cycle", 0, true}, {"switch_workspace", 8, true}, {"switch_workspace", 9, false},
		{"switch_workspace", -1, false}, {"zoom_focus_cycle", 1, false}, {"detach", 0, false}, {"close_pane", 0, false},
		{"toggle_sidebar_visible", 0, true},
	} {
		if got := ViewActionAllowed(tc.name, tc.index); got != tc.ok {
			t.Errorf("%s %d = %v, want %v", tc.name, tc.index, got, tc.ok)
		}
	}
}

const cmdShiftLeftBracket = "\x1b[91;10u"

func sidebarsShown(a *App) bool {
	return a.st.SidebarVisible && !a.st.SidebarHidden && a.st.RightSidebarMode != "hidden"
}

// Splitting in the focus mode shows the new pane, so the focus mode ends
// there and then: the sidebars come back without another ⌘Z.
func TestZoomFocusEndsWhenASplitTakesFocus(t *testing.T) {
	for _, stage := range []int{1, 2} {
		t.Run(fmt.Sprint("stage", stage), func(t *testing.T) { zoomFocusSplitAt(t, stage) })
	}
}

func zoomFocusSplitAt(t *testing.T, stage int) {
	{
		a, _ := zoomFocusApp(t)
		a.st.RightSidebarMode = "compact"
		for range stage {
			specFeed(a, cmdZ)
		}
		a.exec(model.CmdSplitFocused{Dir: layout.Horizontal})
		tab := a.st.ActiveWorkspace().TabRef()
		if tab.Zoomed != 0 && tab.Zoomed != model.PaneID(a.focusedPane()) {
			t.Fatalf("stage %d: shows %d, keys go to %d", stage, tab.Zoomed, a.focusedPane())
		}
		if !sidebarsShown(a) || a.st.RightSidebarMode != "compact" || a.focusMode != nil {
			t.Fatalf("stage %d: sidebars not back after the split: visible %v hidden %v right %q", stage, a.st.SidebarVisible, a.st.SidebarHidden, a.st.RightSidebarMode)
		}
	}
}

// Leaving the space, or closing the zoomed pane, ends the focus mode; a
// pane zoomed in the other space goes on from its own state.
func TestZoomFocusEndsWhenLeavingIt(t *testing.T) {
	a, pane := zoomFocusApp(t)
	a.exec(model.CmdNewWorkspace{Name: "other", Cwd: a.cwd})
	a.exec(model.CmdSplitFocused{Dir: layout.Vertical})
	other := a.focusedPane()
	a.exec(model.CmdZoomPane{Pane: other, Mode: "on"})
	a.exec(model.CmdSelectWorkspace{Index: 0})
	a.exec(model.CmdFocusPane{Pane: pane})
	specFeed(a, cmdZ)
	specFeed(a, cmdZ)
	if sidebarsShown(a) {
		t.Fatal("precondition: not in the focus mode")
	}
	a.exec(model.CmdSelectWorkspace{Index: 1})
	if !sidebarsShown(a) || a.focusMode != nil {
		t.Fatal("the focus mode followed into another space")
	}
	specFeed(a, cmdZ)
	if zoomedPane(a) != model.PaneID(other) || sidebarsShown(a) {
		t.Fatalf("the other space's zoom did not go on to its focus mode: zoomed %d", zoomedPane(a))
	}
	specFeed(a, cmdZ)
	a.exec(model.CmdSelectWorkspace{Index: 0})
	a.exec(model.CmdFocusPane{Pane: pane})
	specFeed(a, cmdZ)
	specFeed(a, cmdZ)
	a.exec(model.CmdClosePane{Pane: pane})
	if !sidebarsShown(a) || a.focusMode != nil {
		t.Fatal("closing the zoomed pane left the sidebars hidden")
	}
}

// One pane is already as large as it gets: ⌘Z goes straight to the focus
// mode and back.
func TestZoomFocusWithOnePane(t *testing.T) {
	teststate.Lock(t)
	a := specRuntimeApp(t)
	cfg, err := config.Decode([]byte("[keys]\nprefix=\"ctrl+t\"\nzoom_focus_cycle=\"cmd+z\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	a.SetSidebarConfig(cfg, false)
	specFeed(a, cmdZ)
	if sidebarsShown(a) {
		t.Fatal("one pane: ⌘Z did not hide the sidebars")
	}
	specFeed(a, cmdZ)
	if !sidebarsShown(a) {
		t.Fatal("one pane: ⌘Z did not bring the sidebars back")
	}
}

// ⌘⇧[ opens and closes the left sidebar in two steps, whatever width it had.
func TestLeftSidebarOpensAndCloses(t *testing.T) {
	a, _ := zoomFocusApp(t)
	for _, collapsed := range []bool{false, true} {
		a.st.SidebarVisible, a.st.SidebarHidden = !collapsed, false
		specFeed(a, cmdShiftLeftBracket)
		if a.st.SidebarArea().W != 0 {
			t.Fatalf("collapsed=%v: not closed", collapsed)
		}
		specFeed(a, cmdShiftLeftBracket)
		if a.st.SidebarHidden || a.st.SidebarVisible == collapsed {
			t.Fatalf("collapsed=%v: opened as visible %v hidden %v", collapsed, a.st.SidebarVisible, a.st.SidebarHidden)
		}
	}
}

// What the focus mode hides is never saved: opening one side by hand saves
// the other as it was before, and the ⌘Z steps save nothing.
func TestFocusModeIsNotSaved(t *testing.T) {
	a, _ := zoomFocusApp(t)
	var saved []endpoint.ViewPreferences
	a.preferenceSave = func(p endpoint.ViewPreferences) error { saved = append(saved, p); return nil }
	a.st.RightSidebarMode = "compact"
	specFeed(a, cmdZ)
	specFeed(a, cmdZ)
	specFeed(a, cmdZ)
	if len(saved) != 0 {
		t.Fatalf("the ⌘Z steps saved %+v", saved)
	}
	specFeed(a, cmdZ)
	specFeed(a, cmdZ)
	specFeed(a, cmdShiftLeftBracket)
	if len(saved) != 1 || saved[0].SidebarHidden || saved[0].RightSidebarMode != "compact" {
		t.Fatalf("opening the left saved %+v", saved)
	}
	specFeed(a, cmdShiftLeftBracket)
	const cmdShiftRightBracket = "\x1b[93;10u"
	specFeed(a, cmdShiftRightBracket)
	last := saved[len(saved)-1]
	if len(saved) != 3 || last.RightSidebarMode != "compact" || !last.SidebarHidden {
		t.Fatalf("opening the right saved %+v", saved)
	}
	// Outside the focus mode the right toggle saves as the left one does.
	specFeed(a, cmdZ)
	saved = nil
	specFeed(a, cmdShiftRightBracket)
	if len(saved) != 1 || saved[0].RightSidebarMode != "hidden" {
		t.Fatalf("closing the right saved %+v", saved)
	}
}

func TestClosingOtherPaneEndsZoomAndTraditionalToggleMarksTouched(t *testing.T) {
	t.Parallel()
	a, _ := zoomFocusApp(t)
	var saved []endpoint.ViewPreferences
	a.preferenceSave = func(p endpoint.ViewPreferences) error { saved = append(saved, p); return nil }
	tab := a.st.ActiveWorkspace().TabRef()
	ids := tab.Layout.PaneIDs()
	paneA, paneB := ids[0], ids[1]
	tab.Layout.Focus(paneA)
	// Zoom paneA, then close paneB -> down to 1 pane, zoom must clear.
	a.exec(model.CmdZoomPane{Pane: int(paneA), Mode: "on"})
	if tab.Zoomed != paneA {
		t.Fatalf("Zoomed = %d, want %d", tab.Zoomed, paneA)
	}
	a.exec(model.CmdClosePane{Pane: int(paneB)})
	if tab.Zoomed != 0 {
		t.Fatalf("Zoomed = %d after shrinking to 1 pane, want 0", tab.Zoomed)
	}

	// In focus mode on 1 pane, traditional CmdToggleRightSidebar marks rightTouched and persists.
	a.st.RightSidebarMode = "compact"
	specFeed(a, cmdZ) // enters focus mode (hides both sidebars)
	saved = nil
	a.exec(model.CmdToggleRightSidebar{}) // traditional toggle opens right sidebar
	if len(saved) != 1 || saved[0].RightSidebarMode == "compact" {
		t.Fatalf("traditional right toggle during focus saved %+v", saved)
	}
	afterToggle := a.st.RightSidebarMode
	specFeed(a, cmdZ) // exit focus mode -> manually toggled right side stays as set
	if a.st.RightSidebarMode != afterToggle {
		t.Fatalf("RightSidebarMode = %q after leaving focus, want %q", a.st.RightSidebarMode, afterToggle)
	}
}
