package server

import (
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/x/vt"
	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/dispatch"
	"github.com/kazuph/ikesu/internal/runtime"
	"github.com/kazuph/ikesu/internal/screenprompt"
)

const errAgyTranscriptUnread = "agy_transcript_unread"

type screenTranscriptRefresh struct {
	pid int
	agy bool
}

// agyAcceptVerification holds the result of a single off-loop live transcript
// check strictly scoped to one decision-answer request's retry cycle so an
// interrupted request (e.g. pane_user_active) can NEVER leak its verification
// result into a subsequent answer request (R21 P2).
type agyAcceptVerification struct {
	watch    *screenPromptWatch
	pid      int
	identity string
	key      string
	rev      uint64
	ok       bool
}

func screenOrigin(d api.Decision) bool { return d.Origin != nil && d.Origin.Reason == "screen_prompt" }

func agyPromptMatchesView(orig *screenprompt.Prompt, fullOpts []api.DecisionOption, signature string, current *screenprompt.Prompt, editing bool) bool {
	return agyPromptMatchesViewBound(orig, fullOpts, signature, current, editing, false)
}

func agyPromptMatchesViewBound(orig *screenprompt.Prompt, fullOpts []api.DecisionOption, signature string, current *screenprompt.Prompt, editing, boundAgy bool) bool {
	if current == nil {
		return false
	}
	if !current.AgyQuestion && (orig == nil || !orig.AgyQuestion) {
		return current.Signature() == signature
	}
	if orig == nil {
		return false
	}
	if orig.MatchesAgyExactView(current) {
		return true
	}
	if editing && (orig.MatchesClippedAgyEdit(current) || orig.MatchesTranscriptAgyEdit(current)) {
		return true
	}
	if boundAgy {
		return orig.MatchesBoundTruncatedAgyView(current, fullOpts)
	}
	return orig.MatchesTranscriptAgyView(current, fullOpts)
}

// agyWatchMatchesCurrent reports whether current still represents the same agy
// question as watch w across acceptance, periodic scan, UserActive recovery,
// and write paths (R19 P2-B). For transcript-bound watches (w.agyIdentity != ""),
// a header-clipped shrunk view whose Title gained TruncatedNotice (changing only
// the generic Signature()) is still accepted when agyPromptMatchesViewBound
// confirms finality, body suffix, and visible options. Unbound watches
// (w.agyIdentity == "") continue to require an exact Signature() match.
func agyWatchMatchesCurrent(w *screenPromptWatch, current *screenprompt.Prompt) bool {
	if w == nil || w.prompt == nil || !w.prompt.AgyQuestion || current == nil || !current.AgyQuestion {
		return false
	}
	bound := w.agyIdentity != ""
	if !agyPromptMatchesViewBound(w.prompt, watchDisplayOptions(w), w.signature, current, current.TextOpen, bound) {
		return false
	}
	if current.Signature() == w.signature {
		return true
	}
	return bound && (w.prompt.Truncated || current.Truncated)
}

// shouldUpdateAgyWatchPrompt preserves an agy watch's stronger baseline prompt
// against temporary Write-in editor views (R18 P1-1) and header-clipped shrunk
// views (R19 P2-B).
func shouldUpdateAgyWatchPrompt(orig, cur *screenprompt.Prompt) bool {
	if orig == nil || !orig.AgyQuestion {
		return true
	}
	if !orig.TextOpen && cur.TextOpen {
		return false
	}
	if !orig.Truncated && cur.Truncated {
		return false
	}
	return true
}

