package client

import (
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/kazuph/ikesu/internal/input"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/render"
)

// serverDrawsSidebar reports one machine without HQ: the server's frame
// shows the sidebar, its ⌘J/⌘K and its ⌘ hints.
func (m *machineClient) serverDrawsSidebar() bool {
	return len(m.displayMachineOrder()) < 2 && m.oyagoi == nil
}

// commandKeyInput takes the ⌘ key alone pressed or released (Ikesu.app sends
// it as kitty's LeftSuper after ⌘ is held a moment): while it is down the
// sidebar shows the ⌘ keys in place. With one machine the server draws the
// sidebar, so it gets the key too. Any other key, a mouse event, paste or
// focus loss ends the hints and goes on as usual.
func (m *machineClient) commandKeyInput(event input.Event) (bool, error) {
	super := (event.Kind == input.KindKey || event.Kind == input.KindKeyRelease) &&
		(event.Key.Code == uv.KeyLeftSuper || event.Key.Code == uv.KeyRightSuper)
	if !super {
		switch event.Kind {
		case input.KindKey, input.KindPaste, input.KindBlur, input.KindMouseClick, input.KindMouseRelease, input.KindMouseWheel, input.KindMouseMotion:
			if m.commandHeld {
				m.commandHeld = false
				if err := m.paint(); err != nil {
					return true, err
				}
			}
		}
		return false, nil
	}
	m.commandHeld = event.Kind == input.KindKey
	if m.serverDrawsSidebar() {
		if err := m.sendInput(m.active, eventBytes(event)); err != nil {
			return true, err
		}
	}
	return true, m.paint()
}

// commandHints are the ⌘ keys the composed sidebar draws while ⌘ is held:
// ⌘1…⌘9 on the active machine's spaces in the order its server switches to
// them, and next / previous on the stop they move to (a plugin heading's
// goes in panels, by its key).
func (m *machineClient) commandHints() (map[render.SidebarStop]string, map[string]string) {
	local, active := m.endpoints["local"], m.endpoints[m.active]
	if !m.commandHeld || m.serverDrawsSidebar() || local == nil || local.snapshot == nil || active == nil || active.snapshot == nil || active.snapshot.State == nil {
		return nil, nil
	}
	s := active.snapshot.State
	if s.Mobile() || !s.SidebarVisible || s.SidebarArea().W < model.SidebarMinDefault {
		return nil, nil
	}
	hints, panels := map[render.SidebarStop]string{}, map[string]string{}
	// The active machine's server takes ⌘1…⌘9 with its own keys and order.
	digits := active.snapshot.SidebarConfig.CommandHintKeys().Digits
	for i, ws := range m.activeSwitchOrder() {
		if i >= len(digits) {
			break
		}
		id := s.Workspaces[ws].ID
		render.AddCommandHint(hints, render.SidebarStop{Kind: render.StopWorkspace, Machine: m.active, Workspace: id}, digits[i])
		if m.oyagoi != nil && m.oyagoi.Machine == m.active && m.oyagoi.Workspace == id {
			render.AddCommandHint(hints, render.SidebarStop{Kind: render.StopWorkspace, Machine: m.active, Workspace: id, Oyagoi: true}, digits[i])
		}
	}
	// The client moves ⌘J/⌘K with the local keys.
	keys := local.snapshot.SidebarConfig.CommandHintKeys()
	if stops := m.sidebarStops(); len(stops) > 0 {
		for _, move := range []struct {
			dir   int
			label string
		}{{1, keys.Next}, {-1, keys.Previous}} {
			if move.label == "" {
				continue
			}
			at := m.cycleStart(stops, s, move.dir)
			stop := stops[(at+move.dir+len(stops))%len(stops)]
			if stop.Kind == render.StopPanel {
				render.AddCommandHint(panels, stop.Panel, move.label)
			} else {
				render.AddCommandHint(hints, stop, move.label)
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
