package tui

import (
	"time"

	uv "github.com/charmbracelet/ultraviolet"

	"github.com/kazuph/ikesu/internal/input"
	"github.com/kazuph/ikesu/internal/model"
)

// focusModeSaved is the focus mode zoom_focus_cycle entered: where, and how
// the sidebars looked before it hid them.
type focusModeSaved struct {
	workspace, tab int
	pane           model.PaneID
	// zoomed is false for a one-pane tab, which is shown whole without zoom.
	zoomed                        bool
	sidebarVisible, sidebarHidden bool
	rightMode                     string
	rightBrowserShown             uint64
	// leftTouched and rightTouched mark a side the user opened or closed by
	// hand since: it stays as they left it.
	leftTouched, rightTouched bool
}

// maximizedHere reports whether the focused pane fills the pane area: it is
// zoomed, or it is the tab's only pane.
func (a *App) maximizedHere() (tab *model.Tab, zoomed, ok bool) {
	ws := a.st.ActiveWorkspace()
	if ws == nil {
		return nil, false, false
	}
	tab = ws.TabRef()
	if tab == nil || tab.Layout == nil {
		return nil, false, false
	}
	pane := model.PaneID(a.focusedPane())
	if tab.Zoomed != 0 {
		return tab, true, tab.Zoomed == pane
	}
	return tab, false, tab.Layout.PaneCount() == 1 && tab.Layout.HasPane(pane)
}

// zoomFocusCycle steps zoom → focus → back: an unzoomed pane is zoomed; a
// zoomed one (or a tab's only pane) also hides both sidebars (the focus
// mode); in the focus mode the sidebars come back as they were and the zoom
// ends. The step follows what the screen shows now: the focus mode ends by
// itself when its zoom does or the screen moves elsewhere (settleFocusMode).
func (a *App) zoomFocusCycle() {
	a.settleFocusMode()
	pane := a.focusedPane()
	tab, zoomed, maximized := a.maximizedHere()
	if tab == nil {
		return
	}
	if !maximized {
		_ = a.exec(model.CmdZoomPane{Pane: pane, Mode: "on"})
		return
	}
	if a.focusMode == nil {
		saved := &focusModeSaved{workspace: a.st.ActiveWorkspace().ID, tab: tab.ID, pane: model.PaneID(pane), zoomed: zoomed,
			sidebarVisible: a.st.SidebarVisible, sidebarHidden: a.st.SidebarHidden, rightMode: a.st.RightSidebarMode, rightBrowserShown: a.st.RightSidebarBrowserShown}
		_ = a.exec(model.CmdSetSidebars{SidebarVisible: false, SidebarHidden: true, RightSidebarMode: "hidden", RightSidebarBrowserShown: a.st.RightSidebarBrowserShown})
		a.focusMode = saved
		return
	}
	a.endFocusMode()
	if zoomed {
		_ = a.exec(model.CmdZoomPane{Pane: pane, Mode: "off"})
	}
}

// endFocusMode brings back the sides the user did not touch.
func (a *App) endFocusMode() {
	saved := a.focusMode
	if saved == nil {
		return
	}
	a.focusMode = nil
	cmd := model.CmdSetSidebars{SidebarVisible: saved.sidebarVisible, SidebarHidden: saved.sidebarHidden, RightSidebarMode: saved.rightMode, RightSidebarBrowserShown: saved.rightBrowserShown}
	if saved.leftTouched {
		cmd.SidebarVisible, cmd.SidebarHidden = a.st.SidebarVisible, a.st.SidebarHidden
	}
	if saved.rightTouched {
		cmd.RightSidebarMode, cmd.RightSidebarBrowserShown = a.st.RightSidebarMode, a.st.RightSidebarBrowserShown
	}
	_ = a.exec(cmd)
}

