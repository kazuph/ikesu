package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/kazuph/ikesu/internal/input"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/render"
)

func TestOyagoiNavigatorSectionOrderReview(t *testing.T) {
	a, _ := worktreeApp(t)
	for i := 0; i < 3; i++ {
		a.st.Apply(model.CmdNewWorkspace{Cwd: t.TempDir(), NoFocus: true})
	}
	a.st.Workspaces[2].Section = model.SectionWork
	a.st.Workspaces[3].Section = model.SectionFavorite
	a.oyagoiWorkspace = a.st.Workspaces[1].ID
	a.oyagoiGeneration = a.st.Workspaces[1].Generation
	a.navigator = &navigatorView{}
	rows, _ := a.navigatorRows()
	var order []int
	for _, r := range rows {
		if r.Pane == -1 {
			order = append(order, r.Workspace)
		}
	}
	if fmt.Sprint(order) != "[1 3 2 0]" {
		t.Fatalf("navigator order: %v", order)
	}
}

func TestOyagoiReusedNumberIsNotProjectedInMobileOrNavigator(t *testing.T) {
	a, _ := worktreeApp(t)
	a.st.Apply(model.CmdNewWorkspace{Cwd: t.TempDir(), NoFocus: true})
	ws := a.st.Workspaces[1]
	a.oyagoiWorkspace, a.oyagoiGeneration = ws.ID, ws.Generation
	ws.Generation = "different-generation"
	// The narrow switcher is the regular sidebar: HQ comes only from the
	// client's composed machine list, never from this number.
	a.st.Cols, a.st.Rows, a.st.MobileWidthThreshold = 40, 30, 60
	out := render.Compose(render.Input{State: a.st, ServerUI: true, MobileSwitcher: true, MobileOyagoi: a.oyagoiWorkspace, MobileOyagoiGeneration: a.oyagoiGeneration})
	for y := 0; y < out.Frame.H; y++ {
		line := ""
		for x := 0; x < out.Frame.W; x++ {
			line += out.Frame.Cell(x, y).Content
		}
		if strings.Contains(line, "HQ") {
			t.Fatal("reused number displayed as HQ in mobile")
		}
	}
	a.navigator = &navigatorView{}
	rows, _ := a.navigatorRows()
	for _, row := range rows {
		if strings.Contains(row.Name, "🎏 HQ") {
			t.Fatal("reused number displayed as HQ in navigator")
		}
	}
}

func TestOyagoiNavigatorMovesWorkspaceAndKeepsSelectionTarget(t *testing.T) {
	a, _ := worktreeApp(t)
	a.st.Apply(model.CmdNewWorkspace{Cwd: t.TempDir(), NoFocus: true})
	want := a.st.Workspaces[1].ID
	a.oyagoiWorkspace = want
	a.oyagoiGeneration = a.st.Workspaces[1].Generation
	a.navigator = &navigatorView{}
	rows, _ := a.navigatorRows()
	if len(rows) == 0 || rows[0].Workspace != 1 || !strings.Contains(rows[0].Name, "🎏 HQ") {
		t.Fatalf("HQ not first: %+v", rows)
	}
	a.navigator.selected = 0
	a.navigatorSelect()
	if a.st.ActiveWorkspace().ID != want {
		t.Fatal("navigator selected a different workspace")
	}
}

func TestOyagoiMobileTapSelectsOtherMachine(t *testing.T) {
	a, _ := worktreeApp(t)
	a.st.Cols, a.st.Rows = 40, 35
	a.st.MobileWidthThreshold = 60
	a.mobileSwitcher = true
	a.oyagoiForeignName, a.oyagoiForeignOnline = "remote · mini", true
	var action string
	a.machineRequest = func(s string) error { action = s; return nil }
	// The switcher is the regular sidebar. The other machine's HQ is a row of
	// the client's composed list, which selects it there; this endpoint's
	// rows are its own sidebar's, and a tap on its title asks for nothing.
	sidebarEvent(a, input.KindMouseClick, 4, render.MobileHeaderRows)
	sidebarEvent(a, input.KindMouseRelease, 4, render.MobileHeaderRows)
	if action != "" || !a.mobileSwitcher {
		t.Fatalf("action=%q open=%v", action, a.mobileSwitcher)
	}
}

func TestOyagoiWorkspaceCycleIncludesCollapsedOriginalSection(t *testing.T) {
	a, _ := worktreeApp(t)
	a.st.Apply(model.CmdNewWorkspace{Cwd: t.TempDir(), NoFocus: true})
	a.st.Workspaces[1].Section = model.SectionFavorite
	a.st.CollapsedSections = map[model.Section]bool{model.SectionFavorite: true}
	a.oyagoiWorkspace = a.st.Workspaces[1].ID
	a.oyagoiGeneration = a.st.Workspaces[1].Generation
	a.cycleWorkspace(-1)
	if a.st.ActiveWorkspace().ID != a.oyagoiWorkspace {
		t.Fatal("HQ omitted from previous workspace")
	}
}

func TestCollapsedOyagoiExcludedFromVisibleWorkspaceOrder(t *testing.T) {
	a, _ := worktreeApp(t)
	for i := 0; i < 2; i++ {
		a.st.Apply(model.CmdNewWorkspace{Cwd: t.TempDir(), NoFocus: true})
	}
	a.st.Workspaces[1].Section = model.SectionFavorite
	a.oyagoiWorkspace, a.oyagoiGeneration = a.st.Workspaces[1].ID, a.st.Workspaces[1].Generation
	for _, sectionCollapsed := range []bool{false, true} {
		a.st.CollapsedSections = map[model.Section]bool{model.SectionFavorite: sectionCollapsed}
		for _, collapsed := range []bool{false, true, false} {
			a.oyagoiCollapsed = collapsed
			order := a.visibleWorkspaceOrder()
			want := "[1 0 2]"
			if collapsed {
				want = "[0 2]"
			}
			if fmt.Sprint(order) != want {
				t.Fatalf("section collapsed=%v HQ collapsed=%v: got %v want %s", sectionCollapsed, collapsed, order, want)
			}
		}
	}
}

func TestOyagoiNavigatorSelectsOtherMachine(t *testing.T) {
	a, _ := worktreeApp(t)
	var action string
	a.machineRequest = func(s string) error { action = s; return nil }
	a.oyagoiForeignName, a.oyagoiForeignOnline = "remote HQ · mini", true
	a.navigator = &navigatorView{}
	rows, _ := a.navigatorRows()
	if len(rows) == 0 || rows[0].Pane != -3 || !strings.Contains(rows[0].Name, "remote HQ") {
		t.Fatalf("foreign HQ absent: %+v", rows)
	}
	a.navigatorSelect()
	if action != "oyagoi:select" {
		t.Fatalf("selection action = %q", action)
	}
}
