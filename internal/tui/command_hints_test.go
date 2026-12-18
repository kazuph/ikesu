package tui

import (
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/sidebarplugin"
	"github.com/kazuph/ikesu/internal/teststate"
)

// hintsOn / hintsOff are what Ikesu.app sends once ⌘ alone has been held a
// moment, and when the hold ends.
const hintsOn, hintsOff = "\x1b_ikesu;command-hints=1\x1b\\", "\x1b_ikesu;command-hints=0\x1b\\"

// A physical ⌘ press (kitty's LeftSuper, which a pane asking for every key
// makes the terminal send) is not the request.
const physicalSuper, physicalSuperUp = "\x1b[57444;9u", "\x1b[57444;9:3u"

func hintApp(t *testing.T, keys string, spaces int) *App {
	t.Helper()
	a := specRuntimeApp(t)
	cfg, err := config.Decode([]byte("[keys]\nprefix=\"ctrl+t\"\n" + keys))
	if err != nil || len(cfg.Warnings) != 0 {
		t.Fatal(cfg.Warnings, err)
	}
	a.SetSidebarConfig(cfg, false)
	for i := 1; i < spaces; i++ {
		a.exec(model.CmdNewWorkspace{Name: "space", Cwd: a.cwd})
	}
	a.exec(model.CmdSelectWorkspace{Index: 0})
	return a
}

const cmdKeys = "switch_workspace=\"cmd+1..9\"\nnext_workspace=\"cmd+j\"\nprevious_workspace=\"cmd+k\"\n"

// The request shows ⌘1… on the spaces and ⌘J / ⌘K on where they move; its
// end, another key, paste or focus loss ends it.
func TestCommandHeldShowsKeysInPlace(t *testing.T) {
	teststate.Lock(t)
	a := hintApp(t, cmdKeys, 3)
	if a.commandHints() != nil {
		t.Fatal("hints before ⌘ was held")
	}
	specFeed(a, hintsOn)
	h := a.commandHints()
	if h == nil {
		t.Fatal("no hints while ⌘ is held")
	}
	order := a.visibleWorkspaceOrder()
	// stops: [spaces heading, 0, 1, 2]; the first space is active.
	if h.Workspaces[order[0]] != "⌘1" || h.Workspaces[order[1]] != "⌘2 ⌘J" || h.Workspaces[order[2]] != "⌘3" || h.Sections[model.SectionNone] != "⌘K" {
		t.Fatalf("hints = %+v", h)
	}
	specFeed(a, hintsOff)
	if a.commandHints() != nil {
		t.Fatal("the end of the hold did not end the hints")
	}
	for _, end := range []string{"x", "\x1b[O", "\x1b[200~p\x1b[201~"} {
		specFeed(a, hintsOn)
		specFeed(a, end)
		if a.commandHints() != nil {
			t.Fatalf("%q did not end the hints", end)
		}
	}
}

// A physical ⌘ (sent when a pane asks for every key) neither shows the
// hints nor ends them, and reaches no pane.
func TestPhysicalSuperIsNotTheRequest(t *testing.T) {
	teststate.Lock(t)
	a := hintApp(t, cmdKeys, 2)
	specFeed(a, physicalSuper)
	if a.commandHints() != nil {
		t.Fatal("a physical ⌘ press showed the hints")
	}
	specFeed(a, hintsOn)
	specFeed(a, physicalSuperUp)
	if a.commandHints() == nil {
		t.Fatal("a physical ⌘ release ended the hints")
	}
}

// The request reaches no pane and does not leave a heading ⌘J rests on.
func TestCommandRequestKeepsHeading(t *testing.T) {
	teststate.Lock(t)
	a := hintApp(t, cmdKeys, 2)
	specFeed(a, "\x1b[107;9u") // cmd+k: the spaces heading
	if a.sidebarHeadingFocus == "" {
		t.Fatal("precondition: cmd+k did not stop at the heading")
	}
	specFeed(a, hintsOn)
	specFeed(a, hintsOff)
	if a.sidebarHeadingFocus == "" {
		t.Fatal("the request left the heading")
	}
}

// A hold whose end never arrives ends by itself.
func TestCommandHintsExpire(t *testing.T) {
	teststate.Lock(t)
	a := hintApp(t, cmdKeys, 2)
	specFeed(a, hintsOn)
	a.expireCommandHints(time.Now())
	if a.commandHints() == nil {
		t.Fatal("hints ended at once")
	}
	a.expireCommandHints(time.Now().Add(commandHintsTTL + time.Second))
	if a.commandHints() != nil {
		t.Fatal("hints outlived their time")
	}
}

