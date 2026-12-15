package detect

import (
	"os"
	"strings"
	"testing"
)

func TestClaudeNarrowRealQuestionIsBlocked(t *testing.T) {
	b, err := os.ReadFile("../screenprompt/testdata/claude-multi-narrow.txt")
	if err != nil {
		t.Fatal(err)
	}
	d := Detect("claude", Input{Screen: string(b)})
	if d.State != Blocked || d.RuleID != "live_blocked_form" {
		t.Fatal(d)
	}
	if m := manifestFor("claude"); m.version != "2026.12.15.2" {
		t.Fatal(m.version)
	}
}

func TestClaudeCapturedMCPConfirmationIsBlocked(t *testing.T) {
	for _, cursor := range []string{"accept", "decline"} {
		t.Run(cursor, func(t *testing.T) {
			data, err := os.ReadFile("../screenprompt/testdata/claude-mcp-" + cursor + ".txt")
			if err != nil {
				t.Fatal(err)
			}
			d := Detect("claude", Input{Screen: string(data)})
			if d.State != Blocked || d.RuleID != "mcp_elicitation_prompt" {
				t.Fatal(d)
			}
		})
	}
}

func TestClaudeCompleteFooterAcceptsWhitespaceWrapOnly(t *testing.T) {
	base := "Question?\n──────────\n❯ 1. First\n  2. Second\n──────────\n"
	for _, footer := range []string{"Enter to select · Tab/Arrow keys to navigate · Esc to cancel", "Enter to select · ↑/↓ to navigate · Esc to cancel", "Enter to confirm · Esc to cancel"} {
		for at, r := range footer {
			if r != ' ' {
				continue
			}
			wrapped := footer[:at] + "\n" + footer[at+1:]
			d := Detect("claude", Input{Screen: base + wrapped + "\n"})
			if d.State != Blocked || d.RuleID != "live_blocked_form" {
				t.Fatalf("footer=%q: %+v", wrapped, d)
			}
		}
	}
	for _, footer := range []string{
		"Enter to select · Tab/Arrow keys to navigate · Esc to\n",
		"Enter to select · Tab/Arrow keys to navigate\nThe prose mentions esc to\nUnrelated prose has cancel here",
		"The text quotes Enter to select · Tab/Arrow keys to navigate · Esc to\ncancel as an example",
		"Enter to select · Tab/Arrow keys to navi\ngate · Esc to\ncancel",
	} {
		d := Detect("claude", Input{Screen: base + footer + "\n"})
		if d.State != Idle {
			t.Fatalf("partial/prose=%q: %+v", footer, d)
		}
	}
	// The existing one-line rule also accepts footer controls with extra hints.
	d := Detect("claude", Input{Screen: base + strings.Join([]string{"Enter to select", "↑/↓ to navigate", "n to add notes", "Esc to cancel"}, " · ")})
	if d.State != Blocked {
		t.Fatal(d)
	}
}

func TestClaudeAskSubmitFooter(t *testing.T) {
	b, err := os.ReadFile("../screenprompt/testdata/claude-ask-edit.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, screen := range []string{string(b), strings.Replace(string(b), " · ctrl+g", "\n · ctrl+g", 1), strings.Replace(string(b), " · ctrl+g to edit in Vim", "", 1)} {
		if d := Detect("claude", Input{Screen: screen}); d.State != Blocked || !d.VisibleBlocker {
			t.Fatalf("missed Ask: %+v", d)
		}
	}
	for _, screen := range []string{strings.Replace(string(b), "Ask · 送付先", "Help", 1), string(b) + "\n❯ next prompt", strings.Replace(string(b), "esc to cancel", "", 1)} {
		if d := Detect("claude", Input{Screen: screen}); d.State == Blocked {
			t.Fatalf("stale or incomplete Ask: %+v", d)
		}
	}
}

