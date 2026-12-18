package tui

import (
	"fmt"
	"slices"

	"github.com/kazuph/ikesu/internal/config"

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
//	< >      the previous / next space that waits for the human ("check")
//	i        Agents ↔ Jobs on the right sidebar
//	I        the jobs, to open one's log
//
// A key the user bound explicitly (keys.command or [keys]) keeps its own
// meaning. It reports whether it took the key.
func (a *App) navigateExtraKey(k uv.Key) bool {
	if a.explicitlyBound(k) {
		return false
	}
	code := typedRune(k)
	shift := k.Mod == uv.ModShift
	switch {
	case shift && (k.Code == uv.KeyUp || k.Code == uv.KeyDown):
		dir := 1
		if k.Code == uv.KeyUp {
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
	case code == '<' || code == '>':
		dir := 1
		if code == '<' {
			dir = -1
		}
		a.selectWaitingSpace(dir)
	case code == 'i':
		a.jobsPanel = !a.jobsPanel
		a.agentScroll = 0
		a.changed()
	case code == 'I':
		a.openJobsMenu()
	default:
		return false
	}
	a.dirty = true
	return true
}

// typedRune is the character a key types: shifted keys (+, I, <) arrive
// as their base key with Shift on some terminals.
func typedRune(k uv.Key) rune {
	if k.Mod.Contains(uv.ModShift) && k.ShiftedCode != 0 {
		return k.ShiftedCode
	}
	if r := []rune(k.Text); len(r) == 1 {
		return r[0]
	}
	if k.Mod.Contains(uv.ModShift) && k.Code >= 'a' && k.Code <= 'z' {
		return k.Code - 'a' + 'A'
	}
	return k.Code
}

// explicitlyBound reports a key the user bound in the config, with or
// without the prefix: their binding wins over the NAVIGATE extras.
func (a *App) explicitlyBound(k uv.Key) bool {
	match := func(spec string) bool {
		chord, err := config.ParseChord(spec)
		return err == nil && (chord.Match(k, true) || chord.Match(k, false))
	}
	for _, binding := range a.sidebarConfig.Keys.Command {
		if match(binding.Key) {
			return true
		}
	}
	for name, specs := range a.sidebarConfig.Keys.Actions {
		// Decode fills in the defaults; only a binding the user changed counts.
		if slices.Equal(specs, config.ActionDefaults[name]) {
			continue
		}
		for _, spec := range specs {
			if spec != "" && match(spec) {
				return true
			}
		}
	}
	return false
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
	// Keep ids, not positions: another viewer may reorder spaces or tabs
	// before a choice is made.
	spaceID, generation := a.st.Workspaces[ws].ID, a.st.Workspaces[ws].Generation
	labels := []string{"このスペースのメニュー"}
	actions := []func(){func() {
		for i, w := range a.st.Workspaces {
			if w.ID == spaceID && w.Generation == generation {
				a.openWorkspaceMenu(x, y, i)
				return
			}
		}
		a.ShowToast("スペースが見つかりません", "", "error", -1)
	}}
	if w := a.st.ActiveWorkspace(); w != nil && len(w.Tabs) > 0 {
		tabID := a.tabIDAt(a.st.Active, w.ActiveTab)
		labels = append(labels, "今のタブのメニュー")
		actions = append(actions, func() {
			if wi, ti := a.tabIndexByID(tabID); wi >= 0 {
				a.openTabMenu(x, y, wi, ti)
				return
			}
			a.ShowToast("タブが見つかりません", "", "error", -1)
		})
	}
	if pid := a.focusedPane(); pid >= 0 && a.paneInLayout(pid) {
		labels = append(labels, "今のペインのメニュー")
		actions = append(actions, func() {
			if a.paneInLayout(pid) {
				a.openPaneMenu(x, y, pid)
				return
			}
			a.ShowToast("ペインが見つかりません", "", "error", -1)
		})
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
	// HQ is shown first by itself; neither it nor its place moves.
	if at < 0 || next < 0 || next >= len(order) || a.isOyagoiWorkspace(a.st.Workspaces[from]) ||
		a.st.Workspaces[order[next]].SidebarSection() != section || a.isOyagoiWorkspace(a.st.Workspaces[order[next]]) {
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

// openJobsMenu lists this machine's jobs; choosing one opens its log, as
// clicking its row in the Jobs list does.
func (a *App) openJobsMenu() {
	if len(a.jobRows) == 0 {
		a.ShowToast("このマシンのジョブはありません", "", "", -1)
		return
	}
	labels := make([]string, len(a.jobRows))
	actions := make([]func(), len(a.jobRows))
	for i, job := range a.jobRows {
		labels[i] = fmt.Sprintf("%s  %s", job.Status, job.Label)
		id := job.ID
		// The list changes as jobs come and go: find the chosen one again.
		actions[i] = func() {
			for index, row := range a.jobRows {
				if row.ID == id {
					a.openJobLog(index)
					return
				}
			}
			a.ShowToast("ジョブが見つかりません", "", "error", -1)
		}
	}
	a.workspaceNavigate = false
	a.openMoveMenu(2, 2, "ジョブのログ", labels, actions)
}

// paneInLayout reports a pane of a tab's layout (not a popup), which the
// pane menu acts on.
func (a *App) paneInLayout(pid int) bool {
	wi, _ := a.st.FindPane(pid)
	return wi >= 0
}
