package server

import (
	"fmt"
	"strings"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/screenprompt"
)

// Whitespace differs at terminal wrapping boundaries; compare the visible
// non-whitespace characters and refuse when the editor truncates the answer.
func agyTextIdentity(s string) string { return strings.Join(strings.Fields(s), "") }

// agyTextMatches accepts either the complete pasted text or a non-empty visible
// suffix when agy's Write-in editor scrolls a long/multiline answer to keep
// the cursor row in view. An empty expected value still requires an empty
// editor so existing user drafts are never overwritten.
func agyTextMatches(visible, expected string) bool {
	got := agyTextIdentity(visible)
	want := agyTextIdentity(expected)
	if want == "" {
		return got == ""
	}
	if got == "" {
		return false
	}
	return got == want || strings.HasSuffix(want, got)
}

func (s *Server) navigateAgyRow(pid int, signature string, orig *screenprompt.Prompt, agyIdentity, row string) error {
	for {
		var current *screenprompt.Prompt
		var fullOpts []api.DecisionOption
		s.app.Do(func() {
			current = s.readScreenPrompt(pid)
			if w := s.screenPrompts.watches[pid]; w != nil && w.displayParams != nil {
				fullOpts = w.displayParams.Options
			}
		})
		if current == nil || !current.AgyQuestion || current.TextOpen || current.Cursor < 0 {
			return fmt.Errorf("cannot locate agy row")
		}
		if !agyPromptMatchesViewBound(orig, fullOpts, signature, current, false, agyIdentity != "") {
			return fmt.Errorf("question changed during agy navigation")
		}
		if (agyIdentity != "" || current.AgyTranscriptOnly) && !s.verifyAgyTranscriptLive(pid, current, agyIdentity) {
			return fmt.Errorf("recorded agy question changed during navigation")
		}
		target := -1
		for i, id := range current.Items {
			if id == row {
				target = i
			}
		}
		if target < 0 {
			return fmt.Errorf("agy row is unavailable")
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
			s.app.Do(func() {
				after = s.readScreenPrompt(pid)
				if w := s.screenPrompts.watches[pid]; w != nil && w.displayParams != nil {
					fullOpts = w.displayParams.Options
				}
			})
			if after == nil || (after.AgyTranscriptOnly && agyIdentity == "") || !agyPromptMatchesViewBound(orig, fullOpts, signature, after, false, agyIdentity != "") {
				return fmt.Errorf("agy navigation did not advance")
			}
			now := time.Now()
			if after.Cursor == next && !now.Before(nextInput) {
				break
			}
			if !now.Before(deadline) {
				return fmt.Errorf("agy navigation did not advance")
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

func (s *Server) deliverAgyWriteIn(pid int, signature string, prompt *screenprompt.Prompt, text, agyIdentity string) error {
	if err := s.navigateAgyRow(pid, signature, prompt, agyIdentity, prompt.TextID); err != nil {
		return err
	}
	var current *screenprompt.Prompt
	s.app.Do(func() { current = s.readScreenPrompt(pid) })
	if current == nil || current.Cursor < 0 || current.Cursor >= len(current.Items) || current.Items[current.Cursor] != prompt.TextID {
		return fmt.Errorf("agy write-in row changed")
	}
	if (agyIdentity != "" || current.AgyTranscriptOnly) && !s.verifyAgyTranscriptLive(pid, current, agyIdentity) {
		return fmt.Errorf("recorded agy question changed before opening write-in")
	}
	if err := s.screenInputChecked(pid, signature, "\r", true, nil, &current.Cursor); err != nil {
		return err
	}
	deadline := time.Now().Add(multiSelectSettle)
	for {
		interrupted := false
		var fullOpts []api.DecisionOption
		s.app.Do(func() {
			interrupted = s.screenUserActive(pid) || s.screenAnswerInterrupted(pid)
			current = s.readScreenPrompt(pid)
			if w := s.screenPrompts.watches[pid]; w != nil && w.displayParams != nil {
				fullOpts = w.displayParams.Options
			}
		})
		if interrupted {
			return fmt.Errorf("pane_user_active: external input interrupted delivery")
		}
		if current != nil && ((current.AgyTranscriptOnly && agyIdentity == "") || !agyPromptMatchesViewBound(prompt, fullOpts, signature, current, true, agyIdentity != "")) {
			return fmt.Errorf("question changed before agy editor opened")
		}
		if current != nil && current.TextOpen {
			break
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("agy editor did not open")
		}
		timer := time.NewTimer(eventWaitPoll)
		select {
		case <-timer.C:
		case <-s.decisions.stopped:
			timer.Stop()
			return fmt.Errorf("server stopped during input delivery")
		}
	}
	if (agyIdentity != "" || current.AgyTranscriptOnly) && !s.verifyAgyTranscriptEditLive(pid, current, agyIdentity) {
		return fmt.Errorf("recorded agy question changed before pasting write-in")
	}
	open := true
	empty := ""
	if err := s.screenInputCheckedPaste(pid, signature, text, true, &open, nil, true, &empty, nil); err != nil {
		return err
	}
	deadline = time.Now().Add(multiSelectSettle)
	for {
		interrupted := false
		var fullOpts []api.DecisionOption
		s.app.Do(func() {
			interrupted = s.screenUserActive(pid) || s.screenAnswerInterrupted(pid)
			current = s.readScreenPrompt(pid)
			if w := s.screenPrompts.watches[pid]; w != nil && w.displayParams != nil {
				fullOpts = w.displayParams.Options
			}
		})
		if interrupted {
			return fmt.Errorf("pane_user_active: external input interrupted delivery")
		}
		if current == nil || (current.AgyTranscriptOnly && agyIdentity == "") || !agyPromptMatchesViewBound(prompt, fullOpts, signature, current, true, agyIdentity != "") || !current.TextOpen {
			return fmt.Errorf("agy editor changed after paste")
		}
		if agyTextIdentity(current.TextValue) == agyTextIdentity(text) {
			break
		}
		if agyTextMatches(current.TextValue, text) {
			matched := agyTextIdentity(current.TextValue)
			if err := s.screenInputDelay(); err != nil {
				return err
			}
			s.app.Do(func() {
				interrupted = s.screenUserActive(pid) || s.screenAnswerInterrupted(pid)
				current = s.readScreenPrompt(pid)
				if w := s.screenPrompts.watches[pid]; w != nil && w.displayParams != nil {
					fullOpts = w.displayParams.Options
				}
			})
			if interrupted {
				return fmt.Errorf("pane_user_active: external input interrupted delivery")
			}
			if current == nil || (current.AgyTranscriptOnly && agyIdentity == "") || !agyPromptMatchesViewBound(prompt, fullOpts, signature, current, true, agyIdentity != "") || !current.TextOpen {
				return fmt.Errorf("agy editor changed after paste")
			}
			if agyTextIdentity(current.TextValue) == agyTextIdentity(text) ||
				(agyTextMatches(current.TextValue, text) && agyTextIdentity(current.TextValue) == matched) {
				break
			}
			continue
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("agy editor does not show the submitted text")
		}
		timer := time.NewTimer(eventWaitPoll)
		select {
		case <-timer.C:
		case <-s.decisions.stopped:
			timer.Stop()
			return fmt.Errorf("server stopped during input delivery")
		}
	}
	if (agyIdentity != "" || current.AgyTranscriptOnly) && !s.verifyAgyTranscriptEditLive(pid, current, agyIdentity) {
		return fmt.Errorf("recorded agy question changed before submitting write-in")
	}
	return s.screenInputCheckedPaste(pid, signature, "\r", true, &open, nil, false, &text, nil)
}
