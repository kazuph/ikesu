package server

import (
	"testing"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/layout"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/teststate"
)

// B6: a label spelled like a pane id ("p7", "%7", "p_7", "7") would be
// unreachable by name and silently resolve to another pane with that id.
// Such labels are rejected when set, through every rename path.
func TestPaneLabelInPaneIDFormIsRejected(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "label-id-form")
	state := s.app.State()
	for i := 0; i < 2; i++ {
		state.Apply(model.CmdSplitFocused{Dir: layout.Vertical})
	}
	for _, label := range []string{"p3", "%3", "p_3", "3", " p3 ", "+3"} {
		resp := s.paneRename("rename", api.PaneRenameParams{PaneID: "p2", Label: &label})
		if resp.Err == nil {
			t.Fatalf("pane.rename accepted id-form label %q", label)
		}
		name := label
		resp = s.agentRename("rename", api.AgentRenameParams{Target: "p2", Name: &name})
		if resp.Err == nil {
			t.Fatalf("agent.rename accepted id-form label %q", label)
		}
		if got := state.PaneLabels[2]; got != "" {
			t.Fatalf("label %q was stored: %q", label, got)
		}
		if state.Apply(model.CmdRenamePane{Pane: 2, Label: label}); state.PaneLabels[2] != "" {
			t.Fatalf("model accepted id-form label %q", label)
		}
	}
	// Ordinary labels, including ones that merely contain digits, still work.
	for _, label := range []string{"reviewer", "p3-tests", "pp3", "p0"} {
		l := label
		if resp := s.paneRename("rename", api.PaneRenameParams{PaneID: "p2", Label: &l}); resp.Err != nil {
			t.Fatalf("ordinary label %q rejected: %+v", label, resp.Err)
		}
	}
}

// B6: a pane id always names that pane. A label left over in id form (from a
// session saved before labels were checked) makes the target ambiguous
// instead of silently picking the pane with that id.
func TestLegacyIDFormLabelMakesTargetAmbiguous(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "label-id-legacy")
	state := s.app.State()
	for i := 0; i < 2; i++ {
		state.Apply(model.CmdSplitFocused{Dir: layout.Vertical})
	}
	if state.PaneLabels == nil {
		state.PaneLabels = map[model.PaneID]string{}
	}
	state.PaneLabels[2] = "p3"
	if _, err := s.resolveTarget("p3", false); err == nil || err.Code != api.ErrAmbiguous {
		t.Fatalf("p3 with a legacy label p3 on another pane resolved: %+v", err)
	}
	if target, err := s.resolveTarget("p2", false); err != nil || target.pid != 2 {
		t.Fatalf("pane id p2 did not resolve to pane 2: %+v %+v", target, err)
	}
}
