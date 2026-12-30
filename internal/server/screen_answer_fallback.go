package server

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/dispatch"
	"github.com/kazuph/ikesu/internal/screenprompt"
)

// An answer a person gave is never refused because of the state of the pane
// (2026-12-31 decision of the user). One that cannot be typed into its question
// is tried again, and then sent to the pane as a message, as ikesu send does.
const (
	answerRetryEvery = 500 * time.Millisecond
	// answerRetryFor outlasts the quiet period after someone types in the pane.
	answerRetryFor = 5 * time.Second
	// answerRetryLimit ends the wait for someone who keeps typing in the pane.
	answerRetryLimit = time.Minute
	answerRetypes    = 2
	answerEscapes    = 3
	answerEscapeWait = time.Second
)

// answerRetry is an accepted answer that has not reached its question yet.
type answerRetry struct {
	pid       int
	w         *screenPromptWatch
	started   time.Time
	types     int
	escapes   int
	escapedAt time.Time
}

// answerTakesMail reports whether the answer still means something as a
// message. An approval does not: words must never stand for the permission of
// a command, a tool or an MCP server.
func answerTakesMail(d api.Decision) bool {
	o := d.Origin
	if d.QuestionLabel != nil && *d.QuestionLabel == screenprompt.FinalLabel {
		return false // submits the screen it is on, and says nothing elsewhere
	}
	return (d.Kind == "agent_prompt" || d.Kind == "ask") && o != nil && o.Tool == "" && !o.OutsidePane &&
		(o.Machine == "" || o.Machine == "local") && dispatch.IsGlobalPaneID(o.PaneID)
}

// sameAnswer reports a repeated answer, such as after a lost reply.
func sameAnswer(d api.Decision, p api.DecisionAnswerParams) bool {
	if d.Status != "answered" || d.Answer == nil || !screenOrigin(d) {
		return false
	}
	a, err := dispatch.ValidateDecisionAnswer(d, p)
	if err != nil {
		return false
	}
	text := func(a api.DecisionAnswer) string {
		if a.Text == nil {
			return ""
		}
		return *a.Text
	}
	return slices.Equal(answerOptionIDs(a), answerOptionIDs(*d.Answer)) && text(a) == text(*d.Answer)
}

func answerOptionIDs(a api.DecisionAnswer) []string {
	if len(a.OptionIDs) == 0 && a.OptionID != nil {
		return []string{*a.OptionID}
	}
	return a.OptionIDs
}

// answerResolved takes an answer to a question that was closed before it came.
func (s *Server) answerResolved(d api.Decision, p api.DecisionAnswerParams) (api.Decision, bool, error) {
	if d.Status == "pending" || !screenOrigin(d) && (d.Kind != "ask" || d.Status == "answered") {
		return d, false, nil // the one answer of an "ask" went to the command that waits
	}
	answer, err := dispatch.ValidateDecisionAnswer(d, p)
	if err != nil {
		return d, true, err
	}
	if !answerTakesMail(d) {
		// Its screen is gone: the state of the decision says that nothing took the answer.
		if d.Status != "answered" {
			s.app.ShowToast("回答は届いていません", "確認画面はもう閉じています", "info", 0)
		}
		return d, true, nil
	}
	d, err = s.mailAnswer(d, answer, nil)
	return d, true, err
}

// answerLater accepts an answer that cannot be typed now. handled is false for
// one that is wrong in itself and not for the state of the screen.
func (s *Server) answerLater(d api.Decision, p api.DecisionAnswerParams, refusal error) (_ api.Decision, handled bool, _ error) {
	if !screenOrigin(d) {
		return d, false, nil
	}
	var refused *api.Error
	if !answerTakesMail(d) && p.Text != nil && errors.As(refusal, &refused) && refused.Code == "screen_prompt_unsupported" {
		return d, false, nil
	}
	answer, err := dispatch.ValidateDecisionAnswer(d, p)
	if err != nil {
		return d, true, err
	}
	if answerTakesMail(d) {
		if _, err := lateCodexAnswerText(d, answer); err != nil {
			return d, true, &api.Error{Code: api.ErrInvalidRequest, Message: err.Error()}
		}
	}
	pid, _, _, ok := s.findPane(d.Origin.PaneID)
	if !ok || !s.questionOpen(pid, d.DecisionID) {
		if answerTakesMail(d) {
			d, err = s.mailAnswer(d, answer, &p)
			return d, true, err
		}
		s.cancelScreenPrompt(&screenPromptWatch{decisionID: d.DecisionID})
		s.app.ShowToast("回答は届いていません", "確認画面はもう閉じています", "info", pid)
		d, err = s.store.Decision(d.DecisionID)
		return d, true, err
	}
	d, err = s.store.AnswerDecision(p, time.Now())
	if err != nil {
		return d, true, err
	}
	w := s.screenPrompts.watches[pid]
	w.resolved, w.delivery = true, nil
	s.decisionChanged("decision_resolved", d)
	s.retryAnswer(pid, w)
	d.Delivery = &api.DecisionDelivery{Status: "pending"}
	return d, true, nil
}

