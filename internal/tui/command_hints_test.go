package tui

import (
	"testing"

	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/teststate"
)

const superPress, superRelease = "\x1b[57444;9u", "\x1b[57444;9:3u"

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

// ⌘ alone pressed (as Ikesu.app sends it) shows ⌘1… on the spaces and ⌘J /
// ⌘K on where they move; its release, another key or focus loss ends it.
func TestCommandHeldShowsKeysInPlace(t *testing.T) {
	teststate.Lock(t)
	a := hintApp(t, cmdKeys, 3)
	if a.commandHints() != nil {
		t.Fatal("hints before ⌘ was held")
	}
	specFeed(a, superPress)
	h := a.commandHints()
	if h == nil {
		t.Fatal("no hints while ⌘ is held")
	}
	order := a.visibleWorkspaceOrder()
	// stops: [spaces heading, 0, 1, 2]; the first space is active.
	if h.Workspaces[order[0]] != "⌘1" || h.Workspaces[order[1]] != "⌘2 ⌘J" || h.Workspaces[order[2]] != "⌘3" || h.Sections[model.SectionNone] != "⌘K" {
		t.Fatalf("hints = %+v", h)
	}
	specFeed(a, superRelease)
	if a.commandHeld || a.commandHints() != nil {
		t.Fatal("the release did not end the hints")
	}
	for _, end := range []string{"x", "\x1b[O", "\x1b[200~p\x1b[201~"} {
		specFeed(a, superPress)
		specFeed(a, end)
		if a.commandHeld {
			t.Fatalf("%q did not end the hints", end)
		}
	}
}

// The ⌘ press reaches no pane and does not leave a heading ⌘J rests on.
func TestCommandPressKeepsHeadingAndPane(t *testing.T) {
	teststate.Lock(t)
	a := hintApp(t, cmdKeys, 2)
	specFeed(a, "\x1b[107;9u") // cmd+k: the spaces heading
	if a.sidebarHeadingFocus == "" {
		t.Fatal("precondition: cmd+k did not stop at the heading")
	}
	specFeed(a, superPress)
	specFeed(a, superRelease)
	if a.sidebarHeadingFocus == "" {
		t.Fatal("⌘ alone left the heading")
	}
}

// Keys that are not typed with ⌘ (ctrl+1..9, a prefix key) are not shown:
// the hints show only while ⌘ is held.
func TestCommandHintsOnlyForCommandKeys(t *testing.T) {
	teststate.Lock(t)
	a := hintApp(t, "switch_workspace=\"ctrl+1..9\"\nnext_workspace=\"prefix+j\"\nprevious_workspace=\"alt+k\"\n", 3)
	specFeed(a, superPress)
	if h := a.commandHints(); h != nil {
		t.Fatalf("hints for keys without ⌘: %+v", h)
	}
}

// Past nine spaces only the first nine get a digit; ⌘J still marks its stop.
func TestCommandHintsPastNineSpaces(t *testing.T) {
	teststate.Lock(t)
	a := hintApp(t, cmdKeys, 11)
	specFeed(a, superPress)
	h := a.commandHints()
	order := a.visibleWorkspaceOrder()
	if len(order) != 11 || h.Workspaces[order[8]] != "⌘9" || h.Workspaces[order[9]] != "" || h.Workspaces[order[10]] != "" {
		t.Fatalf("hints past nine = %+v (order %v)", h.Workspaces, order)
	}
}

// A sidebar too narrow (or hidden) for the cards' text shows no hints.
func TestCommandHintsNeedAWideSidebar(t *testing.T) {
	teststate.Lock(t)
	a := hintApp(t, cmdKeys, 3)
	specFeed(a, superPress)
	// The narrow sidebar (spaces as numbers only) and the hidden one.
	a.st.SidebarVisible, a.st.SidebarSize = false, 10
	if w := a.st.SidebarArea().W; w == 0 || w >= model.SidebarMinDefault {
		t.Fatalf("precondition: narrow sidebar width %d", w)
	}
	if h := a.commandHints(); h != nil {
		t.Fatalf("hints in a narrow sidebar: %+v", h)
	}
	a.st.SidebarHidden, a.st.SidebarSize = true, 0
	if h := a.commandHints(); h != nil {
		t.Fatalf("hints with the sidebar hidden: %+v", h)
	}
}