// A positive pane ID with no watch selects durable mail instead of screen input.
// Decide from one snapshot so the original cannot be cancelled between reads.
func (s *Server) validateScreenAnswer(d api.Decision, p api.DecisionAnswerParams, agyVerify *agyAcceptVerification) (*screenPromptWatch, int, error) {
	if !screenOrigin(d) || d.Status != "pending" {
		return nil, 0, nil
	}
	pid, _, _, ok := s.findPane(d.Origin.PaneID)
	w := s.screenPrompts.watches[pid]
	current := s.readScreenPrompt(pid)
	if ok && s.cfg.ScreenPrompts() && codexScreenQuestion(d) {
		if s.screenPrompts.late[d.DecisionID] != nil || s.screenPrompts.verifying[d.DecisionID] != nil || w == nil || w.decisionID != d.DecisionID || current == nil || !current.CodexQuestion || current.Signature() != w.signature {
			return nil, pid, nil
		}
		if w.codexAnchorSession != "" && currentCodexSession(s.sup.Get(pid)) != w.codexAnchorSession {
			return nil, 0, &api.Error{Code: api.ErrDecisionStale, Message: "元の Codex セッションが変わりました"}
		}
	}
	if typing := s.screenPrompts.answering[pid]; ok && typing != nil {
		// One answer at a time: the keys of two could not be told apart.
		return nil, 0, &api.Error{Code: api.ErrDecisionStale, Message: "前の回答をこのペインへ送っています。少し待ってからもう一度送ってください"}
	}
	if s.screenPrompts.verifying[d.DecisionID] != nil {
		return nil, 0, &api.Error{Code: api.ErrDecisionStale, Message: "waiting for recorded Codex question result"}
	}
	if ok && s.screenUserActive(pid) {
		return nil, 0, &api.Error{Code: "pane_user_active", Message: "pane received external input within the last three seconds"}
	}
	if ok && w != nil && w.prompt != nil && w.prompt.AgyQuestion && current == nil {
		return nil, 0, &api.Error{Code: api.ErrDecisionStale, Message: "cannot verify the current agy question"}
	}
	if ok && w != nil && w.prompt != nil && w.prompt.CodexQuestion && current == nil {
		return nil, 0, &api.Error{Code: api.ErrDecisionStale, Message: "cannot verify the current Codex question and notes state"}
	}
	if ok && w != nil && w.prompt != nil && w.prompt.MCPServer != "" && current == nil {
		return nil, 0, &api.Error{Code: api.ErrDecisionStale, Message: "cannot verify current MCP confirmation"}
	}
	if ok && w != nil && w.decisionID == d.DecisionID && w.transcriptID != "" {
		if current == nil {
			return nil, 0, &api.Error{Code: api.ErrDecisionStale, Message: "cannot verify the recorded question against the current screen"}
		}
		id, _, matched, _, _, unread := s.claudeTranscriptPrompt(pid, current)
		if unread {
			return nil, 0, &api.Error{Code: errClaudeTranscriptUnread, Message: "cannot verify the recorded question against the current screen"}
		}
		if !matched || id != w.transcriptID {
			return nil, 0, &api.Error{Code: api.ErrDecisionStale, Message: "cannot verify the recorded question against the current screen"}
		}
		w.signature = current.Signature()
		s.applyClaudeTranscriptFlow(pid, current, id)
	}
	if ok && w != nil && w.decisionID == d.DecisionID && w.transcriptID == "" && current != nil {
		if current.Final && !s.claudeFinalContextMatches(pid, w, d.DecisionID) {
			return nil, 0, &api.Error{Code: api.ErrDecisionStale, Message: "recorded question context changed"}
		}
		if s.store.Opened() {
			paneID, expected, start, found, err := s.store.ClaudeScreenContext(d.DecisionID)
			if err != nil {
				return nil, 0, &api.Error{Code: api.ErrDecisionStale, Message: "cannot verify recorded question context"}
			}
			if found {
				pane := s.sup.Get(pid)
				if pane == nil {
					return nil, 0, &api.Error{Code: api.ErrDecisionStale, Message: "cannot verify recorded question context"}
				}
				sessionID, currentStart, valid := observedClaudeSession(pane)
				if !valid || paneID != fmtPaneID(pid) || sessionID != expected || currentStart.UnixMilli() != start.UnixMilli() {
					return nil, 0, &api.Error{Code: api.ErrDecisionStale, Message: "recorded question context changed"}
				}
			}
		}
		id, params, matched, unverified, resolved, unread := s.claudeTranscriptPrompt(pid, current)
		if unread {
			return nil, 0, &api.Error{Code: errClaudeTranscriptUnread, Message: "cannot verify the recorded question against the current screen"}
		}
		if unverified || resolved {
			return nil, 0, &api.Error{Code: api.ErrDecisionStale, Message: "cannot verify the recorded question against the current screen"}
		}
		if matched {
			if !s.claudeDecisionMatchesIdentity(pid, d.DecisionID, id, s.claudeTranscriptScan(pid).read) {
				return nil, 0, &api.Error{Code: api.ErrDecisionStale, Message: "recorded question does not match this decision"}
			}
			store, err := s.db()
			if err == nil {
				err = store.BindScreenQuestion(d.DecisionID, fmtPaneID(pid), id)
			}
			if err != nil {
				return nil, 0, &api.Error{Code: api.ErrDecisionStale, Message: "cannot bind recorded question to this decision"}
			}
			w.transcriptID, w.displayParams = id, &params
			s.applyClaudeTranscriptFlow(pid, current, id)
		}
	}
	damaged := current == nil && s.hasScreenOptions(pid)
	if ok && w != nil && w.decisionID == d.DecisionID && w.waitAskRedraw(current, damaged, time.Now()) {
		return nil, 0, &api.Error{Code: api.ErrDecisionStale, Message: "質問を再確認しています。少し待ってからもう一度送ってください"}
	}
	isAgyWatch := w != nil && w.prompt != nil && w.prompt.AgyQuestion
	agyMatched := isAgyWatch && agyWatchMatchesCurrent(w, current)
	if ok && w != nil && w.decisionID == d.DecisionID && s.cfg.ScreenPrompts() && s.sup.Get(pid) != nil && !s.sup.Get(pid).Snapshot().Dead &&
		isAgyWatch && current != nil && !agyMatched {
		// One-off agy view mismatch must NOT cancel the pending DB decision
		// immediately; let normal consecutive scans decide cancellation so
		// returning to the original screen can still answer (R17 P1-A / R18 P2-1).
		return nil, 0, &api.Error{Code: api.ErrDecisionStale, Message: "screen prompt no longer matches this decision"}
	}
	if !ok || w == nil || w.decisionID != d.DecisionID || !s.cfg.ScreenPrompts() || current != nil && !agyMatched && current.Signature() != w.signature || current == nil && (!w.lastMatched || !damaged || w.freeTextAsk()) || s.sup.Get(pid) == nil || s.sup.Get(pid).Snapshot().Dead {
		if w == nil {
			w = &screenPromptWatch{decisionID: d.DecisionID}
		}
		if w.decisionID == d.DecisionID {
			s.cancelScreenPrompt(w)
		}
		return nil, 0, &api.Error{Code: api.ErrDecisionStale, Message: "screen prompt no longer matches this decision"}
	}
	// For EVERY transcript-bound agy prompt (whether signatures match or differ,
	// R20 P2-1 / R21 P2 / R23 P2-B), require a request-local off-loop live
	// transcript verification uniquely matching w.agyIdentity BEFORE updating
	// w.prompt/w.signature or marking the DB decision answered.
	if agyMatched && current != nil && w.agyIdentity != "" {
		pane := s.sup.Get(pid)
		curRev := pane.OutputRevision()
		key := agyTranscriptPollKey(current)
		if agyVerify == nil || agyVerify.watch != w || agyVerify.pid != pid ||
			agyVerify.identity != w.agyIdentity || agyVerify.key != key || agyVerify.rev != curRev {
			return nil, 0, &api.Error{Code: errAgyTranscriptUnread, Message: "cannot verify the recorded agy question against the current screen"}
		}
		if !agyVerify.ok {
			return nil, 0, &api.Error{Code: api.ErrDecisionStale, Message: "cannot verify the recorded agy question against the current screen"}
		}
	}
	checkPrompt := w.prompt
	if current != nil && shouldUpdateAgyWatchPrompt(w.prompt, current) {
		checkPrompt = current
	}
	// A question of several (Flow) has the same write-in: number keys would type into it.
	if (w.freeTextAsk() || checkPrompt.Flow != "") && checkPrompt.TextOpen {
		return nil, 0, &api.Error{Code: "screen_prompt_unsupported", Message: "Claude Codeで入力中の回答を送信するか、Escで入力を閉じてください"}
	}
	liveOpen := checkPrompt.TextOpen || (current != nil && current.TextOpen)
	if (checkPrompt.CodexQuestion || checkPrompt.AgyQuestion) && liveOpen && p.Text == nil {
		return nil, 0, &api.Error{Code: "screen_prompt_unsupported", Message: "close Codex notes before choosing a numbered option"}
	}
	answer, err := dispatch.ValidateDecisionAnswer(d, p)
	if err != nil {
		return nil, 0, err
	}
	if d.MultiSelect && (checkPrompt.Progress < 0 || checkPrompt.Cursor < 0) {
		return nil, 0, &api.Error{Code: "screen_prompt_unsupported", Message: "multi-select prompt has no supported cursor or Next/Submit row"}
	}
	if checkPrompt.Final && checkPrompt.Cursor < 0 {
		return nil, 0, &api.Error{Code: "screen_prompt_unsupported", Message: "final confirmation prompt has no supported cursor row"}
	}
	liveTranscriptOnly := checkPrompt.AgyTranscriptOnly || (current != nil && current.AgyTranscriptOnly)
	if checkPrompt.AgyQuestion && liveTranscriptOnly && w.agyIdentity == "" {
		return nil, 0, &api.Error{Code: api.ErrDecisionStale, Message: "cannot verify the recorded agy question"}
	}
	liveCursor := checkPrompt.Cursor
	if current != nil {
		liveCursor = current.Cursor
	}
	if checkPrompt.AgyQuestion && liveCursor < 0 {
		return nil, 0, &api.Error{Code: "screen_prompt_unsupported", Message: "agy prompt cursor is off-screen; widen the pane or answer in the pane"}
	}
	if d.MultiSelect && checkPrompt.TextID != "" && checkPrompt.Checked[checkPrompt.TextID] && p.Text == nil {
		// The checked free input would be submitted with the answer. Refuse
		// before the answer is recorded so the decision stays pending.
		return nil, 0, &api.Error{Code: "screen_prompt_unsupported", Message: "free input is already selected on screen"}
	}
	if !d.MultiSelect && len(answer.OptionIDs) > 1 {
		return nil, 0, &api.Error{Code: "screen_prompt_unsupported", Message: "single-choice screen cannot submit multiple options"}
	}
	if checkPrompt.AgyQuestion && p.Text != nil && (strings.TrimSpace(*p.Text) == "" || strings.IndexFunc(*p.Text, func(r rune) bool { return unicode.IsControl(r) && r != '\n' }) >= 0 || answer.OptionID != nil) {
		return nil, 0, &api.Error{Code: "screen_prompt_unsupported", Message: "agy write-in requires safe nonempty text without an option"}
	}
	if checkPrompt.AgyQuestion && liveOpen {
		return nil, 0, &api.Error{Code: "screen_prompt_unsupported", Message: "agy editor is already open"}
	}
	if p.Text != nil && checkPrompt.TextID == "" && !(checkPrompt.Params.Origin != nil && checkPrompt.Params.Origin.Tool != "") {
		return nil, 0, &api.Error{Code: "screen_prompt_unsupported", Message: "free input row is unavailable"}
	}
	if p.Text != nil && checkPrompt.Params.Origin != nil && checkPrompt.Params.Origin.Tool != "" {
		rejected := false
		for _, option := range d.Options {
			if answer.OptionID != nil && option.ID == *answer.OptionID && option.Role == "reject" {
				rejected = true
			}
		}
		if !rejected || *p.Text == "" || strings.IndexFunc(*p.Text, func(r rune) bool { return unicode.IsControl(r) && r != '\n' }) >= 0 {
			return nil, 0, &api.Error{Code: "screen_prompt_unsupported", Message: "feedback requires No and safe text"}
		}
	}
	// Mutate shared watch state ONLY after every validation check has passed
	// (prevents invalid option errors from mutating w.prompt/w.signature, R23 P2-B).
	if current != nil && shouldUpdateAgyWatchPrompt(w.prompt, current) {
		upgradedFromTruncated := w.prompt != nil && w.prompt.AgyQuestion && w.prompt.Truncated && !current.Truncated
		w.prompt = current
		if upgradedFromTruncated && w.agyIdentity != "" {
			w.signature = current.Signature()
		}
	}
	if d.ExpiresUnixMS != nil && w.prompt.Params.Origin != nil && w.prompt.Params.Origin.Tool != "" {
		w.permissionDeadline = time.UnixMilli(*d.ExpiresUnixMS)
	}
	return w, pid, nil
}