// questionOpen reports whether the pane still shows the decision's question.
func (s *Server) questionOpen(pid int, decisionID string) bool {
	w := s.screenPrompts.watches[pid]
	pane := s.sup.Get(pid)
	if w == nil || w.decisionID != decisionID || w.prompt == nil || pane == nil || pane.Snapshot().Dead {
		return false
	}
	current := s.readScreenPrompt(pid)
	if current == nil {
		return s.hasScreenOptions(pid)
	}
	return current.Signature() == w.signature || current.ChoiceSignature() == w.prompt.ChoiceSignature()
}

// questionVerified reports whether the screen shows exactly the question of w,
// so that a key for it cannot reach another one. unread asks for a read of the
// transcript off the app loop.
func (s *Server) questionVerified(pid int, w *screenPromptWatch) (ok, unread bool) {
	current := s.readScreenPrompt(pid)
	if current == nil {
		return false, false
	}
	if w.transcriptID != "" {
		id, _, matched, _, _, unread := s.claudeTranscriptPrompt(pid, current)
		if unread || !matched || id != w.transcriptID {
			return false, unread
		}
		w.signature = current.Signature()
		s.applyClaudeTranscriptFlow(pid, current, id)
	} else if ok, unread := s.unboundQuestionVerified(pid, w, current); !ok {
		return false, unread
	}
	if current.Signature() != w.signature ||
		current.Final && !s.claudeFinalContextMatches(pid, w, w.decisionID) ||
		w.codexAnchorSession != "" && currentCodexSession(s.sup.Get(pid)) != w.codexAnchorSession {
		return false, false
	}
	w.prompt = current
	return true, false
}

// unboundQuestionVerified checks a question of w that was not found in the
// transcript when it was shown. The same words may be on screen for another
// question by now, or in another session.
func (s *Server) unboundQuestionVerified(pid int, w *screenPromptWatch, current *screenprompt.Prompt) (ok, unread bool) {
	paneID, session, start, found, err := s.store.ClaudeScreenContext(w.decisionID)
	if err != nil {
		return false, false
	}
	if found {
		id, now, live := observedClaudeSession(s.sup.Get(pid))
		if !live || paneID != fmtPaneID(pid) || id != session || now.UnixMilli() != start.UnixMilli() {
			return false, false
		}
	}
	id, _, matched, unverified, resolved, unread := s.claudeTranscriptPrompt(pid, current)
	if unread || unverified || resolved {
		return false, unread
	}
	return !matched || s.claudeDecisionMatchesIdentity(pid, w.decisionID, id, s.claudeTranscriptScan(pid).read), false
}

// typable reports whether the verified question of w takes the answer as keys.
func (w *screenPromptWatch) typable(answer api.DecisionAnswer) bool {
	p := w.prompt
	tool := p.Params.Origin != nil && p.Params.Origin.Tool != ""
	switch {
	case p.TextOpen, !p.Params.MultiSelect && len(answer.OptionIDs) > 1:
		return false
	case p.Params.MultiSelect && (p.Progress < 0 || p.Cursor < 0), p.Final && p.Cursor < 0:
		return false
	case answer.Text != nil:
		return tool || p.TextID != "" && (!p.AgyQuestion || answer.OptionID == nil && strings.TrimSpace(*answer.Text) != "" && plainAnswer(*answer.Text) == *answer.Text)
	}
	return !p.Params.MultiSelect || p.TextID == "" || !p.Checked[p.TextID]
}

// retryAnswer goes on with an accepted answer that is not typed. It runs on the
// app loop; what it starts ends when the answer is typed, sent or given up.
func (s *Server) retryAnswer(pid int, w *screenPromptWatch) {
	if s.screenPrompts.retrying == nil {
		s.screenPrompts.retrying = map[string]*answerRetry{}
	}
	r := s.screenPrompts.retrying[w.decisionID]
	if r == nil {
		r = &answerRetry{pid: pid, w: w, started: time.Now()}
		s.screenPrompts.retrying[w.decisionID] = r
	}
	go func() {
		for {
			timer := time.NewTimer(answerRetryEvery)
			select {
			case <-timer.C:
			case <-s.decisions.stopped: // mailUntypedAnswers has the answer
				timer.Stop()
				return
			}
			done, unread := true, false
			s.app.Do(func() { done, unread = s.retryAnswerStep(r) })
			if unread {
				s.refreshClaudeTranscript(pid)
			}
			if done {
				return
			}
		}
	}()
}