// Claude Code 2.1.347 asks several questions under a tab bar
// "Ask  Color ✔   Size   Submit". The footer loses its hints as the pane
// narrows ("enter to select · esc to cancel" at 49 columns, captured
// 2026-12-15), which no earlier rule accepted, so no decision was made.
func TestClaudeAskTabsAreBlocked(t *testing.T) {
	for _, name := range []string{
		"claude-ask-tabs-wide-q1", "claude-ask-tabs-wide-q2", "claude-ask-tabs-wide-back", "claude-ask-tabs-wide-submit",
		"claude-ask-tabs-narrow-q1", "claude-ask-tabs-narrow-q2", "claude-ask-tabs-narrow-submit", "claude-ask-tabs-narrow-submit-stale",
		"claude-ask-tabs-mid60-q1", "claude-ask-tabs-4q-narrow-multi", "claude-ask-tabs-4q-narrow-multi-toggled",
		"claude-ask-tabs-4q-wide-multi", "claude-ask-tabs-4q-narrow-submit", "claude-ask-tabs-writein-wide",
		"claude-ask-tabs-writein-narrow", "claude-ask-tabs-scrolled-detection",
		// A single Ask in a narrow pane has the same short footer.
		"claude-ask-single-narrow",
		// Long headers wrap the tab bar onto 2, 3 and 5 rows (49, 35 and 26
		// columns); at 26 columns the footer is only "esc to cancel".
		"claude-ask-tabs-2rows-long-q1", "claude-ask-tabs-3rows-q1", "claude-ask-tabs-3rows-q2",
		"claude-ask-tabs-5rows-q2", "claude-ask-tabs-scrolled-q2",
	} {
		t.Run(name, func(t *testing.T) {
			b, err := os.ReadFile("../screenprompt/testdata/" + name + ".txt")
			if err != nil {
				t.Fatal(err)
			}
			if d := Detect("claude", Input{Screen: string(b)}); d.State != Blocked || d.RuleID != "live_blocked_form" || !d.VisibleBlocker {
				t.Fatalf("%+v", d)
			}
		})
	}
}

// The short footer alone is not a question: the screen still needs the Ask
// header or a complete tab bar, a first option, and the footer at the end.
func TestClaudeAskTabsShortFooterNeedsTheAsk(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile("../screenprompt/testdata/" + name + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	q1, single := read("claude-ask-tabs-narrow-q1"), read("claude-ask-single-narrow")
	wrapped, tall := read("claude-ask-tabs-4q-narrow-multi"), read("claude-ask-tabs-5rows-q2")
	for _, screen := range []string{
		strings.Replace(tall, "Ask  Architecture", "Help  Architecture", 1),
		strings.Replace(tall, "\n   Submit\n", "\n\n", 1),
		strings.Replace(tall, "esc to cancel", "", 1),
		tall + "\n❯ next prompt",
		strings.Replace(q1, "Ask  Color", "Help  Color", 1),
		strings.Replace(q1, "Size   Submit", "Size", 1),
		strings.Replace(wrapped, "\n   Submit\n", "\n\n", 1),
		strings.Replace(single, "Ask · Color", "Help · Color", 1),
		q1 + "\n❯ next prompt",
		strings.Replace(q1, "esc to cancel", "", 1),
		strings.Replace(q1, "1. Red", "Red", 1),
		// Only the scrolled tail is visible: the header is not on screen.
		read("claude-ask-tabs-scrolled-visible"),
	} {
		if d := Detect("claude", Input{Screen: screen}); d.State == Blocked {
			t.Fatalf("not a live Ask: %+v\n%s", d, screen)
		}
	}
}

// A reviewer's 49-column probe: tabs that wrap onto three rows.
func TestClaudeAskTabsWrappedOntoThreeRows(t *testing.T) {
	screen := strings.Join([]string{
		"─────────────────────────────────────────────────",
		"  Ask  Architecture ✔   Deployment",
		"   Monitoring   Rollback",
		"   Submit",
		"",
		"  Is the deployment fine?",
		"  ❯ 1. Yes",
		"    2. No",
		"    3. Type something else",
		"",
		"  enter to select · esc to cancel",
	}, "\n")
	if d := Detect("claude", Input{Screen: screen}); d.State != Blocked || d.RuleID != "live_blocked_form" {
		t.Fatalf("%+v", d)
	}
}
