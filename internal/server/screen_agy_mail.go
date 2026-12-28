package server

import (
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
	seenEpisode   uint64
	cancelledKey  string

	// Lightweight memory-only mutex used by observeVisibleAgyAsk and
	// noteAgyAskCleared so the app loop never blocks on slow st.mu
	// transcript/FD I/O. Strict one-way lock order: st.mu -> st.recMu.
	recMu              sync.Mutex
	screenAskActive    bool
	screenAskSig       string
	screenAskEpisode   uint64
	screenAskFirstAt   time.Time
	recRecordedEpisode uint64
	recRunning         bool
	recHasPending      bool
	recPendingLines    []string
	recPendingEpisode  uint64
	recPendingFirstAt  time.Time
	recPendingSess     string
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

// agyScreenHasAskLines returns the exact lines slice that matched a visible agy
// ask prompt (either screen lines or expanded detection lines).
func agyScreenHasAskLines(pane *runtime.Pane) ([]string, bool) {
	if pane == nil || pane.Snapshot().Dead {
		return nil, false
	}
	screenLines := pane.DetectionScreenLines()
	if agyLinesHaveAsk(screenLines) {
		return screenLines, true
	}
	detLines := pane.DetectionLines()
	if agyLinesHaveAsk(detLines) {
		return detLines, true
	}
	return nil, false
}

// askScreenSignature returns a normalized signature of ONLY the visible ask
// block (heading/body, options, and ask footer), intentionally excluding
// status/quota rows, blank lines, cursor marker differences, multi-select
// checkbox toggle states ([ ]/[x]/[✓]), Write-in editor open/close state, and
// unrelated output (e.g. OSC) so user interaction on the same question keeps
// the exact same ask episode and firstAt timestamp (P1-1).
func askScreenSignature(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	parsed := screenprompt.Parse("agy", lines)
	if parsed == nil {
		parsed = screenprompt.ParseAgyTranscriptCandidate(lines)
	}
	if parsed != nil && parsed.AgyQuestion {
		var b strings.Builder
		b.WriteString("agy:")
		qNum, qTot := 0, 0
		if parsed.Question > 0 {
			qNum, qTot = parsed.Question, parsed.Total
		}
		fmt.Fprintf(&b, "%d/%d:%s:%s", qNum, qTot, parsed.TextID, compactQuestion(agyVisibleQuestionText(parsed)))
		for _, opt := range parsed.Params.Options {
			b.WriteByte('|')
			b.WriteString(opt.ID)
			b.WriteByte('=')
			b.WriteString(compactQuestion(opt.Label))
		}
		return b.String()
	}
	// Multi-select or raw ask block: extract only the block ending at the ask
	// footer (excluding status/quota rows below the footer and unrelated log
	// lines above the block boundary).
	footerIdx := -1
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if (strings.Contains(t, "↑/↓ Navigate") && (strings.Contains(t, "esc Skip") || strings.Contains(t, "Toggle"))) ||
			(strings.Contains(t, "esc Back") && strings.Contains(t, "Submit")) {
			if agyview.Tail(lines[i+1:]) {
				footerIdx = i
			}
			break
		}
	}
	if footerIdx > 0 {
		var block []string
		for i := footerIdx - 1; i >= 0; i-- {
			t := strings.TrimSpace(lines[i])
			if t == "" {
				continue
			}
			if isMultiSelectBlockBoundary(t) {
				break
			}
			// Normalize option rows (both "> 1. [✓] Web" and "> [x] 1. Web") so
			// cursor moves and space-key checkbox toggles keep the same episode.
			if idx, lbl, ok := parseMultiSelectOptionRow(lines[i]); ok {
				block = append(block, fmt.Sprintf("%d.%s", idx, compactQuestion(lbl)))
				continue
			}
			// Normalize leading cursor marker so cursor moves don't start a new episode.
			for _, cur := range []string{"> ", "❯ ", "› ", "▶ ", "▸ "} {
				if strings.HasPrefix(t, cur) {
					t = strings.TrimSpace(strings.TrimPrefix(t, cur))
					break
				}
			}
			block = append(block, compactQuestion(t))
		}
		var b strings.Builder
		b.WriteString("block:")
		for i := len(block) - 1; i >= 0; i-- {
			b.WriteString(block[i])
			b.WriteByte('\n')
		}
		b.WriteString(compactQuestion(lines[footerIdx]))
		return b.String()
	}
	var b strings.Builder
	b.WriteString("raw:")
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "esc to cancel") || strings.HasPrefix(t, "? for shortcuts") {
			continue
		}
		b.WriteString(compactQuestion(t))
		b.WriteByte('\n')
	}
	return b.String()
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

