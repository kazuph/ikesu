package server

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/kazuph/ikesu/internal/agyview"
	"github.com/kazuph/ikesu/internal/detect"
	"github.com/kazuph/ikesu/internal/platform"
	"github.com/kazuph/ikesu/internal/runtime"
	"github.com/kazuph/ikesu/internal/screenprompt"
	"github.com/kazuph/ikesu/internal/session"
)

type agyMailPaneState struct {
	mu            sync.Mutex
	cache         session.AgyQuestionCache
	lastSessionID string
	seenActiveKey string
	cancelledKey  string
}

func (s *Server) mailAgyState(pid int) *agyMailPaneState {
	s.mailAgyMu.Lock()
	defer s.mailAgyMu.Unlock()
	if s.mailAgyCaches == nil {
		s.mailAgyCaches = map[int]*agyMailPaneState{}
	}
	st := s.mailAgyCaches[pid]
	if st == nil {
		st = &agyMailPaneState{}
		s.mailAgyCaches[pid] = st
	}
	return st
}

func (s *Server) deleteMailAgyCache(pid int) {
	s.mailAgyMu.Lock()
	delete(s.mailAgyCaches, pid)
	s.mailAgyMu.Unlock()
}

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

// agyScreenIsStrictlyIdle returns true only when agy's idle prompt is detected
// AND the screen ends cleanly at "? for shortcuts..." (with optional quota rows
// only, no subsequent prompt/question lines beginning below it).
func agyScreenIsStrictlyIdle(pane *runtime.Pane) bool {
	if pane == nil || pane.Snapshot().Dead {
		return false
	}
	screen := pane.ScreenText()
	d := detect.Detect("agy", detect.Input{Screen: screen})
	if d.State != detect.Idle || !d.VisibleIdle {
		return false
	}
	lines := strings.Split(screen, "\n")
	shortcutsIdx := -1
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "? for shortcuts") {
			shortcutsIdx = i
			break
		}
	}
	if shortcutsIdx < 0 {
		return false
	}
	// Validate that only optional quota rows follow "? for shortcuts".
	// Reuse agyview.Tail by synthesizing a valid status header row.
	tail := append([]string{"esc to cancel"}, lines[shortcutsIdx+1:]...)
	return agyview.Tail(tail)
}

func isAgyMailTarget(pane *runtime.Pane) bool {
	if pane == nil || pane.Snapshot().Dead {
		return false
	}
	return foregroundAgent(pane) == "agy" || pane.Snapshot().ScreenAgent() == "agy"
}

// agyMailBlockedOnLoop checks in-memory state on the app loop (zero file I/O)
// to hold mail/nudges whenever an agy pane has an active ask watch or visible
// ask screen. Transcript freshness is verified off the app loop in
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

// noteAgySeenActive records that an ask_question for (sessionID, stepIndex)
// was observed while active (either on screen or while non-idle) so a later
// user Esc cancellation back to strict idle releases mail without deadlocking.
func (s *Server) noteAgySeenActive(pid int, sessionID string, stepIndex int) {
	if sessionID == "" || stepIndex <= 0 {
		return
	}
	st := s.mailAgyState(pid)
	st.mu.Lock()
	if st.lastSessionID != sessionID {
		st.lastSessionID = sessionID
		st.seenActiveKey = ""
		st.cancelledKey = ""
	}
	st.seenActiveKey = fmt.Sprintf("%s:%d", sessionID, stepIndex)
	st.cancelledKey = ""
	st.mu.Unlock()
}

func (s *Server) noteAgySeenActiveIdentity(pid int, identity string) {
	if identity == "" {
		return
	}
	var tuple []any
	if err := json.Unmarshal([]byte(identity), &tuple); err != nil || len(tuple) < 3 {
		return
	}
	sid, ok1 := tuple[1].(string)
	stepF, ok2 := tuple[2].(float64)
	if !ok1 || !ok2 {
		return
	}
	s.noteAgySeenActive(pid, sid, int(stepF))
}

