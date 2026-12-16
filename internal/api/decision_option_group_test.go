package api

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

// The space grants offer 1h・3h・6h・12h・24h; the 12h and 24h IDs are kept so
// answers from UIs that predate the shorter durations still work.
func TestGuardSpaceDurationEveryOption(t *testing.T) {
	want := map[string]time.Duration{
		"space_1h": time.Hour, "space_3h": 3 * time.Hour, "space_6h": 6 * time.Hour,
		"space_12h": 12 * time.Hour, "space_24h": 24 * time.Hour,
	}
	var ids []string
	for id, d := range want {
		if got := GuardSpaceDuration(id); got != d {
			t.Errorf("GuardSpaceDuration(%q)=%v want %v", id, got, d)
		}
		ids = append(ids, id)
	}
	if !slices.Equal(GuardSpaceOptions, []string{"space_1h", "space_3h", "space_6h", "space_12h", "space_24h"}) {
		t.Fatalf("GuardSpaceOptions=%v", GuardSpaceOptions)
	}
	for _, id := range []string{"", "approve", "day_allow", "reject", "space_2h", "space_48h", "space_"} {
		if GuardSpaceDuration(id) != 0 {
			t.Errorf("GuardSpaceDuration(%q) is not 0", id)
		}
	}
}

func TestDecisionOptionGroupJSONAndChoiceLabel(t *testing.T) {
	plain, err := json.Marshal(DecisionOption{ID: "approve", Label: "承認", Role: "approve"})
	if err != nil {
		t.Fatal(err)
	}
	if string(plain) != `{"id":"approve","label":"承認","role":"approve"}` {
		t.Fatalf("an ungrouped option gained fields: %s", plain)
	}
	grouped := DecisionOption{ID: GuardSpace3h, Label: "3時間任せる（このスペースの rm）", Role: "approve", Group: "space", GroupLabel: "任せる（このスペースの rm）"}
	data, err := json.Marshal(grouped)
	if err != nil {
		t.Fatal(err)
	}
	var back DecisionOption
	if err := json.Unmarshal(data, &back); err != nil || back != grouped {
		t.Fatalf("round trip %s: %+v %v", data, back, err)
	}
	for _, tc := range []struct {
		option DecisionOption
		want   string
	}{
		{grouped, "3時間"},
		{DecisionOption{Label: "承認"}, "承認"},
		{DecisionOption{Label: "1時間任せる", Group: "space"}, "1時間任せる"},
		{DecisionOption{Label: "1時間任せる", Group: "space", GroupLabel: "別の文"}, "1時間任せる"},
		{DecisionOption{Label: "任せる", Group: "space", GroupLabel: "任せる"}, "任せる"},
	} {
		if got := tc.option.ChoiceLabel(); got != tc.want {
			t.Errorf("ChoiceLabel(%+v)=%q want %q", tc.option, got, tc.want)
		}
	}
}

func TestDecisionOptionSlots(t *testing.T) {
	o := func(id, group string) DecisionOption { return DecisionOption{ID: id, Group: group} }
	for _, tc := range []struct {
		options []DecisionOption
		want    [][]int
	}{
		{nil, nil},
		{[]DecisionOption{o("a", ""), o("b", "")}, [][]int{{0}, {1}}},
		{[]DecisionOption{o("approve", ""), o("1h", "space"), o("3h", "space"), o("6h", "space"), o("12h", "space"), o("24h", "space"), o("reject", "")},
			[][]int{{0}, {1, 2, 3, 4, 5}, {6}}},
		// Members apart still form one slot at the first member's place.
		{[]DecisionOption{o("x1", "x"), o("a", ""), o("y1", "y"), o("x2", "x")}, [][]int{{0, 3}, {1}, {2}}},
	} {
		if got := DecisionOptionSlots(tc.options); !slices.EqualFunc(got, tc.want, slices.Equal) {
			t.Errorf("DecisionOptionSlots=%v want %v", got, tc.want)
		}
	}
}
