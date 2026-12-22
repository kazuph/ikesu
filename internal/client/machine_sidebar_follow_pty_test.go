package client

import (
	"testing"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/render"
)

// ⌘J down and ⌘K back up through more spaces than the list holds keeps the
// selected card on screen, against real servers and shell PTYs.
func TestMachineCycleKeepsSelectedSpaceShown(t *testing.T) {
	t.Parallel()
	h := newRightMachineHarness(t)
	m := h.m
	e := m.endpoints["local"]
	const extra = 24
	before := len(e.snapshot.State.Workspaces)
	for range extra {
		h.api("local", api.MethodWorkspaceCreate, map[string]any{"focus": false})
	}
	h.until("the new spaces", func() bool { return len(e.snapshot.State.Workspaces) == before+extra })
	cfg, err := config.Decode([]byte("onboarding=false\n[keys]\nnext_workspace='cmd+j'\nprevious_workspace='cmd+k'\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.connection.enqueue(msg{Type: "view_config", Config: &cfg}); err != nil {
		t.Fatal(err)
	}
	h.until("the bindings", func() bool {
		return workspaceCycleDirection(e.snapshot.SidebarConfig, cycleKey('j').Key) == 1
	})
	deepest := 0
	press := func(key rune, times int) {
		t.Helper()
		for i := range times {
			if err := m.input(cycleKey(key)); err != nil {
				t.Fatal(err)
			}
			h.until("the switch", func() bool { return m.pending == nil })
			if err := m.paint(); err != nil {
				t.Fatal(err)
			}
			deepest = max(deepest, m.sidebar.Scroll)
			if m.headingFocus != nil {
				continue
			}
			state := m.endpoints[m.active].snapshot.State
			want, shown := state.ActiveWorkspace().ID, false
			for _, hit := range m.sidebar.Hits {
				shown = shown || !hit.Right && hit.Machine == m.active && hit.Row.Kind == render.RowWorkspace && hit.Workspace == want
			}
			if !shown {
				t.Fatalf("⌘%c press %d selected s%d on %s, which is not on screen (scroll %d of %d)", key, i+1, want, m.active, m.sidebar.Scroll, m.sidebar.MaxScroll)
			}
		}
	}
	press('j', before+extra+2)
	press('k', before+extra+2)
	if deepest == 0 {
		t.Fatal("the list never had to scroll")
	}
}