// knownAgySessionOnLoop reads the in-memory agy session record on the app loop
// with zero I/O.
func (s *Server) knownAgySessionOnLoop(pid int) string {
	if rec, hasRec := s.app.SessionRecord(pid); hasRec && rec.Agent == "agy" && rec.Kind == "id" {
		return rec.Value
	}
	return ""
}

// agyMailBlockedOnLoop checks in-memory state on the app loop (zero file I/O)
// to hold mail/nudges whenever an agy pane has an active ask watch or visible
// ask screen. When a visible ask screen is detected, it returns the exact lines
// slice and known in-memory agy session ID; when no visible ask is present it
// marks the screen ask episode cleared (without clobbering any pending record
// slot) so a later real redraw opens a fresh episode (P1-1 / P1-3).
func (s *Server) agyMailBlockedOnLoop(pid int, pane *runtime.Pane) (bool, []string, string) {
	if pane == nil || pane.Snapshot().Dead {
		return false, nil, ""
	}
	if s.screenPromptAgent(pid, pane.Snapshot()) != "agy" {
		return false, nil, ""
	}
	if askLines, ok := agyScreenHasAskLines(pane); ok {
		return true, askLines, s.knownAgySessionOnLoop(pid)
	}
	s.noteAgyAskCleared(pid)
	if w := s.screenPrompts.watches[pid]; w != nil && !w.resolved && w.prompt != nil && w.prompt.AgyQuestion {
		return true, nil, ""
	}
	return false, nil, ""
}

// noteAgyAskCleared marks that no agy ask is currently visible on pid's screen.
// It acquires ONLY the lightweight memory-only recMu (zero I/O, never st.mu)
// and intentionally preserves any queued recPendingLines snapshot so a rapid
// Esc right after capture still completes its async recording.
func (s *Server) noteAgyAskCleared(pid int) {
	s.mailAgyMu.Lock()
	st := s.mailAgyCaches[pid]
	s.mailAgyMu.Unlock()
	if st == nil {
		return
	}
	st.recMu.Lock()
	st.screenAskActive = false
	st.recMu.Unlock()
}

