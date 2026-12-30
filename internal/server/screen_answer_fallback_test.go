package server

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/screenprompt"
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
	// The next server finds the question still open and shows it again.
	next := f.create(t, `["`+f.id+`","tool",0]`)
	if next.DecisionID == "" || next.DecisionID == d.DecisionID || next.Status != "pending" {
		t.Fatalf("the open question is not shown again: %+v", next)
	}
}

func TestTypedAnswerIsNotLeftToTheNextServer(t *testing.T) {
	teststate.Lock(t)
	f := newReview2Fixture(t)
	d := f.asked(t)
	if r := answerScreen(f.s, d, "1", nil); r.Err != nil {
		t.Fatal(r.Err)
	}
	waitPromptCondition(t, func() bool { return f.typed(t) == "1" })
	f.s.app.Do(f.s.stopDecisions)
	if got := mailedAnswers(t, f.s); len(got) != 0 {
		t.Fatalf("mail %q", got)
	}
}

// A repeated answer to a cancelled question is known from the store, as after
// a restart, and the record tells a failed delivery.
func TestAnswerMailIsKnownFromTheStore(t *testing.T) {
	teststate.Lock(t)
	f := newReview2Fixture(t)
	d := f.create(t, "")
	f.s.app.Do(func() { f.s.cancelScreenPrompt(f.s.screenPrompts.watches[1]) })
	for range 2 {
		if r := answerScreen(f.s, d, "1", nil); r.Err != nil {
			t.Fatal(r.Err)
		}
		f.s.app.Do(func() { f.s.screenPrompts.mailed = nil })
	}
	if got := mailedAnswers(t, f.s); len(got) != 1 {
		t.Fatalf("mail %q", got)
	}
	f.s.app.Do(func() { f.s.sup.Kill(1) })
	if r := answerScreen(f.s, d, "2", nil); r.Err != nil {
		t.Fatal(r.Err)
	}
	got, err := f.s.store.Decision(d.DecisionID)
	if err != nil || got.Delivery == nil || got.Delivery.Status != "failed" || got.Delivery.Reason == "" {
		t.Fatal(got.Delivery, err)
	}
}

// A question restored from the last server has no watch while it is gone.
func TestRestoredQuestionGoneFromTheScreenCloses(t *testing.T) {
	teststate.Lock(t)
	f := newReview2Fixture(t)
	d := f.asked(t)
	paintScreen(f.pane, "⏺ Going on.")
	f.s.app.Do(func() {
		f.s.app.SetReported(1, "claude", "idle")
		f.s.screenPrompts.watches = nil
		f.s.screenPrompts.claudeRestore = map[string]int{d.DecisionID: 1}
	})
	scanScreen(f.s)
	if got, err := f.s.store.Decision(d.DecisionID); err != nil || got.Status != "pending" {
		t.Fatal("closed at once", got, err)
	}
	f.s.app.Do(func() { f.s.screenPrompts.claudeRestoreGone[d.DecisionID] = time.Now().Add(-claudeGoneAfter) })
	waitPromptCondition(t, func() bool { // a read of the transcript may be under way
		scanScreen(f.s)
		got, err := f.s.store.Decision(d.DecisionID)
		return err == nil && got.Status == "cancelled"
	})
}

// Codex: keys that failed are not left waiting for its transcript.
func TestCodexAnswerInterruptedOnItsQuestionIsTypedAgain(t *testing.T) {
	s, pane, _, keys := codexRolloutTerminal(t)
	d := screenRecord(t, s)
	s.app.Do(func() {
		choice := d.Options[0].ID
		got, err := s.store.AnswerDecision(api.DecisionAnswerParams{DecisionID: d.DecisionID, OptionID: &choice}, time.Now())
		if err != nil {
			t.Error(err)
			return
		}
		pane.RecordExternalInput()
		s.startScreenAnswer(1, s.screenPrompts.watches[1], *got.Answer)
	})
	waitPromptCondition(t, func() bool { b, _ := os.ReadFile(keys); return len(b) > 0 })
}

