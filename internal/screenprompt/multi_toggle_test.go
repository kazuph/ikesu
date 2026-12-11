package screenprompt

import (
	"strings"
	"testing"
)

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
	// A footer drawn over two lines still names Space as the toggle.
	var split []string
	for _, line := range fixture(t, "claude-multi-toggle") {
		if strings.Contains(line, "Space to toggle") {
			split = append(split, " ↑/↓ to navigate · Space to toggle", " Esc to cancel")
			continue
		}
		split = append(split, line)
	}
	if q := Parse("claude", split); q == nil || !q.SpaceToggle {
		t.Fatalf("split footer: %+v", q)
	}
	// An option description that mentions Space is not the footer.
	wide := strings.Split(strings.Replace(strings.Join(fixture(t, "claude-multi-wide"), "\n"), "A concise overview.", "Use Space to toggle this setting.", 1), "\n")
	if q := Parse("claude", wide); q == nil || q.SpaceToggle || q.Progress < 0 || len(q.Params.Options) != 2 {
		t.Fatalf("description read as footer: %+v", q)
	}
}
