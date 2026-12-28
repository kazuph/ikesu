package server

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kazuph/ikesu/internal/agyview"
	"github.com/kazuph/ikesu/internal/detect"
	"github.com/kazuph/ikesu/internal/platform"
	"github.com/kazuph/ikesu/internal/runtime"
	"github.com/kazuph/ikesu/internal/screenprompt"
	"github.com/kazuph/ikesu/internal/session"
)

var agyMultiHeaderRe = regexp.MustCompile(`^Question ([1-9][0-9]*)/([1-9][0-9]*):\s*(.*)$`)

type agyMailPaneState struct {
	mu            sync.Mutex
	cache         session.AgyQuestionCache
	lastSessionID string
	seenActiveKey string
	cancelledKey  string

	// Lightweight memory-only mutex used by recordVisibleAgyAskAsync so the app
	// loop never blocks on slow st.mu transcript/FD I/O and rapid Esc never
	// loses a captured visible-ask snapshot (P1-7 / P2-2).
	recMu           sync.Mutex
	recRunning      bool
	recHasPending   bool
	recPendingLines []string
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

// recordVisibleAgyAskAsync captures the visible screen lines at the moment mail
// is held and records the matching transcript step asynchronously off the app
// loop. It acquires only the lightweight memory-only recMu (never st.mu) so the
// app loop never blocks on slow transcript/FD I/O, and overwrites a single-slot
// queue so rapid updates or quick Esc cancellations are never dropped (P1-7 / P2-2).
func (s *Server) recordVisibleAgyAskAsync(pid int, pane *runtime.Pane, lines []string) {
	if pane == nil || pane.Snapshot().Dead {
		return
	}
	if len(lines) == 0 {
		lines = pane.DetectionScreenLines()
	}
	snap := append([]string(nil), lines...)
	st := s.mailAgyState(pid)
	st.recMu.Lock()
	st.recPendingLines = snap
	st.recHasPending = true
	if st.recRunning {
		st.recMu.Unlock()
		return
	}
	st.recRunning = true
	st.recMu.Unlock()
	go func() {
		for {
			st.recMu.Lock()
			if !st.recHasPending {
				st.recRunning = false
				st.recMu.Unlock()
				return
			}
			curLines := st.recPendingLines
			st.recPendingLines = nil
			st.recHasPending = false
			st.recMu.Unlock()

			s.recordVisibleAgyAskFromLines(pid, pane, curLines)
		}
	}()
}

// agyVisibleScreenMatchesPendingLines confirms that the captured visible agy
// ask screen lines (single-select, clipped, write-in editor, or multi-select)
// match at least one pending question in transcript. For multi-select prompts,
// it inspects ONLY the active question block above the Toggle footer and checks
// Question X/Y numbering, header/body text, and options (P1-8).
func agyVisibleScreenMatchesPendingLines(lines []string, questions []session.AgyQuestion) bool {
	if len(lines) == 0 || len(questions) == 0 {
		return false
	}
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
	return matchMultiSelectAgyBlock(lines, questions)
}

func isMultiSelectBlockBoundary(trim string) bool {
	if trim == "" {
		return false
	}
	if trim == "Question" || strings.Contains(trim, "↑/↓ Navigate") || strings.HasPrefix(trim, "esc to cancel") {
		return true
	}
	// Solid horizontal rule (e.g. "──────────").
	if len([]rune(trim)) >= 4 && strings.Trim(trim, "─━═-") == "" {
		return true
	}
	for _, prefix := range []string{"⚠ ", "⎿ ", "╭─", "╰─", "○ Thought for ", "○ Running ", "● Ran ", "● Explored ", "● Read ", "● Edited ", "● Used ", "● Created ", "● Updated ", "● Searched "} {
		if strings.HasPrefix(trim, prefix) {
			return true
		}
	}
	return strings.Contains(trim, "Antigravity CLI ")
}

// matchMultiSelectAgyBlock extracts ONLY the current multi-select question
// block directly above the "↑/↓ Navigate · ... Toggle ... · esc Skip" footer,
// ignoring unrelated numbered lines elsewhere on screen, and requires any
// visible Question X/Y header, body text, and options to agree with q (P1-8).
func matchMultiSelectAgyBlock(lines []string, questions []session.AgyQuestion) bool {
	footerIdx := -1
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if strings.Contains(t, "↑/↓ Navigate") && strings.Contains(t, "Toggle") && strings.Contains(t, "esc Skip") {
			if agyview.Tail(lines[i+1:]) {
				footerIdx = i
			}
			break
		}
	}
	if footerIdx <= 0 {
		return false
	}
	// Walk upward from footerIdx to collect only the contiguous option rows of
	// this question block (option numbers strictly decreasing as we walk up).
	optEnd := footerIdx - 1
	for optEnd >= 0 && strings.TrimSpace(lines[optEnd]) == "" {
		optEnd--
	}
	if optEnd < 0 {
		return false
	}
	type optEntry struct {
		idx   int
		label string
	}
	var revOpts []optEntry
	optStart := optEnd + 1
	expectedNext := -1
	for i := optEnd; i >= 0; i-- {
		trim := strings.TrimSpace(lines[i])
		if trim == "" || isMultiSelectBlockBoundary(trim) || agyMultiHeaderRe.MatchString(trim) {
			break
		}
		if m := agyview.OptionRow.FindStringSubmatch(lines[i]); m != nil {
			idx, err := strconv.Atoi(m[2])
			if err != nil || idx < 1 || idx > 64 {
				break
			}
			if expectedNext >= 0 && idx != expectedNext {
				break
			}
			lbl := strings.TrimSpace(m[3])
			if len(lbl) >= 4 && lbl[0] == '[' && lbl[2] == ']' && lbl[3] == ' ' {
				lbl = strings.TrimSpace(lbl[4:])
			}
			if lbl == "" {
				break
			}
			revOpts = append(revOpts, optEntry{idx: idx, label: lbl})
			expectedNext = idx - 1
			optStart = i
			if idx == 1 {
				break
			}
			continue
		}
		// Wrapped continuation line between two option rows (e.g. option 1
		// wrapped onto a second line above option 2): keep scanning upward for
		// the preceding option row without advancing optStart into body text.
		if len(revOpts) == 0 || !strings.HasPrefix(lines[i], " ") {
			break
		}
	}
	if len(revOpts) == 0 {
		return false
	}
	visibleOpts := map[int]string{}
	for _, o := range revOpts {
		if o.label != "Write-in..." {
			visibleOpts[o.idx] = o.label
		}
	}
	if len(visibleOpts) == 0 {
		return false
	}

	// Extract Question X/Y header and visible body lines strictly within the
	// header region above optStart (stopping at any rule/tool/boundary line).
	qIndex, qTotal := 0, 0
	var headerParts []string
	blockTop := optStart
	for i := optStart - 1; i >= 0; i-- {
		trim := strings.TrimSpace(lines[i])
		if isMultiSelectBlockBoundary(trim) {
			break
		}
		blockTop = i
		if m := agyMultiHeaderRe.FindStringSubmatch(trim); m != nil {
			qIndex, _ = strconv.Atoi(m[1])
			qTotal, _ = strconv.Atoi(m[2])
			if first := strings.TrimSpace(m[3]); first != "" {
				headerParts = append(headerParts, first)
			}
			for j := i + 1; j < optStart; j++ {
				if bt := strings.TrimSpace(lines[j]); bt != "" {
					headerParts = append(headerParts, bt)
				}
			}
			break
		}
	}
	if qIndex == 0 {
		for j := blockTop; j < optStart; j++ {
			if bt := strings.TrimSpace(lines[j]); bt != "" {
				headerParts = append(headerParts, bt)
			}
		}
	}
	visibleHeading := compactQuestion(strings.Join(headerParts, " "))

	for _, q := range questions {
		if !q.Multi {
			continue
		}
		if qIndex > 0 && (q.Index != qIndex || q.Total != qTotal) {
			continue
		}
		if visibleHeading != "" && !strings.Contains(compactQuestion(q.Question), visibleHeading) {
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

// recordVisibleAgyAskFromLines records the currently pending transcript step as
// seenActive using the screen snapshot captured when mail was held, so a rapid
// user Esc back to idle does not lose the observation (P1-7).
func (s *Server) recordVisibleAgyAskFromLines(pid int, pane *runtime.Pane, snapLines []string) {
	if pane == nil || pane.Snapshot().Dead || !agyLinesHaveAsk(snapLines) {
		return
	}
	if s.agyRecordFDHook != nil {
		s.agyRecordFDHook()
	}
	home, sessionID, _, ok := resolveAgyLiveHomeAndSessionState(pane)
	if !ok || home == "" || sessionID == "" {
		return
	}
	st := s.mailAgyState(pid)
	st.mu.Lock()
	questions, pending, readOK := st.cache.ReadLatest(home, sessionID)
	if readOK && pending && len(questions) > 0 && agyVisibleScreenMatchesPendingLines(snapLines, questions) {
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

// agyAskBlockingDeliveryBound performs strict pre-start (0-byte) verification
// for an agy pane. It checks visible ask screens, live agy presence/session,
// transcript pending status, transcript snapshot stability, OutputRevision,
// and re-verifies the foreground agy process generation (expectedPGID +
// expectedStarts) AFTER the final slow FD check (P1-6 / 重大4).
func (s *Server) agyAskBlockingDeliveryBound(pid int, pane *runtime.Pane, expectedPGID int, expectedStarts map[int]time.Time) (string, bool) {
	if !isAgyMailTarget(pane) {
		return "", true
	}
	revBefore := pane.OutputRevision()
	if agyScreenHasAsk(pane) {
		s.recordVisibleAgyAskAsync(pid, pane, pane.DetectionScreenLines())
		return "", true
	}
	strictIdle := agyScreenIsStrictlyIdle(pane)
	jobBefore := pane.LiveForegroundJob()
	if jobBefore.Incomplete {
		return "", true
	}
	if expectedPGID == 0 || len(expectedStarts) == 0 {
		starts, okStarts := agentProcessStarts(jobBefore, "agy")
		if !okStarts {
			return "", true
		}
		expectedPGID = jobBefore.ProcessGroupID
		expectedStarts = starts
	} else if !sameAgentProcessStarts(jobBefore, "agy", expectedPGID, expectedStarts) {
		return "", true
	}

	home, sessionID, state, ok := resolveAgyLiveHomeAndSessionStateFromJob(pane, jobBefore)
	if !ok || home == "" || sessionID == "" {
		if !strictIdle || state != session.AgyPresenceAbsent || agyScreenHasAsk(pane) {
			return "", true
		}
		if s.agySecondFDHook != nil {
			s.agySecondFDHook()
		}
		jobAfter := pane.LiveForegroundJob()
		if !sameAgentProcessStarts(jobAfter, "agy", expectedPGID, expectedStarts) {
			return "", true
		}
		_, _, stateAfter, okAfter := resolveAgyLiveHomeAndSessionStateFromJob(pane, jobAfter)
		if okAfter || stateAfter != session.AgyPresenceAbsent {
			return "", true
		}
		if s.agyAfterSecondFDHook != nil {
			s.agyAfterSecondFDHook()
		}
		// Final re-check AFTER slow FD inspection: foreground process generation,
		// screen ask, strict idle, and OutputRevision (P1-6 / 重大4).
		jobFinal := pane.LiveForegroundJob()
		if !sameAgentProcessStarts(jobFinal, "agy", expectedPGID, expectedStarts) {
			return "", true
		}
		if agyScreenHasAsk(pane) {
			s.recordVisibleAgyAskAsync(pid, pane, pane.DetectionScreenLines())
			return "", true
		}
		if !isAgyMailTarget(pane) || !agyScreenIsStrictlyIdle(pane) || pane.OutputRevision() != revBefore {
			return "", true
		}
		return "", false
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
			st.cancelledKey = key
			blocked = false
		} else {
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
	// Re-check foreground process generation and live presence after slow transcript read.
	jobAfter := pane.LiveForegroundJob()
	if !sameAgentProcessStarts(jobAfter, "agy", expectedPGID, expectedStarts) {
		return sessionID, true
	}
	_, sessionAfter, _, okAfter := resolveAgyLiveHomeAndSessionStateFromJob(pane, jobAfter)
	if !okAfter || sessionAfter != sessionID {
		return sessionID, true
	}
	if s.agyAfterSecondFDHook != nil {
		s.agyAfterSecondFDHook()
	}
	// Final re-verification AFTER the second slow FD check (P1-6 / 重大4):
	// 1. Live terminal foreground still matches expectedPGID + expectedStarts;
	// 2. No ask appeared and OutputRevision did not move;
	// 3. Transcript file (path/inode/size/mtime) did not change during the FD check.
	jobFinal := pane.LiveForegroundJob()
	if !sameAgentProcessStarts(jobFinal, "agy", expectedPGID, expectedStarts) {
		return sessionID, true
	}
	if agyScreenHasAsk(pane) {
		s.recordVisibleAgyAskAsync(pid, pane, pane.DetectionScreenLines())
		return sessionID, true
	}
	if !isAgyMailTarget(pane) || pane.OutputRevision() != revBefore {
		return sessionID, true
	}
	if !transcriptSnapshotUnchanged(home, sessionID, readPath, snapInfo) {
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
