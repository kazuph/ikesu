package model

import (
	"testing"

	"github.com/kazuph/ikesu/internal/layout"
)

// A zoomed tab shows one pane, so keys must go to that pane: whatever moves
// the tab's focus to another pane ends the zoom (a split that takes focus,
// a focus move, a cycle). A split that leaves focus where it is keeps it.
func TestZoomEndsWhenFocusLeavesTheZoomedPane(t *testing.T) {
	for _, tc := range []struct {
		name string
		cmd  func(s *AppState, zoomed PaneID) Command
		keep bool
	}{
		{"split focused", func(*AppState, PaneID) Command { return CmdSplitFocused{Dir: layout.Vertical} }, false},
		{"split pane with focus", func(_ *AppState, z PaneID) Command {
			return CmdSplitPane{Pane: z, Dir: layout.Horizontal, Ratio: 0.5, Focus: true}
		}, false},
		{"split pane without focus", func(_ *AppState, z PaneID) Command {
			return CmdSplitPane{Pane: z, Dir: layout.Horizontal, Ratio: 0.5}
		}, true},
		{"cycle", func(*AppState, PaneID) Command { return CmdCyclePane{Next: true} }, false},
		{"focus dir", func(*AppState, PaneID) Command { return CmdFocusDir{Dir: layout.NavLeft} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := New(t.TempDir(), 120, 40)
			s.Apply(CmdSplitFocused{Dir: layout.Vertical})
			tab := s.ActiveWorkspace().TabRef()
			zoomed := tab.Layout.Focused()
			s.Apply(CmdZoomPane{Pane: zoomed, Mode: "on"})
			s.Apply(tc.cmd(s, zoomed))
			shown := tab.PaneRects(s.PanesArea())
			focused := tab.Layout.Focused()
			if tc.keep {
				if tab.Zoomed != zoomed || focused != zoomed {
					t.Fatalf("zoom %d focus %d, want both %d", tab.Zoomed, focused, zoomed)
				}
				return
			}
			if focused == zoomed {
				t.Fatalf("focus did not move (precondition)")
			}
			if tab.Zoomed != 0 {
				t.Fatalf("pane %d still zoomed while keys go to %d", tab.Zoomed, focused)
			}
			found := false
			for _, r := range shown {
				found = found || r.ID == focused
			}
			if !found {
				t.Fatalf("focused pane %d is not on screen: %+v", focused, shown)
			}
		})
	}
}
