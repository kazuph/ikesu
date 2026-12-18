package client

import (
	"encoding/json"
	"slices"
	"testing"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/input"
)

func viewFixture(t *testing.T, localKeys string) *machineClient {
	t.Helper()
	m := cycleFixture(t)
	c, err := config.Decode([]byte(localKeys))
	if err != nil {
		t.Fatal(err)
	}
	// The local config reaches the client as JSON in the snapshot.
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var crossed config.Config
	if err := json.Unmarshal(data, &crossed); err != nil {
		t.Fatal(err)
	}
	m.endpoints["local"].snapshot.SidebarConfig = crossed
	// The shown machine's own config binds nothing.
	m.endpoints["mini"].snapshot.SidebarConfig = config.Config{}
	m.active = "mini"
	return m
}

func withDesktopApp(t *testing.T, on bool) {
	t.Helper()
	was := desktopApp
	desktopApp = on
	t.Cleanup(func() { desktopApp = was })
}

func cmdKey(code rune, mod uv.KeyMod) input.Event {
	return input.Event{Kind: input.KindKey, Key: uv.Key{Code: code, Mod: uv.ModSuper | mod}, Raw: []byte("key")}
}

// sentAction presses the key and returns the action named on the one input
// message it sent ("" for a plain key).
func sentAction(t *testing.T, m *machineClient, event input.Event) (string, int) {
	t.Helper()
	if err := m.input(event); err != nil {
		t.Fatal(err)
	}
	if got := queued(m.endpoints["mini"], endpoint.ViewActionMessage); len(got) != 0 {
		t.Fatalf("a separate view_action message bypasses the ordered input: %+v", got)
	}
	inputs := queued(m.endpoints["mini"], "input")
	if len(inputs) != 1 {
		t.Fatalf("%d input messages, want 1", len(inputs))
	}
	if inputs[0].Data == "" {
		t.Fatal("the key's own bytes were not sent")
	}
	m.endpoints["mini"].connection.queue = nil
	return inputs[0].ViewAction, inputs[0].ActionIndex
}

// A key this client's config binds runs on the machine it shows, even when
// that machine's own config does not bind it (⌘[ while looking at mini).
// It travels as the ordered key itself, numbered like any other key.
func TestViewActionRidesTheOrderedKey(t *testing.T) {
	withDesktopApp(t, false)
	m := viewFixture(t, "[keys]\nprefix='ctrl+t'\nfocus_history_back='cmd+['\n")
	if err := m.input(cmdKey('[', 0)); err != nil {
		t.Fatal(err)
	}
	inputs := queued(m.endpoints["mini"], "input")
	if len(inputs) != 1 || inputs[0].ViewAction != "focus_history_back" || inputs[0].InputSequence == 0 {
		t.Fatalf("inputs %+v", inputs)
	}
	if len(queued(m.endpoints["mini"], endpoint.ViewActionMessage)) != 0 {
		t.Fatal("a separate view_action message bypasses the ordered input")
	}
	if len(queued(m.endpoints["local"], "input")) != 0 {
		t.Fatal("ran on the local machine instead of the shown one")
	}
}

// Ikesu.app adds the ⌘ keys; a plain terminal does not.
func TestDesktopKeysOnlyInsideApp(t *testing.T) {
	for _, tc := range []struct {
		desktop bool
		key     input.Event
		action  string
		index   int
	}{
		{false, cmdKey('z', 0), "", 0},
		{true, cmdKey('z', 0), "zoom_focus_cycle", 0},
		{true, cmdKey('3', 0), "switch_workspace", 2},
		{true, cmdKey('[', uv.ModShift), "toggle_sidebar_visible", 0},
		{true, cmdKey(']', uv.ModShift), "toggle_right_sidebar_visible", 0},
		{true, cmdKey(']', 0), "focus_history_forward", 0},
	} {
		withDesktopApp(t, tc.desktop)
		m := viewFixture(t, "[keys]\nprefix='ctrl+t'\n")
		action, index := sentAction(t, m, tc.key)
		if action != tc.action || index != tc.index {
			t.Errorf("desktop=%v %+v: got %q %d, want %q %d", tc.desktop, tc.key.Key, action, index, tc.action, tc.index)
		}
	}
}

