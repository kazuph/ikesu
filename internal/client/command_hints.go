package client

import (
	"time"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/input"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/render"
)

// commandHintsTTL ends a hold whose end never arrives.
const commandHintsTTL = 15 * time.Second

// serverDrawsSidebar reports one machine without HQ: the server's frame
// shows the sidebar, its ⌘J/⌘K and its ⌘ hints.
func (m *machineClient) serverDrawsSidebar() bool {
	return len(m.displayMachineOrder()) < 2 && m.oyagoi == nil
}

// commandKeyInput takes Ikesu.app's request (⌘ alone held a moment, and its
// end): while it lasts the sidebar shows the ⌘ keys in place. When the
// server draws the sidebar, a server that knows the hints is told with a
// command_hints message; the raw request never goes to a machine. Any other
// key, a mouse event, paste or focus loss ends the hints and goes on as
// usual. A physical ⌘ key is not the request.
func (m *machineClient) commandKeyInput(event input.Event) (bool, error) {
	held, ok := input.CommandHintsRequest(event)
	if !ok {
		switch event.Kind {
		case input.KindKey, input.KindPaste, input.KindBlur, input.KindMouseClick, input.KindMouseRelease, input.KindMouseWheel, input.KindMouseMotion:
			if modifierKey(event.Key) {
				return false, nil
			}
			if m.commandHeld || m.commandSentTo != "" {
				m.endCommandHints()
				if err := m.paint(); err != nil {
					return true, err
				}
			}
		case input.KindFocus, input.KindUnknown, input.KindTerminalReport, input.KindKeyRelease:
		}
		return false, nil
	}
	if !held {
		m.endCommandHints()
		return true, m.paint()
	}
	m.commandHeld, m.commandHeldAt = true, time.Now()
	if m.serverDrawsSidebar() && m.commandSentTo == "" {
		if e := m.endpoints[m.active]; e != nil && e.connection != nil &&
			endpoint.Allows(e.connection.writer.available, 1, e.connection.writer.methods, endpoint.CommandHints) {
			on := true
			if err := e.connection.enqueue(msg{Type: endpoint.CommandHints, CommandHeld: &on}); err != nil {
				return true, err
			}
			m.commandSentTo = m.active
		}
	}
	return true, m.paint()
}

// endCommandHints ends the hold here and on the machine that was told of
// it, whatever the layout is now.
func (m *machineClient) endCommandHints() {
	m.commandHeld = false
	id := m.commandSentTo
	m.commandSentTo = ""
	if e := m.endpoints[id]; id != "" && e != nil && e.connection != nil {
		off := false
		_ = e.connection.enqueue(msg{Type: endpoint.CommandHints, CommandHeld: &off})
	}
}

// commandHintsDeadline is when a hold whose end never arrives ends.
func (m *machineClient) commandHintsDeadline() time.Time {
	if !m.commandHeld && m.commandSentTo == "" {
		return time.Time{}
	}
	return m.commandHeldAt.Add(commandHintsTTL)
}

func (m *machineClient) expireCommandHints(now time.Time) {
	if at := m.commandHintsDeadline(); !at.IsZero() && now.After(at) {
		m.endCommandHints()
	}
}

