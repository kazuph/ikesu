package client

import (
	"os"
	"testing"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/kazuph/ikesu/internal/input"
	"github.com/kazuph/ikesu/internal/machine"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/render"
	"github.com/kazuph/ikesu/internal/tui"
)

// A click on the composed list's "↓ check" line scrolls the list to the
// hidden space that waits for the human without sending input to a machine.
func TestMachineSidebarCheckLineClickScrolls(t *testing.T) {
	out, err := os.CreateTemp(t.TempDir(), "viewer")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()

	state := model.New(t.TempDir(), 120, 30)
	for i := 0; i < 12; i++ {
		state.Apply(model.CmdNewWorkspace{Name: "ws", Section: model.SectionPersonal, NoFocus: true})
	}
	// The list opens at the active space; start from the top one.
	state.Apply(model.CmdSelectWorkspace{Index: 1})
	last := state.Workspaces[len(state.Workspaces)-1]
	snapshot := &render.Input{State: state, Panes: map[int]*render.PaneSnap{
		last.Tabs[0].Layout.Focused(): {Status: render.StatusGlyph{Key: "blocked", Rune: "●", Color: render.Red}},
	}}
	m := &machineClient{
		active:   "local",
		order:    []string{"local", "remote"},
		out:      out,
		settings: &localSettings{},
		size:     tui.Winsize{Cols: 120, Rows: 30},
		endpoints: map[string]*managedEndpoint{
			"local":  {profile: machine.Profile{ID: "local", Enabled: true}, snapshot: snapshot},
			"remote": {profile: machine.Profile{ID: "remote", Enabled: true}, snapshot: snapshot},
		},
	}
	if err := m.paint(); err != nil {
		t.Fatal(err)
	}
	var check *render.MachineHit
	for i := range m.sidebar.Hits {
		if m.sidebar.Hits[i].Check {
			check = &m.sidebar.Hits[i]
		}
	}
	if check == nil || check.Scroll <= 0 {
		t.Fatalf("no ↓ check line for the hidden blocked space: %+v", check)
	}
	want := check.Scroll
	click := uv.Mouse{X: check.Rect.X + 3, Y: check.Rect.Y, Button: uv.MouseLeft}
	if err := m.input(input.Event{Kind: input.KindMouseClick, Mouse: click}); err != nil {
		t.Fatal(err)
	}
	if err := m.input(input.Event{Kind: input.KindMouseRelease, Mouse: click}); err != nil {
		t.Fatal(err)
	}
	if m.sidebar.Scroll != min(want, m.sidebar.MaxScroll) || m.sidebar.Scroll == 0 {
		t.Fatalf("Scroll=%d, want %d", m.sidebar.Scroll, want)
	}
	shown := false
	for _, h := range m.sidebar.Hits {
		if h.Machine == "local" && h.Row.Kind == render.RowWorkspace && h.Row.Ws == len(state.Workspaces)-1 {
			shown = true
		}
	}
	if !shown {
		t.Fatal("the blocked space is still hidden after the click")
	}
}
