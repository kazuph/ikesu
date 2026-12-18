package tui

import (
	uv "github.com/charmbracelet/ultraviolet"

	"github.com/kazuph/ikesu/internal/model"
)

// focusModeSaved is how the sidebars looked before the focus mode hid them.
type focusModeSaved struct {
	sidebarVisible, sidebarHidden bool
	rightMode                     string
	rightBrowserShown             uint64
}

// zoomedHere reports whether the focused pane is zoomed in the active tab.
func (a *App) zoomedHere() bool {
	ws := a.st.ActiveWorkspace()
	if ws == nil {
		return false
	}
	tab := ws.TabRef()
	return tab != nil && tab.Zoomed != 0 && tab.Zoomed == model.PaneID(a.focusedPane())
}

// zoomFocusCycle steps zoom → focus → back: an unzoomed pane is zoomed; a
// zoomed one also hides both sidebars (the focus mode); in the focus mode
// the sidebars come back as they were and the zoom ends. The step follows
// what the screen shows now, so a zoom or sidebar the user changed by hand
// in between is taken as it is.
func (a *App) zoomFocusCycle() {
	pane := a.focusedPane()
	if !a.zoomedHere() {
		// A zoom ended by hand during the focus mode brings the sidebars
		// back with the new zoom, so they are never left hidden for good.
		if saved := a.focusMode; saved != nil {
			a.focusMode = nil
			_ = a.exec(model.CmdSetSidebars{SidebarVisible: saved.sidebarVisible, SidebarHidden: saved.sidebarHidden, RightSidebarMode: saved.rightMode, RightSidebarBrowserShown: saved.rightBrowserShown})
		}
		_ = a.exec(model.CmdZoomPane{Pane: pane, Mode: "on"})
		return
	}
	if a.focusMode == nil {
		saved := &focusModeSaved{a.st.SidebarVisible, a.st.SidebarHidden, a.st.RightSidebarMode, a.st.RightSidebarBrowserShown}
		_ = a.exec(model.CmdSetSidebars{SidebarVisible: false, SidebarHidden: true, RightSidebarMode: "hidden", RightSidebarBrowserShown: a.st.RightSidebarBrowserShown})
		a.focusMode = saved
		return
	}
	saved := *a.focusMode
	a.focusMode = nil
	_ = a.exec(model.CmdSetSidebars{SidebarVisible: saved.sidebarVisible, SidebarHidden: saved.sidebarHidden, RightSidebarMode: saved.rightMode, RightSidebarBrowserShown: saved.rightBrowserShown})
	_ = a.exec(model.CmdZoomPane{Pane: pane, Mode: "off"})
}

// toggleRightSidebarVisible opens or closes the right sidebar; it opens in
// the mode it had when it was closed.
func (a *App) toggleRightSidebarVisible() {
	if a.st.RightSidebarShown() && a.st.RightSidebarMode != "hidden" {
		a.rightOpenMode = a.st.RightSidebarMode
	}
	_ = a.exec(model.CmdToggleRightSidebarVisible{OpenMode: a.rightOpenMode})
}

// viewActions are the actions a display client may run on this screen by
// name (endpoint.ViewActionMessage): the keys it resolved with its own
// config, so they work on whichever machine the client shows.
var viewActions = map[string]bool{
	"switch_workspace": true, "next_workspace": true, "previous_workspace": true,
	"focus_history_back": true, "focus_history_forward": true,
	"zoom_focus_cycle": true, "toggle_sidebar": true, "toggle_right_sidebar": true, "toggle_right_sidebar_visible": true,
}

// ViewActionAllowed reports whether RunViewAction takes the action.
func ViewActionAllowed(name string, index int) bool {
	return viewActions[name] && (name != "switch_workspace" || index >= 0 && index < 9) && (name == "switch_workspace" || index == 0)
}

// RunViewAction runs a named action on this viewer's screen, as its key
// would. index is the 0-based space for switch_workspace.
func (v *Viewer) RunViewAction(a *App, name string, index int) bool {
	if !ViewActionAllowed(name, index) {
		return false
	}
	v.with(a, func(ui *App) {
		key := uv.Key{}
		if name == "switch_workspace" {
			key.Code = rune('1' + index)
		}
		ui.configAction(name, key)
		ui.dirty = true
	})
	return true
}