// commandHints are the ⌘ keys the composed sidebar draws while ⌘ is held,
// each where its key acts as the client would dispatch it: ⌘1…⌘9 on the
// active machine's spaces in the order its server switches to them (a key
// the client takes first is left out), and next / previous on the stop
// they move to (only keys the client cycles with, and not while the server
// holds a plugin heading; a plugin heading's goes in panels, by its key).
func (m *machineClient) commandHints() (map[render.SidebarStop]string, map[string]string) {
	local, active := m.endpoints["local"], m.endpoints[m.active]
	if !m.commandHeld || m.serverDrawsSidebar() || local == nil || local.snapshot == nil || active == nil || active.snapshot == nil || active.snapshot.State == nil {
		return nil, nil
	}
	s := active.snapshot.State
	view := *active.snapshot
	if m.forms != nil {
		m.forms.Overlay(&view)
	}
	if s.Mobile() || keysTaken(view) || m.search != nil {
		// The keys do something else now.
		return nil, nil
	}
	_, cycles := m.clientCycles()
	left := s.SidebarVisible && s.SidebarArea().W >= model.SidebarMinDefault
	localCfg, activeCfg := local.snapshot.SidebarConfig, active.snapshot.SidebarConfig
	// keyTo reports what the client does with k: cycle (1/-1), open the
	// search (2), or hand it to the active machine (0).
	keyTo := func(k uv.Key) int {
		if workspaceCycleCommand(activeCfg, k) || m.activeCommandBound(k) {
			return 0
		}
		if dir := workspaceCycleDirection(localCfg, k); dir != 0 {
			return dir
		}
		if open, _ := m.workspaceSearchKey(input.Event{Kind: input.KindKey, Key: k}); open {
			return 2
		}
		return 0
	}
	hints, panels := map[render.SidebarStop]string{}, map[string]string{}
	// The active machine's server takes ⌘1…⌘9 with its own keys and order.
	digits := activeCfg.CommandHintKeys().Digits
	for i, ws := range m.activeSwitchOrder() {
		if !left || i >= len(digits) {
			break
		}
		label := config.JoinHints(digits[i], func(k uv.Key) bool { return keyTo(k) == 0 })
		id := s.Workspaces[ws].ID
		render.AddCommandHint(hints, render.SidebarStop{Kind: render.StopWorkspace, Machine: m.active, Workspace: id}, label)
		if m.oyagoi != nil && m.oyagoi.Machine == m.active && m.oyagoi.Workspace == id {
			render.AddCommandHint(hints, render.SidebarStop{Kind: render.StopWorkspace, Machine: m.active, Workspace: id, Oyagoi: true}, label)
		}
	}
	// The client moves ⌘J/⌘K with the local keys, unless the server holds
	// a plugin heading (it moves on from there itself).
	keys := localCfg.CommandHintKeys()
	if stops := m.sidebarStops(); len(stops) > 0 && cycles {
		for _, move := range []struct {
			dir  int
			keys []config.CommandHint
		}{{1, keys.Next}, {-1, keys.Previous}} {
			label := config.JoinHints(move.keys, func(k uv.Key) bool { return keyTo(k) == move.dir })
			if label == "" {
				continue
			}
			at := m.cycleStart(stops, s, move.dir)
			stop := stops[(at+move.dir+len(stops))%len(stops)]
			switch {
			case stop.Kind == render.StopPanel:
				render.AddCommandHint(panels, stop.Panel, label)
			case left:
				render.AddCommandHint(hints, stop, label)
			}
		}
	}
	if len(hints) == 0 {
		hints = nil
	}
	if len(panels) == 0 {
		panels = nil
	}
	return hints, panels
}

// activeSwitchOrder is the order the active machine's server gives ⌘1…⌘9:
// its HQ space first while HQ is on it and open, then the visible spaces.
func (m *machineClient) activeSwitchOrder() []int {
	s := m.endpoints[m.active].snapshot.State
	var order []int
	hq := -1
	if m.oyagoi != nil && m.oyagoi.Machine == m.active {
		for i, ws := range s.Workspaces {
			if ws.ID == m.oyagoi.Workspace && ws.Generation == m.oyagoi.Generation {
				hq = i
				if !m.oyagoi.Collapsed {
					order = append(order, i)
				}
				break
			}
		}
	}
	for _, i := range s.VisibleWorkspaceOrder() {
		if i != hq {
			order = append(order, i)
		}
	}
	return order
}

// modifierKey reports a modifier key alone (Shift, ⌘, ...), which a pane
// asking for every key makes the terminal report.
func modifierKey(k uv.Key) bool {
	return k.Code >= uv.KeyLeftShift && k.Code <= uv.KeyIsoLevel5Shift
}
