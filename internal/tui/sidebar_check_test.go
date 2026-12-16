package tui

import (
	"testing"

	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/input"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/render"
	"github.com/kazuph/ikesu/internal/teststate"
)

func sidebarShows(a *App, ws int) bool {
	for _, pos := range a.sidebarView().Rows {
		if !pos.Right && pos.Row.Kind == render.RowWorkspace && pos.Row.Ws == ws {
			return true
		}
	}
	return false
}

// A space waiting for a decision below the fold shows on the "↓ check" line;
// a click on the line scrolls the list until that space is visible, and the
// space now hidden above shows on "↑ check".
func TestSidebarCheckLineClickRevealsHiddenSpaceActualPTY(t *testing.T) {
	teststate.Lock(t)
	a := specRuntimeApp(t)
	a.effect(model.EffSpawnPane{Pane: a.focusedPane(), Cwd: a.cwd})
	a.SetSidebarConfig(config.Config{}, true)
	a.exec(model.CmdResize{Cols: 100, Rows: 20})
	for i := 0; i < 7; i++ {
		a.exec(model.CmdNewWorkspace{Cwd: a.cwd})
	}
	a.exec(model.CmdSelectWorkspace{Index: 0})
	a.sidebarScroll = 0
	last := len(a.st.Workspaces) - 1
	first := a.st.Workspaces[0].Tabs[0].Layout.Focused()
	hidden := a.st.Workspaces[last].Tabs[0].Layout.Focused()
	a.SetDecisionAttention(map[int]bool{first: true, hidden: true})
	if sidebarShows(a, last) || !sidebarShows(a, 0) {
		t.Fatal("fixture must hide the last space below the list")
	}
	view := a.sidebarView()
	below := view.CheckBelow
	if !below.Visible() || len(below.Glyphs) != 1 || below.Glyphs[0].Key != "blocked" || view.CheckAbove.Visible() {
		t.Fatalf("check lines %+v %+v", view.CheckAbove, below)
	}
	sidebarEvent(a, input.KindMouseClick, below.Rect.X+3, below.Rect.Y)
	sidebarEvent(a, input.KindMouseRelease, below.Rect.X+3, below.Rect.Y)
	if a.sidebarScroll != below.Scroll || !sidebarShows(a, last) {
		t.Fatalf("click on ↓ check scrolled to %d", a.sidebarScroll)
	}
	if a.st.Active != 0 {
		t.Fatal("the check line must not select a space")
	}
	above := a.sidebarView().CheckAbove
	if !above.Visible() || len(above.Glyphs) != 1 {
		t.Fatalf("↑ check after scrolling: %+v", above)
	}
	sidebarEvent(a, input.KindMouseClick, above.Rect.X+3, above.Rect.Y)
	sidebarEvent(a, input.KindMouseRelease, above.Rect.X+3, above.Rect.Y)
	if !sidebarShows(a, 0) {
		t.Fatalf("click on ↑ check scrolled to %d", a.sidebarScroll)
	}
}
