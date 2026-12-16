package render

import (
	"fmt"
	"strings"
	"testing"

	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/layout"
	"github.com/kazuph/ikesu/internal/model"
)

// checkInput lays out eight spaces in a list that shows about four. Spaces 0
// and 6 are blocked and space 7 is done; the rest are idle.
func checkInput(t *testing.T, server bool, statuses map[int]StatusGlyph) Input {
	t.Helper()
	s := model.New("/tmp", 100, 20)
	for i := 1; i < 8; i++ {
		s.Apply(model.CmdNewWorkspace{Cwd: fmt.Sprintf("/tmp/w%d", i), NoFocus: true})
	}
	panes := map[int]*PaneSnap{}
	for i, w := range s.Workspaces {
		st, ok := statuses[i]
		if !ok {
			st = StatusGlyph{Key: "idle", Rune: "○", Color: Green}
		}
		panes[w.Tabs[0].Layout.Focused()] = &PaneSnap{Status: st}
	}
	return Input{State: s, Panes: panes, ServerUI: server}
}

var (
	checkBlocked = StatusGlyph{Key: "blocked", Rune: "●", Color: Red}
	checkDone    = StatusGlyph{Key: "done", Rune: "●", Color: Mauve}
	checkSudo    = StatusGlyph{Key: "working", Rune: "◆", Color: Mauve}
)

func visibleSpace(view SidebarView, ws int) bool {
	for _, pos := range view.Rows {
		if !pos.Right && pos.Row.Kind == RowWorkspace && pos.Row.Ws == ws {
			return true
		}
	}
	return false
}

func TestSidebarCheckLineShowsHiddenSpacesThatNeedTheHuman(t *testing.T) {
	for _, server := range []bool{false, true} {
		t.Run(fmt.Sprint("server=", server), func(t *testing.T) {
			in := checkInput(t, server, map[int]StatusGlyph{0: checkBlocked, 6: checkBlocked, 7: checkDone})
			full := SidebarWorkspaceRect(in.State)
			view := SidebarViewForInput(in)
			below := view.CheckBelow
			if view.CheckAbove.Visible() || !below.Visible() {
				t.Fatalf("at the top only the ↓ line belongs: %+v %+v", view.CheckAbove, below)
			}
			// The line takes the list's last row; the list keeps every other row.
			if below.Rect != (layout.Rect{X: full.X, Y: full.Y + full.H - 1, W: full.W, H: 1}) || view.Workspace.Rect != (layout.Rect{X: full.X, Y: full.Y, W: full.W, H: full.H - 1}) {
				t.Fatalf("check row %+v list %+v full %+v", below.Rect, view.Workspace.Rect, full)
			}
			for _, pos := range view.Rows {
				if !pos.Right && pos.Y >= below.Rect.Y && pos.Y < SidebarFooter(in.State).Y {
					t.Fatalf("row %+v overlaps the check line", pos)
				}
			}
			if visibleSpace(view, 6) || visibleSpace(view, 7) || !visibleSpace(view, 0) {
				t.Fatal("fixture no longer hides spaces 6 and 7 below the list")
			}
			f := Compose(in).Frame
			if got := frameLine(f, below.Rect.Y); !strings.HasPrefix(got, " ↓ check ● ●") {
				t.Fatalf("check line %q", got)
			}
			if f.Cell(9, below.Rect.Y).Style.Fg != f.ThemeColor(Red) || f.Cell(11, below.Rect.Y).Style.Fg != f.ThemeColor(Mauve) {
				t.Fatal("glyphs must keep each space's status color in list order")
			}
			// A click scrolls the list to the first hidden space that needs the human.
			in.SidebarScroll = below.Scroll
			next := SidebarViewForInput(in)
			if !visibleSpace(next, 6) {
				t.Fatalf("scroll %d does not reveal space 6", below.Scroll)
			}
			above := next.CheckAbove
			if !above.Visible() || len(above.Glyphs) != 1 || above.Glyphs[0] != checkBlocked || above.Rect.Y != full.Y {
				t.Fatalf("↑ line after scrolling: %+v", above)
			}
			f = Compose(in).Frame
			if got := frameLine(f, full.Y); !strings.HasPrefix(got, " ↑ check ●") {
				t.Fatalf("↑ check line %q", got)
			}
			for _, pos := range next.Rows {
				if !pos.Right && pos.Y == full.Y {
					t.Fatalf("row %+v overlaps the ↑ line", pos)
				}
			}
			in.SidebarScroll = above.Scroll
			if back := SidebarViewForInput(in); !visibleSpace(back, 0) {
				t.Fatalf("↑ scroll %d does not reveal space 0", above.Scroll)
			}
		})
	}
}

func TestSidebarCheckLineHiddenWithoutAttentionBelowTheFold(t *testing.T) {
	for _, server := range []bool{false, true} {
		// Only visible spaces need the human: no line, and the list keeps its rows.
		in := checkInput(t, server, map[int]StatusGlyph{0: checkBlocked, 1: checkDone})
		view := SidebarViewForInput(in)
		if view.CheckAbove.Visible() || view.CheckBelow.Visible() || view.Workspace.Rect != SidebarWorkspaceRect(in.State) {
			t.Fatalf("server=%v: unexpected check line %+v %+v", server, view.CheckAbove, view.CheckBelow)
		}
		if strings.Contains(screenText(t, Compose(in), 100, 20), "check") {
			t.Fatal("check line drawn without hidden attention")
		}
		// Working and idle spaces below the fold do not count.
		in = checkInput(t, server, map[int]StatusGlyph{7: {Key: "working", Rune: "⠋", Color: Yellow}})
		if v := SidebarViewForInput(in); v.CheckBelow.Visible() {
			t.Fatal("a working space must not ask for a check")
		}
		// A sudo prompt (◆) does.
		in = checkInput(t, server, map[int]StatusGlyph{7: checkSudo})
		if v := SidebarViewForInput(in); !v.CheckBelow.Visible() || v.CheckBelow.Glyphs[0].Rune != "◆" {
			t.Fatal("a sudo prompt must ask for a check")
		}
	}
}