// The user's own key wins over the app's default on the same key, and a
// punctuation key with Shift keeps its owner (⌘⇧[ is not ⌘[).
func TestUserKeyBeatsDesktopDefault(t *testing.T) {
	withDesktopApp(t, true)
	for _, tc := range []struct {
		config string
		key    input.Event
		action string
	}{
		{"new_tab='cmd+z'", cmdKey('z', 0), ""},
		{"new_tab='cmd+shift+['", cmdKey('[', uv.ModShift), ""},
		{"new_tab='cmd+shift+['", cmdKey('[', 0), "focus_history_back"},
		{"new_tab='cmd+['", cmdKey('[', 0), ""},
		{"new_tab='cmd+['", cmdKey('[', uv.ModShift), "toggle_sidebar_visible"},
		{"zoom_focus_cycle=''", cmdKey('z', 0), ""},
	} {
		m := viewFixture(t, "[keys]\nprefix='ctrl+t'\n"+tc.config+"\n")
		if action, _ := sentAction(t, m, tc.key); action != tc.action {
			t.Errorf("%s %+v: got %q, want %q", tc.config, tc.key.Key, action, tc.action)
		}
	}
}

// switch_workspace on single digits keeps the digit pressed; a digit given
// to something else leaves the other defaults working.
func TestSwitchWorkspaceDigits(t *testing.T) {
	withDesktopApp(t, false)
	m := viewFixture(t, "[keys]\nprefix='ctrl+t'\nswitch_workspace=['cmd+3', 'cmd+5']\n")
	if action, index := sentAction(t, m, cmdKey('3', 0)); action != "switch_workspace" || index != 2 {
		t.Errorf("cmd+3 -> %q %d, want switch_workspace 2", action, index)
	}
	if action, index := sentAction(t, m, cmdKey('5', 0)); action != "switch_workspace" || index != 4 {
		t.Errorf("cmd+5 -> %q %d, want switch_workspace 4", action, index)
	}
	if action, _ := sentAction(t, m, cmdKey('4', 0)); action != "" {
		t.Errorf("cmd+4 -> %q, want nothing", action)
	}
	withDesktopApp(t, true)
	m = viewFixture(t, "[keys]\nprefix='ctrl+t'\nnew_tab='cmd+3'\n")
	if action, index := sentAction(t, m, cmdKey('2', 0)); action != "switch_workspace" || index != 1 {
		t.Errorf("desktop cmd+2 -> %q %d, want switch_workspace 1", action, index)
	}
	if action, _ := sentAction(t, m, cmdKey('3', 0)); action != "" {
		t.Errorf("desktop cmd+3 -> %q, want the user's new_tab", action)
	}
}

// An older server gets the key alone, as before.
func TestViewActionNeedsTheServer(t *testing.T) {
	withDesktopApp(t, true)
	m := viewFixture(t, "[keys]\nprefix='ctrl+t'\n")
	w := m.endpoints["mini"].connection.writer
	w.methods = slices.DeleteFunc(slices.Clone(w.methods), func(s string) bool { return s == endpoint.ViewActionMessage })
	if action, _ := sentAction(t, m, cmdKey('z', 0)); action != "" {
		t.Fatalf("named %q to a server without it", action)
	}
}

// One machine without HQ: the server draws the sidebar, so ⌘J goes there
// named instead of moving along a sidebar the client does not draw.
func TestSingleMachineCycleRunsOnServer(t *testing.T) {
	withDesktopApp(t, true)
	m := viewFixture(t, "[keys]\nprefix='ctrl+t'\n")
	m.order, m.active = []string{"local"}, "local"
	if m.workspaceCycleInput(cmdKey('j', 0)) {
		t.Fatal("the client moved along a sidebar the server draws")
	}
	if err := m.input(cmdKey('j', 0)); err != nil {
		t.Fatal(err)
	}
	if got := queued(m.endpoints["local"], "input"); len(got) != 1 || got[0].ViewAction != "next_workspace" {
		t.Fatalf("got %+v", got)
	}
}
