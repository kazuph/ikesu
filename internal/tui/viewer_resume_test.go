package tui

import (
	"io"
	"testing"

	"github.com/kazuph/ikesu/internal/layout"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/render"
	"github.com/kazuph/ikesu/internal/runtime"
)

// Text has a pane only while nothing else takes the keys.
func TestInputTargetOnlyWhilePlainTextReachesAPane(t *testing.T) {
	st := model.New(t.TempDir(), 120, 40)
	st.Apply(model.CmdSplitFocused{Dir: layout.Vertical})
	app := NewApp(st, runtime.NewSupervisor(), io.Discard, "")
	viewer := app.NewViewer(io.Discard, 120, 40, nil)
	first := viewer.InputTarget(app)
	if first == nil || first.Pane != st.FocusedPane() || first.Workspace != st.ActiveWorkspace().ID {
		t.Fatalf("target of an idle view = %+v", first)
	}
	for name, change := range map[string]func(*App) (undo func()){
		"prefix":         func(a *App) func() { a.prefix = true; return func() { a.prefix = false } },
		"menu":           func(a *App) func() { a.menu = &uiMenu{}; return func() { a.menu = nil } },
		"dialog":         func(a *App) func() { a.dialog = &uiDialog{}; return func() { a.dialog = nil } },
		"settings":       func(a *App) func() { a.settings = &render.Settings{}; return func() { a.settings = nil } },
		"navigator":      func(a *App) func() { a.navigator = &navigatorView{}; return func() { a.navigator = nil } },
		"copy mode":      func(a *App) func() { a.cm = &copyMode{}; return func() { a.cm = nil } },
		"resize mode":    func(a *App) func() { a.resizeMode = true; return func() { a.resizeMode = false } },
		"navigate mode":  func(a *App) func() { a.workspaceNavigate = true; return func() { a.workspaceNavigate = false } },
		"heading":        func(a *App) func() { a.sidebarHeadingFocus = "x"; return func() { a.sidebarHeadingFocus = "" } },
		"half an escape": func(a *App) func() { a.fr.Push([]byte("\x1b[")); return func() { a.fr.FlushTimeout() } },
		"phone switcher": func(a *App) func() {
			width := a.st.MobileWidthThreshold
			a.mobileSwitcher, a.st.MobileWidthThreshold = true, a.st.Cols
			return func() { a.mobileSwitcher, a.st.MobileWidthThreshold = false, width }
		},
	} {
		viewer.with(app, func(ui *App) {
			undo := change(ui)
			if got := ui.inputTarget(); got != nil {
				t.Errorf("%s: text would reach pane %d", name, got.Pane)
			}
			undo()
		})
	}
	if again := viewer.InputTarget(app); again == nil || *again != *first {
		t.Fatalf("target after all of them = %+v, want %+v", again, first)
	}
	// Another display moves the focus both share.
	st.Apply(model.CmdClosePane{Pane: first.Pane})
	if after := viewer.InputTarget(app); after == nil || *after == *first {
		t.Fatalf("target after the pane closed = %+v", after)
	}
}