func TestSidebarCheckLineFitsGlyphsAndCountsTheRest(t *testing.T) {
	glyphs := make([]StatusGlyph, 10)
	for i := range glyphs {
		glyphs[i] = checkBlocked
	}
	for _, tc := range []struct {
		width int
		want  string
	}{
		{30, " ↓ check ● ● ● ● ● ● ● ● ● ●"},
		{14, " ↓ check ● +9"},
		{6, "↓●●●+7"},
		{2, "↓"},
	} {
		f := NewFrame(tc.width, 1)
		drawSidebarCheck(f, SidebarCheck{Rect: layout.Rect{W: tc.width, H: 1}, Glyphs: glyphs}, "↓", nil)
		if got := strings.TrimRight(frameLine(f, 0), " "); got != tc.want {
			t.Fatalf("width %d: %q, want %q", tc.width, got, tc.want)
		}
	}
	f := NewFrame(2, 1)
	drawSidebarCheck(f, SidebarCheck{Rect: layout.Rect{W: 2, H: 1}, Glyphs: glyphs}, "↓", nil)
	if f.Cell(0, 0).Style.Fg != f.ThemeColor(Red) {
		t.Fatal("a one-column strip keeps the first space's color")
	}
}

func TestMachineSidebarCheckLineScrollsToHiddenSpace(t *testing.T) {
	for _, style := range []string{config.MachineSidebarRules, config.MachineSidebarBands} {
		t.Run(style, func(t *testing.T) {
			in := checkInput(t, true, map[int]StatusGlyph{0: checkBlocked, 7: checkDone})
			in.SidebarConfig.UI.MachineSidebarStyle = style
			remote := in
			m := MachineSidebar{Active: "local", Groups: []MachineGroup{
				{ID: "local", Label: "Local", Status: "online", Input: &in},
				{ID: "remote", Label: "Mini", Status: "online", Input: &remote},
			}}
			full := SidebarWorkspaceRect(in.State)
			checks := func() (above, below *MachineHit) {
				f := ComposeMachines(in, &m).Frame
				for i := range m.Hits {
					h := &m.Hits[i]
					if !h.Check {
						continue
					}
					line := frameLine(f, h.Rect.Y)
					if h.Rect.Y == full.Y && strings.HasPrefix(line, " ↑ check") {
						above = h
					} else if h.Rect.Y == full.Y+full.H-1 && strings.HasPrefix(line, " ↓ check") {
						below = h
					} else {
						t.Fatalf("check hit %+v on %q", h.Rect, line)
					}
				}
				for _, h := range m.Hits {
					if !h.Check && !h.Right && (above != nil && h.Rect.Y == full.Y || below != nil && h.Rect.Y == full.Y+full.H-1) {
						t.Fatalf("hit %+v overlaps a check line", h)
					}
				}
				return above, below
			}
			shown := func(machine string, ws int) bool {
				for _, h := range m.Hits {
					if h.Machine == machine && !h.Right && h.Row.Kind == RowWorkspace && h.Row.Ws == ws {
						return true
					}
				}
				return false
			}
			above, below := checks()
			if above != nil || below == nil || shown("local", 7) {
				t.Fatalf("at the top only the ↓ line belongs: %v %v", above, below)
			}
			// The client sets the scroll from the clicked line.
			m.Scroll = below.Scroll
			above, _ = checks()
			if !shown("local", 7) {
				t.Fatalf("scroll %d does not reveal the done space", m.Scroll)
			}
			if above == nil {
				t.Fatal("the blocked space scrolled above needs the ↑ line")
			}
			m.Scroll = above.Scroll
			checks()
			if !shown("local", 0) {
				t.Fatalf("↑ scroll %d does not reveal the blocked space", m.Scroll)
			}
		})
	}
}

// Narrow sidebars copy the 18-column layout; the check line is redrawn for
// the actual width so the arrow and glyphs stay readable.
func TestNarrowSidebarCheckLinePacksGlyphs(t *testing.T) {
	for _, server := range []bool{false, true} {
		for _, tc := range []struct {
			width int
			want  string
		}{{10, "↓●●"}, {2, "↓"}} {
			in := checkInput(t, server, map[int]StatusGlyph{0: checkBlocked, 6: checkBlocked, 7: checkDone})
			s := in.State
			s.SidebarSize = tc.width
			s.SidebarVisible = tc.width >= 18
			view := SidebarViewForInput(in)
			if !view.CheckBelow.Visible() || view.CheckBelow.Rect.W != s.SidebarArea().W-1 {
				t.Fatalf("width %d server=%v: %+v", tc.width, server, view.CheckBelow)
			}
			f := Compose(in).Frame
			var got strings.Builder
			for x := 0; x < view.CheckBelow.Rect.W; x++ {
				got.WriteString(f.Cell(x, view.CheckBelow.Rect.Y).Content)
			}
			if line := strings.TrimRight(got.String(), " "); line != tc.want {
				t.Fatalf("width %d server=%v: %q, want %q", tc.width, server, line, tc.want)
			}
		}
	}
}
