package server

import (
	"os"
	"testing"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/screenprompt"
	"github.com/kazuph/ikesu/internal/session"
	"github.com/kazuph/ikesu/internal/teststate"
)

// A Claude Code 2.1.347 Ask of two questions in a 49-column pane (screens
// captured 2026-12-15): each question becomes a decision, the answers go to
// the pane as number keys, and the review screen is submitted once both are
// answered through ikesu.
func TestScreenClaudeAskTabsFlow(t *testing.T) {
	teststate.Lock(t)
	s, p, input := screenTerminal(t, "claude-ask-tabs-narrow-q1", "claude")
	scanScreen(s)
	first := screenRecord(t, s)
	assertAskTabsDecision(t, first, "質問 1/2 Color", "Which color do you want?", "Red", "Blue")
	if resp := answerScreen(s, first, "1", nil); resp.Err != nil {
		t.Fatal(resp.Err)
	}
	waitPromptCondition(t, func() bool { keys, _ := os.ReadFile(input); return string(keys) == "1" })

	paintScreen(p, screenDialog(t, "claude-ask-tabs-narrow-q2"))
	waitPromptCondition(t, func() bool {
		scanScreen(s)
		var id string
		s.app.Do(func() {
			if w := s.screenPrompts.watches[1]; w != nil {
				id = w.decisionID
			}
		})
		return id != "" && id != first.DecisionID
	})
	second := screenRecord(t, s)
	assertAskTabsDecision(t, second, "質問 2/2 Size", "Which size do you want?", "Small", "Large")
	if resp := answerScreen(s, second, "2", nil); resp.Err != nil {
		t.Fatal(resp.Err)
	}
	waitPromptCondition(t, func() bool { keys, _ := os.ReadFile(input); return string(keys) == "12" })
	waitPromptCondition(t, func() bool {
		answered := false
		s.app.Do(func() {
			f := s.screenPrompts.flows[1]
			answered = f != nil && f.answered[0] && f.answered[1] && !f.delivering
		})
		return answered
	})

	paintScreen(p, screenDialog(t, "claude-ask-tabs-narrow-submit"))
	waitPromptCondition(t, func() bool {
		scanScreen(s)
		keys, _ := os.ReadFile(input)
		return string(keys) == "12\r"
	})
	all, err := s.store.Decisions("")
	if err != nil || len(all) != 2 {
		t.Fatalf("the review became a decision: %d %v", len(all), err)
	}
}

func assertAskTabsDecision(t *testing.T, d api.Decision, label, title string, options ...string) {
	t.Helper()
	if d.Kind != "agent_prompt" || d.QuestionLabel == nil || *d.QuestionLabel != label || d.Title != title || !d.AllowText || d.MultiSelect || len(d.Options) != len(options) {
		t.Fatalf("%+v", d)
	}
	for i, o := range d.Options {
		if o.Label != options[i] {
			t.Fatalf("option %d = %q, want %q", i, o.Label, options[i])
		}
	}
}

// While the pane is writing an answer in "Type something else", a number key
// would be typed into that answer: the choice is refused and stays pending.
func TestScreenClaudeAskTabsWriteInRefusesChoice(t *testing.T) {
	teststate.Lock(t)
	s, _, input := screenTerminal(t, "claude-ask-tabs-writein-wide", "claude")
	scanScreen(s)
	d := screenRecord(t, s)
	resp := answerScreen(s, d, "1", nil)
	if resp.Err == nil || resp.Err.Code != "screen_prompt_unsupported" {
		t.Fatal(resp)
	}
	if got, err := s.store.Decision(d.DecisionID); err != nil || got.Status != "pending" {
		t.Fatal(got, err)
	}
	if keys, _ := os.ReadFile(input); len(keys) != 0 {
		t.Fatalf("keys sent: %q", keys)
	}
}

// Claude Code 2.1.347 writes the AskUserQuestion call to the transcript before
// it is answered (observed 2026-12-15), one entry per question. Each screen
// must pick its own question, or the decision waits for the transcript
// deadline and then shows the screen text.
func TestClaudeAskTabsMatchTranscriptQuestions(t *testing.T) {
	questions := []session.ClaudeQuestion{
		{ToolID: "toolu_1", Index: 0, Header: "Color", Question: "Which color do you want?", Options: []session.ClaudeQuestionOption{{Label: "Red", Description: "Choose red."}, {Label: "Blue", Description: "Choose blue."}}},
		{ToolID: "toolu_1", Index: 1, Header: "Size", Question: "Which size do you want?", Options: []session.ClaudeQuestionOption{{Label: "Small", Description: "Choose small."}, {Label: "Large", Description: "Choose large."}}},
	}
	for want, name := range []string{"claude-ask-tabs-narrow-q1", "claude-ask-tabs-narrow-q2"} {
		p := screenprompt.Parse("claude", screenpromptLines(t, name))
		match, unverified, resolved := chooseClaudeQuestion(p, questions)
		if match == nil || match.Index != want || unverified || resolved {
			t.Fatalf("%s: match=%+v unverified=%v resolved=%v", name, match, unverified, resolved)
		}
	}
}