// Keys that are not typed with ⌘ (ctrl+1..9, a prefix key) are not shown.
func TestCommandHintsOnlyForCommandKeys(t *testing.T) {
	teststate.Lock(t)
	a := hintApp(t, "switch_workspace=\"ctrl+1..9\"\nnext_workspace=\"prefix+j\"\nprevious_workspace=\"alt+k\"\n", 3)
	specFeed(a, hintsOn)
	if h := a.commandHints(); h != nil {
		t.Fatalf("hints for keys without ⌘: %+v", h)
	}
}

// Past nine spaces only the first nine get a digit.
func TestCommandHintsPastNineSpaces(t *testing.T) {
	teststate.Lock(t)
	a := hintApp(t, cmdKeys, 11)
	specFeed(a, hintsOn)
	h := a.commandHints()
	order := a.visibleWorkspaceOrder()
	if len(order) != 11 || h.Workspaces[order[8]] != "⌘9" || h.Workspaces[order[9]] != "" || h.Workspaces[order[10]] != "" {
		t.Fatalf("hints past nine = %+v (order %v)", h.Workspaces, order)
	}
}

// A narrow or hidden left sidebar shows no space hints.
func TestCommandHintsNeedAWideSidebar(t *testing.T) {
	teststate.Lock(t)
	a := hintApp(t, cmdKeys, 3)
	specFeed(a, hintsOn)
	a.st.SidebarVisible, a.st.SidebarSize = false, 10
	if w := a.st.SidebarArea().W; w == 0 || w >= model.SidebarMinDefault {
		t.Fatalf("precondition: narrow sidebar width %d", w)
	}
	if h := a.commandHints(); h != nil && len(h.Workspaces)+len(h.Sections) > 0 {
		t.Fatalf("space hints in a narrow sidebar: %+v", h)
	}
	a.st.SidebarHidden, a.st.SidebarSize = true, 0
	if h := a.commandHints(); h != nil && len(h.Workspaces)+len(h.Sections) > 0 {
		t.Fatalf("space hints with the sidebar hidden: %+v", h)
	}
}

// With the left sidebar closed, ⌘J / ⌘K still show on a right sidebar
// plugin heading they move to.
func TestCommandHintOnRightPluginWithLeftClosed(t *testing.T) {
	teststate.Lock(t)
	a := hintApp(t, cmdKeys, 1)
	a.panel = &sidebarPanelState{plugins: []sidebarplugin.Item{
		{File: "tenki.1h.sh", Name: "tenki", Lines: []string{"sunny"}, Ran: true, Position: sidebarplugin.Right},
	}}
	a.st.SidebarVisible = false
	specFeed(a, hintsOn)
	h := a.commandHints()
	if h == nil || h.Panels["tenki.1h.sh"] == "" {
		t.Fatalf("no hint on the right plugin: %+v", h)
	}
}

// A display whose client was told ⌘ is held (one machine; the server draws
// the sidebar) starts and ends the hints with SetCommandHeld.
func TestViewerSetCommandHeld(t *testing.T) {
	teststate.Lock(t)
	a := hintApp(t, cmdKeys, 2)
	v := a.NewViewer(nil, 120, 35, nil)
	shown := func() (on bool) {
		v.with(a, func(ui *App) { on = ui.commandHints() != nil })
		return on
	}
	v.SetCommandHeld(a, true)
	if !shown() {
		t.Fatal("SetCommandHeld(true) showed nothing")
	}
	v.SetCommandHeld(a, false)
	if shown() {
		t.Fatal("SetCommandHeld(false) left the hints")
	}
}

// No hint while a prefix waits or a dialog takes the keys: the keys do
// something else then.
func TestCommandHintsHiddenWhileKeysAreTaken(t *testing.T) {
	teststate.Lock(t)
	a := hintApp(t, cmdKeys, 2)
	specFeed(a, hintsOn)
	a.prefix = true
	if h := a.commandHints(); h != nil {
		t.Fatalf("hints while the prefix waits: %+v", h)
	}
	a.prefix = false
	a.resizeMode = true
	if h := a.commandHints(); h != nil {
		t.Fatalf("hints in RESIZE: %+v", h)
	}
}

// A physical ⌘ press and release (a pane asking for every key) do not
// leave a heading ⌘J rests on.
func TestPhysicalSuperKeepsTheHeading(t *testing.T) {
	teststate.Lock(t)
	a := hintApp(t, cmdKeys, 2)
	specFeed(a, "\x1b[107;9u") // cmd+k: the spaces heading
	focus := a.sidebarHeadingFocus
	if focus == "" {
		t.Fatal("precondition: cmd+k did not stop at the heading")
	}
	specFeed(a, physicalSuper)
	specFeed(a, hintsOn)
	specFeed(a, hintsOff)
	specFeed(a, physicalSuperUp)
	if a.sidebarHeadingFocus != focus {
		t.Fatalf("a physical ⌘ left the heading: %q", a.sidebarHeadingFocus)
	}
}
