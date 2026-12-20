package render

import (
	"image/color"
	"slices"
	"testing"

	"github.com/kazuph/ikesu/internal/layout"
	"github.com/kazuph/ikesu/internal/model"
)

func TestFoldedDotsBySpace(t *testing.T) {
	in := continuousInput(t, true, false)
	s := in.State
	for i, key := range []string{"done", "working", "idle", "working", "blocked", "blocked"} {
		if i >= len(s.Workspaces) {
			s.Apply(model.CmdNewWorkspace{Cwd: t.TempDir(), NoFocus: true})
		}
		s.Workspaces[i].Section = model.SectionFavorite
		in.Panes[i+1] = &PaneSnap{Agent: "codex", Status: StatusGlyph{Key: key}}
	}
	s.Workspaces[5].Section = model.SectionWork
	s.CollapsedSections = map[model.Section]bool{model.SectionFavorite: true}
	f := NewFrame(36, 6)
	p := f.Palette
	check := func(y int, want ...color.Color) {
		t.Helper()
		var got []color.Color
		last := -1
		for x := 0; x < f.W; x++ {
			c := f.Cell(x, y)
			if c.Content == "●" {
				if last >= 0 && x != last+1 {
					t.Fatal("non-contiguous dots")
				}
				last = x
				got = append(got, c.Style.Fg)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("row %d: got %v want %v", y, got, want)
		}
	}
	row := SidebarRow{Kind: RowSection, Section: model.SectionFavorite}
	drawSidebarRowContent(f, s, in, row, 0, 0, 36, false, sidebarSpaceNumber{})
	check(0, p.Red, p.Yellow, p.Yellow, p.Blue)
	drawMachineSection(f, in, row.Section, 2, 1, 34, true)
	check(1, p.Red, p.Yellow, p.Yellow, p.Blue)
	drawSidebarRowContent(f, s, in, row, 0, 2, 19, false, sidebarSpaceNumber{})
	check(2, p.Red)
	if f.Cell(14, 2).Content != "[" || f.Cell(18, 2).Content != "]" {
		t.Fatal("lost [new]")
	}
	g := MachineGroup{ID: "local", Label: "Local", Input: &in}
	drawMachineHeader(f, in, MachineHit{Rect: layout.Rect{Y: 3, W: 36, H: 1}}, 36, g, true, false)
	check(3, p.Red, p.Red, p.Yellow, p.Yellow, p.Blue)
	s.CollapsedSections[row.Section] = false
	drawMachineSection(f, in, row.Section, 2, 4, 34, true)
	check(4)
	g.ID, g.Status = "remote", "disconnected"
	drawMachineHeader(f, in, MachineHit{Rect: layout.Rect{Y: 5, W: 36, H: 1}}, 36, g, true, false)
	check(5)
}
