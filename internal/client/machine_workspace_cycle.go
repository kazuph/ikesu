package client

import (
	"slices"
	"strings"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/input"
	"github.com/kazuph/ikesu/internal/machine"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/render"
)

type workspaceCycleTarget struct {
	machine    string
	workspace  int
	generation string
}

func workspaceCycleCommand(c config.Config, key uv.Key) bool {
	for _, binding := range c.Keys.Command {
		chord, err := config.ParseChord(binding.Key)
		if err == nil && chord.Match(key, false) {
			return true
		}
	}
	return false
}

func workspaceCycleDirection(c config.Config, key uv.Key) int {
	if workspaceCycleCommand(c, key) {
		return 0
	}
	for _, action := range []struct {
		name string
		dir  int
	}{{"next_workspace", 1}, {"previous_workspace", -1}} {
		for _, binding := range c.ActionBindings(action.name) {
			chord, err := config.ParseChord(binding)
			if err == nil && chord.Match(key, false) {
				return action.dir
			}
		}
	}
	return 0
}

// sidebarStops lists where ⌘J/⌘K stop in the left sidebar, in the order
// it is drawn: headings (🎏 HQ, machines, sections) and the space cards
// they show. It needs no painted frame.
func (m *machineClient) sidebarStops() []render.SidebarStop {
	sidebar, active := m.stopSidebar()
	headings := active.State != nil && !active.State.Mobile() && active.State.SidebarVisible && active.State.SidebarArea().W >= model.SidebarMinDefault
	var stops []render.SidebarStop
	for _, stop := range sidebar.KeyboardStops(active) {
		if stop.IsHeading() && !headings {
			// A heading that is not on screen must not take Enter.
			continue
		}
		if !stop.IsHeading() {
			// A space is a stop only while its machine can switch to it.
			e := m.endpoints[stop.Machine]
			if e == nil || !e.profile.Enabled || e.connection == nil || e.snapshot == nil || e.snapshot.State == nil {
				continue
			}
		}
		stops = append(stops, stop)
	}
	// The active machine's plugin headings at the bottom (マシン, usage, ...) come last.
	for _, key := range m.panelHeadingKeys() {
		stops = append(stops, render.SidebarStop{Kind: render.StopPanel, Machine: m.active, Panel: key})
	}
	return stops
}

// panelHeadingKeys lists the plugin headings the active machine's panels
// draw on this terminal, left panel first, while that machine can fold them
// by key. The left panel needs the left sidebar's headings on screen; the
// right one is drawn whenever the right sidebar is. While a switch to
// another machine waits, the panels shown are about to be replaced, so none
// is a stop. A heading past the terminal's edge (the frame not yet resized)
// is not one either.
func (m *machineClient) panelHeadingKeys() []string {
	e := m.endpoints[m.active]
	if m.pending != nil && m.pending.id != m.active || e == nil || e.connection == nil || e.snapshot == nil || e.snapshot.State == nil || e.snapshot.State.Mobile() ||
		!endpoint.Allows(e.connection.writer.available, 1, e.connection.writer.methods, endpoint.SidebarPanelToggle) {
		return nil
	}
	in := e.snapshot
	var headings []render.SidebarPanelHeading
	if in.State.SidebarVisible && in.State.SidebarArea().W >= model.SidebarMinDefault {
		headings = render.SidebarPanelLayout(in.State, in.SidebarPanel)
	}
	if in.RightSidebarPanel != nil {
		headings = append(headings, render.SidebarPanelHeadings(in.RightSidebarPanel, render.RightSidebarPanelRect(in.State, in.RightSidebarPanel))...)
	}
	var keys []string
	for _, h := range headings {
		r := h.Rect
		if strings.TrimSpace(h.Key) == "" || r.W <= 0 || r.H <= 0 || r.X+r.W > m.size.Cols || r.Y+r.H > m.size.Rows {
			continue
		}
		keys = append(keys, h.Key)
	}
	return keys
}

// panelKeyFocus is the active machine's plugin heading ⌘J/⌘K rests on.
func (m *machineClient) panelKeyFocus() string {
	if f := m.headingFocus; f != nil && f.Kind == render.StopPanel && f.Machine == m.active {
		return f.Panel
	}
	return ""
}

