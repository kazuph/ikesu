package server

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/teststate"
)

func mailedAnswers(t *testing.T, s *Server) (bodies []string) {
	t.Helper()
	history, err := s.store.History("default", nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range history {
		bodies = append(bodies, m.Body)
	}
	return bodies
}

// 2026-12-31: a question asked again word for word after a restart was
// answered, but its notice stayed: the two could not be told apart by words.
func TestQuestionAskedTwiceClosesWhenAnswered(t *testing.T) {
	teststate.Lock(t)
	f := newReview2Fixture(t)
	d := f.asked(t)
	before := time.Now()
	f.transcript(t, f.recorded(t, d, "first", before), f.result("first", before), f.recorded(t, d, "tool", before), f.result("tool", time.Now()))
	paintScreen(f.pane, "⏺ Going on.")
	waitPromptCondition(t, func() bool {
		scanScreen(f.s)
		got, err := f.s.store.Decision(d.DecisionID)
		return err == nil && got.Status == "cancelled"
	})
}

// A question that is gone from the screen while its agent went on is over even
// if the transcript never says so.
func TestQuestionGoneFromAWorkingAgentCloses(t *testing.T) {
	teststate.Lock(t)
	f := newReview2Fixture(t)
	d := f.asked(t)
	paintScreen(f.pane, "⏺ Going on.")
	f.s.app.Do(func() { f.s.app.SetReported(1, "claude", "idle") })
	for range 3 {
		scanScreen(f.s)
	}
	if got, err := f.s.store.Decision(d.DecisionID); err != nil || got.Status != "pending" {
		t.Fatal("closed at once", got, err)
	}
	f.s.app.Do(func() { f.s.screenPrompts.watches[1].goneSince = time.Now().Add(-claudeGoneAfter) })
	scanScreen(f.s)
	if got, err := f.s.store.Decision(d.DecisionID); err != nil || got.Status != "cancelled" {
		t.Fatal(got, err)
	}
}

func TestAnswerToAClosedQuestionIsMailed(t *testing.T) {
	for _, closed := range []string{"screen", "cancelled", "expired"} {
		t.Run(closed, func(t *testing.T) {
			teststate.Lock(t)
			f := newReview2Fixture(t)
			startCodexMail(t, f.s)
			d := f.create(t, "")
			paintScreen(f.pane, "⏺ Going on.")
			f.s.app.Do(func() {
				f.s.app.SetReported(1, "claude", "idle")
				switch closed {
				case "cancelled":
					f.s.cancelScreenPrompt(f.s.screenPrompts.watches[1])
				case "expired":
					f.s.cancelScreenPrompt(f.s.screenPrompts.watches[1])
					ms := uint64(1)
					params := f.s.screenPrompts.watches[1].prompt.Params
					params.Origin, params.TimeoutMS = d.Origin, &ms
					var err error
					if d, err = f.s.store.CreateDecision(params, time.Now().Add(-time.Second)); err != nil {
						t.Error(err)
					}
				}
			})
			want := "さっきの質問『" + d.Title + "』への回答：Plain"
			for range 2 { // a repeated answer is sent once
				r := answerScreen(f.s, d, "1", nil)
				if r.Err != nil {
					t.Fatal(r.Err)
				}
				var got api.DecisionResult
				if err := json.Unmarshal(r.Result, &got); err != nil || closed == "screen" && got.Decision.Status != "answered" {
					t.Fatal(got, err)
				}
			}
			waitPromptCondition(t, func() bool { return f.typed(t) == want+"\r" })
			if got := mailedAnswers(t, f.s); len(got) != 1 || got[0] != want {
				t.Fatalf("mail %q", got)
			}
		})
	}
}

// Someone typed in the pane a moment ago: the answer waits for quiet and is
// then typed into its question.
func TestAnswerWaitsForAQuietPane(t *testing.T) {
	teststate.Lock(t)
	f := newReview2Fixture(t)
	d := f.asked(t)
	f.pane.RecordExternalInput()
	if r := answerScreen(f.s, d, "1", nil); r.Err != nil || f.typed(t) != "" {
		t.Fatal(r, f.typed(t))
	}
	waitPromptCondition(t, func() bool { return f.typed(t) == "1" })
	if got := mailedAnswers(t, f.s); len(got) != 0 {
		t.Fatalf("mail %q", got)
	}
}

// A half-drawn question is waited for, and answered once it is whole again.
func TestAnswerWaitsForAHalfDrawnQuestion(t *testing.T) {
	teststate.Lock(t)
	f := newReview2Fixture(t)
	d := f.asked(t)
	paintScreen(f.pane, f.picture[strings.Index(f.picture, "❯ 1."):])
	if r := answerScreen(f.s, d, "1", nil); r.Err != nil || f.typed(t) != "" {
		t.Fatal(r, f.typed(t))
	}
	paintScreen(f.pane, f.picture)
	waitPromptCondition(t, func() bool { return f.typed(t) == "1" })
}

// A question that takes no keys is closed, and then the answer is sent.
func TestAnswerClosesAQuestionItCannotTypeInto(t *testing.T) {
	teststate.Lock(t)
	s, p, input := screenTerminal(t, "claude-ask-tabs-writein-wide", "claude")
	scanScreen(s)
	d := screenRecord(t, s)
	if r := answerScreen(s, d, "1", nil); r.Err != nil {
		t.Fatal(r.Err)
	}
	s.app.Do(func() { // the wait itself is covered above
		s.screenPrompts.retrying[d.DecisionID].started = time.Now().Add(-answerRetryFor)
	})
	waitPromptCondition(t, func() bool { b, _ := os.ReadFile(input); return string(b) == "\x1b" })
	if got := mailedAnswers(t, s); len(got) != 0 {
		t.Fatalf("mailed while the question is open: %q", got)
	}
	paintScreen(p, "⏺ Going on.")
	waitPromptCondition(t, func() bool { return len(mailedAnswers(t, s)) == 1 })
	if got := mailedAnswers(t, s)[0]; !strings.HasSuffix(got, "への回答："+d.Options[0].Label) {
		t.Fatalf("mail %q", got)
	}
}

// An approval must never become words, and its lost screen is no error.
func TestLatePermissionIsNeitherTypedNorMailed(t *testing.T) {
	teststate.Lock(t)
	s, p, input := screenTerminal(t, "claude-permission", "claude")
	scanScreen(s)
	d := screenRecord(t, s)
	paintScreen(p, "⏺ Going on.")
	if r := answerScreen(s, d, d.Options[0].ID, nil); r.Err != nil {
		t.Fatal(r.Err)
	}
	if got, err := s.store.Decision(d.DecisionID); err != nil || got.Status != "cancelled" {
		t.Fatal(got, err)
	}
	if b, _ := os.ReadFile(input); len(b) != 0 || len(mailedAnswers(t, s)) != 0 {
		t.Fatalf("typed %q, mail %q", b, mailedAnswers(t, s))
	}
}

// An accepted answer survives a server that stops before typing it.
func TestUntypedAnswerIsLeftToTheNextServer(t *testing.T) {
	teststate.Lock(t)
	f := newReview2Fixture(t)
	d := f.asked(t)
	f.pane.RecordExternalInput()
	if r := answerScreen(f.s, d, "1", nil); r.Err != nil {
		t.Fatal(r.Err)
	}
	f.s.app.Do(f.s.stopDecisions)
	if got := mailedAnswers(t, f.s); len(got) != 1 || f.typed(t) != "" {
		t.Fatalf("mail %q, typed %q", got, f.typed(t))
	}
}