func (s *Server) retryAnswerStep(r *answerRetry) (done, unread bool) {
	id := r.w.decisionID
	if s.screenPrompts.retrying[id] != r {
		return true, false
	}
	d, err := s.store.Decision(id)
	if err != nil {
		if time.Since(r.started) < answerRetryLimit {
			return false, false // a locked database is a passing state too
		}
		s.dropAnswer(r, err.Error())
		return true, false
	}
	if d.Answer == nil {
		delete(s.screenPrompts.retrying, id)
		return true, false
	}
	mail := answerTakesMail(d)
	if !s.questionOpen(r.pid, id) {
		if mail {
			s.mailRetried(r, d)
		} else {
			s.dropAnswer(r, "確認画面はもう閉じています")
		}
		return true, false
	}
	if !r.w.permissionDeadline.IsZero() && !time.Now().Before(r.w.permissionDeadline) {
		s.dropAnswer(r, "確認の期限が過ぎました")
		return true, false
	}
	elapsed := time.Since(r.started)
	if (s.screenPrompts.answering[r.pid] != nil || s.screenUserActive(r.pid)) && elapsed < answerRetryLimit {
		return false, false
	}
	verified, unread := s.questionVerified(r.pid, r.w)
	if verified && r.types < answerRetypes && r.escapes == 0 && r.w.typable(*d.Answer) {
		r.types++
		r.w.retyping = true
		s.startScreenAnswer(r.pid, r.w, *d.Answer) // goes on here if it fails
		return true, false
	}
	if elapsed < answerRetryFor {
		return false, unread
	}
	if !mail {
		s.showQuestionAgain(r) // only its own screen can take the answer
		s.dropAnswer(r, "確認画面に入力できなかったので、もう一度表示します")
		return true, false
	}
	// A message waits while a question is open, so close the question first.
	if time.Since(r.escapedAt) < answerEscapeWait {
		return false, unread
	}
	if verified && r.escapes < answerEscapes && elapsed < answerRetryLimit {
		r.escapes++
		r.escapedAt = time.Now()
		sequence := s.sup.Get(r.pid).ExternalInputSequence()
		if _, err := s.sup.Get(r.pid).WriteScreenPrompt([]byte("\x1b"), &sequence, time.Time{}); err != nil {
			fmt.Fprintf(os.Stderr, "ikesu: closing the question of %s: %v\n", id, err)
		}
		return false, false
	}
	if !verified && elapsed < 2*answerRetryFor {
		return false, unread
	}
	s.mailRetried(r, d)
	s.showQuestionAgain(r) // it is still open, and must not wait unseen
	return true, false
}

// showQuestionAgain lets the next scan make a new decision of a question that
// stays open although it was answered.
func (s *Server) showQuestionAgain(r *answerRetry) {
	if err := s.store.ReleaseScreenQuestion(r.w.decisionID); err != nil {
		s.app.SetConfigWarning("screen question identity: " + err.Error())
	}
	if s.screenPrompts.watches[r.pid] == r.w {
		delete(s.screenPrompts.watches, r.pid)
	}
	s.scheduleScreenPrompts()
}

func (s *Server) mailRetried(r *answerRetry, d api.Decision) {
	delete(s.screenPrompts.retrying, d.DecisionID)
	d, err := s.mailAnswer(d, *d.Answer, nil)
	if err != nil {
		s.dropAnswer(r, err.Error())
		return
	}
	if d.Delivery != nil && d.Delivery.Status == "failed" {
		return // said by mailAnswer
	}
	s.app.ShowToast("回答をメッセージで送りました", fmt.Sprintf("ペイン %s の質問に直接入力できなかったため", fmtPaneID(r.pid)), "info", r.pid)
}

func (s *Server) dropAnswer(r *answerRetry, reason string) {
	delete(s.screenPrompts.retrying, r.w.decisionID)
	if d, err := s.store.Decision(r.w.decisionID); err == nil && d.Answer != nil {
		text, err := lateCodexAnswerText(d, *d.Answer)
		if err == nil {
			_, err = s.store.QueueAnswerMail(d.DecisionID, nil, time.Now(), "", plainAnswer(text), reason)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "ikesu: recording the failed answer %s: %v\n", d.DecisionID, err)
		}
		s.noteMailed(d.DecisionID)
	}
	fmt.Fprintf(os.Stderr, "ikesu: answer not delivered: decision=%s pane=%s: %s\n", r.w.decisionID, fmtPaneID(r.pid), reason)
	s.app.ShowToast("回答は届いていません", reason, "info", r.pid)
}