// stopSidebar is the left sidebar as the next paint lays it out, without
// painting.
func (m *machineClient) stopSidebar() (render.MachineSidebar, render.Input) {
	sidebar := render.MachineSidebar{Active: m.active, Collapsed: m.sidebar.Collapsed, Scroll: m.sidebar.Scroll}
	if m.oyagoi != nil {
		sidebar.Oyagoi = m.oyagoiForSidebar()
	}
	for _, id := range m.displayMachineOrder() {
		if e := m.endpoints[id]; e != nil {
			sidebar.Groups = append(sidebar.Groups, e.machineGroup(id))
		}
	}
	var active render.Input
	if e := m.endpoints[m.active]; e != nil && e.snapshot != nil {
		active = *e.snapshot
	}
	return sidebar, active
}

func (m *machineClient) workspaceCycleTargets() []workspaceCycleTarget {
	var targets []workspaceCycleTarget
	for _, stop := range m.sidebarStops() {
		if !stop.IsHeading() {
			targets = append(targets, m.stopTarget(stop))
		}
	}
	return targets
}

func (m *machineClient) stopTarget(stop render.SidebarStop) workspaceCycleTarget {
	target := workspaceCycleTarget{machine: stop.Machine, workspace: stop.Workspace}
	if stop.Oyagoi && m.oyagoi != nil {
		target.generation = m.oyagoi.Generation
	}
	return target
}

// headingFocusInput handles keys while ⌘J/⌘K rests on a heading: Enter
// folds it, + makes a space under it (its [new]), m opens a machine
// heading's menu (its right click), Esc leaves it, and any other key leaves
// it and goes on.
func (m *machineClient) headingFocusInput(event input.Event) (bool, error) {
	if m.headingFocus == nil {
		return false, nil
	}
	if event.Kind == input.KindMouseClick || event.Kind == input.KindPaste || event.Kind == input.KindBlur || m.headingFocusCovered() {
		m.headingFocus = nil
		return false, m.paint()
	}
	if event.Kind != input.KindKey || modifierKey(event.Key) {
		// A modifier alone (sent when a pane asks for every key) is not a
		// key that leaves the heading: ⌘ of the next ⌘J comes first.
		return false, nil
	}
	if local := m.endpoints["local"]; local != nil && local.snapshot != nil && workspaceCycleDirection(local.snapshot.SidebarConfig, event.Key) != 0 {
		return false, nil
	}
	focus := *m.headingFocus
	if focus.Kind == render.StopPanel && (focus.Machine != m.active || m.pending != nil && m.pending.id != m.active) {
		// The plugin belongs to a machine no longer shown; the key goes on.
		m.headingFocus = nil
		return false, m.paint()
	}
	code := event.Key.Code
	if event.Key.Mod.Contains(uv.ModShift) && event.Key.ShiftedCode != 0 {
		code = event.Key.ShiftedCode
	} else if r := []rune(event.Key.Text); len(r) == 1 {
		// + is a shifted key on most layouts.
		code = r[0]
	}
	if (code == '+' || code == 'm') && m.activeCommandBound(event.Key) {
		// The user's own command on this key keeps it.
		m.headingFocus = nil
		return false, m.paint()
	}
	if (code == '+' || code == 'm') && focus.Kind != render.StopPanel && (!slices.Contains(m.sidebarStops(), focus) || !m.headingDrawn(focus)) {
		// The heading went away (a machine removed, a section emptied).
		m.consumeWorkspaceKey(event.Key.Code)
		m.headingFocus = nil
		return true, m.paint()
	}
	if event.Key.Mod&^uv.ModShift == 0 {
		switch code {
		case uv.KeyEnter:
			m.consumeWorkspaceKey(event.Key.Code)
			if !slices.Contains(m.sidebarStops(), focus) || !m.headingDrawn(focus) {
				// The heading went away; do not fold what is no longer drawn.
				m.headingFocus = nil
				return true, m.paint()
			}
			return true, m.toggleHeading(focus)
		case uv.KeyEscape:
			m.consumeWorkspaceKey(event.Key.Code)
			m.headingFocus = nil
			return true, m.paint()
		case '+':
			if focus.Kind == render.StopSection || focus.Kind == render.StopMachine {
				m.consumeWorkspaceKey(event.Key.Code)
				m.headingFocus = nil
				if focus.Kind == render.StopSection {
					return true, m.createSectionWorkspace(focus.Machine, focus.Section)
				}
				return true, m.createWorkspace(focus.Machine)
			}
		case 'm':
			if focus.Kind == render.StopMachine && focus.Machine != "local" {
				m.consumeWorkspaceKey(event.Key.Code)
				return true, m.openMachineHeadingMenu(focus.Machine)
			}
		}
	}
	m.headingFocus = nil
	return false, m.paint()
}