// settleFocusMode ends the focus mode once the screen no longer shows it:
// another space or tab, its zoom ended (by hand, a split, a closed pane),
// or a one-pane tab that got a second pane.
func (a *App) settleFocusMode() {
	saved := a.focusMode
	if saved == nil {
		return
	}
	ws := a.st.ActiveWorkspace()
	var tab *model.Tab
	if ws != nil {
		tab = ws.TabRef()
	}
	still := ws != nil && ws.ID == saved.workspace && tab != nil && tab.ID == saved.tab && tab.Layout != nil && tab.Layout.HasPane(saved.pane)
	if still && saved.zoomed {
		still = tab.Zoomed == saved.pane
	} else if still {
		still = tab.Zoomed == 0 && tab.Layout.PaneCount() == 1
	}
	if !still {
		a.endFocusMode()
	}
}

// toggleSidebarVisible opens or closes the left sidebar; it opens at the
// width it had when it was closed.
func (a *App) toggleSidebarVisible() {
	if a.st.SidebarArea().W > 0 {
		a.leftOpenCollapsed = !a.st.SidebarVisible
	}
	if f := a.focusMode; f != nil {
		if !f.leftTouched && !f.sidebarHidden {
			// Hidden by the focus mode: open as it was before.
			a.leftOpenCollapsed = !f.sidebarVisible
		}
		f.leftTouched = true
	}
	_ = a.exec(model.CmdToggleSidebarVisible{OpenCollapsed: a.leftOpenCollapsed})
}

// toggleRightSidebarVisible opens or closes the right sidebar; it opens in
// the mode it had when it was closed.
func (a *App) toggleRightSidebarVisible() {
	if a.st.RightSidebarShown() && a.st.RightSidebarMode != "hidden" {
		a.rightOpenMode = a.st.RightSidebarMode
	}
	if f := a.focusMode; f != nil && !a.st.Portrait {
		if !f.rightTouched && f.rightMode != "hidden" {
			// Hidden by the focus mode: open as it was before.
			a.rightOpenMode = f.rightMode
		}
		f.rightTouched = true
	}
	_ = a.exec(model.CmdToggleRightSidebarVisible{OpenMode: a.rightOpenMode})
}

// viewActions are the actions a display client may name for a key it
// resolved with its own config (endpoint.ViewActionMessage), so they work on
// whichever machine the client shows.
var viewActions = map[string]bool{
	"switch_workspace": true, "next_workspace": true, "previous_workspace": true,
	"focus_history_back": true, "focus_history_forward": true,
	"zoom_focus_cycle": true, "toggle_sidebar_visible": true, "toggle_right_sidebar_visible": true,
}

// ViewActionAllowed reports whether a key may carry the named action.
func ViewActionAllowed(name string, index int) bool {
	return viewActions[name] && (name != "switch_workspace" || index >= 0 && index < 9) && (name == "switch_workspace" || index == 0)
}

// viewKeyAction is the action a display client named for a key.
type viewKeyAction struct {
	name  string
	index int
}

// InputAction is Input for a key the display client named an action for.
// The key goes the way of every key (held on a focus return, in order); at
// the point the screen would look up its own binding, it runs the named
// action instead. A prefix, dialog or other mode before it keeps the key.
func (v *Viewer) InputAction(a *App, bytes []byte, jobs *bool, name string, index int) {
	if !ViewActionAllowed(name, index) {
		v.InputWithSidebarPanel(a, bytes, jobs)
		return
	}
	action := &viewKeyAction{name, index}
	v.with(a, func(ui *App) {
		if jobs != nil && ui.jobsPanel != *jobs {
			ui.jobsPanel = *jobs
			ui.agentScroll = 0
		}
		ui.dispatchInputEvents(ui.fr.Push(bytes), func(event input.Event) {
			if event.Kind == input.KindKey && action != nil {
				named := action
				action = nil
				ui.resizeInput(event, func() { v.applyInputAction(ui, event, named) })
				return
			}
			v.onInput(ui, event)
		})
		v.pendingAt = time.Now()
	})
}

// runViewKeyAction runs a named action for the key, as the screen's own
// binding would.
func (a *App) runViewKeyAction(action *viewKeyAction, k uv.Key) bool {
	if action.name == "switch_workspace" {
		k.Code = rune('1' + action.index)
	}
	return a.configAction(action.name, k)
}
