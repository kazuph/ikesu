package server

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/runtime"
	"github.com/kazuph/ikesu/internal/screenprompt"
	"github.com/kazuph/ikesu/internal/session"
)

// agy writes the ask_question tool call to transcript_full.jsonl before its TUI
// finishes painting the prompt, so a short async wait avoids flashing a clipped
// TruncatedNotice before the full text arrives.
const agyTranscriptWait = 500 * time.Millisecond

type agyTranscriptResult struct {
	started   time.Time
	signature string
	id        string
	params    api.DecisionCreateParams
	ok        bool
}

type agyTranscriptScan struct {
	result chan agyTranscriptResult
	latest agyTranscriptResult
	cache  session.AgyQuestionCache
}

func agyVisibleQuestionText(p *screenprompt.Prompt) string {
	if p == nil {
		return ""
	}
	text := p.Params.Title
	if p.Params.Body != nil && strings.HasPrefix(*p.Params.Body, p.Params.Title) {
		text = *p.Params.Body
	}
	return strings.TrimSpace(strings.TrimPrefix(text, screenprompt.TruncatedNotice))
}

func agyOptionLabelMatches(screenLabel, transcriptLabel string) bool {
	s := screenprompt.NormalizeAgyExactText(screenLabel)
	t := screenprompt.NormalizeAgyExactText(transcriptLabel)
	if s == "" || t == "" {
		return false
	}
	if s == t {
		return true
	}
	for _, ell := range []string{"…", "..."} {
		if strings.HasSuffix(s, ell) {
			prefix := strings.TrimSuffix(s, ell)
			if prefix != "" && strings.HasPrefix(t, prefix) {
				return true
			}
		}
	}
	return false
}

// agyQuestionTextMatches compares a parsed screen prompt's question text
// against a transcript question: complete ("Question X/Y:", !Truncated) prompts
// require exact or explicit ellipsis agreement, while genuinely top-clipped
// (Truncated) prompts allow suffix (or explicit ellipsis) agreement (R15 P1-2),
// preserving internal consecutive ASCII spaces and full-width spaces (R19 P1-C).
func agyQuestionTextMatches(p *screenprompt.Prompt, transcriptQuestion string) bool {
	visible := screenprompt.NormalizeAgyExactText(agyVisibleQuestionText(p))
	if visible == "" {
		return true
	}
	full := screenprompt.NormalizeAgyExactText(transcriptQuestion)
	if full == "" {
		return false
	}
	if !p.Truncated {
		return visible == full || agyOptionLabelMatches(visible, full)
	}
	return strings.HasSuffix(full, visible) || agyOptionLabelMatches(visible, full)
}

func matchAgyQuestion(p *screenprompt.Prompt, q session.AgyQuestion) bool {
	if p == nil || !p.AgyQuestion || q.Question == "" || p.Params.MultiSelect != q.Multi {
		return false
	}
	if !p.Truncated && p.Total > 0 {
		if q.Total != p.Total || q.Index != p.Question {
			return false
		}
	} else if p.Truncated && !p.TextOpen {
		if p.Total == 1 && q.Index != q.Total {
			return false
		}
		if p.Total > 1 && q.Index >= q.Total {
			return false
		}
	}
	if p.TextOpen && p.IsEditorSubmitAll() && q.Index != q.Total {
		return false
	}
	if p.AgyTranscriptOnly {
		writeInID, err := strconv.Atoi(p.TextID)
		if err != nil || writeInID < 2 || len(q.Options) != writeInID-1 {
			return false
		}
		if !agyQuestionTextMatches(p, q.Question) {
			return false
		}
		// Fail closed when neither visible rows nor continuous history recover
		// any regular options (P1-4).
		if len(p.Params.Options) == 0 {
			return false
		}
		for _, opt := range p.Params.Options {
			idx, err := strconv.Atoi(opt.ID)
			if err != nil || idx < 1 || idx > len(q.Options) {
				return false
			}
			if !agyOptionLabelMatches(opt.Label, q.Options[idx-1]) {
				return false
			}
		}
		return true
	}
	if len(p.Params.Options) != len(q.Options) {
		return false
	}
	if screenprompt.NormalizeAgyExactText(agyVisibleQuestionText(p)) == "" || !agyQuestionTextMatches(p, q.Question) {
		return false
	}
	for i, opt := range p.Params.Options {
		if !agyOptionLabelMatches(opt.Label, q.Options[i]) {
			return false
		}
	}
	return true
}

