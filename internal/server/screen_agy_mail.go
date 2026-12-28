package server

import (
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
	seenActiveKey string
	cancelledKey  string
	hadIdle       bool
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

// agyAskBlockingDelivery runs off the app loop (both before queueing a mail
// write and inside the PTY writer's post-POLLOUT pre-write guard). It uses a
// per-pane mutex so one slow pane never stalls other panes or handoff, checks
// screen revision and foreground stability around slow FD/file I/O, and
// distinguishes cancelled-to-idle prompts from newly written pending prompts
// whose TUI has not finished painting yet.
func (s *Server) agyAskBlockingDelivery(pid int, pane *runtime.Pane) bool {
	if !isAgyMailTarget(pane) {
		return false
	}
	revBefore := pane.OutputRevision()
	if agyScreenHasAsk(pane) {
		return true
	}
	strictIdle := agyScreenIsStrictlyIdle(pane)
	jobBefore := pane.LiveForegroundJob()
	if jobBefore.Incomplete {
		return true
	}
	home, sessionID, ok := resolveAgyLiveHomeAndSessionFromJob(pane, jobBefore)
	if !ok || home == "" || sessionID == "" {
		// Even on strictIdle, require verified live agy session if the screen
		// changed; if strictIdle and no session lock exists yet (brand-new idle
		// agy before first conversation), allow only when no ask is visible.
		if strictIdle && !jobBefore.Incomplete && pane.OutputRevision() == revBefore && !agyScreenHasAsk(pane) {
			return false
		}
		return true
	}
	st := s.mailAgyState(pid)
	st.mu.Lock()
	questions, pending, modTime, readOK := st.cache.ReadLatestMeta(home, sessionID)
	if !readOK {
		st.mu.Unlock()
		return true
	}
	blocked := false
	if pending && len(questions) > 0 {
		key := fmt.Sprintf("%s:%d", sessionID, questions[0].StepIndex)
		if !strictIdle {
			st.seenActiveKey = key
			st.cancelledKey = ""
			blocked = true
		} else if st.seenActiveKey == key || st.cancelledKey == key {
			// Known ask that transitioned from non-idle back to strict idle (cancelled).
			st.cancelledKey = key
			st.hadIdle = true
			blocked = false
		} else if st.hadIdle {
			// Pane was already idle and a new pending ask appeared before TUI painted.
			blocked = true
		} else {
			// First observation on a strict idle screen: treat as already-cancelled
			// only if the idle output occurred at or after the transcript write.
			lastOut := pane.LastOutputTime()
			if !lastOut.IsZero() && !modTime.After(lastOut) {
				st.cancelledKey = key
				st.hadIdle = true
				blocked = false
			} else {
				blocked = true
			}
		}
	} else {
		st.seenActiveKey = ""
		st.cancelledKey = ""
		if strictIdle {
			st.hadIdle = true
		}
		blocked = false
	}
	st.mu.Unlock()
	if blocked {
		return true
	}
	// Re-check screen revision, ask screen, and foreground after slow FD/file I/O.
	if agyScreenHasAsk(pane) || pane.OutputRevision() != revBefore || !isAgyMailTarget(pane) {
		return true
	}
	jobAfter := pane.LiveForegroundJob()
	if jobAfter.Incomplete || jobAfter.ProcessGroupID != jobBefore.ProcessGroupID {
		return true
	}
	return false
}

// resolveAgyLiveHomeAndSession is the single live-evidence identifier shared
// by both mail delivery guards and answer verification. It relies solely on
// session.ObserveAgyLiveSession (unique presence lock, or consistent agy-only
// launch flag when presence is verified absent) and never falls back to stale
// stored SessionRecords or non-agy processes.
func resolveAgyLiveHomeAndSession(pane *runtime.Pane) (string, string, bool) {
	if pane == nil || pane.Snapshot().Dead {
		return "", "", false
	}
	return resolveAgyLiveHomeAndSessionFromJob(pane, pane.LiveForegroundJob())
}

func resolveAgyLiveHomeAndSessionFromJob(pane *runtime.Pane, job platform.ForegroundJob) (string, string, bool) {
	if pane == nil || job.Incomplete {
		return "", "", false
	}
	home := agyPaneHome(pane)
	if home == "" {
		return "", "", false
	}
	id, ok := session.ObserveAgyLiveSession(home, job)
	if !ok || id == "" {
		return home, "", false
	}
	return home, id, true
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