// activeCommandBound reports a keys.command of the active machine on this
// key, typed without the prefix.
func (m *machineClient) activeCommandBound(key uv.Key) bool {
	active := m.endpoints[m.active]
	if active == nil || active.snapshot == nil {
		return false
	}
	cfg := active.snapshot.SidebarConfig
	prefix := cfg.Keys.Prefix
	if prefix == "" {
		prefix = "ctrl+b"
	}
	if chord, err := config.ParseChord(prefix); err == nil && chord.Match(key, false) {
		// The user's prefix starts a command, not a heading action.
		return true
	}
	return workspaceCycleCommand(cfg, key)
}

// openMachineHeadingMenu opens what right-clicking the machine's heading
// opens, beside the heading.
func (m *machineClient) openMachineHeadingMenu(id string) error {
	e, active := m.endpoints[id], m.endpoints[m.active]
	if e == nil || active == nil || active.snapshot == nil || m.forms == nil {
		return nil
	}
	x, y := 0, 0
	for _, hit := range m.sidebar.Hits {
		if hit.Header && !hit.Right && hit.Machine == id {
			x, y = hit.Rect.X+1, hit.Rect.Y
			break
		}
	}
	m.headingFocus = nil
	open := m.forms.OpenMachine
	if e.connection == nil {
		open = m.forms.OpenOfflineMachine
	}
	open(e.profile, active.snapshot.State, x, y)
	return m.paint()
}

// headingFocusCovered reports whether something on top of the panes takes
// the keys, so Enter must reach it rather than fold a heading.
func (m *machineClient) headingFocusCovered() bool {
	e := m.endpoints[m.active]
	if e == nil || e.snapshot == nil || e.snapshot.State == nil || e.guardApproval.takesKeys() || m.prune != nil || m.idle != nil {
		return true
	}
	view := *e.snapshot
	if m.forms != nil {
		m.forms.Overlay(&view)
	}
	return view.Dialog != nil || view.Menu != nil || view.Help != nil || view.Navigator != nil || view.Settings != nil || view.Prefix || view.Copy != nil || view.ModeHint != ""
}

// headingDrawn reports whether the last paint drew the heading, so Enter
// never folds a heading the person cannot see.
func (m *machineClient) headingDrawn(stop render.SidebarStop) bool {
	for _, hit := range m.sidebar.Hits {
		if hit.Right || hit.Rect.W <= 0 {
			continue
		}
		switch stop.Kind {
		case render.StopOyagoi:
			if hit.OyagoiHeading {
				return true
			}
		case render.StopMachine:
			if hit.Header && hit.Machine == stop.Machine && hit.Row.Kind == render.RowWorkspace && hit.Workspace == 0 {
				return true
			}
		case render.StopSection:
			if hit.Machine == stop.Machine && hit.Row.Kind == render.RowSection && hit.Row.Section == stop.Section {
				return true
			}
		case render.StopWorkspace, render.StopPanel:
		}
	}
	if stop.Kind == render.StopPanel {
		// The panel is drawn from the active machine's own view.
		return stop.Machine == m.active && (m.pending == nil || m.pending.id == m.active) && slices.Contains(m.panelHeadingKeys(), stop.Panel)
	}
	return false
}

