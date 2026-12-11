package screenprompt

import "testing"

func TestClaudeMultiSelectSpaceToggleParses(t *testing.T) {
	p := Parse("claude", fixture(t, "claude-multi-toggle"))
	if p == nil || !p.Params.MultiSelect || !p.SpaceToggle || !p.Params.AllowText {
		t.Fatalf("prompt = %+v", p)
	}
	if len(p.Params.Options) != 3 || p.TextID != "4" || p.Progress < 0 || p.Items[p.Progress] != "progress" {
		t.Fatalf("options=%d text=%q items=%v", len(p.Params.Options), p.TextID, p.Items)
	}
	if q := Parse("claude", fixture(t, "claude-multi-wide")); q == nil || q.SpaceToggle {
		t.Fatal("tabbed questions keep number-key toggles")
	}
}
