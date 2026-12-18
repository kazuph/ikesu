package tui

import (
	"bytes"
	"testing"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/kazuph/ikesu/internal/input"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/render"
	"github.com/kazuph/ikesu/internal/runtime"
)

func TestViewerFocusAcknowledgmentCannotReleaseNewerKeys(t *testing.T) {
	app := NewApp(model.New(t.TempDir(), 80, 24), runtime.NewSupervisor(), &bytes.Buffer{}, "")
	viewer := app.NewViewer(&bytes.Buffer{}, 80, 24, nil)
	viewer.with(app, func(ui *App) { viewer.onInput(ui, input.Event{Kind: input.KindFocus}) })
	old := viewer.FocusEpoch()
	viewer.with(app, func(ui *App) {
		viewer.onInput(ui, input.Event{Kind: input.KindFocus})
		viewer.onInput(ui, input.Event{Kind: input.KindKey, Key: uv.Key{Code: 'x', Text: "x"}})
	})
	current := viewer.FocusEpoch()
	if current == old || len(viewer.heldKeys) != 1 {
		t.Fatal("new focus did not hold input")
	}
	viewer.Rendered(app, render.Output{}, old)
	if !viewer.AwaitingFocusRender() || len(viewer.heldKeys) != 1 {
		t.Fatal("stale frame released input")
	}
	viewer.Rendered(app, render.Output{}, current)
	if viewer.AwaitingFocusRender() || len(viewer.heldKeys) != 0 {
		t.Fatal("current frame failed to release input")
	}
	viewer.with(app, func(ui *App) {
		viewer.onInput(ui, input.Event{Kind: input.KindFocus})
		viewer.onInput(ui, input.Event{Kind: input.KindKey, Key: uv.Key{Code: 'y', Text: "y"}})
	})
	viewer.focusUntil = time.Now().Add(-time.Nanosecond)
	viewer.Tick(app)
	if viewer.AwaitingFocusRender() || len(viewer.heldKeys) != 0 {
		t.Fatal("deadline failed to release input")
	}
}

func TestViewerInputReceiptWaitsForFramingAndFocusDelivery(t *testing.T) {
	app := NewApp(model.New(t.TempDir(), 80, 24), runtime.NewSupervisor(), &bytes.Buffer{}, "")
	viewer := app.NewViewer(&bytes.Buffer{}, 80, 24, nil)
	viewer.Input(app, []byte("\x1b["))
	viewer.RecordInput(app, 1)
	if viewer.ProcessedInput() != 0 {
		t.Fatal("incomplete sequence acknowledged")
	}
	viewer.Input(app, []byte("9u"))
	viewer.RecordInput(app, 2)
	if viewer.ProcessedInput() != 2 {
		t.Fatal("complete input not acknowledged")
	}
	viewer.Input(app, []byte("\x1b[I\x02"))
	viewer.RecordInput(app, 3)
	if viewer.ProcessedInput() != 2 {
		t.Fatal("focus-held prefix acknowledged before delivery")
	}
	viewer.Rendered(app, render.Output{}, viewer.FocusEpoch())
	if viewer.ProcessedInput() != 3 || !viewer.app.prefix {
		t.Fatal("receipt did not follow actual prefix delivery")
	}
}

// viewerActive is the space the viewer shows (it keeps its own selection).
func viewerActive(app *App, viewer *Viewer) int {
	active := -1
	viewer.with(app, func(ui *App) { active = ui.st.Active })
	return active
}

// A key the display client named an action for waits with the keys held
// for a focus return, so it cannot overtake one typed before it.
func TestViewerActionKeyWaitsBehindHeldKeys(t *testing.T) {
	app := NewApp(model.New(t.TempDir(), 80, 24), runtime.NewSupervisor(), &bytes.Buffer{}, "")
	app.exec(model.CmdNewWorkspace{Name: "second", Cwd: app.cwd})
	app.exec(model.CmdSelectWorkspace{Index: 0})
	viewer := app.NewViewer(&bytes.Buffer{}, 80, 24, nil)
	viewer.Input(app, []byte("\x1b[I"))
	viewer.Input(app, []byte("x"))
	viewer.InputAction(app, []byte("\x1b[50;9u"), nil, "switch_workspace", 1)
	if viewerActive(app, viewer) != 0 || len(viewer.heldKeys) != 2 {
		t.Fatalf("the action key did not wait: active %d held %d", viewerActive(app, viewer), len(viewer.heldKeys))
	}
	viewer.Rendered(app, render.Output{}, viewer.FocusEpoch())
	if viewerActive(app, viewer) != 1 {
		t.Fatal("the held action key did not run")
	}
}

// After the prefix the key is the prefix's: the named action does not run.
func TestViewerActionKeyAfterPrefixIsThePrefixs(t *testing.T) {
	app := NewApp(model.New(t.TempDir(), 80, 24), runtime.NewSupervisor(), &bytes.Buffer{}, "")
	app.exec(model.CmdNewWorkspace{Name: "second", Cwd: app.cwd})
	app.exec(model.CmdSelectWorkspace{Index: 0})
	viewer := app.NewViewer(&bytes.Buffer{}, 80, 24, nil)
	viewer.Input(app, []byte("\x02"))
	viewer.InputAction(app, []byte("\x1b[50;9u"), nil, "switch_workspace", 1)
	if viewerActive(app, viewer) != 0 {
		t.Fatal("the named action ran after the prefix")
	}
	viewer.InputAction(app, []byte("\x1b[50;9u"), nil, "switch_workspace", 1)
	if viewerActive(app, viewer) != 1 {
		t.Fatal("the named action did not run without the prefix")
	}
}

// Even after focusUntil expires before Tick runs, queued heldKeys flush first
// so a named action cannot overtake a held prefix or character.
func TestViewerActionDoesNotOvertakeExpiredHeldKeys(t *testing.T) {
	app := NewApp(model.New(t.TempDir(), 80, 24), runtime.NewSupervisor(), &bytes.Buffer{}, "")
	app.exec(model.CmdNewWorkspace{Name: "second", Cwd: app.cwd})
	app.exec(model.CmdSelectWorkspace{Index: 0})
	viewer := app.NewViewer(&bytes.Buffer{}, 80, 24, nil)
	viewer.Input(app, []byte("\x1b[I")) // focus gain starts hold
	viewer.Input(app, []byte("\x02"))   // prefix held
	// Expire deadline without calling Tick yet.
	viewer.focusUntil = time.Now().Add(-time.Second)
	viewer.InputAction(app, []byte("\x1b[50;9u"), nil, "switch_workspace", 1)
	if viewerActive(app, viewer) != 0 {
		t.Fatal("switch_workspace overtook expired held prefix")
	}
}
