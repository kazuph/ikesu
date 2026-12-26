package tui

import "github.com/kazuph/ikesu/internal/endpoint"

// InputResume tells where a display client's next key would have gone, so
// that a later viewer of the same client can take over in the middle of its
// typing. It crosses the private live-handoff stream.
type InputResume struct {
	Selection *endpoint.ViewSelection
	// KeyPane is the pane that receives keys, a popup's included.
	KeyPane int
	// Plain is false while the next key would not simply reach KeyPane: after
	// the prefix, in a menu or dialog, or inside a split escape sequence. A
	// new viewer has none of that state.
	Plain bool
}

// CaptureInputResume first delivers the keys held for the next focus frame,
// so that every key received so far has been handled.
func (v *Viewer) CaptureInputResume(a *App) InputResume {
	var resume InputResume
	v.with(a, func(ui *App) {
		v.releaseKeys(ui)
		resume = InputResume{
			Selection: endpoint.CaptureSelection(ui.st),
			KeyPane:   ui.focusedPane(),
			Plain: !ui.fr.Pending() && !ui.prefix && !ui.resizeMode && !ui.workspaceNavigate &&
				ui.sidebarHeadingFocus == "" && ui.cm == nil && ui.popupCopy == nil && ui.menu == nil &&
				ui.settings == nil && ui.help == nil && ui.dialog == nil && ui.navigator == nil && ui.prune == nil,
		}
	})
	return resume
}

// Continues reports whether a key typed in the next view reaches the pane it
// would have reached in r.
func (r InputResume) Continues(next InputResume) bool {
	if !r.Plain || !next.Plain || r.Selection == nil || next.Selection == nil {
		return false
	}
	workspace := r.Selection.Workspace
	return r.KeyPane >= 0 && r.KeyPane == next.KeyPane && workspace == next.Selection.Workspace &&
		r.Selection.Tabs[workspace] == next.Selection.Tabs[workspace]
}
