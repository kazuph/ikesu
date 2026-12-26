package tui

import (
	"io"
	"testing"

	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/layout"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/runtime"
)

func TestInputResumeContinuesOnlyInTheSamePane(t *testing.T) {
	at := func(workspace, tab, pane int, plain bool) InputResume {
		return InputResume{Selection: &endpoint.ViewSelection{Workspace: workspace, Tabs: map[int]int{workspace: tab}, Pane: pane}, KeyPane: pane, Plain: plain}
	}
	for name, test := range map[string]struct {
		before, after InputResume
		want          bool
	}{
		"same pane":         {at(1, 2, 3, true), at(1, 2, 3, true), true},
		"another pane":      {at(1, 2, 3, true), at(1, 2, 4, true), false},
		"another tab":       {at(1, 2, 3, true), at(1, 5, 3, true), false},
		"another workspace": {at(1, 2, 3, true), at(6, 2, 3, true), false},
		"after the prefix":  {at(1, 2, 3, false), at(1, 2, 3, true), false},
		"dialog now":        {at(1, 2, 3, true), at(1, 2, 3, false), false},
		"no pane":           {at(1, 2, -1, true), at(1, 2, -1, true), false},
		"nothing recorded":  {InputResume{}, at(1, 2, 3, true), false},
	} {
		if got := test.before.Continues(test.after); got != test.want {
			t.Errorf("%s: continues = %v, want %v", name, got, test.want)
		}
	}
}

// Keys typed for a pane, tab or space that is gone when the client returns
// must not reach the one shown instead.
func TestInputDoesNotContinueInTheReplacementPane(t *testing.T) {
	for name, closeIt := range map[string]func(*model.AppState, *endpoint.ViewSelection){
		"still there":    nil,
		"pane gone":      func(st *model.AppState, s *endpoint.ViewSelection) { st.Apply(model.CmdClosePane{Pane: s.Pane}) },
		"tab gone":       func(st *model.AppState, _ *endpoint.ViewSelection) { st.Apply(model.CmdCloseTab{Workspace: 1, Tab: 1}) },
		"workspace gone": func(st *model.AppState, _ *endpoint.ViewSelection) { st.Apply(model.CmdCloseWorkspace{Index: 1}) },
	} {
		st := model.New(t.TempDir(), 120, 40)
		st.Apply(model.CmdNewWorkspace{})
		st.Apply(model.CmdNewTab{Workspace: 1})
		st.Apply(model.CmdSplitFocused{Dir: layout.Vertical})
		app := NewApp(st, runtime.NewSupervisor(), io.Discard, "")
		before := app.NewViewer(io.Discard, 120, 40, nil).CaptureInputResume(app)
		if closeIt != nil {
			closeIt(st, before.Selection)
		}
		viewer := app.NewViewer(io.Discard, 120, 40, nil)
		viewer.RestoreSelection(app, before.Selection)
		if got := before.Continues(viewer.CaptureInputResume(app)); got != (closeIt == nil) {
			t.Errorf("%s: continues = %v", name, got)
		}
	}
}

func TestInputDoesNotContinueAfterThePrefix(t *testing.T) {
	app := NewApp(model.New(t.TempDir(), 120, 40), runtime.NewSupervisor(), io.Discard, "")
	viewer := app.NewViewer(io.Discard, 120, 40, nil)
	if !viewer.CaptureInputResume(app).Plain {
		t.Fatal("an idle pane does not take plain keys")
	}
	viewer.with(app, func(ui *App) { ui.prefix = true })
	if viewer.CaptureInputResume(app).Plain {
		t.Fatal("a key after the prefix counts as plain")
	}
}