func (s *Server) startScreenAnswer(pid int, w *screenPromptWatch, answer api.DecisionAnswer) {
	result := make(chan error, 1)
	w.delivery = result
	if s.screenPrompts.answering == nil {
		s.screenPrompts.answering = map[int]*screenPromptWatch{}
	}
	s.screenPrompts.answering[pid] = w
	w.resolved = true
	if w.prompt.CodexQuestion && w.codex != nil && w.codex.identity != "" && s.store.Opened() {
		identity, err := s.store.ScreenQuestionIdentity(w.decisionID)
		if err == nil && identity == w.codex.identity {
			d, err := s.store.Decision(w.decisionID)
			if err == nil {
				if text, err := lateCodexAnswerText(d, answer); err == nil {
					if s.screenPrompts.verifying == nil {
						s.screenPrompts.verifying = map[string]*lateCodexQuestion{}
					}
					s.screenPrompts.verifying[w.decisionID] = &lateCodexQuestion{pid: pid, w: w, recoveryText: text, delivery: &api.DecisionDelivery{Status: "pending", Text: text}}
				}
			}
		}
	}
	recovering := s.screenPrompts.verifying[w.decisionID] != nil && s.screenPrompts.verifying[w.decisionID].delivery != nil
	s.beginScreenFlowAnswer(pid, w)
	prompt := w.prompt
	signature := w.signature
	recorded := w.transcriptID != ""
	agyIdentity := w.agyIdentity
	w.editingText = (prompt.Params.MultiSelect || prompt.CodexQuestion || prompt.AgyQuestion || prompt.Params.Origin != nil && prompt.Params.Origin.Tool != "") && answer.Text != nil
	go func() {
		err := s.deliverScreenAnswer(pid, signature, prompt, answer, recorded, agyIdentity)
		s.app.Do(func() {
			w.editingText = false
			w.deliveryFinished = true
			s.screenAnswerTyped(pid, w)
			w.deliveryErr = err
			if err != nil && prompt.CodexQuestion && s.cfg.ScreenPrompts() {
				current := s.readScreenPrompt(pid)
				if (current == nil || !current.CodexQuestion || current.Signature() != signature) && s.recoverCodexAnswer(pid, w) {
					err = nil
				}
			}
			s.finishScreenFlowAnswer(pid, w, prompt, err)
		})
		if err != nil && !recovering {
			message := fmt.Sprintf("screen prompt input failed: decision=%s pane=%s: %v", w.decisionID, fmtPaneID(pid), err)
			fmt.Fprintln(os.Stderr, "ikesu: "+message)
			s.app.Do(func() {
				s.app.SetConfigWarning(message)
				s.app.ShowToast("画面への回答送信に失敗", fmt.Sprintf("ペイン %s: %v", fmtPaneID(pid), err), "info", pid)
			})
		}
		result <- err
	}()
}