// answerTyped ends the retries of an answer; a failed one goes on. It reports
// whether the answer is taken care of.
func (s *Server) answerTyped(pid int, w *screenPromptWatch, err error) bool {
	if err == nil {
		delete(s.screenPrompts.retrying, w.decisionID)
		return true
	}
	select {
	case <-s.decisions.stopped:
		return false
	default:
	}
	delete(s.screenPrompts.verifying, w.decisionID) // nothing was typed that a transcript could confirm
	s.retryAnswer(pid, w)
	return true
}

func plainAnswer(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, text)
}

// mailAnswer sends the answer to the pane that asked. p is set when the
// decision is still pending and is answered by this. A pane that is gone keeps
// the answer on record as failed; that is not an error of the person's.
func (s *Server) mailAnswer(d api.Decision, answer api.DecisionAnswer, p *api.DecisionAnswerParams) (api.Decision, error) {
	text, err := lateCodexAnswerText(d, answer)
	if err != nil {
		return d, &api.Error{Code: api.ErrInvalidRequest, Message: err.Error()}
	}
	text = plainAnswer(text)
	pid, _, _, ok := s.findPane(d.Origin.PaneID)
	pane := s.sup.Get(pid)
	if !ok || pane == nil || pane.Snapshot().Dead {
		if d, err = s.store.QueueAnswerMail(d.DecisionID, p, time.Now(), "", text, "ペインが閉じました"); err != nil {
			return d, err
		}
		s.noteMailed(d.DecisionID)
		if p != nil {
			s.decisionChanged("decision_resolved", d)
		}
		s.app.ShowToast("回答は届いていません", "質問したペインが閉じています", "info", 0)
		return d, nil
	}
	if d.Delivery != nil && d.Delivery.Text == text && d.Delivery.Status != "failed" {
		return d, nil // the same answer again, such as after a lost reply
	}
	if codexScreenQuestion(d) && (p != nil || d.Status == "answered" && d.Delivery == nil) {
		// Keep an answer to its own Codex conversation where that is known.
		if queued, err := s.queueCodexAnswer(pid, d, p); err == nil {
			return queued, nil
		}
	}
	d, err = s.store.QueueAnswerMail(d.DecisionID, p, time.Now(), s.app.State().PaneGeneration(pid), text, "")
	if err != nil {
		return d, err
	}
	s.noteMailed(d.DecisionID)
	delete(s.screenPrompts.verifying, d.DecisionID)
	delete(s.screenPrompts.late, d.DecisionID)
	if w := s.screenPrompts.watches[pid]; w != nil && w.decisionID == d.DecisionID {
		w.resolved = true
	}
	s.invalidateJobCache()
	if p != nil {
		s.decisionChanged("decision_resolved", d)
	}
	s.flushMailForPane(pid)
	return d, nil
}

func (s *Server) noteMailed(id string) {
	if s.screenPrompts.mailed == nil {
		s.screenPrompts.mailed = map[string]bool{}
	}
	s.screenPrompts.mailed[id] = true
}

// mailUntypedAnswers leaves the accepted answers that are not typed yet to the
// next server, as messages.
func (s *Server) mailUntypedAnswers() {
	ids := map[string]int{}
	for id, r := range s.screenPrompts.retrying {
		if !r.w.keysSent.Load() {
			ids[id] = r.pid
		}
	}
	for pid, w := range s.screenPrompts.answering {
		if !w.keysSent.Load() {
			ids[w.decisionID] = pid
		}
	}
	for id, pid := range ids {
		d, err := s.store.Decision(id)
		if err != nil || d.Answer == nil || !answerTakesMail(d) || d.Delivery != nil {
			continue
		}
		// The next server must be able to show the question if it is still open.
		if err := s.store.ReleaseScreenQuestion(id); err != nil {
			fmt.Fprintf(os.Stderr, "ikesu: answer %s at shutdown: %v\n", id, err)
		}
		text, err := lateCodexAnswerText(d, *d.Answer)
		if err == nil {
			_, err = s.store.QueueAnswerMail(id, nil, time.Now(), s.app.State().PaneGeneration(pid), plainAnswer(text), "")
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "ikesu: answer %s at shutdown: %v\n", id, err)
		}
	}
}
