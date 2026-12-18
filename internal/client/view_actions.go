package client

import (
	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/input"
)

// desktopApp is read once: Ikesu.app sets the variable on the client it runs.
var desktopApp = config.DesktopApp()

// localKeys is this client's own key config (the local machine's), with the
// ⌘ defaults Ikesu.app adds. These keys act on whichever machine the client
// shows, so a remote machine's own config does not decide them.
func (m *machineClient) localKeys() (config.Config, bool) {
	local := m.endpoints["local"]
	if local == nil || local.snapshot == nil {
		return config.Config{}, false
	}
	keys := local.snapshot.SidebarConfig
	if desktopApp {
		keys = keys.WithDesktopKeys()
	}
	return keys, true
}

// viewKeyActions are the actions the client resolves with localKeys and
// runs on the shown machine by name (endpoint.ViewActionMessage). The
// space cycle (next/previous) is listed for one machine without HQ, where
// the server draws the sidebar and moves along it itself.
var viewKeyActions = []string{
	"switch_workspace", "next_workspace", "previous_workspace",
	"focus_history_back", "focus_history_forward",
	"zoom_focus_cycle", "toggle_sidebar", "toggle_right_sidebar_visible",
}

// viewKeyAction finds the action and space index a key runs by localKeys.
// Chords after the prefix are not taken: the prefix belongs to the shown
// machine's own keys.
func viewKeyAction(keys config.Config, event input.Event) (string, int, bool) {
	if workspaceCycleCommand(keys, event.Key) {
		return "", 0, false
	}
	// A chord's punctuation matches with or without Shift (terminals keep
	// Shift on the character it made), so ⌘⇧[ would also match ⌘[. The
	// chord with exactly the pressed modifiers is tried first.
	for _, exact := range []bool{true, false} {
		for _, name := range viewKeyActions {
			for _, spec := range keys.ActionBindings(name) {
				chord, err := config.ParseChord(spec)
				if err != nil || chord.Prefix || !chord.Match(event.Key, false) {
					continue
				}
				if exact && chord.Key.Mod != event.Key.Mod {
					continue
				}
				index := 0
				if chord.Indexed {
					index = int(chord.IndexCode(event.Key) - '1')
				}
				return name, index, true
			}
		}
	}
	return "", 0, false
}

// viewActionInput runs a locally bound key action on the shown machine. An
// older server without the message gets the key itself, as before.
func (m *machineClient) viewActionInput(event input.Event) bool {
	if event.Kind != input.KindKey {
		return false
	}
	keys, ok := m.localKeys()
	if !ok {
		return false
	}
	name, index, ok := viewKeyAction(keys, event)
	if !ok {
		return false
	}
	if (name == "next_workspace" || name == "previous_workspace") && !(len(m.order) < 2 && m.oyagoi == nil) {
		// With several machines or HQ the client moves along its own
		// sidebar (workspaceCycleInput); when it declines, the key waits.
		return false
	}
	active := m.endpoints[m.active]
	if active == nil || active.connection == nil || active.snapshot == nil || active.snapshot.State == nil || m.pending != nil {
		return false
	}
	view := *active.snapshot
	if m.forms != nil {
		m.forms.Overlay(&view)
	}
	if view.Dialog != nil || view.Menu != nil || view.Help != nil || view.Navigator != nil || view.Settings != nil || view.Prefix || view.Copy != nil || view.ModeHint != "" {
		return false
	}
	if workspaceCycleCommand(active.snapshot.SidebarConfig, event.Key) {
		// The shown machine's own command on this key keeps it.
		return false
	}
	if !endpoint.Allows(active.connection.writer.available, 1, active.connection.writer.methods, endpoint.ViewActionMessage) {
		return false
	}
	if err := active.connection.enqueue(msg{Type: endpoint.ViewActionMessage, ViewAction: name, ActionIndex: index}); err != nil {
		return false
	}
	m.consumeWorkspaceKey(event.Key.Code)
	return true
}
