package core

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
)

// The panel and the Android app read the dialog spec: grouped options carry the
// group, the button text and the pulldown text; others keep their old JSON.
func TestBuildDialogSpecCarriesOptionGroups(t *testing.T) {
	button := "任せる（このスペースの http-write）"
	d := api.Decision{DecisionID: "d1", Kind: "command_guard", Title: "確認", Status: "pending", Options: []api.DecisionOption{
		{ID: "approve", Label: "承認", Role: "approve"},
		{ID: api.GuardSpace1h, Label: "1時間" + button, Role: "approve", Group: api.GuardSpaceGroup, GroupLabel: button},
		{ID: api.GuardSpace24h, Label: "24時間" + button, Role: "approve", Group: api.GuardSpaceGroup, GroupLabel: button},
		{ID: "reject", Label: "却下", Role: "reject"},
	}}
	spec := BuildDialogSpec(d, Machine{ID: "local"}, 0, time.Minute, time.Unix(1700000000, 0))
	want := []SpecOption{
		{ID: "approve", Label: "承認"},
		{ID: api.GuardSpace1h, Label: "1時間" + button, Group: "space", GroupLabel: button, ChoiceLabel: "1時間"},
		{ID: api.GuardSpace24h, Label: "24時間" + button, Group: "space", GroupLabel: button, ChoiceLabel: "24時間"},
		{ID: "reject", Label: "却下"},
	}
	if len(spec.Options) != len(want) {
		t.Fatalf("options: %+v", spec.Options)
	}
	for i := range want {
		if spec.Options[i] != want[i] {
			t.Fatalf("option %d: %+v want %+v", i, spec.Options[i], want[i])
		}
	}
	data, err := json.Marshal(spec.Options)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `{"id":"approve","label":"承認","description":"","preview":"","preview_unavailable":false}`) ||
		!strings.Contains(string(data), `"group":"space","group_label":"`+button+`","choice_label":"1時間"`) {
		t.Fatalf("spec options JSON: %s", data)
	}
}
