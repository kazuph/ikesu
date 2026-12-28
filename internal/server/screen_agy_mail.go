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
	recording     bool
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

// recordVisibleAgyAskAsync records the visible ask_question's (session, step)
// off the app loop whenever the app loop holds mail for a visible agy ask,
// independent of screen_prompts config or the 3-second quiet window (重大5).
func (s *Server) recordVisibleAgyAskAsync(pid int, pane *runtime.Pane) {
	if pane == nil || pane.Snapshot().Dead {
		return
	}
	st := s.mailAgyState(pid)
	st.mu.Lock()
	if st.recording {
		st.mu.Unlock()
		return
	}
	st.recording = true
	st.mu.Unlock()
	go func() {
		defer func() {
			st.mu.Lock()
			st.recording = false
			st.mu.Unlock()
		}()
		s.recordVisibleAgyAsk(pid, pane)
	}()
}

// agyVisibleScreenMatchesPending confirms that the currently visible agy ask
// screen (single-select, clipped, write-in editor, or multi-select) is
// consistent with at least one pending question in transcript so stale screens
// paired with a brand-new unseen pending step are never marked seenActive (重大5).
func agyVisibleScreenMatchesPending(pane *runtime.Pane, questions []session.AgyQuestion) bool {
	if pane == nil || pane.Snapshot().Dead || len(questions) == 0 {
		return false
	}
	lines := pane.DetectionScreenLines()
	parsed := screenprompt.Parse("agy", lines)
	if parsed == nil {
		parsed = screenprompt.ParseAgyTranscriptCandidate(lines)
	}
	if parsed != nil && parsed.AgyQuestion {
		if parsed.TextOpen {
			for i := range questions {
				if matchAgyEditAgainstQuestion(parsed, questions[i]) {
					return true
				}
			}
			return false
		}
		return chooseAgyQuestion(parsed, questions) != nil
	}
	// Multi-select agy ask (excluded from screenprompt.Parse): match visible
	// option rows against a Multi==true pending question.
	hasMultiFooter := false
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if strings.Contains(t, "↑/↓ Navigate") && strings.Contains(t, "Toggle") && strings.Contains(t, "esc Skip") {
			hasMultiFooter = agyview.Tail(lines[i+1:])
			break
		}
	}
	if !hasMultiFooter {
		return false
	}
	visibleOpts := map[int]string{}
	for _, line := range lines {
		if m := agyview.OptionRow.FindStringSubmatch(line); m != nil {
			var idx int
			if _, err := fmt.Sscanf(m[2], "%d", &idx); err == nil && idx >= 1 {
				lbl := strings.TrimSpace(m[3])
				// Strip leading checkbox "[ ] " / "[x] " if present.
				if len(lbl) >= 4 && lbl[0] == '[' && lbl[2] == ']' && lbl[3] == ' ' {
					lbl = strings.TrimSpace(lbl[4:])
				}
				if lbl != "" && lbl != "Write-in..." {
					visibleOpts[idx] = lbl
				}
			}
		}
	}
	if len(visibleOpts) == 0 {
		return false
	}
	for _, q := range questions {
		if !q.Multi {
			continue
		}
		allMatch := true
		for idx, lbl := range visibleOpts {
			if idx > len(q.Options) || !agyOptionLabelMatches(lbl, q.Options[idx-1]) {
				allMatch = false
				break
			}
		}
		if allMatch {
			return true
		}
	}
	return false
}

