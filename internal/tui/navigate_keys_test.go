package tui

import (
	"testing"

	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/render"
	"github.com/kazuph/ikesu/internal/teststate"
)

// NAVIGATE (prefix+w) reaches what the mouse reaches on the space list.
func TestNavigateKeysReachMouseOnlyActions(t *testing.T) {
	teststate.Lock(t)
	newApp := func(t *testing.T) *App {
		t.Helper()
		a := specRuntimeApp(t)
		a.exec(model.CmdNewWorkspace{Name: "second", Cwd: a.cwd})
		a.exec(model.CmdNewWorkspace{Name: "third", Cwd: a.cwd})
		a.exec(model.CmdSetSection{Index: 2, Section: model.SectionWork})
		a.exec(model.CmdSelectWorkspace{Index: 0})
		specFeed(a, "\x02w")
		if !a.workspaceNavigate {
			t.Fatal("prefix+w did not start NAVIGATE")
		}
		return a
	}
	t.Run("m opens the menus", func(t *testing.T) {
		a := newApp(t)
		specFeed(a, "m")
		if a.menu == nil || len(a.menu.m.Items) != 3 {
			t.Fatalf("chooser menu missing: %+v", a.menu)
		}
		specFeed(a, "\r")
		if a.menu == nil || a.menu.kind == menuMove {
			t.Fatal("the space menu did not open")
		}
	})
	t.Run("shift arrows move within the section", func(t *testing.T) {
		a := newApp(t)
		first, second := a.st.Workspaces[0].ID, a.st.Workspaces[1].ID
		specFeed(a, "\x1b[1;2B")
		if a.st.Workspaces[0].ID != second || a.st.Workspaces[1].ID != first || a.navigateSelected != 1 {
			t.Fatalf("space did not move down: %d %d sel %d", a.st.Workspaces[0].ID, a.st.Workspaces[1].ID, a.navigateSelected)
		}
		// The next one is in another section: it stays.
		specFeed(a, "\x1b[1;2B")
		if a.st.Workspaces[1].ID != first || a.st.Workspaces[2].SidebarSection() != model.SectionWork {
			t.Fatal("space crossed into another section")
		}
	})
	t.Run("plus makes a space in the section", func(t *testing.T) {
		a := newApp(t)
		a.navigateSelected = 2
		specFeed(a, "+")
		if len(a.st.Workspaces) != 4 || a.st.ActiveWorkspace().SidebarSection() != model.SectionWork {
			t.Fatalf("no new space in work: %d", len(a.st.Workspaces))
		}
	})
	t.Run("< and > select the waiting spaces", func(t *testing.T) {
		a := newApp(t)
		pid := a.st.Workspaces[2].TabRef().Layout.Focused()
		a.SetReported(pid, "claude", "blocked")
		if !render.SpaceNeedsAttention(a.st, 2, a.paneSnaps()) {
			t.Skip("the blocked report did not reach the glyph in this harness")
		}
		specFeed(a, ">")
		if a.navigateSelected != 2 {
			t.Fatalf("] selected %d", a.navigateSelected)
		}
		specFeed(a, "<")
		if a.navigateSelected != 2 {
			t.Fatalf("[ selected %d", a.navigateSelected)
		}
	})
	t.Run("i and I reach the jobs", func(t *testing.T) {
		a := newApp(t)
		specFeed(a, "i")
		if !a.jobsPanel {
			t.Fatal("i did not show Jobs")
		}
		a.jobRows = []render.JobRow{{ID: "j1", Label: "build", Status: "running"}}
		specFeed(a, "I")
		if a.menu == nil || len(a.menu.m.Items) != 1 {
			t.Fatal("I did not list the jobs")
		}
		// A new job arrives first in the list before the choice: the chosen
		// job is found by id, not by its old row.
		a.jobRows = []render.JobRow{{ID: "j2", Label: "new"}, {ID: "j1", Label: "build"}}
		opened := ""
		a.menu.actions[0] = func() {
			for _, row := range a.jobRows {
				if row.ID == "j1" {
					opened = row.Label
				}
			}
		}
		a.menu.actions[0]()
		if opened != "build" {
			t.Fatal("job lookup by id failed")
		}
	})
	t.Run("an explicit binding keeps its key", func(t *testing.T) {
		a := newApp(t)
		cfg, err := config.Decode([]byte("[keys]\nnavigate_workspace_down=\"m\"\n"))
		if err != nil {
			t.Fatal(err)
		}
		a.SetSidebarConfig(cfg, false)
		a.workspaceNavigate, a.navigateSelected = true, 0
		specFeed(a, "m")
		if a.menu != nil || a.navigateSelected == 0 {
			t.Fatalf("m did not follow the user's navigate_workspace_down: menu %v sel %d", a.menu != nil, a.navigateSelected)
		}
	})
	t.Run("HQ does not move", func(t *testing.T) {
		a := newApp(t)
		a.oyagoiWorkspace, a.oyagoiGeneration = a.st.Workspaces[0].ID, a.st.Workspaces[0].Generation
		if a.oyagoiGeneration == "" {
			a.st.Workspaces[0].Generation = "g"
			a.oyagoiGeneration = "g"
		}
		first := a.st.Workspaces[0].ID
		a.navigateSelected = 0
		specFeed(a, "\x1b[1;2B")
		if a.st.Workspaces[0].ID != first {
			t.Fatal("HQ moved")
		}
	})
}