func TestClosedConfirmationStillRefusesAnUnknownOption(t *testing.T) {
	teststate.Lock(t)
	s, _, _ := screenTerminal(t, "claude-permission", "claude")
	scanScreen(s)
	d := screenRecord(t, s)
	s.app.Do(func() { s.cancelScreenPrompt(s.screenPrompts.watches[1]) })
	if r := answerScreen(s, d, "no such option", nil); r.Err == nil {
		t.Fatal("unknown option accepted")
	}
}

func TestRetypedAnswerIsNotLeftToTheNextServer(t *testing.T) {
	teststate.Lock(t)
	f := newReview2Fixture(t)
	d := f.asked(t)
	f.pane.RecordExternalInput()
	if r := answerScreen(f.s, d, "1", nil); r.Err != nil {
		t.Fatal(r.Err)
	}
	f.s.app.Do(func() {
		// The last key is accepted, its callback has not run yet.
		f.s.screenPrompts.retrying[d.DecisionID].w.keysSent.Store(true)
		f.s.stopDecisions()
	})
	if got := mailedAnswers(t, f.s); len(got) != 0 {
		t.Fatalf("mail %q", got)
	}
}

// The question goes away after its free input was opened: neither the text nor
// Enter may reach what the screen shows then.
func TestFreeInputStopsWhenTheQuestionChanges(t *testing.T) {
	for _, after := range []string{"3", "3自由な回答"} {
		t.Run(after, func(t *testing.T) {
			teststate.Lock(t)
			f := newReview2Fixture(t)
			d := f.create(t, "")
			text := "自由な回答"
			done := make(chan api.Response, 1)
			go func() { done <- answerScreen(f.s, d, "", &text) }()
			waitPromptCondition(t, func() bool { return f.typed(t) == after })
			paintScreen(f.pane, strings.ReplaceAll(f.picture, d.Title, "A completely different question?"))
			if r := <-done; r.Err != nil {
				t.Fatal(r.Err)
			}
			if got := f.typed(t); got != after {
				t.Fatalf("typed %q into another question", got)
			}
		})
	}
}

// A second answer replaces the first one while that still waits, so that the
// first cannot lose the conversation it is bound to.
func TestLaterAnswerReplacesAWaitingCodexAnswer(t *testing.T) {
	s, pane, _, _ := codexRolloutTerminal(t)
	d := screenRecord(t, s)
	paintScreen(pane, "Working (esc to interrupt)")
	for _, id := range []string{d.Options[0].ID, d.Options[1].ID} { // no mail worker: both would wait
		if r := answerScreen(s, d, id, nil); r.Err != nil {
			t.Fatal(r.Err)
		}
	}
	waiting, err := s.store.PendingForAgentCreationOrder("p1")
	if err != nil || len(waiting) != 1 || !strings.HasSuffix(waiting[0].Body, d.Options[1].Label) {
		t.Fatalf("waiting %+v %v", waiting, err)
	}
}

// The real screen of an open free input, before and after text is typed into it.
func TestOpenFreeInputIsStillItsQuestion(t *testing.T) {
	for _, name := range []string{"claude-ask-tabs-writein-wide", "claude-ask-tabs-writein-narrow"} {
		open := screenpromptLines(t, name)
		typed := screenprompt.ParseWithTextID("claude", open, "")
		if typed == nil || !typed.TextOpen {
			t.Fatal(name, typed)
		}
		var before []string
		for _, line := range open {
			if i := strings.Index(line, typed.TextID+". "); i >= 0 {
				line = strings.Repeat(" ", i) + typed.TextID + ". Type something else"
			}
			before = append(before, line)
		}
		closed := screenprompt.Parse("claude", before)
		if closed == nil {
			t.Fatal(name, before)
		}
		if err := stillAsks(closed, screenprompt.ParseWithTextID("claude", open, closed.TextID)); err != nil {
			t.Error(name, err)
		}
	}
}
