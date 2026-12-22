package render

import (
	"testing"

	"github.com/kazuph/ikesu/internal/model"
)

func followSidebar(t *testing.T, density string) (*MachineSidebar, *model.AppState) {
	t.Helper()
	local := model.New(t.TempDir(), 120, 30)
	local.WorkspaceDensity = density
	for range 30 {
		local.Apply(model.CmdNewWorkspace{Section: model.SectionPersonal, NoFocus: true})
	}
	local.Apply(model.CmdSelectWorkspace{Index: 1})
	remote := model.New(t.TempDir(), 120, 30)
	return &MachineSidebar{Groups: []MachineGroup{{ID: "local", Input: &Input{State: local}}, {ID: "mini", Status: "online", Input: &Input{State: remote}}}, Active: "local"}, local
}

func activeShown(m *MachineSidebar, s *model.AppState) bool {
	for _, hit := range m.Hits {
		if !hit.Right && hit.Machine == "local" && hit.Row.Kind == RowWorkspace && hit.Workspace == s.Workspaces[s.Active].ID {
			return true
		}
	}
	return false
}

// Moving down and back up through more spaces than fit keeps the active one
// on screen, in every density.
func TestSidebarFollowsActiveSpace(t *testing.T) {
	t.Parallel()
	for _, density := range []string{"full", "slim", "oneline"} {
		t.Run(density, func(t *testing.T) {
			t.Parallel()
			m, s := followSidebar(t, density)
			draw := func() { m.drawExpanded(NewFrame(120, 30), Input{State: s}, nil) }
			var order []int
			for i := 1; i < len(s.Workspaces); i++ {
				order = append(order, i)
			}
			for i := len(s.Workspaces) - 2; i > 0; i-- {
				order = append(order, i)
			}
			deepest := 0
			for _, i := range order {
				s.Apply(model.CmdSelectWorkspace{Index: i})
				draw()
				deepest = max(deepest, m.Scroll)
				if !activeShown(m, s) {
					t.Fatalf("space %d is active but not drawn (scroll %d)", i, m.Scroll)
				}
			}
			if deepest == 0 {
				t.Fatal("the list never had to scroll")
			}
		})
	}
}

// A plugin panel that takes rows from the list must not cover the active
// space, but a list the person scrolled stays where they left it.
func TestSidebarFollowKeepsActiveSpaceUntilScrolledAway(t *testing.T) {
	t.Parallel()
	m, s := followSidebar(t, "slim")
	draw := func() { m.drawExpanded(NewFrame(120, 30), Input{State: s}, nil) }
	draw()
	last := 1
	for i := 2; i < len(s.Workspaces) && m.Scroll == 0; i++ {
		s.Apply(model.CmdSelectWorkspace{Index: i})
		draw()
		last = i
	}
	if m.Scroll == 0 {
		t.Fatal("the list never had to scroll")
	}
	s.SidebarPanelRows = 6
	draw()
	if !activeShown(m, s) {
		t.Fatal("the panel covered the active space")
	}

	s.SidebarPanelRows = 9
	m.Scroll = 0
	draw()
	draw()
	if m.Scroll != 0 || activeShown(m, s) {
		t.Fatalf("scroll went back to %d without the active space changing", m.Scroll)
	}
	s.Apply(model.CmdSelectWorkspace{Index: last - 1})
	draw()
	if !activeShown(m, s) {
		t.Fatal("selecting another space did not scroll to it")
	}
}