func chooseAgyQuestion(p *screenprompt.Prompt, questions []session.AgyQuestion) *session.AgyQuestion {
	var match *session.AgyQuestion
	for i := range questions {
		if !matchAgyQuestion(p, questions[i]) {
			continue
		}
		if match != nil {
			// Ambiguous match across multiple questions in the same ask_question call.
			return nil
		}
		match = &questions[i]
	}
	return match
}

func agyQuestionPresentation(p api.DecisionCreateParams, q session.AgyQuestion) api.DecisionCreateParams {
	p.Title = q.Question
	p.Body = nil
	if q.Total > 0 {
		lbl := fmt.Sprintf("Question %d/%d", q.Index, q.Total)
		p.QuestionLabel = &lbl
	}
	if len(q.Options) > 0 {
		opts := make([]api.DecisionOption, len(q.Options))
		for i, label := range q.Options {
			opts[i] = api.DecisionOption{ID: strconv.Itoa(i + 1), Label: label, Role: "other"}
		}
		p.Options = opts
	} else {
		p.Options = append([]api.DecisionOption(nil), p.Options...)
	}
	return screenprompt.PresentParams(p)
}

func agyQuestionIdentity(sessionID string, q session.AgyQuestion) string {
	identity, _ := json.Marshal([]any{"agy", sessionID, q.StepIndex, q.Index})
	return string(identity)
}

func readAgyTranscript(home, sessionID string, p *screenprompt.Prompt, cache *session.AgyQuestionCache) (string, api.DecisionCreateParams, bool) {
	if home == "" || sessionID == "" || p == nil || !p.AgyQuestion {
		return "", api.DecisionCreateParams{}, false
	}
	if cache == nil {
		cache = new(session.AgyQuestionCache)
	}
	questions, pending, ok := cache.ReadLatest(home, sessionID)
	if !ok || !pending || len(questions) == 0 {
		return "", api.DecisionCreateParams{}, false
	}
	match := chooseAgyQuestion(p, questions)
	if match == nil {
		return "", api.DecisionCreateParams{}, false
	}
	params := agyQuestionPresentation(p.Params, *match)
	return agyQuestionIdentity(sessionID, *match), params, true
}

// verifyAgyTranscriptLive runs off the app loop before sending keys for a
// transcript-backed agy prompt so a stale, replaced, or switched-session
// question is refused.
func (s *Server) verifyAgyTranscriptLive(pid int, prompt *screenprompt.Prompt, expectedIdentity string) bool {
	if prompt == nil || expectedIdentity == "" {
		return false
	}
	var pane *runtime.Pane
	s.app.Do(func() { pane = s.sup.Get(pid) })
	return s.verifyAgyTranscriptLiveForPane(pid, pane, prompt, expectedIdentity)
}

func (s *Server) verifyAgyTranscriptLiveForPane(pid int, pane *runtime.Pane, prompt *screenprompt.Prompt, expectedIdentity string) bool {
	if pane == nil || pane.Snapshot().Dead || prompt == nil || expectedIdentity == "" {
		return false
	}
	jobBefore := pane.LiveForegroundJob()
	home, sessionID, _, ok := resolveAgyLiveHomeAndSessionStateFromJob(pane, jobBefore)
	if !ok || home == "" || sessionID == "" {
		return false
	}
	startsBefore, okStarts := agentProcessStarts(jobBefore, "agy")
	if !okStarts {
		return false
	}
	if s.agyVerifyBeforeLockHook != nil {
		s.agyVerifyBeforeLockHook()
	}
	st := s.mailAgyState(pid)
	st.mu.Lock()
	questions, pending, snapInfo, readPath, readOK := st.cache.ReadLatestSnapshot(home, sessionID)
	st.mu.Unlock()
	if !readOK || !pending || len(questions) == 0 {
		return false
	}
	match := chooseAgyQuestion(prompt, questions)
	if match == nil || agyQuestionIdentity(sessionID, *match) != expectedIdentity {
		return false
	}
	// Re-verify live agy presence, foreground process generation, and transcript
	// file identity AFTER releasing st.mu. Run transcriptSnapshotUnchanged
	// BEFORE the final LiveForegroundJob check so any foreground switch during
	// FD enumeration or file Stat is caught last (P1-1 / P1-6 / 重大7).
	jobAfter := pane.LiveForegroundJob()
	if !sameAgentProcessStarts(jobAfter, "agy", jobBefore.ProcessGroupID, startsBefore) {
		return false
	}
	_, sessionAfter, _, okAfter := resolveAgyLiveHomeAndSessionStateFromJob(pane, jobAfter)
	if !okAfter || sessionAfter != sessionID {
		return false
	}
	if !transcriptSnapshotUnchanged(home, sessionID, readPath, snapInfo) {
		return false
	}
	if s.agyAfterFinalStatHook != nil {
		s.agyAfterFinalStatHook()
	}
	if s.agyAfterSecondFDHook != nil {
		s.agyAfterSecondFDHook()
	}
	jobFinal := pane.LiveForegroundJob()
	return sameAgentProcessStarts(jobFinal, "agy", jobBefore.ProcessGroupID, startsBefore)
}

