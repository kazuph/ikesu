package client

import (
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/render"
)

// The space grants' durations share one Group: the approval screen shows them
// as one numbered row (任せる with the hours, ←→ to change, 1時間 first), so 却下
// keeps its number and Enter answers with the chosen duration's id.
func TestGuardApprovalGroupedSpaceDurationsAreOneRow(t *testing.T) {
	button := "任せる（このスペースの http-write）"
	options := []api.DecisionOption{{ID: "approve", Label: "承認", Role: "approve"}}
	for i, id := range api.GuardSpaceOptions {
		hours := []string{"1時間", "3時間", "6時間", "12時間", "24時間"}[i]
		options = append(options, api.DecisionOption{ID: id, Label: hours + button, Role: "approve", Group: api.GuardSpaceGroup, GroupLabel: button})
	}
	options = append(options, api.DecisionOption{ID: "reject", Label: "却下", Role: "reject"})
	var state approvalState
	state.update(&endpoint.DecisionProjection{BootID: "a", Revision: 1, Pending: []api.Decision{{
		DecisionID: "d1", Kind: "command_guard", Status: "pending", AllowText: true, Origin: &api.DecisionOrigin{PaneID: "p1"}, Options: options,
	}}}, "p1", time.Unix(100, 0), time.Time{})
	paint := func() string {
		in := render.Input{State: model.New(t.TempDir(), 120, 40)}
		state.overlay(&in)
		return strings.Join(in.Approval.Lines, "\n")
	}
	text := paint()
	for _, want := range []string{" 1  承認", " 2  " + button + "  ◀ 1時間 ▶", " 3  却下", "select ↑↓ 1-3", "hours ←→"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "12時間"+button) || strings.Contains(text, " 4  ") {
		t.Fatalf("durations shown as separate rows:\n%s", text)
	}
	// ←→ do nothing until the grouped row is selected.
	if state.moveChoice(1) || state.selected != "" {
		t.Fatalf("moveChoice without a selection: %q", state.selected)
	}
	state.selectOption(2)
	if state.selected != api.GuardSpace1h {
		t.Fatalf("the grouped row does not default to 1h: %q", state.selected)
	}
	for _, step := range []struct {
		move int
		want string
	}{{1, api.GuardSpace3h}, {1, api.GuardSpace6h}, {1, api.GuardSpace12h}, {1, api.GuardSpace24h}, {1, api.GuardSpace24h}, {-1, api.GuardSpace12h}} {
		state.moveChoice(step.move)
		if state.selected != step.want {
			t.Fatalf("after %+d: %q want %q", step.move, state.selected, step.want)
		}
	}
	if text := paint(); !strings.Contains(text, button+"  ◀ 12時間 ▶") {
		t.Fatalf("chosen hours not shown:\n%s", text)
	}
	// Pressing 2 again keeps the chosen hours; the reject note stays off.
	state.selectOption(2)
	if state.selected != api.GuardSpace12h || state.selectedReject() {
		t.Fatalf("re-selecting the row: %q", state.selected)
	}
	answer := state.answer()
	if answer == nil || answer.OptionID == nil || *answer.OptionID != api.GuardSpace12h {
		t.Fatalf("answer=%+v", answer)
	}
	// ↑↓ move by row: down from the group is 却下, up from 却下 is the group at its default.
	state.moveSelection(1)
	if state.selected != "reject" {
		t.Fatalf("down from the group: %q", state.selected)
	}
	state.moveSelection(-1)
	if state.selected != api.GuardSpace1h {
		t.Fatalf("up to the group: %q", state.selected)
	}
	state.moveSelection(-1)
	if state.selected != "approve" || state.moveChoice(1) || state.selected != "approve" {
		t.Fatalf("←→ on an ungrouped row changed it: %q", state.selected)
	}
	state.selectOption(3)
	if state.selected != "reject" || !state.selectedReject() {
		t.Fatalf("却下 is not the third row: %q", state.selected)
	}
}