// Each write is a separate PTY event; delay reuses the established agent prompt submit interval.
func (s *Server) screenInput(pid int, signature, data string, verify bool, notesOpen *bool) error {
	return s.screenInputChecked(pid, signature, data, verify, notesOpen, nil)
}

func (s *Server) screenInputChecked(pid int, signature, data string, verify bool, notesOpen *bool, cursor *int) error {
	return s.screenInputCheckedPaste(pid, signature, data, verify, notesOpen, cursor, false, nil, nil)
}

// check, when set, inspects the same screen read that the cursor is checked
// against, in the app-loop turn that writes data.
func (s *Server) screenInputCheckedPaste(pid int, signature, data string, verify bool, notesOpen *bool, cursor *int, paste bool, expectedText *string, check func(*screenprompt.Prompt) error) error {
	for try := 1; ; try++ {
		unread, err := s.screenInputOnce(pid, signature, data, verify, notesOpen, cursor, paste, expectedText, check)
		if !unread || try == claudeTranscriptTries {
			return err
		}
		s.refreshClaudeTranscript(pid)
	}
}

// screenInputOnce writes nothing when it reports unread: the transcript has to
// be read again, off the app loop, before the question can be verified.
func (s *Server) screenInputOnce(pid int, signature, data string, verify bool, notesOpen *bool, cursor *int, paste bool, expectedText *string, check func(*screenprompt.Prompt) error) (unread bool, err error) {
	err = fmt.Errorf("server stopped before input delivery")
	var done <-chan error
	s.app.Do(func() {
		pane := s.sup.Get(pid)
		if pane == nil || pane.Snapshot().Dead || !s.cfg.ScreenPrompts() {
			err = fmt.Errorf("pane closed or screen prompts disabled")
			return
		}
		if s.screenUserActive(pid) || s.screenAnswerInterrupted(pid) {
			err = fmt.Errorf("pane_user_active: external input interrupted delivery")
			return
		}
		if w := s.screenPrompts.watches[pid]; w != nil && !w.permissionDeadline.IsZero() && !time.Now().Before(w.permissionDeadline) {
			err = fmt.Errorf("permission expired during input delivery")
			return
		}
		var extraValid func() bool
		if verify {
			p := s.readScreenPrompt(pid)
			editingAgy := notesOpen != nil && *notesOpen
			var origPrompt *screenprompt.Prompt
			var fullOpts []api.DecisionOption
			var agyIdentity string
			if w := s.screenPrompts.watches[pid]; w != nil {
				origPrompt = w.prompt
				agyIdentity = w.agyIdentity
				if w.displayParams != nil {
					fullOpts = append([]api.DecisionOption(nil), w.displayParams.Options...)
				}
			}
			if w := s.screenPrompts.watches[pid]; w != nil && w.codexAnchorSession != "" && currentCodexSession(pane) != w.codexAnchorSession {
				err = fmt.Errorf("Codex session changed during input delivery")
				return
			}
			if p != nil && p.AgyQuestion && p.AgyTranscriptOnly && agyIdentity == "" {
				err = fmt.Errorf("recorded agy question identity missing during input delivery")
				return
			}
			if !agyPromptMatchesViewBound(origPrompt, fullOpts, signature, p, editingAgy, agyIdentity != "") {
				err = fmt.Errorf("question changed during input delivery")
				return
			}
			if w := s.screenPrompts.watches[pid]; w != nil && w.prompt != nil && w.prompt.Final {
				if !s.claudeFinalContextMatches(pid, w, w.decisionID) {
					err = fmt.Errorf("Claude session changed during input delivery")
					return
				}
			}
			if w := s.screenPrompts.watches[pid]; w != nil && w.transcriptID != "" {
				var id string
				var ok bool
				id, _, ok, _, _, unread = s.claudeTranscriptPrompt(pid, p)
				if !ok || id != w.transcriptID {
					err = fmt.Errorf("recorded question changed during input delivery")
					return
				}
			}
			if cursor != nil && p.Cursor != *cursor {
				err = fmt.Errorf("selected option changed before input delivery")
				return
			}
			if check != nil {
				if err = check(p); err != nil {
					return
				}
			}
			if p.CodexQuestion || p.AgyQuestion {
				expected := notesOpen != nil && *notesOpen
				if p.TextOpen != expected {
					err = fmt.Errorf("text editor state changed during input delivery")
					return
				}
			}
			if expectedText != nil && (!p.AgyQuestion || !p.TextOpen || !agyTextMatches(p.TextValue, *expectedText)) {
				err = fmt.Errorf("agy editor contents changed during input delivery")
				return
			}
			// Build a lock-safe post-POLLOUT pre-write check (no app-loop calls)
			// so a question change or session switch between enqueue and PTY write
			// drops the key with ErrPTYInputStale instead of delivering it late.
			paneRef := pane
			acceptedRev := pane.OutputRevision()
			agentKind := s.screenPromptAgent(pid, pane.Snapshot())
			editTextID := ""
			if w := s.screenPrompts.watches[pid]; w != nil && w.editingText && w.prompt != nil {
				editTextID = w.prompt.TextID
			}
			if p.AgyQuestion {
				origCopy := origPrompt
				wantCursor := cursor
				wantText := expectedText
				wantEditing := editingAgy
				wantSig := signature
				wantAgyID := agyIdentity
				paneID := pid
				verifyAgyView := func(live *screenprompt.Prompt) bool {
					if live == nil || (live.AgyTranscriptOnly && wantAgyID == "") {
						return false
					}
					if !agyPromptMatchesViewBound(origCopy, fullOpts, wantSig, live, wantEditing, wantAgyID != "") {
						return false
					}
					if wantCursor != nil && live.Cursor != *wantCursor {
						return false
					}
					if live.TextOpen != wantEditing {
						return false
					}
					if wantText != nil && (!live.TextOpen || !agyTextMatches(live.TextValue, *wantText)) {
						return false
					}
					return true
				}
				extraValid = func() bool {
					if paneRef.Snapshot().Dead {
						return false
					}
					revBefore := paneRef.OutputRevision()
					live := parseLiveAgyPromptForPane(paneRef)
					if !verifyAgyView(live) {
						return false
					}
					if wantAgyID != "" {
						var ok bool
						if wantEditing {
							ok = s.verifyAgyTranscriptEditLiveForPane(paneID, paneRef, live, wantAgyID)
						} else {
							ok = s.verifyAgyTranscriptLiveForPane(paneID, paneRef, live, wantAgyID)
						}
						if !ok {
							return false
						}
					}
					// If screen output arrived during slow FD/mutex/transcript
					// verification, re-parse and verify once more so a cursor
					// move or editor change mid-check cannot slip through (P1-G).
					if paneRef.Snapshot().Dead {
						return false
					}
					if paneRef.OutputRevision() != revBefore {
						revAfter := paneRef.OutputRevision()
						liveAfter := parseLiveAgyPromptForPane(paneRef)
						if !verifyAgyView(liveAfter) {
							return false
						}
						if wantAgyID != "" {
							var ok bool
							if wantEditing {
								ok = s.verifyAgyTranscriptEditLiveForPane(paneID, paneRef, liveAfter, wantAgyID)
							} else {
								ok = s.verifyAgyTranscriptLiveForPane(paneID, paneRef, liveAfter, wantAgyID)
							}
							if !ok {
								return false
							}
						}
						if paneRef.OutputRevision() != revAfter {
							return false
						}
					}
					return true
				}
			} else {
				wantSig := signature
				wantCursor := cursor
				wantCodexEdit := p.CodexQuestion
				wantNotesOpen := notesOpen != nil && *notesOpen
				wantCheck := check
				extraValid = func() bool {
					if paneRef.Snapshot().Dead {
						return false
					}
					// Fast path when no PTY output arrived since enqueue.
					if paneRef.OutputRevision() == acceptedRev {
						return true
					}
					// Unrelated OSC/title/status redraws advance OutputRevision
					// without changing the prompt; re-parse off the app loop and
					// allow only when the same prompt, cursor, editor state, and
					// caller check still hold (P2-J).
					live := parseLiveNonAgyPromptForPane(paneRef, agentKind, editTextID)
					if live == nil || live.Signature() != wantSig {
						return false
					}
					if wantCursor != nil && live.Cursor != *wantCursor {
						return false
					}
					if wantCodexEdit && live.TextOpen != wantNotesOpen {
						return false
					}
					if wantCheck != nil && wantCheck(live) != nil {
						return false
					}
					return true
				}
			}
		}
		if paste {
			if pane.BracketedPasteMode() {
				data = "\x1b[200~" + data + "\x1b[201~"
			} else if strings.Contains(data, "\n") {
				err = fmt.Errorf("cannot paste multiline agy answer safely")
				return
			}
		}
		watch := s.screenPrompts.watches[pid]
		sequence := watch.answerInputSequence
		done, err = pane.WriteScreenPromptChecked([]byte(data), &sequence, watch.permissionDeadline, extraValid)
	})
	if err != nil || done == nil {
		return unread, err
	}
	// Wait off the app loop so dropped/stale writes (including handoff exclusion
	// or late question change) report failure instead of appearing successful.
	select {
	case werr := <-done:
		return unread, werr
	case <-s.decisions.stopped:
		return unread, fmt.Errorf("server stopped during input delivery")
	}
}