// verifyAgyTranscriptEditLive verifies off the app loop that expectedIdentity
// is still pending for the live agy session AND that the currently visible
// Write-in editor screen (question number, visible body, options, and finality)
// is consistent with that exact question rather than another question in the
// same ask_question call.
func (s *Server) verifyAgyTranscriptEditLive(pid int, current *screenprompt.Prompt, expectedIdentity string) bool {
	if current == nil || !current.AgyQuestion || !current.TextOpen || expectedIdentity == "" {
		return false
	}
	var pane *runtime.Pane
	s.app.Do(func() { pane = s.sup.Get(pid) })
	return s.verifyAgyTranscriptEditLiveForPane(pid, pane, current, expectedIdentity)
}

func (s *Server) verifyAgyTranscriptEditLiveForPane(pid int, pane *runtime.Pane, current *screenprompt.Prompt, expectedIdentity string) bool {
	if pane == nil || pane.Snapshot().Dead || current == nil || !current.AgyQuestion || !current.TextOpen || expectedIdentity == "" {
		return false
	}
	jobBefore := pane.LiveForegroundJob()
	home, sessionID, _, ok := resolveAgyLiveHomeAndSessionStateFromJob(pane, jobBefore)
	if !ok || home == "" || sessionID == "" {
		return false
	}
	startsBefore, okStarts := agentProcessStarts(jobBefore, "agy")
	if !okStarts {
		return false
	}
	if s.agyVerifyBeforeLockHook != nil {
		s.agyVerifyBeforeLockHook()
	}
	st := s.mailAgyState(pid)
	st.mu.Lock()
	questions, pending, snapInfo, readPath, readOK := st.cache.ReadLatestSnapshot(home, sessionID)
	st.mu.Unlock()
	if !readOK || !pending || len(questions) == 0 {
		return false
	}
	matchCount := 0
	var matchedID string
	for i := range questions {
		if matchAgyEditAgainstQuestion(current, questions[i]) {
			matchCount++
			matchedID = agyQuestionIdentity(sessionID, questions[i])
		}
	}
	if matchCount != 1 || matchedID != expectedIdentity {
		return false
	}
	// Re-verify live agy presence, transcript file identity, and final live
	// foreground process generation after releasing st.mu (P1-1 / P1-6).
	jobAfter := pane.LiveForegroundJob()
	if !sameAgentProcessStarts(jobAfter, "agy", jobBefore.ProcessGroupID, startsBefore) {
		return false
	}
	_, sessionAfter, _, okAfter := resolveAgyLiveHomeAndSessionStateFromJob(pane, jobAfter)
	if !okAfter || sessionAfter != sessionID {
		return false
	}
	if !transcriptSnapshotUnchanged(home, sessionID, readPath, snapInfo) {
		return false
	}
	if s.agyAfterFinalStatHook != nil {
		s.agyAfterFinalStatHook()
	}
	if s.agyAfterSecondFDHook != nil {
		s.agyAfterSecondFDHook()
	}
	jobFinal := pane.LiveForegroundJob()
	return sameAgentProcessStarts(jobFinal, "agy", jobBefore.ProcessGroupID, startsBefore)
}

func transcriptSnapshotUnchanged(home, sessionID, readPath string, snapInfo os.FileInfo) bool {
	if snapInfo == nil || readPath == "" {
		return false
	}
	afterPath, ok := session.AgyTranscriptPath(home, sessionID)
	if !ok || afterPath != readPath {
		return false
	}
	afterStat, err := os.Stat(afterPath)
	if err != nil || !afterStat.Mode().IsRegular() {
		return false
	}
	return os.SameFile(snapInfo, afterStat) && afterStat.Size() == snapInfo.Size() && afterStat.ModTime().Equal(snapInfo.ModTime())
}

