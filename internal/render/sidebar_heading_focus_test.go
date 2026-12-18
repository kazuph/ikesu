package render

import (
	"testing"

	"github.com/kazuph/ikesu/internal/model"
)

func sidebarBackgroundCount(in Input) int {
	f := Compose(in).Frame
	n := 0
	for y := 0; y < f.H; y++ {
		for x := 0; x < in.State.SidebarArea().W; x++ {
			if f.Cell(x, y).Style.Bg != nil {
				n++
			}
		}
	}
	return n
}

// The heading ⌘J/⌘K rests on is drawn like a selected row.
func TestSectionKeyFocusDrawsSelection(t *testing.T) {
	t.Parallel()
	s := model.New(t.TempDir(), 120, 40)
	s.Apply(model.CmdNewWorkspace{})
	s.Apply(model.CmdSetSection{Index: 0, Section: model.SectionFavorite})
	plain := sidebarBackgroundCount(Input{State: s})
	focused := sidebarBackgroundCount(Input{State: s, SectionKeyFocus: model.SectionFavorite})
	if focused <= plain {
		t.Fatalf("focused heading not highlighted: %d vs %d cells", focused, plain)
	}
}

func TestMachineSidebarKeyboardStopsAndFocus(t *testing.T) {
	t.Parallel()
	local := model.New(t.TempDir(), 120, 40)
	local.Apply(model.CmdNewWorkspace{})
	local.Apply(model.CmdSetSection{Index: 0, Section: model.SectionFavorite})
	remote := model.New(t.TempDir(), 120, 40)
	m := &MachineSidebar{
		Oyagoi: &Oyagoi{Machine: "mini", Workspace: remote.Workspaces[0].ID, HideOriginal: true},
		Groups: []MachineGroup{{ID: "local", Input: &Input{State: local}}, {ID: "mini", Status: "online", Input: &Input{State: remote}}},
		Active: "local",
	}
	in := Input{State: local}
	got := m.KeyboardStops(in)
	want := []SidebarStop{
		{Kind: StopOyagoi},
		{Kind: StopWorkspace, Machine: "mini", Workspace: remote.Workspaces[0].ID, Oyagoi: true},
		{Kind: StopSection, Machine: "local", Section: model.SectionFavorite},
		{Kind: StopWorkspace, Machine: "local", Workspace: local.Workspaces[0].ID},
		{Kind: StopSection, Machine: "local", Section: model.SectionNone},
		{Kind: StopWorkspace, Machine: "local", Workspace: local.Workspaces[1].ID},
		{Kind: StopMachine, Machine: "mini"},
	}
	if len(got) != len(want) {
		t.Fatalf("stops %+v\nwant %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("stop %d = %+v want %+v", i, got[i], want[i])
		}
	}
	// A folded machine keeps its heading and hides its spaces.
	m.Collapsed = map[string]bool{"mini": true}
	m.Oyagoi = nil
	stops := m.KeyboardStops(in)
	if last := stops[len(stops)-1]; last != (SidebarStop{Kind: StopMachine, Machine: "mini"}) {
		t.Fatalf("folded mini lost its heading or kept its spaces: %+v", stops)
	}
	m.Collapsed = nil
	for _, focus := range []SidebarStop{{Kind: StopMachine, Machine: "mini"}, {Kind: StopSection, Machine: "local", Section: model.SectionFavorite}} {
		m.KeyFocus = nil
		f := NewFrame(120, 40)
		m.drawExpanded(f, in, nil)
		before := countSelection(f)
		m.KeyFocus = &focus
		f = NewFrame(120, 40)
		m.drawExpanded(f, in, nil)
		if countSelection(f) <= before {
			t.Fatalf("%+v not highlighted", focus)
		}
	}
}

func countSelection(f *Frame) int {
	n := 0
	for y := 0; y < f.H; y++ {
		for x := 0; x < f.W; x++ {
			if _, ok := f.Cell(x, y).Style.Bg.(machineSelectionBackground); ok {
				n++
			}
		}
	}
	return n
}

// A heading pushed below the list by many spaces is scrolled into view.
func TestScrollToShowRevealsHeadingBelow(t *testing.T) {
	t.Parallel()
	local := model.New(t.TempDir(), 120, 20)
	for range 30 {
		local.Apply(model.CmdNewWorkspace{})
	}
	remote := model.New(t.TempDir(), 120, 20)
	m := &MachineSidebar{Groups: []MachineGroup{{ID: "local", Input: &Input{State: local}}, {ID: "mini", Status: "online", Input: &Input{State: remote}}}, Active: "local"}
	in := Input{State: local}
	stop := SidebarStop{Kind: StopMachine, Machine: "mini"}
	scroll := m.ScrollToShow(in, stop)
	if scroll == 0 {
		t.Fatal("heading below the list was not scrolled to")
	}
	m.Scroll = scroll
	f := NewFrame(120, 20)
	m.drawExpanded(f, in, nil)
	for _, hit := range m.Hits {
		if hit.Header && hit.Machine == "mini" {
			return
		}
	}
	t.Fatal("heading still not drawn after scrolling")
}