// recordVisibleAgyAsk opportunistically records the currently pending
// transcript step as seenActive whenever an ask prompt is visibly displayed on
// screen, even if mail arrived while the prompt was visible (P1-E).
func (s *Server) recordVisibleAgyAsk(pid int, pane *runtime.Pane) {
	home, sessionID, _, ok := resolveAgyLiveHomeAndSessionState(pane)
	if !ok || home == "" || sessionID == "" {
		return
	}
	st := s.mailAgyState(pid)
	st.mu.Lock()
	questions, pending, readOK := st.cache.ReadLatest(home, sessionID)
	if readOK && pending && len(questions) > 0 {
		if st.lastSessionID != sessionID {
			st.lastSessionID = sessionID
			st.seenActiveKey = ""
			st.cancelledKey = ""
		}
		st.seenActiveKey = fmt.Sprintf("%s:%d", sessionID, questions[0].StepIndex)
		st.cancelledKey = ""
	}
	st.mu.Unlock()
}

// legacyHandoffInputGuard returns a per-pane post-POLLOUT guard for raw bytes
// carried from an older server (0.4.450 or earlier) that included unguarded
// mail in PendingInputs. Panes without transferred mail (pure manual keystrokes)
// return nil and keep their raw bytes untouched.
func (s *Server) legacyHandoffInputGuard(transferredMailPanes, reportedAgyPanes map[int]bool) func(paneID int, pane *runtime.Pane) func() bool {
	if len(transferredMailPanes) == 0 {
		return nil
	}
	return func(paneID int, pane *runtime.Pane) func() bool {
		if !transferredMailPanes[paneID] || pane == nil || pane.Snapshot().Dead {
			return nil
		}
		wasReportedAgy := reportedAgyPanes[paneID]
		return func() bool {
			if pane.Snapshot().Dead {
				return false
			}
			if isAgyMailTarget(pane) || wasReportedAgy {
				return !s.agyAskBlockingDelivery(paneID, pane)
			}
			return true
		}
	}
}

// agyAskBlockingDelivery runs off the app loop (both before queueing a mail
// write and inside the PTY writer's post-POLLOUT pre-write guard).
func (s *Server) agyAskBlockingDelivery(pid int, pane *runtime.Pane) bool {
	_, blocked := s.agyAskBlockingDeliveryBound(pid, pane, "", false)
	return blocked
}

