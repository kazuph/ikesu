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

// Matches check-first multi-select rows such as "> [ ] 1. Web" or "  [✓] 2. API".
var agyMultiCheckFirstRow = regexp.MustCompile(`^(?:[ \t]+|[ \t]*[>❯›▶▸][ \t]+)\[[^\[\]]+\][ \t]+([1-9][0-9]*)\.[ \t]+(.+)$`)

type agyMailPaneState struct {
	mu            sync.Mutex
	cache         session.AgyQuestionCache
	lastSessionID string
	seenActiveKey string
	cancelledKey  string

	// Lightweight memory-only mutex used by recordVisibleAgyAskAsync so the app
	// loop never blocks on slow st.mu transcript/FD I/O and rapid Esc never
	// loses a captured visible-ask snapshot (P1-1 / P1-2 / P1-3 / P1-4).
	recMu           sync.Mutex
	recRunning      bool
	recHasPending   bool
	recPendingLines []string
	recPendingAt    time.Time
	recPendingRev   uint64
	recPendingSess  string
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

// agyScreenHasAskLines captures time.Now() and OutputRevision() BEFORE reading
// screen lines so any newer transcript question written after screen reading
// starts strictly has CreatedAt > capturedAt (P1-1).
func agyScreenHasAskLines(pane *runtime.Pane) ([]string, time.Time, uint64, bool) {
	if pane == nil || pane.Snapshot().Dead {
		return nil, time.Time{}, 0, false
	}
	capturedAt := time.Now()
	capturedRev := pane.OutputRevision()
	screenLines := pane.DetectionScreenLines()
	if agyLinesHaveAsk(screenLines) {
		return screenLines, capturedAt, capturedRev, true
	}
	detLines := pane.DetectionLines()
	if agyLinesHaveAsk(detLines) {
		return detLines, capturedAt, capturedRev, true
	}
	return nil, time.Time{}, 0, false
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
// ask screen. When a visible ask screen is detected, it returns the exact lines
// slice, pre-read capture timestamp/revision, and any known in-memory agy
// session ID so the caller records that snapshot without re-reading the screen
// or clobbering slots on watch-only/non-ask holds (P1-1 / P1-3).
func (s *Server) agyMailBlockedOnLoop(pid int, pane *runtime.Pane) (bool, []string, time.Time, uint64, string) {
	if pane == nil || pane.Snapshot().Dead {
		return false, nil, time.Time{}, 0, ""
	}
	if s.screenPromptAgent(pid, pane.Snapshot()) != "agy" {
		return false, nil, time.Time{}, 0, ""
	}
	if askLines, capturedAt, capturedRev, ok := agyScreenHasAskLines(pane); ok {
		knownSess := ""
		if rec, hasRec := s.app.SessionRecord(pid); hasRec && rec.Agent == "agy" && rec.Kind == "id" {
			knownSess = rec.Value
		}
		return true, askLines, capturedAt, capturedRev, knownSess
	}
	if w := s.screenPrompts.watches[pid]; w != nil && !w.resolved && w.prompt != nil && w.prompt.AgyQuestion {
		return true, nil, time.Time{}, 0, ""
	}
	return false, nil, time.Time{}, 0, ""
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

// recordVisibleAgyAskAsync captures the visible screen lines, pre-read capture
// timestamp/revision, and any known session ID at the moment mail is held and
// records the matching transcript step asynchronously off the app loop. It
// acquires only the lightweight memory-only recMu (never st.mu) so the app loop
// never blocks on slow transcript/FD I/O, ignores non-ask snapshots so
// watch-only/non-ask holds never overwrite valid slots (P1-3), and preserves
// capturedAt/capturedRev/capturedSess to prevent misattributing an Esc'd step
// to a later step or switched conversation (P1-1 / P1-2).
func (s *Server) recordVisibleAgyAskAsync(pid int, pane *runtime.Pane, lines []string, capturedAt time.Time, capturedRev uint64, capturedSess string) {
	if pane == nil || pane.Snapshot().Dead || len(lines) == 0 || !agyLinesHaveAsk(lines) {
		return
	}
	if capturedAt.IsZero() {
		capturedAt = time.Now()
	}
	snap := append([]string(nil), lines...)
	st := s.mailAgyState(pid)
	st.recMu.Lock()
	st.recPendingLines = snap
	st.recPendingAt = capturedAt
	st.recPendingRev = capturedRev
	st.recPendingSess = capturedSess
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
			curAt := st.recPendingAt
			curRev := st.recPendingRev
			curSess := st.recPendingSess
			st.recPendingLines = nil
			st.recPendingAt = time.Time{}
			st.recPendingRev = 0
			st.recPendingSess = ""
			st.recHasPending = false
			st.recMu.Unlock()

			s.recordVisibleAgyAskFromLines(pid, pane, curLines, curAt, curRev, curSess)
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

func stripMultiSelectCheckboxPrefix(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "[") {
		return s
	}
	closeIdx := strings.IndexByte(s, ']')
	if closeIdx <= 0 {
		return s
	}
	if len([]rune(s[1:closeIdx])) > 2 {
		return s
	}
	rest := s[closeIdx+1:]
	if !strings.HasPrefix(rest, " ") && !strings.HasPrefix(rest, "\t") {
		return s
	}
	return strings.TrimSpace(rest)
}

func parseMultiSelectOptionRow(line string) (int, string, bool) {
	if m := agyMultiCheckFirstRow.FindStringSubmatch(line); m != nil {
		idx, err := strconv.Atoi(m[1])
		if err != nil || idx < 1 || idx > 64 {
			return 0, "", false
		}
		lbl := strings.TrimSpace(m[2])
		if lbl == "" {
			return 0, "", false
		}
		return idx, lbl, true
	}
	if m := agyview.OptionRow.FindStringSubmatch(line); m != nil {
		idx, err := strconv.Atoi(m[2])
		if err != nil || idx < 1 || idx > 64 {
			return 0, "", false
		}
		lbl := stripMultiSelectCheckboxPrefix(m[3])
		if lbl == "" {
			return 0, "", false
		}
		return idx, lbl, true
	}
	return 0, "", false
}

// matchMultiSelectAgyBlock extracts ONLY the current multi-select question
// block directly above the "↑/↓ Navigate · ... Toggle ... · esc Skip" footer,
// ignoring unrelated numbered lines elsewhere on screen, supporting both
// number-first ("> 1. [✓] Web") and check-first ("> [ ] 1. Web") formats, and
// enforcing heading/option-count agreement with q (P1-3 / P1-5).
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
	var contLines []string
	optStart := optEnd + 1
	expectedNext := -1
	for i := optEnd; i >= 0; i-- {
		trim := strings.TrimSpace(lines[i])
		if trim == "" || isMultiSelectBlockBoundary(trim) || agyMultiHeaderRe.MatchString(trim) {
			break
		}
		if idx, lbl, ok := parseMultiSelectOptionRow(lines[i]); ok {
			if expectedNext >= 0 && idx != expectedNext {
				break
			}
			if len(contLines) > 0 {
				var parts []string
				parts = append(parts, lbl)
				for k := len(contLines) - 1; k >= 0; k-- {
					parts = append(parts, contLines[k])
				}
				lbl = strings.Join(parts, " ")
				contLines = nil
			}
			revOpts = append(revOpts, optEntry{idx: idx, label: lbl})
			expectedNext = idx - 1
			optStart = i
			if idx == 1 {
				break
			}
			continue
		}
		// Wrapped continuation line of an option (including the last option
		// directly above the footer): accumulate indented continuation lines
		// and attach them once the option row above is reached (P1-5).
		if !strings.HasPrefix(lines[i], " ") {
			break
		}
		contLines = append(contLines, trim)
	}
	if len(revOpts) == 0 {
		return false
	}
	visibleOpts := map[int]string{}
	writeInIdx := 0
	for _, o := range revOpts {
		if o.label == "Write-in..." {
			writeInIdx = o.idx
		} else {
			visibleOpts[o.idx] = o.label
		}
	}
	if len(visibleOpts) == 0 {
		return false
	}
	maxIdx := revOpts[0].idx
	minIdx := revOpts[len(revOpts)-1].idx
	completeWithoutWriteIn := writeInIdx == 0 && minIdx == 1 && len(revOpts) == maxIdx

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
		if writeInIdx > 0 && len(q.Options) != writeInIdx-1 {
			continue
		}
		if completeWithoutWriteIn && len(q.Options) != maxIdx {
			continue
		}
		if visibleHeading != "" {
			if qIndex > 0 {
				// Full header visible (no top clipping): require exact match,
				// allowing prefix match only when visibly truncated with …/... (P1-5).
				if !agyOptionLabelMatches(visibleHeading, q.Question) {
					continue
				}
			} else if !strings.Contains(compactQuestion(q.Question), visibleHeading) {
				continue
			}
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
// user Esc back to idle does not lose the observation — even if parallel tool
// GENERIC logs bump the transcript file's mtime while the same question stays
// pending (P1-2). If the pending question itself was created AFTER capturedAt
// (or the session switched), recording is allowed ONLY when a freshly redrawn
// live ask screen (OutputRevision != capturedRev) matches the new step (P1-1).
func (s *Server) recordVisibleAgyAskFromLines(pid int, pane *runtime.Pane, snapLines []string, capturedAt time.Time, capturedRev uint64, capturedSess string) {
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
	questions, pending, snapInfo, _, readOK := st.cache.ReadLatestSnapshot(home, sessionID)
	if readOK && pending && len(questions) > 0 {
		matchLines := snapLines
		allow := true
		questionIsNewer := false
		if !capturedAt.IsZero() {
			if !questions[0].CreatedAt.IsZero() {
				questionIsNewer = questions[0].CreatedAt.After(capturedAt)
			} else if snapInfo != nil {
				questionIsNewer = snapInfo.ModTime().After(capturedAt)
			}
		}
		sessionSwitched := (capturedSess != "" && capturedSess != sessionID) ||
			(st.lastSessionID != "" && st.lastSessionID != sessionID)
		if questionIsNewer || sessionSwitched {
			liveLines, _, liveRev, liveAsk := agyScreenHasAskLines(pane)
			if !liveAsk || liveRev == capturedRev {
				allow = false
			} else {
				matchLines = liveLines
			}
		}
		if allow && agyVisibleScreenMatchesPendingLines(matchLines, questions) {
			if st.lastSessionID != sessionID {
				st.lastSessionID = sessionID
				st.seenActiveKey = ""
				st.cancelledKey = ""
			}
			st.seenActiveKey = fmt.Sprintf("%s:%d", sessionID, questions[0].StepIndex)
			st.cancelledKey = ""
		}
	}
	st.mu.Unlock()
}

// agyAskBlockingDeliveryBound performs strict pre-start (0-byte) verification
// for an agy pane. It checks visible ask screens, live agy presence/session
// (enforcing wantSession when enforceSession is true, P1-2), transcript pending
// status, transcript snapshot stability, and finally re-verifies foreground
// process generation, visible ask screen, target kind, and OutputRevision AFTER
// all slow FD and file-Stat I/O (P1-1 / P1-6).
func (s *Server) agyAskBlockingDeliveryBound(pid int, pane *runtime.Pane, expectedPGID int, expectedStarts map[int]time.Time, wantSession string, enforceSession bool) (string, bool) {
	if !isAgyMailTarget(pane) {
		return "", true
	}
	revBefore := pane.OutputRevision()
	if askLines, capturedAt, capturedRev, ok := agyScreenHasAskLines(pane); ok {
		s.recordVisibleAgyAskAsync(pid, pane, askLines, capturedAt, capturedRev, wantSession)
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
		if enforceSession && wantSession != "" {
			return "", true
		}
		if askLines, capturedAt, capturedRev, hasAsk := agyScreenHasAskLines(pane); hasAsk {
			s.recordVisibleAgyAskAsync(pid, pane, askLines, capturedAt, capturedRev, wantSession)
			return "", true
		}
		if !strictIdle || state != session.AgyPresenceAbsent {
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
		// screen ask, strict idle, and OutputRevision (P1-1 / P1-6).
		jobFinal := pane.LiveForegroundJob()
		if !sameAgentProcessStarts(jobFinal, "agy", expectedPGID, expectedStarts) {
			return "", true
		}
		if askLines, capturedAt, capturedRev, hasAsk := agyScreenHasAskLines(pane); hasAsk {
			s.recordVisibleAgyAskAsync(pid, pane, askLines, capturedAt, capturedRev, wantSession)
			return "", true
		}
		if !isAgyMailTarget(pane) || !agyScreenIsStrictlyIdle(pane) || pane.OutputRevision() != revBefore {
			return "", true
		}
		return "", false
	}

	if enforceSession && sessionID != wantSession {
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
	// Verify transcript file stability BEFORE the final live-foreground and
	// screen/OutputRevision checks so any ask or foreground switch during
	// file Stat I/O is caught last (P1-1 / P1-6).
	if !transcriptSnapshotUnchanged(home, sessionID, readPath, snapInfo) {
		return sessionID, true
	}
	if s.agyAfterFinalStatHook != nil {
		s.agyAfterFinalStatHook()
	}
	if s.agyAfterSecondFDHook != nil {
		s.agyAfterSecondFDHook()
	}
	jobFinal := pane.LiveForegroundJob()
	if !sameAgentProcessStarts(jobFinal, "agy", expectedPGID, expectedStarts) {
		return sessionID, true
	}
	if askLines, capturedAt, capturedRev, hasAsk := agyScreenHasAskLines(pane); hasAsk {
		s.recordVisibleAgyAskAsync(pid, pane, askLines, capturedAt, capturedRev, sessionID)
		return sessionID, true
	}
	if !isAgyMailTarget(pane) || pane.OutputRevision() != revBefore {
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