func parseLiveAgyPromptForPane(pane *runtime.Pane) *screenprompt.Prompt {
	if pane == nil || pane.Snapshot().Dead {
		return nil
	}
	visible, screenLines, expandedLines, _, _ := pane.ReadScreenPromptSnapshot()
	if !screenprompt.HasOptionRows(visible) {
		return nil
	}
	return parseAgyPromptFromSnapshot(visible, screenLines, expandedLines)
}

func parseLiveNonAgyPromptForPane(pane *runtime.Pane, agent, textID string) *screenprompt.Prompt {
	if pane == nil || pane.Snapshot().Dead {
		return nil
	}
	visible, _ := pane.ReadLines("visible", true)
	current := screenprompt.ParseWithTextID(agent, pane.DetectionScreenLines(), textID)
	if !screenprompt.HasOptionRows(visible) {
		return nil
	}
	expanded := screenprompt.ParseWithTextID(agent, pane.DetectionLines(), textID)
	if agent == "claude" {
		width := 0
		pane.WithEmu(func(e *vt.Emulator) { width = e.Width() })
		for _, prompt := range []*screenprompt.Prompt{current, expanded} {
			if prompt != nil && prompt.Params.Origin != nil && prompt.Params.Origin.Tool != "" {
				prompt.Params.Origin.ScreenColumns = width
			}
		}
	}
	if current != nil && current.MCPServer != "" {
		return current
	}
	if expanded != nil && expanded.MCPServer != "" {
		return nil
	}
	if agent == "claude" && current != nil && !current.AskTabs && expanded != nil && expanded.AskTabs && sameClaudeAsk(current, expanded) {
		current.Flow, current.Total, current.AskTabs = expanded.Flow, expanded.Total, true
		current.SetAskQuestion(expanded.Question)
	}
	footer := strings.ToLower(strings.Join(visible, " "))
	if expanded != nil && expanded.Params.Kind == "tool_permission" && (current != nil && current.Params.Kind == "tool_permission" || current == nil && strings.Contains(footer, "esc") && strings.Contains(footer, "cancel")) {
		return expanded
	}
	return current
}

