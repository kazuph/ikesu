package detect

import (
	"os"
	"testing"
)

// Claude Code shows a single multi-select question with the footer
// "↑/↓ to navigate · Space to toggle · Esc to cancel" and no Enter hint.
func TestClaudeMultiSelectSpaceToggleIsBlocked(t *testing.T) {
	b, err := os.ReadFile("../screenprompt/testdata/claude-multi-toggle.txt")
	if err != nil {
		t.Fatal(err)
	}
	d := Detect("claude", Input{Screen: string(b)})
	if d.State != Blocked || d.RuleID != "live_blocked_form" || !d.VisibleBlocker {
		t.Fatalf("got %+v, want visible blocked from live_blocked_form", d)
	}
	// The footer words alone, without a checkbox option row, are not a question.
	help := "Keys\n\n ↑/↓ to navigate · Space to toggle · Esc to cancel\n"
	if d := Detect("claude", Input{Screen: help}); d.State == Blocked {
		t.Fatalf("footer text alone was blocked: %+v", d)
	}
}
