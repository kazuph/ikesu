package tui

import (
	"fmt"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/render"
)

// navigateExtraKey handles the NAVIGATE keys that reach what a right click or
// a drag reaches with the mouse:
//
//	m        menu of the selected space, the active tab or the focused pane
//	Shift+↑↓ move the selected space within its section
//	+        a new space in the selected space's section (the heading's [new])
//	[ ]      the previous / next space that waits for the human ("check")
//	J        Agents ↔ Jobs on the right sidebar
//	L        the jobs, to open one's log
//
// It reports whether it took the key.
func (a *App) navigateExtraKey(k uv.Key) bool {
	code := k.Code
	if r := []rune(k.Text); len(r) == 1 {
		// Shifted keys (+, J, L) arrive as their base key with Shift.
		code = r[0]
	}
	shift := k.Mod == uv.ModShift
	switch {
	case shift && (code == uv.KeyUp || code == uv.KeyDown):
		dir := 1
		if code == uv.KeyUp {
			dir = -1
		}
		a.moveNavigatedSpace(dir)
	case k.Mod&^uv.ModShift != 0:
		return false
	case code == 'm':
		a.openNavigateMenu()
	case code == '+':
		if a.navigateSelected >= 0 && a.navigateSelected < len(a.st.Workspaces) {
			section := a.st.Workspaces[a.navigateSelected].SidebarSection()
			a.workspaceNavigate = false
			a.newWorkspaceInSection(section)
		}
	case code == '[' || code == ']':
		dir := 1
		if code == '[' {
			dir = -1
		}
		a.selectWaitingSpace(dir)
	case code == 'J':
		a.jobsPanel = !a.jobsPanel
		a.agentScroll = 0
		a.changed()
	case code == 'L':
		a.openJobsMenu()
	default:
		return false
	}
	a.dirty = true
	return true
}

// navigateCardPosition is where the selected space's card is drawn, for
// placing a menu beside it.
func (a *App) navigateCardPosition() (int, int) {
	for _, pos := range a.sidebarView().Rows {
		if !pos.Right && pos.Row.Kind == render.RowWorkspace && pos.Row.Ws == a.navigateSelected {
			return 2, pos.Y
		}
	}
	return 2, 2
}

func (a *App) openNavigateMenu() {
	ws := a.navigateSelected
	if ws < 0 || ws >= len(a.st.Workspaces) {
		return
	}
	x, y := a.navigateCardPosition()
	a.workspaceNavigate = false
	labels := []string{"このスペースのメニュー"}
	actions := []func(){func() { a.openWorkspaceMenu(x, y, ws) }}
	if w := a.st.ActiveWorkspace(); w != nil && len(w.Tabs) > 0 {
		active, tab := a.st.Active, w.ActiveTab
		labels = append(labels, "今のタブのメニュー")
		actions = append(actions, func() { a.openTabMenu(x, y, active, tab) })
	}
	if pid := a.focusedPane(); pid >= 0 {
		labels = append(labels, "今のペインのメニュー")
		actions = append(actions, func() { a.openPaneMenu(x, y, pid) })
	}
	a.openMoveMenu(x, y, "メニュー", labels, actions)
}

// moveNavigatedSpace moves the selected space one place up or down among
// the spaces of its section, as dragging it does.
func (a *App) moveNavigatedSpace(dir int) {
	from := a.navigateSelected
	if from < 0 || from >= len(a.st.Workspaces) {
		return
	}
	section := a.st.Workspaces[from].SidebarSection()
	order := a.visibleWorkspaceOrder()
	at := -1
	for i, index := range order {
		if index == from {
			at = i
			break
		}
	}
	next := at + dir
	if at < 0 || next < 0 || next >= len(order) || a.st.Workspaces[order[next]].SidebarSection() != section || a.isOyagoiWorkspace(a.st.Workspaces[order[next]]) {
		return
	}
	id := a.st.Workspaces[from].ID
	_ = a.exec(model.CmdMoveWorkspace{Index: from, InsertIndex: order[next]})
	if i := a.wsIndexByID(id); i >= 0 {
		a.navigateSelected = i
	}
}

// selectWaitingSpace selects the previous or next space, in sidebar order,
// that waits for the human (blocked, a sudo prompt, or done and unseen).
func (a *App) selectWaitingSpace(dir int) {
	order := a.visibleWorkspaceOrder()
	if len(order) == 0 {
		return
	}
	at := -1
	for i, index := range order {
		if index == a.navigateSelected {
			at = i
			break
		}
	}
	panes := a.paneSnaps()
	for step := 1; step <= len(order); step++ {
		i := ((at+dir*step)%len(order) + len(order)) % len(order)
		if render.SpaceNeedsAttention(a.st, order[i], panes) {
			a.navigateSelected = order[i]
			return
		}
	}
	a.ShowToast("判断待ちのスペースはありません", "", "", -1)
}

// openJobsMenu lists the jobs; choosing one opens its log, as clicking its
// row in the Jobs list does.
func (a *App) openJobsMenu() {
	if len(a.jobRows) == 0 {
		a.ShowToast("ジョブはありません", "", "", -1)
		return
	}
	labels := make([]string, len(a.jobRows))
	actions := make([]func(), len(a.jobRows))
	for i, job := range a.jobRows {
		labels[i] = fmt.Sprintf("%s  %s", job.Status, job.Label)
		index := i
		actions[i] = func() { a.openJobLog(index) }
	}
	a.workspaceNavigate = false
	a.openMoveMenu(2, 2, "ジョブのログ", labels, actions)
}
