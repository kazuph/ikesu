package screenprompt

import (
	"strings"
	"testing"
)

// A numbered list in a finished reply has Claude's message box under it; the
// same list in a question does not.
func TestNumberedReplyAboveInputBoxIsNotAPrompt(t *testing.T) {
	t.Parallel()
	const rule = "────────────────────────────────"
	list := []string{"  Which one?", "", "  1. Red", "  2. Blue", ""}
	for name, box := range map[string][]string{
		"empty":      {rule, "❯ ", rule, "  ? for shortcuts"},
		"draft":      {rule, "❯ make it red", rule},
		"long draft": {rule, "❯ make it red", "  and larger", rule},
	} {
		if p := Parse("claude", append(append([]string{}, list...), box...)); p != nil {
			t.Errorf("%s: read as a prompt: %q %v", name, p.Params.Title, p.Params.Options)
		}
	}
	question := strings.Split(rule+"\n Which one?\n\n❯ 1. Red\n  2. Blue\n  3. Type something.\n"+rule+"\n  4. Chat about this\n\nEnter to select · ↑/↓ to navigate · Esc to cancel", "\n")
	if p := Parse("claude", question); p == nil || len(p.Params.Options) != 2 {
		t.Fatalf("question not read: %+v", p)
	}
}
