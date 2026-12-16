package tui

import (
	"bytes"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/input"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/render"
	"github.com/kazuph/ikesu/internal/runtime"
	"github.com/kazuph/ikesu/internal/sidebarplugin"
	"github.com/kazuph/ikesu/internal/teststate"
	"reflect"
	"testing"
)

func TestParityMobileNewTabDefaultNumberWithRealPTY(t *testing.T) {
	teststate.Lock(t)
	a := specRuntimeApp(t)
	a.exec(model.CmdNewTab{Workspace: 0})
	a.exec(model.CmdNewTab{Workspace: 0})
	a.exec(model.CmdResize{Cols: 60, Rows: 25})
	a.newTabNameDialog()
	if a.dialog == nil || a.dialog.d.Input != "4" || a.dialog.d.InputCursor != 1 || len(a.st.ActiveWorkspace().Tabs) != 3 {
		t.Fatal("the observed fourth-tab prompt must prefill 4 without creating a tab")
	}
	a.dialogKey(uv.Key{Code: uv.KeyEscape})
	if a.dialog != nil || len(a.st.ActiveWorkspace().Tabs) != 3 {
		t.Fatal("cancel must preserve the three existing real PTYs")
	}
	a.newTabNameDialog()
	a.dialogKey(uv.Key{Code: uv.KeyEnter})
	w := a.st.ActiveWorkspace()
	if a.dialog != nil || len(w.Tabs) != 4 || w.TabRef().Name != "" || a.sup.Get(a.focusedPane()) == nil {
		t.Fatal("accepting the initial number must retain the default tab label and create a real PTY")
	}
}

func TestG2MobileTapCollapseBlankCycleAndWorkspaceSelectionActualPTY(t *testing.T) {
	teststate.Lock(t)
	a := specRuntimeApp(t)
	a.effect(model.EffSpawnPane{Pane: a.focusedPane(), Cwd: a.cwd})
	a.SetSidebarConfig(config.Config{}, true)
	a.exec(model.CmdResize{Cols: 60, Rows: 30})
	a.exec(model.CmdSetSection{Index: 0, Section: model.SectionWork})
	for _, sec := range []model.Section{model.SectionNone, model.SectionFavorite, model.SectionPersonal} {
		a.exec(model.CmdNewWorkspace{Cwd: a.cwd, Section: sec})
	}
	order := []int{2, 0, 3, 1}
	if !reflect.DeepEqual(a.st.VisibleWorkspaceOrder(), order) {
		t.Fatal(a.st.VisibleWorkspaceOrder())
	}
	sw := render.MobileSwitchRect(a.st)
	sidebarEvent(a, input.KindMouseClick, sw.X+1, 1)
	if !a.mobileSwitcher {
		t.Fatal("switch button did not open")
	}
	isWork := func(r render.SidebarRow) bool { return r.Kind == render.RowSection && r.Section == model.SectionWork }
	workY := switcherRowY(t, a, isWork)
	// The switcher's first row is the sidebar's title; a tap on it is inert.
	sidebarEvent(a, input.KindMouseClick, 1, render.MobileHeaderRows)
	sidebarEvent(a, input.KindMouseRelease, 1, render.MobileHeaderRows)
	if a.st.CollapsedSections[model.SectionWork] || !a.mobileSwitcher {
		t.Fatal("list heading activated")
	}
	tapSwitcher(a, 1, workY)
	if !a.st.CollapsedSections[model.SectionWork] || !a.mobileSwitcher {
		t.Fatal("tap did not collapse")
	}
	if cards := switcherCards(a); !reflect.DeepEqual(cards, []int{2, 3, 1}) {
		t.Fatal(cards)
	}
	a.exec(model.CmdSelectWorkspace{Index: 2})
	for _, want := range []int{3, 1, 2} {
		a.cycleWorkspace(1)
		if a.st.Active != want {
			t.Fatal(a.st.Active, want)
		}
	}
	a.cycleWorkspace(-1)
	if a.st.Active != 1 {
		t.Fatal("previous wrap")
	}
	tapSwitcher(a, 1, switcherRowY(t, a, isWork))
	if a.st.CollapsedSections[model.SectionWork] {
		t.Fatal("tap did not expand")
	}
	tapSwitcher(a, 4, switcherRowY(t, a, func(r render.SidebarRow) bool { return r.Kind == render.RowWorkspace && r.Ws == 0 }))
	if a.st.Active != 0 || a.mobileSwitcher {
		t.Fatal("workspace tap did not select and close")
	}
	if a.sup.Get(a.focusedPane()) == nil {
		t.Fatal("selected workspace PTY missing")
	}
}

// switcherRowY is the screen row of the first sidebar row in the open
// switcher that matches.
func switcherRowY(t *testing.T, a *App, match func(render.SidebarRow) bool) int {
	t.Helper()
	restore := render.UseSwitcherSidebar(a.st, a.sidebarPanel(sidebarplugin.Left))
	view := a.sidebarView()
	restore()
	for _, pos := range view.Rows {
		if !pos.Right && match(pos.Row) {
			return pos.Y + render.MobileHeaderRows
		}
	}
	t.Fatal("row not in the switcher")
	return -1
}

func switcherCards(a *App) []int {
	restore := render.UseSwitcherSidebar(a.st, a.sidebarPanel(sidebarplugin.Left))
	defer restore()
	var cards []int
	for _, pos := range a.sidebarView().Rows {
		if pos.Row.Kind == render.RowWorkspace {
			cards = append(cards, pos.Row.Ws)
		}
	}
	return cards
}

// tapSwitcher is a press and release in place, as a finger tap arrives.
func tapSwitcher(a *App, x, y int) {
	sidebarEvent(a, input.KindMouseClick, x, y)
	sidebarEvent(a, input.KindMouseRelease, x, y)
}