func (m *machineClient) toggleHeading(stop render.SidebarStop) error {
	switch stop.Kind {
	case render.StopOyagoi:
		return m.toggleOyagoiHeading()
	case render.StopMachine:
		return m.toggleMachineHeading(stop.Machine, false, true)
	case render.StopSection:
		return m.toggleSectionHeading(stop.Machine, stop.Section)
	case render.StopPanel:
		return m.togglePanelHeading(stop.Machine, stop.Panel)
	case render.StopWorkspace:
	}
	return nil
}

// togglePanelHeading asks the machine to fold or open a plugin section, as
// clicking its heading does.
func (m *machineClient) togglePanelHeading(id, key string) error {
	e := m.endpoints[id]
	if e == nil || e.connection == nil || !endpoint.Allows(e.connection.writer.available, 1, e.connection.writer.methods, endpoint.SidebarPanelToggle) {
		m.notify("endpoint_action_unsupported: " + endpoint.SidebarPanelToggle)
		return m.paint()
	}
	return e.connection.enqueue(msg{Type: endpoint.SidebarPanelToggle, PanelKey: &key})
}

func (m *machineClient) toggleOyagoiHeading() error {
	if err := m.oyagoiStore.toggleCollapsed(); err != nil {
		return err
	}
	if err := m.refreshOyagoi(); err != nil {
		return err
	}
	return m.paint()
}

// toggleMachineHeading folds a machine's rows, and asks a machine that is
// not connected to connect now, as clicking its heading does.
func (m *machineClient) toggleMachineHeading(id string, right, toggle bool) error {
	e := m.endpoints[id]
	if e == nil {
		return nil
	}
	if toggle {
		folded := &m.sidebar.Collapsed
		if right {
			folded = &m.sidebar.RightCollapsed
		}
		if *folded == nil {
			*folded = map[string]bool{}
		}
		(*folded)[id] = !(*folded)[id]
	}
	if !e.profile.Enabled || e.autoDisconnected {
		if toggle {
			return m.paint()
		}
		return nil
	}
	if e.connection == nil {
		if e.approval != "" || e.status == "awaiting approval" || e.status == machine.ApprovalStopped {
			if err := machine.ClearApproval(e.profile.ID); err != nil {
				return err
			}
			e.approval = ""
		}
		e.retry.retryNow(time.Now())
		m.advance(time.Now())
	}
	return m.paint()
}

func (m *machineClient) toggleSectionHeading(id string, section model.Section) error {
	e := m.endpoints[id]
	if e == nil || e.connection == nil || !endpoint.Allows(e.connection.writer.available, endpoint.MachineGeneration, e.connection.writer.methods, "section_toggle") {
		m.notify("endpoint_action_unsupported: section_toggle")
		return m.paint()
	}
	sec := string(section)
	return e.connection.enqueue(msg{Type: "section_toggle", Section: &sec})
}

func (m *machineClient) workspaceCycleInput(event input.Event) bool {
	if event.Kind == input.KindBlur {
		m.workspaceKeyReleases = nil
		return false
	}
	if event.Kind != input.KindKey && event.Kind != input.KindKeyRelease {
		return false
	}
	key := event.Key.Code
	if event.Kind == input.KindKeyRelease {
		if m.workspaceKeyReleases[key] {
			delete(m.workspaceKeyReleases, key)
			return true
		}
		return false
	}
	view, ready := m.clientCycles()
	if !ready {
		return false
	}
	local, active := m.endpoints["local"], m.endpoints[m.active]
	dir := workspaceCycleDirection(local.snapshot.SidebarConfig, event.Key)
	if dir == 0 || workspaceCycleCommand(active.snapshot.SidebarConfig, event.Key) {
		return false
	}
	prefix := active.snapshot.SidebarConfig.Keys.Prefix
	if prefix == "" {
		prefix = "ctrl+b"
	}
	if chord, err := config.ParseChord(prefix); err == nil && chord.Match(event.Key, false) {
		return false
	}
	stops := m.sidebarStops()
	if len(stops) == 0 {
		return false
	}
	at := m.cycleStart(stops, view.State, dir)
	m.consumeWorkspaceKey(key)
	var stop render.SidebarStop
	for step := 1; step <= len(stops); step++ {
		stop = stops[(at+dir*step+len(stops)*step)%len(stops)]
		if !stop.IsHeading() {
			break
		}
		// Stay on the current space; Enter folds the heading. A heading the
		// list cannot show is passed over.
		scroll := m.sidebar.Scroll
		m.headingFocus = &stop
		sidebar, active := m.stopSidebar()
		m.sidebar.Scroll = sidebar.ScrollToShow(active, stop)
		_ = m.paint()
		if m.headingDrawn(stop) {
			return true
		}
		m.headingFocus, m.sidebar.Scroll = nil, scroll
	}
	if stop.IsHeading() {
		_ = m.paint()
		return true
	}
	m.headingFocus = nil
	target := m.stopTarget(stop)
	pending := &pendingMachine{id: target.machine, workspace: target.workspace, generation: target.generation, deadline: time.Now().Add(machineSwitchWait)}
	if m.pending != nil {
		pending.deadline = m.pending.deadline
		pending.keys = m.pending.keys
	}
	m.pending = pending
	m.requestPending()
	return true
}

