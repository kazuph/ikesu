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

// activeRows counts the drawn rows of the active card.
func activeRows(m *MachineSidebar, s *model.AppState) int {
	n := 0
	for _, hit := range m.Hits {
		if !hit.Right && hit.Machine == "local" && hit.Row.isWorkspaceCard() && hit.Row.Ws == s.Active && hit.Workspace == s.Workspaces[s.Active].ID {
			n++
		}
	}
	return n
}

// A panel growing one row at a time must not cut the card's second row.
func TestSidebarFollowKeepsWholeCard(t *testing.T) {
	t.Parallel()
	m, s := followSidebar(t, "slim")
	draw := func() { m.drawExpanded(NewFrame(120, 30), Input{State: s}, nil) }
	s.Apply(model.CmdSelectWorkspace{Index: 12})
	draw()
	whole := activeRows(m, s)
	if whole < 2 {
		t.Fatalf("slim card drew %d rows, want at least 2", whole)
	}
	for rows := 1; rows <= 8; rows++ {
		s.SidebarPanelRows = rows
		draw()
		if got := activeRows(m, s); got != whole {
			t.Fatalf("panel of %d rows left %d of the card's %d rows", rows, got, whole)
		}
	}
}

// After the person scrolls the active space away, a panel that shrinks and
// grows again does not start following it.
func TestSidebarFollowStaysAwayAcrossPanelChanges(t *testing.T) {
	t.Parallel()
	m, s := followSidebar(t, "slim")
	draw := func() { m.drawExpanded(NewFrame(120, 30), Input{State: s}, nil) }
	s.SidebarPanelRows = 10
	s.Apply(model.CmdSelectWorkspace{Index: 10})
	draw()
	if m.Scroll == 0 {
		t.Fatal("the list never had to scroll")
	}
	m.Scroll = 0
	draw()
	if activeShown(m, s) {
		t.Fatal("the active space should be off screen")
	}
	s.SidebarPanelRows = 0
	draw()
	if !activeShown(m, s) {
		t.Fatal("the taller list should show the active space")
	}
	s.SidebarPanelRows = 10
	draw()
	if m.Scroll != 0 {
		t.Fatalf("scroll moved to %d after the person scrolled away", m.Scroll)
	}
}

// Folding and opening the machine does not undo the person's scroll.
func TestSidebarFollowStaysAwayAcrossFold(t *testing.T) {
	t.Parallel()
	m, s := followSidebar(t, "slim")
	draw := func() { m.drawExpanded(NewFrame(120, 30), Input{State: s}, nil) }
	s.Apply(model.CmdSelectWorkspace{Index: 25})
	draw()
	m.Scroll = 0
	draw()
	m.Collapsed = map[string]bool{"local": true}
	draw()
	m.Collapsed = nil
	draw()
	if m.Scroll != 0 || activeShown(m, s) {
		t.Fatalf("scroll moved to %d after folding and opening", m.Scroll)
	}
}

// A window made too short for any card still shows the active one again
// once it has room.
func TestSidebarFollowReturnsAfterNoRoom(t *testing.T) {
	t.Parallel()
	m, s := followSidebar(t, "slim")
	draw := func() { m.drawExpanded(NewFrame(120, 30), Input{State: s}, nil) }
	s.Apply(model.CmdSelectWorkspace{Index: 12})
	draw()
	whole := activeRows(m, s)
	room := SidebarWorkspaceRect(s).H
	for _, height := range []int{0, 1, 2, 3, 4, 8} {
		s.SidebarPanelRows = room - height
		draw()
	}
	if got := activeRows(m, s); got != whole {
		t.Fatalf("card shows %d rows with room again, want %d", got, whole)
	}
}