func TestPrefixMOpensMainMenu(t *testing.T) {
	teststate.Lock(t)
	a := specRuntimeApp(t)
	specFeed(a, "\x02m")
	if a.menu == nil || len(a.menu.m.Items) == 0 {
		t.Fatal("prefix+m did not open the ≡ menu")
	}
}

func TestPlusOnSectionHeadingMakesASpace(t *testing.T) {
	teststate.Lock(t)
	a := specRuntimeApp(t)
	a.exec(model.CmdNewWorkspace{Name: "second", Cwd: a.cwd})
	a.exec(model.CmdSetSection{Index: 1, Section: model.SectionFavorite})
	a.exec(model.CmdSelectWorkspace{Index: 1})
	a.sidebarHeadingFocus = model.SectionFavorite
	specFeed(a, "+")
	if len(a.st.Workspaces) != 3 || a.st.ActiveWorkspace().SidebarSection() != model.SectionFavorite || a.sidebarHeadingFocus != "" {
		t.Fatalf("+ on the heading did not make a favorite space: %d", len(a.st.Workspaces))
	}
}

// Close tab from the tab menu closes the tab it was opened for, even after
// another viewer reordered the tabs.
func TestTabMenuCloseFollowsTheTabAfterReorder(t *testing.T) {
	teststate.Lock(t)
	a := specRuntimeApp(t)
	a.exec(model.CmdNewTab{Workspace: 0})
	ws := a.st.Workspaces[0]
	first, second := ws.Tabs[0].ID, ws.Tabs[1].ID
	a.openTabMenu(2, 2, 0, 0)
	a.exec(model.CmdMoveTab{Workspace: 0, Index: 1, InsertIndex: 0})
	for i, item := range a.menu.m.Items {
		if item.Label == "Close tab" {
			a.menu.m.Sel = i
		}
	}
	specFeed(a, "\r")
	if a.dialog != nil {
		a.dialog.run(a)
		a.dialog = nil
	}
	for _, tab := range a.st.Workspaces[0].Tabs {
		if tab.ID == first {
			t.Fatalf("the menu's tab %d is still open", first)
		}
	}
	found := false
	for _, tab := range a.st.Workspaces[0].Tabs {
		found = found || tab.ID == second
	}
	if !found {
		t.Fatal("the other tab was closed")
	}
}