// screenAnswerTyped notes that the answer to w sends no more keys, so that the
// pane's next question can be answered.
func (s *Server) screenAnswerTyped(pid int, w *screenPromptWatch) {
	if s.screenPrompts.answering[pid] == w {
		delete(s.screenPrompts.answering, pid)
	}
}

// unreadScreenTranscript reports the pane whose transcript (Claude or agy) must
// be read off the app loop before the decision can be answered. The client is
// told only ErrDecisionStale when retries exhaust. Runs on the app loop.
func (s *Server) unreadScreenTranscript(req *api.Request, resp api.Response) screenTranscriptRefresh {
	var p api.DecisionAnswerParams
	if resp.Err == nil {
		return screenTranscriptRefresh{}
	}
	var isAgy bool
	switch resp.Err.Code {
	case errClaudeTranscriptUnread:
		isAgy = false
	case errAgyTranscriptUnread:
		isAgy = true
	default:
		return screenTranscriptRefresh{}
	}
	resp.Err.Code = api.ErrDecisionStale
	if req.DecodeParams(&p) != nil {
		return screenTranscriptRefresh{}
	}
	for pid, w := range s.screenPrompts.watches {
		if w.decisionID == p.DecisionID {
			return screenTranscriptRefresh{pid: pid, agy: isAgy}
		}
	}
	return screenTranscriptRefresh{}
}

// refreshAgyTranscriptForAccept verifies off the app loop that the live agy
// transcript uniquely matches the watch's bound agyIdentity for the current
// screen snapshot before AnswerDecision updates the DB, returning a request-
// local result that is never stored on the shared watch (R20 P2-1 / R21 P2).
func (s *Server) refreshAgyTranscriptForAccept(pid int) agyAcceptVerification {
	var pane *runtime.Pane
	var watch *screenPromptWatch
	var current *screenprompt.Prompt
	var wantID string
	var rev uint64
	s.app.Do(func() {
		pane = s.sup.Get(pid)
		watch = s.screenPrompts.watches[pid]
		if pane == nil || pane.Snapshot().Dead || watch == nil || watch.agyIdentity == "" {
			return
		}
		rev = pane.OutputRevision()
		current = s.readScreenPrompt(pid)
		wantID = watch.agyIdentity
	})
	if pane == nil || watch == nil || current == nil || !current.AgyQuestion || wantID == "" {
		return agyAcceptVerification{}
	}
	var verified bool
	if current.TextOpen {
		verified = s.verifyAgyTranscriptEditLiveForPane(pid, pane, current, wantID)
	} else {
		verified = s.verifyAgyTranscriptLiveForPane(pid, pane, current, wantID)
	}
	return agyAcceptVerification{
		watch:    watch,
		pid:      pid,
		identity: wantID,
		key:      agyTranscriptPollKey(current),
		rev:      rev,
		ok:       verified,
	}
}