// agyAskBlockingDeliveryBound verifies agy ask safety and, when enforceBound is
// true, requires the live agy session to still match boundSession (preventing
// body bytes written to conversation A from sending CR into conversation B).
// It returns the observed live session ID and whether delivery must be blocked.
func (s *Server) agyAskBlockingDeliveryBound(pid int, pane *runtime.Pane, boundSession string, enforceBound bool) (string, bool) {
	if !isAgyMailTarget(pane) {
		return "", enforceBound
	}
	revBefore := pane.OutputRevision()
	if agyScreenHasAsk(pane) {
		s.recordVisibleAgyAsk(pid, pane)
		return "", true
	}
	strictIdle := agyScreenIsStrictlyIdle(pane)
	jobBefore := pane.LiveForegroundJob()
	if jobBefore.Incomplete {
		return "", true
	}
	home, sessionID, state, ok := resolveAgyLiveHomeAndSessionStateFromJob(pane, jobBefore)
	if !ok || home == "" || sessionID == "" {
		// Only a verified AgyPresenceAbsent (brand-new idle agy with no
		// presence lock and no conflicting launch flags) is allowed on strict
		// idle; Unknown and Ambiguous ALWAYS fail closed even on strictIdle.
		if enforceBound && boundSession != "" {
			return "", true
		}
		if strictIdle && state == session.AgyPresenceAbsent && !jobBefore.Incomplete && pane.OutputRevision() == revBefore && !agyScreenHasAsk(pane) {
			jobAfter := pane.LiveForegroundJob()
			if !jobAfter.Incomplete && jobAfter.ProcessGroupID == jobBefore.ProcessGroupID {
				_, _, stateAfter, okAfter := resolveAgyLiveHomeAndSessionStateFromJob(pane, jobAfter)
				if !okAfter && stateAfter == session.AgyPresenceAbsent {
					return "", false
				}
			}
		}
		return "", true
	}
	if enforceBound && sessionID != boundSession {
		return sessionID, true
	}
	st := s.mailAgyState(pid)
	st.mu.Lock()
	if st.lastSessionID != sessionID {
		st.lastSessionID = sessionID
		st.seenActiveKey = ""
		st.cancelledKey = ""
	}
	questions, pending, _, readOK := st.cache.ReadLatestMeta(home, sessionID)
	if !readOK {
		st.mu.Unlock()
		return sessionID, true
	}
	blocked := false
	if pending && len(questions) > 0 {
		key := fmt.Sprintf("%s:%d", sessionID, questions[0].StepIndex)
		if !strictIdle {
			st.seenActiveKey = key
			st.cancelledKey = ""
			blocked = true
		} else if st.seenActiveKey == key || st.cancelledKey == key {
			// Known ask observed while active (non-idle or visibly displayed)
			// that subsequently returned to strict idle (user cancelled via Esc).
			st.cancelledKey = key
			blocked = false
		} else {
			// Unseen pending ask while screen is still on strict idle (e.g.
			// brand-new ask written before its TUI redraws, even if OSC/quota
			// output arrived): always hold until displayed or answered.
			blocked = true
		}
	} else {
		st.seenActiveKey = ""
		st.cancelledKey = ""
		blocked = false
	}
	st.mu.Unlock()
	if blocked {
		return sessionID, true
	}
	// Re-check screen revision, ask screen, foreground group, and live session
	// identity after slow FD/file I/O so an in-flight presence switch cannot slip through.
	if agyScreenHasAsk(pane) || pane.OutputRevision() != revBefore || !isAgyMailTarget(pane) {
		return sessionID, true
	}
	jobAfter := pane.LiveForegroundJob()
	if jobAfter.Incomplete || jobAfter.ProcessGroupID != jobBefore.ProcessGroupID {
		return sessionID, true
	}
	_, sessionAfter, _, okAfter := resolveAgyLiveHomeAndSessionStateFromJob(pane, jobAfter)
	if !okAfter || sessionAfter != sessionID {
		return sessionID, true
	}
	return sessionID, false
}

// resolveAgyLiveHomeAndSession is the single live-evidence identifier shared
// by both mail delivery guards and answer verification. It relies solely on
// session.ObserveAgyLiveSession (unique presence lock, or consistent agy-only
// launch flag when presence is verified absent) and never falls back to stale
// stored SessionRecords or non-agy processes.
func resolveAgyLiveHomeAndSession(pane *runtime.Pane) (string, string, bool) {
	home, id, _, ok := resolveAgyLiveHomeAndSessionState(pane)
	return home, id, ok
}

func resolveAgyLiveHomeAndSessionState(pane *runtime.Pane) (string, string, session.AgyPresenceState, bool) {
	if pane == nil || pane.Snapshot().Dead {
		return "", "", session.AgyPresenceUnknown, false
	}
	return resolveAgyLiveHomeAndSessionStateFromJob(pane, pane.LiveForegroundJob())
}

func resolveAgyLiveHomeAndSessionStateFromJob(pane *runtime.Pane, job platform.ForegroundJob) (string, string, session.AgyPresenceState, bool) {
	if pane == nil || job.Incomplete {
		return "", "", session.AgyPresenceUnknown, false
	}
	home := agyPaneHome(pane)
	if home == "" {
		return "", "", session.AgyPresenceUnknown, false
	}
	id, state, ok := session.ObserveAgyLiveSessionState(home, job)
	if !ok || id == "" {
		return home, "", state, false
	}
	return home, id, state, true
}

func agyPaneHome(pane *runtime.Pane) string {
	if pane == nil {
		return ""
	}
	for _, item := range pane.SessionEnvironment() {
		if strings.HasPrefix(item, "HOME=") {
			return strings.TrimPrefix(item, "HOME=")
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}
