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

// agyMailBlockedOnLoop checks in-memory state on the app loop (zero file I/O)
// to hold mail/nudges whenever an agy pane is waiting on an ask_question.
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
	if agyScreenHasAsk(pane) {
		return true
	}
	if scan := s.screenPrompts.agyTranscripts[pid]; scan != nil && scan.latest.transcriptPending && !agyScreenIsVisibleIdle(pane) {
		return true
	}
	return false
}

// agyAskBlockingDelivery runs in deliverMailWrite (under mailDelivery, off the
// app loop) immediately before WriteMail so neither a screen ask nor a pending
// ask_question in transcript_full.jsonl can receive a stray message + Enter.
func (s *Server) agyAskBlockingDelivery(pid int, pane *runtime.Pane, agySession string) bool {
	if pane == nil || pane.Snapshot().Dead {
		return false
	}
	if foregroundAgent(pane) != "agy" && pane.Snapshot().ScreenAgent() != "agy" {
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
	home, sessionID := agyHomeAndSessionForMail(pane, agySession)
	if home == "" || sessionID == "" {
		return false
	}
	if s.mailAgyCaches == nil {
		s.mailAgyCaches = map[int]*session.AgyQuestionCache{}
	}
	cache := s.mailAgyCaches[pid]
	if cache == nil {
		cache = new(session.AgyQuestionCache)
		s.mailAgyCaches[pid] = cache
	}
	questions, pending, ok := cache.ReadLatest(home, sessionID)
	return ok && pending && len(questions) > 0
}

func agyHomeAndSessionForMail(pane *runtime.Pane, agySession string) (string, string) {
	if agySession != "" {
		home := ""
		for _, item := range pane.SessionEnvironment() {
			if strings.HasPrefix(item, "HOME=") {
				home = strings.TrimPrefix(item, "HOME=")
			}
		}
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		return home, agySession
	}
	return resolveAgyHomeAndSession(pane, tui.AgentRecord{}, false)
}
