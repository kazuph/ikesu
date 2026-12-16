package tui

import (
	"io"
	"testing"

	"github.com/kazuph/ikesu/internal/model"
)

// Ikesu.app's screen gives the right sidebar's columns to the panes while its
// browser is open for the displayed space; a plain terminal on the same
// session keeps the sidebar. Closing the browser brings it back.
func TestBrowserBesideHidesRightSidebarOnlyForTheAppScreen(t *testing.T) {
	a := portraitApp(t)
	desktop := a.NewViewer(io.Discard, 160, 40, nil)
	desktop.SetBrowserBeside(true)
	desktop.Begin(a, 0, 0)
	plain := a.NewViewer(io.Discard, 160, 40, nil)
	plain.Begin(a, 0, 0)
	if got := viewerAreas(a, desktop); got.right == 0 {
		t.Fatalf("right sidebar missing before the browser: %+v", got)
	}
	id := a.st.Workspaces[0].ID
	a.SetBrowserOpen(map[int]bool{id: true})
	got := viewerAreas(a, desktop)
	if got.right != 0 || got.panes != got.cols-got.left {
		t.Fatalf("browser open: the panes did not take the right sidebar: %+v", got)
	}
	if other := viewerAreas(a, plain); other.right == 0 {
		t.Fatalf("plain terminal lost its right sidebar: %+v", other)
	}
	// The toggle key still shows it on the app's screen.
	desktop.with(a, func(ui *App) { _ = ui.exec(model.CmdToggleRightSidebar{}) })
	if got := viewerAreas(a, desktop); got.right == 0 {
		t.Fatalf("toggle did not show the right sidebar: %+v", got)
	}
	a.SetBrowserOpen(nil)
	a.SetBrowserOpen(map[int]bool{id: true})
	if got := viewerAreas(a, desktop); got.right != 0 {
		t.Fatalf("reopened browser kept the earlier toggle: %+v", got)
	}
	a.SetBrowserOpen(nil)
	if got := viewerAreas(a, desktop); got.right == 0 || got.panes != got.cols-got.left-got.right {
		t.Fatalf("closed browser did not bring the right sidebar back: %+v", got)
	}
}
