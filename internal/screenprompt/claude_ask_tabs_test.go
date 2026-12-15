package screenprompt

import (
	"strings"
	"testing"
)

// Claude Code 2.1.347 asks several questions under a tab bar
// "Ask  Color ✔   Size   Submit" (captured 2026-12-15 in 120x40, 80x30
// resized to 60, and 49x47 panes). Each question is its own decision in the
// flow, and the review screen is the flow's final Submit.
func TestClaudeAskTabsQuestions(t *testing.T) {
	for _, tc := range []struct {
		fixture, label, title string
		question, total       int
		options               []string
		multi                 bool
		cursor                int
	}{
		{"claude-ask-tabs-wide-q1", "質問 1/2 Color", "Which color do you want?", 0, 2, []string{"Red", "Blue"}, false, 0},
		{"claude-ask-tabs-narrow-q1", "質問 1/2 Color", "Which color do you want?", 0, 2, []string{"Red", "Blue"}, false, 0},
		{"claude-ask-tabs-mid60-q1", "質問 1/2 色", "どの色にしますか？", 0, 2, []string{"Red", "Blue"}, false, 0},
		{"claude-ask-tabs-wide-q2", "質問 2/2 Size", "Which size do you want?", 1, 2, []string{"Small", "Large"}, false, 0},
		{"claude-ask-tabs-narrow-q2", "質問 2/2 Size", "Which size do you want?", 1, 2, []string{"Small", "Large"}, false, 0},
		// Opened again from the review: the earlier answer is "Large ✔".
		{"claude-ask-tabs-wide-back", "質問 2/2 Size", "Which size do you want?", 1, 2, []string{"Small", "Large"}, false, 1},
		// The narrow tab bar wraps "Submit" onto the next row.
		{"claude-ask-tabs-4q-narrow-multi", "質問 2/4 Toppings", "Which toppings?", 1, 4, []string{"Nuts", "Honey", "Cream"}, true, 0},
		{"claude-ask-tabs-4q-wide-multi", "質問 2/4 Toppings", "Which toppings?", 1, 4, []string{"Nuts", "Honey", "Cream"}, true, 0},
		// Checking a box already marks the tab ✔ before Next.
		{"claude-ask-tabs-4q-narrow-multi-toggled", "質問 2/4 Toppings", "Which toppings?", 1, 4, []string{"Nuts", "Honey", "Cream"}, true, 2},
		// Long headers wrap the tab bar onto 3 and 5 rows (35 and 26 columns).
		{"claude-ask-tabs-3rows-q1", "質問 1/4 Architecture", "Is the architecture fine?", 0, 4, []string{"Yes", "No"}, false, 0},
		{"claude-ask-tabs-3rows-q2", "質問 2/4 Integrations", "Are the integrations fine?", 1, 4, []string{"Yes", "No"}, false, 0},
		{"claude-ask-tabs-5rows-q2", "質問 2/4 Integrations", "", 1, 4, []string{"Yes", "No"}, false, 0},
		// The header scrolled into the rows above the visible screen.
		{"claude-ask-tabs-scrolled-detection", "質問 1/2 Plan", "", 0, 2, []string{"Safe", "Fast"}, false, 0},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			p := Parse("claude", fixture(t, tc.fixture))
			if p == nil {
				t.Fatal("not parsed")
			}
			if p.Params.Kind != "agent_prompt" || p.Params.QuestionLabel == nil || *p.Params.QuestionLabel != tc.label || p.Question != tc.question || p.Total != tc.total || p.Final {
				t.Fatalf("label=%v question=%d/%d final=%v %+v", p.Params.QuestionLabel, p.Question, p.Total, p.Final, p.Params)
			}
			if tc.title != "" && p.Params.Title != tc.title {
				t.Fatalf("title=%q", p.Params.Title)
			}
			if strings.Contains(p.Params.Title, "Submit") || strings.Contains(p.Params.Title, "Ask") {
				t.Fatalf("tab bar leaked into the question: %q", p.Params.Title)
			}
			var labels []string
			for _, o := range p.Params.Options {
				labels = append(labels, o.Label)
			}
			if strings.Join(labels, ",") != strings.Join(tc.options, ",") || !p.Params.AllowText || p.Params.MultiSelect != tc.multi || p.Cursor != tc.cursor {
				t.Fatalf("options=%v allowText=%v multi=%v cursor=%d", labels, p.Params.AllowText, p.Params.MultiSelect, p.Cursor)
			}
			if tc.multi && (!p.SpaceToggle || p.Progress < 0) {
				t.Fatalf("multi-select controls: space=%v progress=%d", p.SpaceToggle, p.Progress)
			}
			if len(strings.Split(p.Flow, "\x00")) != tc.total || strings.Contains(p.Flow, "✔") {
				t.Fatalf("flow=%q", p.Flow)
			}
		})
	}
}

