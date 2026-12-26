package tui

import "github.com/kazuph/ikesu/internal/endpoint"

// InputTarget returns where plain text typed now would go, nil if it would
// not simply reach a pane. Keys held for the next focus frame are delivered
// first: they come before it.
func (v *Viewer) InputTarget(a *App) *endpoint.InputTarget {
	var target *endpoint.InputTarget
	v.with(a, func(ui *App) {
		if len(v.heldKeys) != 0 {
			v.releaseKeys(ui)
		}
		target = ui.inputTarget()
	})
	return target
}

// inputTarget must know every state in which handleKey or a paste does
// anything else than reach the focused pane.
func (a *App) inputTarget() *endpoint.InputTarget {
	if a.fr.Pending() || a.prefix || a.resizeMode || a.workspaceNavigate || a.sidebarHeadingFocus != "" ||
		a.st.Mobile() && a.mobileSwitcher || a.cm != nil || a.popupCopy != nil || a.menu != nil || a.settings != nil ||
		a.help != nil || a.dialog != nil || a.navigator != nil || a.prune != nil {
		return nil
	}
	ws, pane := a.st.ActiveWorkspace(), a.focusedPane()
	if ws == nil || ws.TabRef() == nil || pane < 0 {
		return nil
	}
	return &endpoint.InputTarget{Workspace: ws.ID, Tab: ws.TabRef().ID, Pane: pane}
}

// InputPending reports a key received only in part.
func (v *Viewer) InputPending() bool { return v.app.fr.Pending() }

// SnapshotInputTarget is the target of the view being drawn: its caller runs
// inside that view. Keys still held for the focus frame may change it.
func (v *Viewer) SnapshotInputTarget() *endpoint.InputTarget {
	if len(v.heldKeys) != 0 {
		return nil
	}
	return v.app.inputTarget()
}
