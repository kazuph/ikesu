package client

import (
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
	m.endpoints["local"].snapshot.SidebarConfig = c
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

// A key this client's config binds runs on the machine it shows, even when
// that machine's own config does not bind it (⌘[ while looking at mini).
func TestViewActionRunsOnShownMachine(t *testing.T) {
	withDesktopApp(t, false)
	m := viewFixture(t, "[keys]\nprefix='ctrl+t'\nfocus_history_back='cmd+['\n")
	if err := m.input(cmdKey('[', 0)); err != nil {
		t.Fatal(err)
	}
	got := queued(m.endpoints["mini"], endpoint.ViewActionMessage)
	if len(got) != 1 || got[0].ViewAction != "focus_history_back" {
		t.Fatalf("view actions %+v", got)
	}
	if n := len(queued(m.endpoints["mini"], "input")); n != 0 {
		t.Fatalf("the key also reached mini's pane (%d inputs)", n)
	}
	if n := len(queued(m.endpoints["local"], endpoint.ViewActionMessage)); n != 0 {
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
		{true, cmdKey('[', uv.ModShift), "toggle_sidebar", 0},
		{true, cmdKey(']', uv.ModShift), "toggle_right_sidebar_visible", 0},
		{true, cmdKey(']', 0), "focus_history_forward", 0},
	} {
		withDesktopApp(t, tc.desktop)
		m := viewFixture(t, "[keys]\nprefix='ctrl+t'\n")
		handled := m.viewActionInput(tc.key)
		got := queued(m.endpoints["mini"], endpoint.ViewActionMessage)
		if tc.action == "" {
			if handled || len(got) != 0 {
				t.Errorf("desktop=%v %+v: taken outside the app: %+v", tc.desktop, tc.key.Key, got)
			}
			continue
		}
		if !handled || len(got) != 1 || got[0].ViewAction != tc.action || got[0].ActionIndex != tc.index {
			t.Errorf("desktop=%v %+v: got %+v, want %s %d", tc.desktop, tc.key.Key, got, tc.action, tc.index)
		}
	}
}

// The user's own key wins over the app's default on the same key.
func TestUserKeyBeatsDesktopDefault(t *testing.T) {
	withDesktopApp(t, true)
	m := viewFixture(t, "[keys]\nprefix='ctrl+t'\nnew_tab='cmd+z'\n")
	if m.viewActionInput(cmdKey('z', 0)) {
		t.Fatalf("the app default took the user's cmd+z: %+v", queued(m.endpoints["mini"], endpoint.ViewActionMessage))
	}
}

// An older server without view_action gets the key itself, as before.
func TestViewActionNeedsTheServer(t *testing.T) {
	withDesktopApp(t, true)
	m := viewFixture(t, "[keys]\nprefix='ctrl+t'\n")
	w := m.endpoints["mini"].connection.writer
	w.methods = slices.DeleteFunc(slices.Clone(w.methods), func(s string) bool { return s == endpoint.ViewActionMessage })
	if m.viewActionInput(cmdKey('z', 0)) {
		t.Fatal("sent view_action to a server without it")
	}
	// A dialog on the shown screen keeps its keys.
	m = viewFixture(t, "[keys]\nprefix='ctrl+t'\n")
	m.endpoints["mini"].snapshot.Prefix = true
	if m.viewActionInput(cmdKey('z', 0)) {
		t.Fatal("took a key while the prefix was down")
	}
}

// One machine without HQ: the server draws the sidebar, so the client sends
// ⌘J there by name instead of moving along a sidebar it does not draw.
func TestSingleMachineCycleRunsOnServer(t *testing.T) {
	withDesktopApp(t, true)
	m := viewFixture(t, "[keys]\nprefix='ctrl+t'\n")
	m.order, m.active = []string{"local"}, "local"
	if m.workspaceCycleInput(cmdKey('j', 0)) {
		t.Fatal("the client moved along a sidebar the server draws")
	}
	if !m.viewActionInput(cmdKey('j', 0)) {
		t.Fatal("cmd+j not sent")
	}
	if got := queued(m.endpoints["local"], endpoint.ViewActionMessage); len(got) != 1 || got[0].ViewAction != "next_workspace" {
		t.Fatalf("got %+v", got)
	}
}