// On a phone the space list is the switcher: tapping the space already shown
// opens its menu, as a second click on the active sidebar row does.
func TestMobileTapOnActiveSpaceOpensItsMenu(t *testing.T) {
	teststate.Lock(t)
	a := specRuntimeApp(t)
	a.SetSidebarConfig(config.Config{}, true)
	a.exec(model.CmdResize{Cols: 60, Rows: 30})
	a.exec(model.CmdNewWorkspace{Cwd: a.cwd})
	a.exec(model.CmdSelectWorkspace{Index: 0})
	tap := func(ws int) {
		sw := render.MobileSwitchRect(a.st)
		sidebarEvent(a, input.KindMouseClick, sw.X+1, 1)
		tapSwitcher(a, 4, switcherRowY(t, a, func(r render.SidebarRow) bool { return r.Kind == render.RowWorkspace && r.Ws == ws }))
	}
	tap(1)
	if a.st.Active != 1 || a.menu != nil || a.mobileSwitcher {
		t.Fatal("tap on another space did not just switch", a.st.Active, a.menu != nil)
	}
	tap(1)
	if a.st.Active != 1 || a.menu == nil || a.menu.kind != menuWorkspace || a.menu.ws != 1 || a.mobileSwitcher {
		t.Fatal("second tap on the shown space did not open its menu")
	}
	if a.menu.m.Y < render.MobileHeaderRows {
		t.Fatalf("menu opened above the tap: %+v", a.menu.m)
	}
}

// The ≡ button at the top-left opens and closes the switcher; the old
// top-right corner no longer opens it, and the open header closes it.
func TestMobileHamburgerAtTopLeftTogglesSwitcher(t *testing.T) {
	a := NewApp(model.New(t.TempDir(), 60, 30), runtime.NewSupervisor(), &bytes.Buffer{}, "")
	a.setSidebarConfig(config.Config{}, true)
	sw := render.MobileSwitchRect(a.st)
	if sw.X != 0 || sw.W != render.MobileSwitchWidth {
		t.Fatalf("switch rect %+v", sw)
	}
	sidebarEvent(a, input.KindMouseClick, a.st.Cols-2, 1)
	if a.mobileSwitcher {
		t.Fatal("the old top-right corner still opens the switcher")
	}
	sidebarEvent(a, input.KindMouseClick, sw.X+1, 0)
	if !a.mobileSwitcher {
		t.Fatal("≡ did not open the switcher")
	}
	sidebarEvent(a, input.KindMouseClick, sw.X+1, 0)
	if a.mobileSwitcher {
		t.Fatal("× in the same place did not close the switcher")
	}
	sidebarEvent(a, input.KindMouseClick, sw.X+sw.W-1, 1)
	if !a.mobileSwitcher {
		t.Fatal("the button's last column is part of the button")
	}
	sidebarEvent(a, input.KindMouseClick, sw.X+sw.W+3, 1)
	if a.mobileSwitcher {
		t.Fatal("× close under the title did not close the switcher")
	}
}

// The switcher scrolls like the sidebar and lends the sidebar its geometry
// only while it handles the event: the screen, the user's sidebar width and
// the saved preferences keep their own values.
func TestMobileSwitcherScrollsLikeTheSidebarAndKeepsGeometry(t *testing.T) {
	a := NewApp(model.New(t.TempDir(), 40, 16), runtime.NewSupervisor(), &bytes.Buffer{}, "")
	a.setSidebarConfig(config.Config{}, true)
	for i := 0; i < 8; i++ {
		a.st.Apply(model.CmdNewWorkspace{Cwd: t.TempDir(), NoFocus: true})
	}
	var saved []endpoint.ViewPreferences
	a.preferenceSave = func(p endpoint.ViewPreferences) error { saved = append(saved, p); return nil }
	before := *a.st
	sw := render.MobileSwitchRect(a.st)
	sidebarEvent(a, input.KindMouseClick, sw.X+1, 0)
	a.onMouse(input.Event{Kind: input.KindMouseWheel, Mouse: uv.Mouse{X: 5, Y: 8, Button: uv.MouseWheelDown}})
	if a.sidebarScroll == 0 {
		t.Fatal("wheel did not scroll the switcher's space list")
	}
	a.exec(model.CmdToggleSidebar{})
	if a.st.Cols != before.Cols || a.st.Rows != before.Rows || !a.st.Mobile() || a.st.SidebarSize != before.SidebarSize || a.st.SidebarMax != before.SidebarMax {
		t.Fatalf("switcher geometry leaked: %+v", a.st)
	}
	for _, p := range saved {
		if p.SidebarWidth > before.SidebarMax && before.SidebarMax > 0 || p.SidebarWidth == a.st.Cols+1 {
			t.Fatalf("switcher width saved as a preference: %+v", p)
		}
	}
}

// A space chosen in the client's composed list (in the open switcher)
// arrives as a selection and closes the switcher, as a tap on its own row does.
func TestMobileSwitcherClosesOnClientSelection(t *testing.T) {
	a := portraitApp(t)
	a.st.Apply(model.CmdNewWorkspace{Cwd: t.TempDir(), NoFocus: true})
	v := a.NewViewer(&bytes.Buffer{}, 40, 30, nil)
	v.Begin(a, 0, 0)
	v.with(a, func(ui *App) {
		ui.st.MobileWidthThreshold = 64
		ui.mobileSwitcher = true
	})
	if !v.SelectWorkspace(a, a.st.Workspaces[1].ID) {
		t.Fatal("space not found")
	}
	if v.app.mobileSwitcher {
		t.Fatal("selection kept the switcher open")
	}
}
