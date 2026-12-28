package server

import (
	"os"
	"strings"

	"github.com/kazuph/ikesu/internal/agyview"
	"github.com/kazuph/ikesu/internal/detect"
	"github.com/kazuph/ikesu/internal/runtime"
	"github.com/kazuph/ikesu/internal/screenprompt"
	"github.com/kazuph/ikesu/internal/session"
	"github.com/kazuph/ikesu/internal/tui"
)

func agyLinesHaveAsk(lines []string) bool {
	if agyview.HasCurrentFooter(lines) || screenprompt.Parse("agy", lines) != nil || screenprompt.ParseAgyTranscriptCandidate(lines) != nil {
		return true
	}
	// Multi-select agy questions are excluded from decision prompts but still
	// consume Enter if mail is typed into them.
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if strings.Contains(t, "↑/↓ Navigate") && strings.Contains(t, "Toggle") && strings.Contains(t, "esc Skip") {
			return agyview.Tail(lines[i+1:])
		}
	}
	return false
}

func agyScreenHasAsk(pane *runtime.Pane) bool {
	if pane == nil || pane.Snapshot().Dead {
		return false
	}
	return agyLinesHaveAsk(pane.DetectionScreenLines()) || agyLinesHaveAsk(pane.DetectionLines())
}

func agyScreenIsVisibleIdle(pane *runtime.Pane) bool {
	if pane == nil || pane.Snapshot().Dead {
		return false
	}
	d := detect.Detect("agy", detect.Input{Screen: pane.ScreenText()})
	return d.State == detect.Idle && d.VisibleIdle
}

func (s *Server) agySessionIDOnLoop(pid int) string {
	rec, ok := s.app.SessionRecord(pid)
	if ok && rec.Agent == "agy" && rec.Kind == "id" {
		return rec.Value
	}
	return ""
}

func isAgyMailTarget(pane *runtime.Pane) bool {
	if pane == nil || pane.Snapshot().Dead {
		return false
	}
	return foregroundAgent(pane) == "agy" || pane.Snapshot().ScreenAgent() == "agy"
}

// agyMailBlockedOnLoop checks in-memory state on the app loop (zero file I/O)
// to hold mail/nudges whenever an agy pane has an active ask watch or visible
// ask screen. Transcript freshness is always re-verified off the app loop in
// agyAskBlockingDelivery so stale cached pending states never stall mail.
func (s *Server) agyMailBlockedOnLoop(pid int, pane *runtime.Pane) bool {
	if pane == nil || pane.Snapshot().Dead {
		return false
	}
	if s.screenPromptAgent(pid, pane.Snapshot()) != "agy" {
		return false
	}
	if w := s.screenPrompts.watches[pid]; w != nil && !w.resolved && w.prompt != nil && w.prompt.AgyQuestion {
		return true
	}
	return agyScreenHasAsk(pane)
}

// agyAskBlockingDelivery runs off the app loop (both in deliverMailWrite and
// inside the PTY writer pre-write check) so neither a visible ask screen, a
// pending ask_question in transcript_full.jsonl, nor an unreadable/unverified
// non-idle agy session can receive a stray message + Enter.
func (s *Server) agyAskBlockingDelivery(pid int, pane *runtime.Pane, recordedSession string) bool {
	if !isAgyMailTarget(pane) {
		return false
	}
	if agyScreenHasAsk(pane) {
		return true
	}
	// An explicit idle prompt ("? for shortcuts") proves the turn is no longer
	// waiting on ask_question, avoiding deadlocks after esc-to-cancel aborts.
	if agyScreenIsVisibleIdle(pane) {
		return false
	}
	home, sessionID, ok := resolveAgyHomeAndSessionForMail(pane, recordedSession)
	if !ok || home == "" || sessionID == "" {
		// Fail closed while non-idle: cannot verify that no ask_question is pending.
		return true
	}
	s.mailAgyMu.Lock()
	defer s.mailAgyMu.Unlock()
	if s.mailAgyCaches == nil {
		s.mailAgyCaches = map[int]*session.AgyQuestionCache{}
	}
	cache := s.mailAgyCaches[pid]
	if cache == nil {
		cache = new(session.AgyQuestionCache)
		s.mailAgyCaches[pid] = cache
	}
	questions, pending, readOK := cache.ReadLatest(home, sessionID)
	if !readOK {
		// Fail closed while non-idle when the transcript cannot be read.
		return true
	}
	return pending && len(questions) > 0
}

// resolveAgyHomeAndSessionForMail re-verifies the live foreground agy session
// before falling back to recordedSession, failing closed on incomplete process
// snapshots so a queued mail never trusts a stale session ID.
func resolveAgyHomeAndSessionForMail(pane *runtime.Pane, recordedSession string) (string, string, bool) {
	if pane == nil {
		return "", "", false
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
			return "", "", false
		}
	}
	job := pane.LiveForegroundJob()
	if job.Incomplete {
		return home, "", false
	}
	if id, state := session.ObserveAgyPresence(job, env); state == session.AgyPresenceUnique && id != "" {
		return home, id, true
	} else if state == session.AgyPresenceAmbiguous {
		return home, "", false
	}
	for _, proc := range job.Processes {
		if value, _, ok := session.ObserveNativeResume(proc); ok && value != "" {
			return home, value, true
		}
	}
	if recordedSession != "" {
		return home, recordedSession, true
	}
	// Fallback through resolveAgyHomeAndSession only when already checked above.
	_, id := resolveAgyHomeAndSession(pane, tui.AgentRecord{}, false)
	if id == "" {
		return home, "", false
	}
	return home, id, true
}