// clientCycles reports whether the client moves along the sidebar itself
// now (a next/previous key then goes no further), with the active view it
// moves from. Otherwise the key goes to the active machine.
func (m *machineClient) clientCycles() (render.Input, bool) {
	local, active := m.endpoints["local"], m.endpoints[m.active]
	// One machine without HQ is drawn by the server, which moves on its own.
	if len(m.order) < 2 && m.oyagoi == nil || local == nil || local.snapshot == nil || active == nil || active.connection == nil || active.snapshot == nil || (m.regions == nil && m.pending == nil) {
		return render.Input{}, false
	}
	if active.snapshotAttempt != active.attempt || local.snapshotAttempt != local.attempt {
		return render.Input{}, false
	}
	view := *active.snapshot
	if m.forms != nil {
		m.forms.Overlay(&view)
	}
	if keysTaken(view) {
		return view, false
	}
	if m.pending != nil && len(m.pending.keys) > 0 {
		return view, false
	}
	if m.headingFocus == nil && view.PanelKeyFocus != "" {
		// The server holds a plugin heading (it moved there itself); it
		// moves on from it, so the sidebar never shows two selections.
		return view, false
	}
	if !endpoint.Allows(active.connection.writer.available, endpoint.InputReceiptGeneration, active.connection.writer.methods, "input_receipt") {
		return view, false
	}
	sent := active.connection.lastSentInput()
	if sent > active.processedInput && !(m.pending != nil && m.pending.id == m.active && sent == m.pending.inputSequence) {
		return view, false
	}
	return view, true
}

// keysTaken reports something on top of the panes that takes the keys (a
// dialog, a menu, a waiting prefix, COPY, a mode).
func keysTaken(view render.Input) bool {
	return view.State == nil || view.Dialog != nil || view.Menu != nil || view.Help != nil || view.Navigator != nil || view.Settings != nil || view.Prefix || view.Copy != nil || view.ModeHint != ""
}

// cycleStart is where next_workspace / previous_workspace (dir) count from
// in stops: the heading held, else the space selected or being switched to.
func (m *machineClient) cycleStart(stops []render.SidebarStop, state *model.AppState, dir int) int {
	at := -1
	if m.headingFocus != nil {
		for i, stop := range stops {
			if stop == *m.headingFocus {
				at = i
				break
			}
		}
	}
	if at < 0 {
		current := workspaceCycleTarget{machine: m.active}
		if ws := state.ActiveWorkspace(); ws != nil {
			current.workspace = ws.ID
		}
		if m.pending != nil {
			current = workspaceCycleTarget{machine: m.pending.id, workspace: m.pending.workspace}
		}
		for i, stop := range stops {
			if !stop.IsHeading() && stop.Machine == current.machine && stop.Workspace == current.workspace {
				at = i
				break
			}
		}
	}
	if at < 0 && dir < 0 {
		at = 0
	}
	return at
}

func (m *machineClient) consumeWorkspaceKey(key rune) {
	if m.workspaceKeyReleases == nil {
		m.workspaceKeyReleases = map[rune]bool{}
	}
	m.workspaceKeyReleases[key] = true
}