// observeVisibleAgyAsk is the single entry point for recording visible agy ask
// episodes across mail, decision scanning, and pre-write guards (P1-1 / P1-2 / P2-1).
// It acquires ONLY the lightweight memory-only recMu (zero I/O, never st.mu):
//   - A new episode (episode++, firstAt=time.Now()) starts ONLY when transitioning
//     from non-ask (screenAskActive==false) or when the ask content signature
//     itself changes (screenAskSig != sig).
//   - Repeated scans or unrelated output (OSC/quota/status) keep the exact same
//     episode and firstAt, preventing later unrendered steps from ever sliding
//     under the timestamp barrier.
//   - Once an episode has recorded a step (recRecordedEpisode == episode), no
//     further async worker is scheduled for that continuous display.
func (s *Server) observeVisibleAgyAsk(pid int, pane *runtime.Pane, lines []string, capturedSess string) {
	if pane == nil || pane.Snapshot().Dead || len(lines) == 0 || !agyLinesHaveAsk(lines) {
		return
	}
	sig := askScreenSignature(lines)
	if sig == "" {
		return
	}
	snap := append([]string(nil), lines...)
	st := s.mailAgyState(pid)
	st.recMu.Lock()
	if !st.screenAskActive || st.screenAskSig != sig {
		st.screenAskActive = true
		st.screenAskSig = sig
		st.screenAskEpisode++
		st.screenAskFirstAt = time.Now()
	}
	episode := st.screenAskEpisode
	firstAt := st.screenAskFirstAt
	if st.recRecordedEpisode == episode {
		st.recMu.Unlock()
		return
	}
	st.recPendingLines = snap
	st.recPendingEpisode = episode
	st.recPendingFirstAt = firstAt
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
			curEpisode := st.recPendingEpisode
			curFirstAt := st.recPendingFirstAt
			curSess := st.recPendingSess
			st.recPendingLines = nil
			st.recPendingEpisode = 0
			st.recPendingFirstAt = time.Time{}
			st.recPendingSess = ""
			st.recHasPending = false
			st.recMu.Unlock()

			s.recordVisibleAgyAskFromLines(pid, pane, curLines, curEpisode, curFirstAt, curSess)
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
		// Because only blank lines separate optEnd from footerIdx, maxIdx is
		// structurally the final option even when top options are clipped (P1-3).
		if writeInIdx == 0 && len(q.Options) != maxIdx {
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

// recordVisibleAgyAskFromLines binds one visible ask episode (episode, firstAt)
// to at most one pending transcript step under st.mu:
//   - Injection barrier (P1-1): once an episode recorded a step key, it can
//     never be promoted to a newer step appended while the same display stays up.
//   - Timestamp barrier (P1-1 / P1-2(a)): questions with CreatedAt > firstAt are
//     rejected; when created_at is omitted and mtime > firstAt, only a same-step
//     parallel GENERIC append (with no prior identical ask_question) or a step
//     already cached before firstAt is accepted.
//   - Session check (P1-2(b)): only mismatches against capturedSess (if known)
//     are rejected, never blocking a new conversation B's first question merely
//     because lastSessionID was A.
func (s *Server) recordVisibleAgyAskFromLines(pid int, pane *runtime.Pane, snapLines []string, episode uint64, firstAt time.Time, capturedSess string) {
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
	if capturedSess != "" && capturedSess != sessionID {
		return
	}
	st := s.mailAgyState(pid)
	st.mu.Lock()
	defer st.mu.Unlock()
	questions, pending, snapInfo, _, meta, readOK := st.cache.ReadLatestSnapshotMeta(home, sessionID)
	if !readOK || !pending || len(questions) == 0 {
		return
	}
	key := fmt.Sprintf("%s:%d", sessionID, questions[0].StepIndex)
	if episode != 0 && st.seenEpisode == episode && st.seenActiveKey != "" && st.seenActiveKey != key {
		return
	}
	if !firstAt.IsZero() {
		if !questions[0].CreatedAt.IsZero() {
			if questions[0].CreatedAt.After(firstAt) {
				return
			}
		} else if snapInfo != nil && snapInfo.ModTime().After(firstAt) {
			sameStepGenericAppend := meta.LastNonEmptyType == "GENERIC" && !meta.HasPriorIdenticalAsk
			alreadyObservedBefore := !meta.FirstObservedAt.IsZero() && !meta.FirstObservedAt.After(firstAt)
			if !sameStepGenericAppend && !alreadyObservedBefore {
				return
			}
		}
	}
	if !agyVisibleScreenMatchesPendingLines(snapLines, questions) {
		return
	}
	if st.lastSessionID != sessionID {
		st.lastSessionID = sessionID
		st.seenActiveKey = ""
		st.seenEpisode = 0
		st.cancelledKey = ""
	}
	st.seenActiveKey = key
	st.seenEpisode = episode
	st.cancelledKey = ""
	if episode != 0 {
		// Strict one-way lock order: st.mu -> st.recMu.
		st.recMu.Lock()
		st.recRecordedEpisode = episode
		st.recMu.Unlock()
	}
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
	if askLines, ok := agyScreenHasAskLines(pane); ok {
		s.observeVisibleAgyAsk(pid, pane, askLines, wantSession)
		return "", true
	}
	s.noteAgyAskCleared(pid)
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
		if askLines, hasAsk := agyScreenHasAskLines(pane); hasAsk {
			s.observeVisibleAgyAsk(pid, pane, askLines, wantSession)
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
		if askLines, hasAsk := agyScreenHasAskLines(pane); hasAsk {
			s.observeVisibleAgyAsk(pid, pane, askLines, wantSession)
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
		st.seenEpisode = 0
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
		st.seenEpisode = 0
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
	if askLines, hasAsk := agyScreenHasAskLines(pane); hasAsk {
		s.observeVisibleAgyAsk(pid, pane, askLines, sessionID)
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