func TestClaudeAskTabsReviewIsFinal(t *testing.T) {
	for _, name := range []string{"claude-ask-tabs-wide-submit", "claude-ask-tabs-narrow-submit", "claude-ask-tabs-4q-narrow-submit", "claude-ask-tabs-narrow-submit-stale"} {
		t.Run(name, func(t *testing.T) {
			p := Parse("claude", fixture(t, name))
			if p == nil || !p.Final || p.Question != -1 || p.Flow == "" || p.Params.QuestionLabel == nil || *p.Params.QuestionLabel != "最終確認" {
				t.Fatalf("%+v", p)
			}
		})
	}
	// The same flow from its first question to its review.
	q1 := Parse("claude", fixture(t, "claude-ask-tabs-wide-q1"))
	review := Parse("claude", fixture(t, "claude-ask-tabs-wide-submit"))
	if q1.Flow != review.Flow || q1.Flow != "Color\x00Size" {
		t.Fatalf("flow %q vs %q", q1.Flow, review.Flow)
	}
}

// Checking boxes and answering other tabs change only the tab bar's ✔ marks;
// the question keeps its identity while ikesu delivers the answer.
func TestClaudeAskTabsIdentityIgnoresTabMarks(t *testing.T) {
	a := Parse("claude", fixture(t, "claude-ask-tabs-4q-narrow-multi"))
	b := Parse("claude", fixture(t, "claude-ask-tabs-4q-narrow-multi-toggled"))
	if a.Signature() != b.Signature() || !b.Checked["1"] || !b.Checked["3"] || b.Checked["2"] {
		t.Fatalf("signature changed or checks lost: %v", b.Checked)
	}
}

// Writing an answer in "Type something else" shows the text in that row and
// the editor footer, wrapped in a narrow pane. The text is not an option.
func TestClaudeAskTabsWriteIn(t *testing.T) {
	for _, name := range []string{"claude-ask-tabs-writein-wide", "claude-ask-tabs-writein-narrow"} {
		t.Run(name, func(t *testing.T) {
			p := Parse("claude", fixture(t, name))
			if p == nil || !p.TextOpen || p.TextID != "3" || len(p.Params.Options) != 2 || p.Question != 0 || p.Total != 2 {
				t.Fatalf("%+v", p)
			}
			for _, o := range p.Params.Options {
				if strings.Contains(o.Label, "hello") {
					t.Fatalf("typed text became an option: %+v", p.Params.Options)
				}
			}
		})
	}
}

// Only a complete tab bar ending in Submit is an Ask; other rows starting
// with "Ask" stay question text.
func TestClaudeAskTabsNeedSubmit(t *testing.T) {
	screen := strings.Join(fixture(t, "claude-ask-tabs-wide-q1"), "\n")
	for _, changed := range []string{
		strings.Replace(screen, "Ask  Color   Size   Submit", "Ask  Color   Size", 1),
		strings.Replace(screen, "Ask  Color   Size   Submit", "Asked  Color   Size   Submit", 1),
	} {
		p := Parse("claude", strings.Split(changed, "\n"))
		if p == nil || p.Flow != "" || p.Params.QuestionLabel != nil {
			t.Fatalf("%+v", p)
		}
	}
}
