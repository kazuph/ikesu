package server

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/detect"
	"github.com/kazuph/ikesu/internal/platform"
	"github.com/kazuph/ikesu/internal/runtime"
	"github.com/kazuph/ikesu/internal/screenprompt"
	"github.com/kazuph/ikesu/internal/session"
	"github.com/kazuph/ikesu/internal/tui"
)

// agy writes the ask_question tool call to transcript_full.jsonl before its TUI
// finishes painting the prompt, so a short async wait avoids flashing a clipped
// TruncatedNotice before the full text arrives.
const agyTranscriptWait = 500 * time.Millisecond

type agyTranscriptResult struct {
	started           time.Time
	signature         string
	id                string
	params            api.DecisionCreateParams
	ok                bool
	transcriptPending bool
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
	s := compactQuestion(screenLabel)
	t := compactQuestion(transcriptLabel)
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
	if p.AgyTranscriptOnly {
		writeInID, err := strconv.Atoi(p.TextID)
		if err != nil || writeInID < 2 || len(q.Options) != writeInID-1 {
			return false
		}
		if visible := compactQuestion(agyVisibleQuestionText(p)); visible != "" && !strings.Contains(compactQuestion(q.Question), visible) {
			return false
		}
		if len(p.Params.Options) == 0 && q.Total != 1 {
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
	visible := compactQuestion(agyVisibleQuestionText(p))
	if visible == "" || !strings.Contains(compactQuestion(q.Question), visible) {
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

func foregroundHasAgyProcess(job platform.ForegroundJob) bool {
	for _, proc := range job.Processes {
		argv0 := ""
		if len(proc.Argv) > 0 {
			argv0 = proc.Argv[0]
		}
		if detect.Identify(proc.Name, argv0) == "agy" {
			return true
		}
	}
	return false
}

// resolveAgyHomeAndSession prefers live foreground session evidence over a
// stored SessionRecord so switching conversations inside an agy pane cannot
// consult the previous conversation's transcript. When a real agy process is
// in the foreground, only verified live evidence (unique presence lock, or
// explicit launch flag when presence is verified absent) is trusted; stored
// rec is used only when no foreground agy process exists (e.g. unit fixtures).
func resolveAgyHomeAndSession(pane *runtime.Pane, rec tui.AgentRecord, hasRec bool) (string, string) {
	if pane == nil {
		return "", ""
	}
	env := pane.SessionEnvironment()
	home := ""
	for _, item := range env {
		if strings.HasPrefix(item, "HOME=") {
			home = strings.TrimPrefix(item, "HOME=")
		}
	}
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return "", ""
		}
	}
	job := pane.LiveForegroundJob()
	if job.Incomplete {
		return home, ""
	}
	id, state := session.ObserveAgyPresence(job, env)
	switch state {
	case session.AgyPresenceUnique:
		if id != "" {
			return home, id
		}
		return home, ""
	case session.AgyPresenceAmbiguous:
		return home, ""
	case session.AgyPresenceAbsent:
		for _, proc := range job.Processes {
			if value, _, ok := session.ObserveNativeResume(proc); ok && value != "" {
				return home, value
			}
		}
		return home, ""
	case session.AgyPresenceUnknown:
	}
	if foregroundHasAgyProcess(job) {
		// Real agy process with unknown presence (unreadable FDs): fail closed.
		return home, ""
	}
	if hasRec && rec.Agent == "agy" && rec.Kind == "id" && rec.Value != "" {
		return home, rec.Value
	}
	return home, ""
}

func readAgyTranscript(home, sessionID string, p *screenprompt.Prompt, cache *session.AgyQuestionCache) (string, api.DecisionCreateParams, bool) {
	id, params, ok, _ := readAgyTranscriptWithState(home, sessionID, p, cache)
	return id, params, ok
}

func readAgyTranscriptWithState(home, sessionID string, p *screenprompt.Prompt, cache *session.AgyQuestionCache) (string, api.DecisionCreateParams, bool, bool) {
	if home == "" || sessionID == "" || p == nil || !p.AgyQuestion {
		return "", api.DecisionCreateParams{}, false, false
	}
	if cache == nil {
		cache = new(session.AgyQuestionCache)
	}
	questions, pending, ok := cache.ReadLatest(home, sessionID)
	if !ok || !pending || len(questions) == 0 {
		return "", api.DecisionCreateParams{}, false, false
	}
	match := chooseAgyQuestion(p, questions)
	if match == nil {
		return "", api.DecisionCreateParams{}, false, true
	}
	params := agyQuestionPresentation(p.Params, *match)
	identity, _ := json.Marshal([]any{"agy", sessionID, match.StepIndex, match.Index})
	return string(identity), params, true, true
}

// verifyAgyTranscriptLive runs off the app loop before sending keys for a
// transcript-backed agy prompt so a stale or replaced question is refused.
func (s *Server) verifyAgyTranscriptLive(pid int, prompt *screenprompt.Prompt, expectedIdentity string) bool {
	if prompt == nil || expectedIdentity == "" {
		return false
	}
	pane, rec, hasRec := s.agyPaneSnapshotForVerify(pid)
	if pane == nil {
		return false
	}
	home, sessionID := resolveAgyHomeAndSession(pane, rec, hasRec)
	id, _, ok := readAgyTranscript(home, sessionID, prompt, nil)
	return ok && id == expectedIdentity
}

// verifyAgyTranscriptIdentityLive verifies off the app loop that the exact
// recorded agy question identity (sessionID, stepIndex, questionIndex) is still
// pending in transcript_full.jsonl, including while the Write-in editor is open
// and has clipped additional rows off the top of the viewport.
func (s *Server) verifyAgyTranscriptIdentityLive(pid int, expectedIdentity string) bool {
	if expectedIdentity == "" {
		return false
	}
	pane, rec, hasRec := s.agyPaneSnapshotForVerify(pid)
	if pane == nil {
		return false
	}
	home, sessionID := resolveAgyHomeAndSession(pane, rec, hasRec)
	if home == "" || sessionID == "" {
		return false
	}
	var cache session.AgyQuestionCache
	questions, pending, ok := cache.ReadLatest(home, sessionID)
	if !ok || !pending || len(questions) == 0 {
		return false
	}
	for _, q := range questions {
		identity, _ := json.Marshal([]any{"agy", sessionID, q.StepIndex, q.Index})
		if string(identity) == expectedIdentity {
			return true
		}
	}
	return false
}

func (s *Server) agyPaneSnapshotForVerify(pid int) (*runtime.Pane, tui.AgentRecord, bool) {
	var pane *runtime.Pane
	var rec tui.AgentRecord
	var hasRec bool
	s.app.Do(func() {
		pane = s.sup.Get(pid)
		rec, hasRec = s.app.SessionRecord(pid)
	})
	if pane == nil || pane.Snapshot().Dead {
		return nil, tui.AgentRecord{}, false
	}
	return pane, rec, hasRec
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
	rec, hasRec := s.app.SessionRecord(pid)
	if s.screenPrompts.agyTranscripts == nil {
		s.screenPrompts.agyTranscripts = map[int]*agyTranscriptScan{}
	}
	scan := s.screenPrompts.agyTranscripts[pid]
	if scan == nil {
		scan = &agyTranscriptScan{}
		s.screenPrompts.agyTranscripts[pid] = scan
	}
	if scan.result != nil {
		select {
		case scan.latest = <-scan.result:
			scan.result = nil
		default:
		}
	}
	signature := p.Signature()
	if !p.AgyTranscriptOnly && scan.latest.signature == signature && scan.latest.ok {
		return scan.latest.id, scan.latest.params, true, false
	}
	if scan.result == nil {
		scan.result = make(chan agyTranscriptResult, 1)
		result := scan.result
		copyPrompt := *p
		copyPrompt.Params.Options = append([]api.DecisionOption(nil), p.Params.Options...)
		started := time.Now()
		go func() {
			home, sessionID := resolveAgyHomeAndSession(pane, rec, hasRec)
			id, params, ok, transcriptPending := readAgyTranscriptWithState(home, sessionID, &copyPrompt, &scan.cache)
			result <- agyTranscriptResult{started: started, signature: signature, id: id, params: params, ok: ok, transcriptPending: transcriptPending}
		}()
	}
	if scan.latest.signature == signature {
		return scan.latest.id, scan.latest.params, scan.latest.ok, false
	}
	return "", api.DecisionCreateParams{}, false, true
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
