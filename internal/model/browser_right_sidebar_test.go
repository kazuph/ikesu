package model

import "testing"

// Ikesu.app shows its browser beside the terminal. While the browser is open
// for the displayed space, the right sidebar gives its columns to the panes.
func TestBrowserHidesRightSidebarForTheDisplayedSpace(t *testing.T) {
	s := New("/tmp", 160, 30)
	s.Apply(CmdNewWorkspace{})
	s.Apply(CmdSelectWorkspace{Index: 0})
	s.BrowserBeside = true
	first, second := s.Workspaces[0].ID, s.Workspaces[1].ID
	areas := func() (int, int, int) {
		return s.SidebarArea().W, s.RightSidebarArea().W, s.PanesArea().W
	}
	if _, right, _ := areas(); right != 26 {
		t.Fatalf("right sidebar before the browser: %d", right)
	}
	if !s.SetBrowserOpen(map[WorkspaceID]bool{first: true}) {
		t.Fatal("opening the browser was not a change")
	}
	if s.SetBrowserOpen(map[WorkspaceID]bool{first: true}) {
		t.Fatal("the same set counted as a change")
	}
	left, right, panes := areas()
	if right != 0 || panes != 160-left {
		t.Fatalf("browser open: left=%d right=%d panes=%d", left, right, panes)
	}
	if s.RightSidebarMode != "" {
		t.Fatalf("the browser rule changed the saved mode: %q", s.RightSidebarMode)
	}
	// Another space has no browser: its right sidebar stays.
	s.Apply(CmdSelectWorkspace{Index: 1})
	if _, right, _ := areas(); right != 26 {
		t.Fatalf("space without the browser lost the right sidebar: %d", right)
	}
	s.Apply(CmdSelectWorkspace{Index: 0})
	// A screen that is not Ikesu.app keeps it as well.
	s.BrowserBeside = false
	if _, right, _ := areas(); right != 26 {
		t.Fatalf("plain terminal lost the right sidebar: %d", right)
	}
	s.BrowserBeside = true
	// Closing the browser brings it back.
	s.SetBrowserOpen(map[WorkspaceID]bool{second: true})
	if _, right, _ := areas(); right != 26 {
		t.Fatalf("closed browser kept the right sidebar hidden: %d", right)
	}
}

// The browser rule is only the default: the toggle key still shows and hides
// the right sidebar, and the next browser change returns to the default.
func TestBrowserRightSidebarToggleOverridesDefault(t *testing.T) {
	s := New("/tmp", 160, 30)
	s.BrowserBeside = true
	id := s.Workspaces[0].ID
	s.SetBrowserOpen(map[WorkspaceID]bool{id: true})
	if s.RightSidebarArea().W != 0 {
		t.Fatal("browser did not hide the right sidebar")
	}
	s.Apply(CmdToggleRightSidebar{})
	if s.RightSidebarArea().W != 26 || s.RightSidebarMode != "" {
		t.Fatalf("toggle did not show the chosen mode: w=%d mode=%q", s.RightSidebarArea().W, s.RightSidebarMode)
	}
	for _, want := range []struct {
		mode string
		w    int
	}{{"compact", 2}, {"hidden", 0}, {"", 26}} {
		s.Apply(CmdToggleRightSidebar{})
		if s.RightSidebarMode != want.mode || s.RightSidebarArea().W != want.w {
			t.Fatalf("cycle: mode=%q w=%d want %+v", s.RightSidebarMode, s.RightSidebarArea().W, want)
		}
	}
	// Closing and reopening the browser restores the default.
	s.SetBrowserOpen(nil)
	s.SetBrowserOpen(map[WorkspaceID]bool{id: true})
	if s.RightSidebarArea().W != 0 {
		t.Fatal("reopened browser kept the earlier toggle")
	}
}