// answerAfterReading repeats an answer that needs the pane's transcript, which
// it reads off the app loop. answer runs the whole request again on the loop,
// so an answer, a new question or a closed pane in between is noticed there.
func (s *Server) answerAfterReading(unread screenTranscriptRefresh, answer func(*agyAcceptVerification) screenTranscriptRefresh) {
	for try := 1; unread.pid != 0 && try < claudeTranscriptTries; try++ {
		var agyVerify *agyAcceptVerification
		if unread.agy {
			v := s.refreshAgyTranscriptForAccept(unread.pid)
			agyVerify = &v
		} else {
			s.refreshClaudeTranscript(unread.pid)
		}
		unread = answer(agyVerify)
	}
}

func (s *Server) screenInputDelay() error {
	timer := time.NewTimer(agentPromptSubmitDelay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-s.decisions.stopped:
		return fmt.Errorf("server stopped during input delivery")
	}
}

// multiSelectSettle bounds how long a slow terminal may take to show the
// toggled check marks before the answer is refused.
const multiSelectSettle = 3 * time.Second

// waitMultiSelectState waits until the screen shows exactly the desired
// check marks. A slow terminal can still be drawing the last toggle after the
// fixed input delay, so the state is watched instead of read once. A changed
// question fails at once; marks that never match fail after multiSelectSettle.
func (s *Server) waitMultiSelectState(pid int, signature string, desired map[string]bool) (*screenprompt.Prompt, error) {
	deadline := time.Now().Add(multiSelectSettle)
	for {
		var current *screenprompt.Prompt
		s.app.Do(func() { current = s.readScreenPrompt(pid) })
		if current == nil || current.Signature() != signature {
			return nil, fmt.Errorf("question changed after multi-select input")
		}
		matched := true
		for _, o := range current.Params.Options {
			if current.Checked[o.ID] != desired[o.ID] {
				matched = false
				break
			}
		}
		if matched {
			return current, nil
		}
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("multi-select check state did not match the answer")
		}
		timer := time.NewTimer(eventWaitPoll)
		select {
		case <-timer.C:
		case <-s.decisions.stopped:
			timer.Stop()
			return nil, fmt.Errorf("server stopped during input delivery")
		}
	}
}

func (s *Server) deliverScreenAnswer(pid int, signature string, prompt *screenprompt.Prompt, answer api.DecisionAnswer, recorded bool, agyIdentity string) error {
	if prompt.Params.Origin != nil && prompt.Params.Origin.Tool != "" && answer.Text != nil {
		return s.deliverClaudePermissionText(pid, signature, prompt, answer)
	}
	if prompt.MCPServer != "" {
		return s.deliverMCPAnswer(pid, signature, prompt, answer)
	}
	if prompt.AgyQuestion {
		if prompt.AgyTranscriptOnly && !s.verifyAgyTranscriptLive(pid, prompt, agyIdentity) {
			return fmt.Errorf("recorded agy question changed before input delivery")
		}
		if answer.Text != nil {
			return s.deliverAgyWriteIn(pid, signature, prompt, *answer.Text, agyIdentity)
		}
		if answer.OptionID == nil {
			return fmt.Errorf("missing agy option")
		}
		if err := s.navigateAgyRow(pid, signature, prompt, agyIdentity, *answer.OptionID); err != nil {
			return err
		}
		var current *screenprompt.Prompt
		s.app.Do(func() { current = s.readScreenPrompt(pid) })
		if current == nil || current.Cursor < 0 || current.Cursor >= len(current.Items) || current.Items[current.Cursor] != *answer.OptionID {
			return fmt.Errorf("agy selected row changed")
		}
		if (agyIdentity != "" || current.AgyTranscriptOnly) && !s.verifyAgyTranscriptLive(pid, current, agyIdentity) {
			return fmt.Errorf("recorded agy question changed before submitting answer")
		}
		return s.screenInputChecked(pid, signature, "\r", true, nil, &current.Cursor)
	}
	if prompt.CodexQuestion {
		return s.deliverCodexQuestionAnswer(pid, signature, prompt, answer)
	}
	if !prompt.Params.MultiSelect {
		if answer.Text == nil {
			if answer.OptionID == nil {
				return fmt.Errorf("missing option")
			}
			if prompt.Final {
				if prompt.Cursor < 0 {
					return fmt.Errorf("final confirmation prompt has no supported cursor row")
				}
				if err := s.navigateScreenRow(pid, signature, *answer.OptionID); err != nil {
					return err
				}
				return s.inputOnRow(pid, signature, *answer.OptionID, "\r", nil)
			}
			verify := recorded || prompt.Params.Origin != nil && prompt.Params.Origin.Tool != ""
			if err := s.screenInput(pid, signature, prompt.Keys[*answer.OptionID], verify, nil); err != nil {
				return err
			}
			if prompt.HasPreview {
				return s.confirmPreviewAnswer(pid, signature, *answer.OptionID)
			}
			return nil
		}
		for index, data := range []string{prompt.TextID, *answer.Text, "\r"} {
			if err := s.screenInput(pid, signature, data, recorded && index == 0, nil); err != nil {
				return err
			}
			if index < 2 {
				if err := s.screenInputDelay(); err != nil {
					return err
				}
			}
		}
		return nil
	}
	ids := answer.OptionIDs
	if len(ids) == 0 && answer.OptionID != nil {
		ids = []string{*answer.OptionID}
	}
	desired := map[string]bool{}
	for _, id := range ids {
		desired[id] = true
	}
	if prompt.TextID != "" && prompt.Checked[prompt.TextID] && answer.Text == nil {
		// A free input already checked on screen would be submitted too.
		return fmt.Errorf("free input is already selected on screen")
	}
	for _, o := range prompt.Params.Options {
		if prompt.Checked[o.ID] == desired[o.ID] {
			continue
		}
		if prompt.SpaceToggle {
			// The footer names Space as the toggle: move to the row and press it.
			if err := s.navigateScreenRow(pid, signature, o.ID); err != nil {
				return err
			}
			if err := s.inputOnRow(pid, signature, o.ID, " ", nil); err != nil {
				return err
			}
		} else if err := s.screenInput(pid, signature, o.ID, true, nil); err != nil {
			return err
		}
		if err := s.screenInputDelay(); err != nil {
			return err
		}
	}
	if answer.Text != nil {
		if err := s.navigateScreenRow(pid, signature, prompt.TextID); err != nil {
			return err
		}
		for _, data := range []string{*answer.Text, "\r"} {
			if err := s.screenInput(pid, signature, data, false, nil); err != nil {
				return err
			}
			if err := s.screenInputDelay(); err != nil {
				return err
			}
		}
	}
	current, err := s.waitMultiSelectState(pid, signature, desired)
	if err != nil {
		return err
	}
	if answer.Text != nil && !current.Checked[prompt.TextID] {
		// Committing edited text leaves the row unchecked. Enter on its
		// focused row selects it; number keys are ignored while editing.
		if err := s.navigateScreenRow(pid, signature, prompt.TextID); err != nil {
			return err
		}
		if err := s.screenInput(pid, signature, "\r", true, nil); err != nil {
			return err
		}
		if err := s.screenInputDelay(); err != nil {
			return err
		}
		s.app.Do(func() { current = s.readScreenPrompt(pid) })
		if current == nil || current.Signature() != signature || !current.Checked[prompt.TextID] {
			return fmt.Errorf("free input was not selected")
		}
	}
	if err := s.navigateScreenRow(pid, signature, "progress"); err != nil {
		return err
	}
	// Press Enter only on the screen where the cursor is on Next/Submit and
	// every check matches the answer, read in the same turn as the write.
	wantText := answer.Text != nil
	return s.inputOnRow(pid, signature, "progress", "\r", func(p *screenprompt.Prompt) error {
		for _, o := range p.Params.Options {
			if p.Checked[o.ID] != desired[o.ID] {
				return fmt.Errorf("multi-select check state changed before submitting")
			}
		}
		if p.TextID != "" && p.Checked[p.TextID] != wantText {
			return fmt.Errorf("free input selection changed before submitting")
		}
		return nil
	})
}