// recordVisibleAgyAsk records the currently pending transcript step as
// seenActive only when the visible ask screen actually matches the pending
// transcript question (重大5).
func (s *Server) recordVisibleAgyAsk(pid int, pane *runtime.Pane) {
	if pane == nil || pane.Snapshot().Dead || !agyScreenHasAsk(pane) {
		return
	}
	home, sessionID, _, ok := resolveAgyLiveHomeAndSessionState(pane)
	if !ok || home == "" || sessionID == "" {
		return
	}
	st := s.mailAgyState(pid)
	st.mu.Lock()
	questions, pending, readOK := st.cache.ReadLatest(home, sessionID)
	if readOK && pending && len(questions) > 0 && agyVisibleScreenMatchesPending(pane, questions) {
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

// isUnsafeLegacyTransferredPane reports whether carrying raw unguarded
// PendingInputs bytes from a legacy server (0.4.450 or earlier) into pane is
// unsafe because the pane is agy (by foreground job, ScreenAgent, or reported
// agent name) or its foreground cannot be verified as a non-agy agent (重大1/2).
func (s *Server) isUnsafeLegacyTransferredPane(pane *runtime.Pane, reportedAgy bool) bool {
	if pane == nil || pane.Snapshot().Dead {
		return false
	}
	if reportedAgy || isAgyMailTarget(pane) {
		return true
	}
	fg := foregroundAgent(pane)
	if fg == "" || fg == "agy" {
		return true
	}
	job := pane.LiveForegroundJob()
	return job.Incomplete || job.ProcessGroupID <= 0
}

// rejectUnsafeTransferredMailBeforeCommit runs in restoreLive before "ready"
// and "commit" so any sender announcing transferred mail on an agy or
// unverifiable pane rolls back cleanly to the old server (重大1/2).
func (s *Server) rejectUnsafeTransferredMailBeforeCommit(transferredPanes map[int]bool) error {
	for pid := range transferredPanes {
		pane := s.sup.Get(pid)
		if pane == nil || pane.Snapshot().Dead {
			continue
		}
		reportedAgy := s.screenPromptAgent(pid, pane.Snapshot()) == "agy"
		if s.isUnsafeLegacyTransferredPane(pane, reportedAgy) {
			return fmt.Errorf("handoff rejected before commit: pane p%d has unverified transferred mail on agy or unverifiable foreground", pid)
		}
	}
	return nil
}

// filterLegacyTransferredInputs inspects post-commit final.Mail/PendingInputs
// from an older server (0.4.450 or earlier) whose PendingInputs concatenate
// unguarded mail and keystrokes without boundaries. Panes with no Transferred
// mail (pure manual keystrokes) and verified non-agy panes are restored
// untouched; agy or unverifiable panes with Transferred mail drop the unverified
// raw bytes (0 bytes written) and return ErrPTYInputStale so the durable ledger
// retains the mail for safe post-handoff delivery (重大1/2).
func (s *Server) filterLegacyTransferredInputs(mail []handedOffMail, pendingInputs map[int][]byte) (map[int][]byte, map[int]<-chan error) {
	transferredMailPanes := map[int]bool{}
	for _, m := range mail {
		if m.Transferred {
			transferredMailPanes[m.Pane] = true
		}
	}
	if len(transferredMailPanes) == 0 {
		return pendingInputs, nil
	}
	reportedAgy := map[int]bool{}
	s.app.Do(func() {
		for pid := range transferredMailPanes {
			if pane := s.sup.Get(pid); pane != nil && s.screenPromptAgent(pid, pane.Snapshot()) == "agy" {
				reportedAgy[pid] = true
			}
		}
	})
	safeInputs := make(map[int][]byte, len(pendingInputs))
	rejectedDones := map[int]<-chan error{}
	for pid, raw := range pendingInputs {
		if !transferredMailPanes[pid] || len(raw) == 0 {
			safeInputs[pid] = raw
			continue
		}
		pane := s.sup.Get(pid)
		if s.isUnsafeLegacyTransferredPane(pane, reportedAgy[pid]) {
			fmt.Fprintf(os.Stderr, "ikesu: live handoff: dropped unverified legacy carried input on pane p%d; pending mail remains queued\n", pid)
			ch := make(chan error, 1)
			ch <- runtime.ErrPTYInputStale
			rejectedDones[pid] = ch
			continue
		}
		safeInputs[pid] = raw
	}
	return safeInputs, rejectedDones
}

// agyAskBlockingDeliveryBound verifies agy ask safety and, when enforceBound is
// true, requires the live agy session to still match boundSession (preventing
// body bytes written to conversation A from sending CR into conversation B).
// It retries at most once on unrelated OutputRevision movement (e.g. OSC/echo
// right after writing body bytes: 重大3) and re-verifies screen, OutputRevision,
// and transcript FileInfo AFTER the second FD check (重大4).
func (s *Server) agyAskBlockingDeliveryBound(pid int, pane *runtime.Pane, boundSession string, enforceBound bool) (string, bool) {
	if !isAgyMailTarget(pane) {
		return "", enforceBound
	}
	for range 2 {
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
			if enforceBound && boundSession != "" {
				return "", true
			}
			if !strictIdle || state != session.AgyPresenceAbsent || jobBefore.Incomplete || agyScreenHasAsk(pane) {
				return "", true
			}
			if s.agySecondFDHook != nil {
				s.agySecondFDHook()
			}
			jobAfter := pane.LiveForegroundJob()
			if jobAfter.Incomplete || jobAfter.ProcessGroupID != jobBefore.ProcessGroupID {
				return "", true
			}
			_, _, stateAfter, okAfter := resolveAgyLiveHomeAndSessionStateFromJob(pane, jobAfter)
			if okAfter || stateAfter != session.AgyPresenceAbsent {
				return "", true
			}
			// Final re-check AFTER second FD inspection (重大4).
			if agyScreenHasAsk(pane) || !isAgyMailTarget(pane) || !agyScreenIsStrictlyIdle(pane) {
				return "", true
			}
			if pane.OutputRevision() != revBefore {
				continue // retry once on unrelated OSC/echo
			}
			return "", false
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
		questions, pending, snapInfo, readPath, readOK := st.cache.ReadLatestSnapshot(home, sessionID)
		if !readOK {
			st.mu.Unlock()
			return sessionID, true
		}
		blocked := false
		if pending && len(questions) > 0 {
			key := fmt.Sprintf("%s:%d", sessionID, questions[0].StepIndex)
			if strictIdle && (st.seenActiveKey == key || st.cancelledKey == key) {
				// Known ask verified visible while active that later returned
				// to strict idle (user cancelled via Esc).
				st.cancelledKey = key
				blocked = false
			} else {
				// Never set seenActiveKey merely from !strictIdle without
				// matching a visible ask screen (重大5).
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
		if s.agySecondFDHook != nil {
			s.agySecondFDHook()
		}
		// Re-check foreground group and live presence after slow transcript read.
		jobAfter := pane.LiveForegroundJob()
		if jobAfter.Incomplete || jobAfter.ProcessGroupID != jobBefore.ProcessGroupID {
			return sessionID, true
		}
		_, sessionAfter, _, okAfter := resolveAgyLiveHomeAndSessionStateFromJob(pane, jobAfter)
		if !okAfter || sessionAfter != sessionID {
			return sessionID, true
		}
		// Final re-verification AFTER the second FD check (重大4):
		// 1. No ask appeared and pane is still agy;
		// 2. Transcript file (path/inode/size/mtime) did not change during the
		//    second FD check;
		// 3. OutputRevision remained stable (retry once if only OSC/echo moved it).
		if agyScreenHasAsk(pane) || !isAgyMailTarget(pane) {
			return sessionID, true
		}
		if !transcriptSnapshotUnchanged(home, sessionID, readPath, snapInfo) {
			continue // transcript mutated during second FD check; re-read once
		}
		if pane.OutputRevision() != revBefore {
			continue // output moved (e.g. OSC/echo); re-verify once
		}
		return sessionID, false
	}
	return "", true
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