func matchAgyEditAgainstQuestion(current *screenprompt.Prompt, q session.AgyQuestion) bool {
	if current == nil || !current.AgyQuestion || !current.TextOpen || q.Question == "" {
		return false
	}
	if current.Params.MultiSelect != q.Multi {
		return false
	}
	writeInID, err := strconv.Atoi(current.TextID)
	if err != nil || writeInID < 2 || len(q.Options) != writeInID-1 {
		return false
	}
	if !current.Truncated && current.Total > 0 {
		if q.Total != current.Total || q.Index != current.Question {
			return false
		}
	}
	if current.IsEditorSubmitAll() && q.Index != q.Total {
		return false
	}
	if !agyQuestionTextMatches(current, q.Question) {
		return false
	}
	// Fail closed when neither visible rows nor continuous history recover
	// any regular options (P1-4).
	if len(current.Params.Options) == 0 {
		return false
	}
	for _, opt := range current.Params.Options {
		idx, err := strconv.Atoi(opt.ID)
		if err != nil || idx < 1 || idx > len(q.Options) {
			return false
		}
		if !agyOptionLabelMatches(opt.Label, q.Options[idx-1]) {
			return false
		}
	}
	return true
}

func (s *Server) hasAgySession(pid int) bool {
	pane := s.sup.Get(pid)
	if pane == nil || pane.Snapshot().Dead {
		return false
	}
	rec, hasRec := s.app.SessionRecord(pid)
	return hasRec && rec.Agent == "agy" && rec.Kind == "id" && rec.Value != ""
}

func (s *Server) pollAgyTranscript(pid int, p *screenprompt.Prompt) (string, api.DecisionCreateParams, bool, bool) {
	if p == nil || !p.AgyQuestion {
		return "", api.DecisionCreateParams{}, false, false
	}
	pane := s.sup.Get(pid)
	if pane == nil || pane.Snapshot().Dead {
		return "", api.DecisionCreateParams{}, false, false
	}
	if s.screenPrompts.agyTranscripts == nil {
		s.screenPrompts.agyTranscripts = map[int]*agyTranscriptScan{}
	}
	scan := s.screenPrompts.agyTranscripts[pid]
	if scan == nil {
		scan = &agyTranscriptScan{}
		s.screenPrompts.agyTranscripts[pid] = scan
	}
	// Decision scanning is completely decoupled from mail Esc release authority
	// (P1-1 / P2-1): never acquire st.mu or mutate seenActiveKey here. Visible
	// ask episodes are observed solely via observeVisibleAgyAsk (st.recMu only).
	if scan.result != nil {
		select {
		case scan.latest = <-scan.result:
			scan.result = nil
		default:
		}
	}
	signature := agyTranscriptPollKey(p)
	if scan.result == nil {
		scan.result = make(chan agyTranscriptResult, 1)
		result := scan.result
		copyPrompt := *p
		copyPrompt.Params.Options = append([]api.DecisionOption(nil), p.Params.Options...)
		started := time.Now()
		pollHook := s.agyPollTranscriptHook
		go func() {
			if pollHook != nil {
				pollHook()
			}
			home, sessionID, liveOK := resolveAgyLiveHomeAndSession(pane)
			if !liveOK {
				result <- agyTranscriptResult{started: started, signature: signature}
				return
			}
			id, params, ok := readAgyTranscript(home, sessionID, &copyPrompt, &scan.cache)
			result <- agyTranscriptResult{started: started, signature: signature, id: id, params: params, ok: ok}
		}()
	}
	if scan.latest.signature == signature {
		return scan.latest.id, scan.latest.params, scan.latest.ok, false
	}
	return "", api.DecisionCreateParams{}, false, true
}

func agyTranscriptPollKey(p *screenprompt.Prompt) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s|%d/%d|tr=%t|to=%t|ed=%t|sa=%t|tid=%s|txt=%s",
		p.Signature(), p.Question, p.Total, p.Truncated, p.AgyTranscriptOnly,
		p.TextOpen, p.IsEditorSubmitAll(), p.TextID, agyVisibleQuestionText(p))
	for _, opt := range p.Params.Options {
		fmt.Fprintf(&b, "|%s=%s", opt.ID, opt.Label)
	}
	return b.String()
}

func (s *Server) waitAgyQuestion(pid int, w *screenPromptWatch, matched, pending bool) bool {
	if w == nil || w.agyDeadline.IsZero() || matched {
		return false
	}
	if !pending {
		return false
	}
	return time.Now().Before(w.agyDeadline)
}