// inputOnRow sends data only while the cursor is on row; the cursor is checked
// in the same app-loop turn as the write.
func (s *Server) inputOnRow(pid int, signature, row, data string, check func(*screenprompt.Prompt) error) error {
	var current *screenprompt.Prompt
	s.app.Do(func() { current = s.readScreenPrompt(pid) })
	if current == nil || current.Signature() != signature {
		return fmt.Errorf("question changed during input delivery")
	}
	target := -1
	for i, id := range current.Items {
		if id == row {
			target = i
		}
	}
	if target < 0 {
		return fmt.Errorf("multi-select row is unavailable")
	}
	return s.screenInputCheckedPaste(pid, signature, data, true, nil, &target, false, nil, check)
}

// Number keys toggle multi-select checks without moving its cursor. Free
// input accepts text only on its focused row, like navigation to Next/Submit.
func (s *Server) navigateScreenRow(pid int, signature, row string) error {
	for {
		var current *screenprompt.Prompt
		s.app.Do(func() { current = s.readScreenPrompt(pid) })
		if current == nil || current.Signature() != signature || (!current.CodexQuestion && !current.AgyQuestion && !current.Final && current.Progress < 0 && (current.Params.Origin == nil || current.Params.Origin.Tool == "")) || current.Cursor < 0 {
			return fmt.Errorf("cannot locate multi-select row")
		}
		target := -1
		for i, id := range current.Items {
			if id == row {
				target = i
			}
		}
		if target < 0 {
			return fmt.Errorf("multi-select row is unavailable")
		}
		if current.Cursor == target {
			return nil
		}
		arrow := "\x1b[B"
		next := current.Cursor + 1
		if target < current.Cursor {
			arrow = "\x1b[A"
			next = current.Cursor - 1
		}
		if err := s.screenInputChecked(pid, signature, arrow, true, nil, &current.Cursor); err != nil {
			return err
		}
		sentAt := time.Now()
		deadline := sentAt.Add(multiSelectSettle)
		nextInput := sentAt.Add(agentPromptSubmitDelay)
		for {
			select {
			case <-s.decisions.stopped:
				return fmt.Errorf("server stopped during input delivery")
			default:
			}
			var after *screenprompt.Prompt
			s.app.Do(func() { after = s.readScreenPrompt(pid) })
			if after == nil || after.Signature() != signature {
				return fmt.Errorf("progress navigation did not advance")
			}
			now := time.Now()
			if after.Cursor == next && !now.Before(nextInput) {
				break
			}
			if !now.Before(deadline) {
				return fmt.Errorf("progress navigation did not advance")
			}
			timer := time.NewTimer(eventWaitPoll)
			select {
			case <-timer.C:
			case <-s.decisions.stopped:
				timer.Stop()
				return fmt.Errorf("server stopped during input delivery")
			}
		}
	}
}
