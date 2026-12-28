package server

import (
	"fmt"
	"os"
	"regexp"
	"sort"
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

// Matches standalone overflow/truncation rows (never numbered options or
// ordinary wrapped English sentences) indicating more options may be clipped
// below the viewport (P1-5).
var agyMultiTruncationRowRe = regexp.MustCompile(`(?i)^(?:\.{3,}|…|[↓▼▾].*|(?:[0-9]+[ \t]+)?more(?:[ \t]+options?)?(?:\.{3,}|…)?)$`)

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
	recMu                sync.Mutex
	screenAskActive      bool
	screenAskEpisode     uint64
	screenAskFirstAt     time.Time
	screenAskRev         uint64
	screenAskVisual      string
	screenAskSess        string
	screenAskSessFirstAt time.Time
	recRecordedEpisode   uint64
	recRecordedSess      string
	recRecordedRev       uint64
	recRecordedVisual    string
	// Unverified visual frame seen while an earlier conversation A is already
	// recorded in this episode (e.g. SessionRecord lag for conversation B):
	// pins the earliest capture time t1 so later B promotion never drifts to t3 (P1-A).
	pendingVisual        string
	pendingVisualFirstAt time.Time
	recRunning           bool
	recHasPending        bool
	recPendingLines      []string
	recPendingMatchable  bool
	recPendingEpisode    uint64
	recPendingFirstAt    time.Time
	recPendingRev        uint64
	recPendingSess       string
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

func agyLinesHaveMultiSelectFooter(lines []string) bool {
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if strings.Contains(t, "↑/↓ Navigate") && strings.Contains(t, "Toggle") && strings.Contains(t, "esc Skip") {
			return agyview.Tail(lines[i+1:])
		}
	}
	return false
}

func agyLinesHaveWriteInFooter(lines []string) bool {
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if (strings.Contains(t, "enter Submit") || strings.Contains(t, "enter Next")) && strings.Contains(t, "esc Back") {
			return agyview.Tail(lines[i+1:])
		}
	}
	return false
}

// agyAnalyzeLines inspects lines ONCE and returns whether they carry enough
// substantive question/option structure for transcript matching (matchable)
// along with a visual signature restricted STRICTLY to the active question
// heading, body, and numbered option labels — excluding unrelated output above
// the question, Write-in "Your answer:" / typed text, footers, status/quota
// rows, cursor markers, and checkbox states (P1-B / P1-D / P1-E).
func agyAnalyzeLines(lines []string) (matchable bool, visualSig string) {
	if len(lines) == 0 {
		return false, ""
	}
	parsed := screenprompt.Parse("agy", lines)
	if parsed == nil {
		parsed = screenprompt.ParseAgyTranscriptCandidate(lines)
	}
	if parsed != nil && parsed.AgyQuestion {
		// Clipped screen showing only "> N. Write-in..." with 0 regular options
		// has no substantive content to distinguish competing 2-option prompts (P1-D).
		if len(parsed.Params.Options) == 0 {
			return false, ""
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Q:%d/%d|%s|text:%s", parsed.Question, parsed.Total,
			compactQuestion(strings.TrimPrefix(parsed.Params.Title, screenprompt.TruncatedNotice)), parsed.TextID)
		for _, opt := range parsed.Params.Options {
			fmt.Fprintf(&b, "|%s:%s", opt.ID, compactQuestion(opt.Label))
		}
		return true, b.String()
	}
	if blk, ok := extractMultiSelectAgyBlock(lines); ok {
		idxs := make([]int, 0, len(blk.visibleOpts))
		for idx := range blk.visibleOpts {
			idxs = append(idxs, idx)
		}
		sort.Ints(idxs)
		var b strings.Builder
		fmt.Fprintf(&b, "M:%d/%d|%s|wi:%d", blk.qIndex, blk.qTotal, blk.visibleHeading, blk.writeInIdx)
		for _, idx := range idxs {
			fmt.Fprintf(&b, "|%d:%s", idx, compactQuestion(blk.visibleOpts[idx]))
		}
		return true, b.String()
	}
	return false, ""
}

// agyLinesCanMatchTranscript reports whether lines carry substantive
// option/question structure for recordVisibleAgyAskFromLines (P1-D / P1-E):
// excludes options-less Write-in footers, options-less Toggle footers, and
// clipped "> N. Write-in..." rows with 0 regular options.
func agyLinesCanMatchTranscript(lines []string) bool {
	ok, _ := agyAnalyzeLines(lines)
	return ok
}

func agyLinesHaveAsk(lines []string) bool {
	if agyview.HasCurrentFooter(lines) || agyLinesHaveMultiSelectFooter(lines) || agyLinesHaveWriteInFooter(lines) {
		return true
	}
	return screenprompt.Parse("agy", lines) != nil || screenprompt.ParseAgyTranscriptCandidate(lines) != nil
}

// agySelectAskLines separates mail blocking (hasAsk) from transcript-matchable
// line selection (P1-D / P1-E): when screenLines is a narrow options-less
// Write-in, clipped "> N. Write-in..." (0 regular options), or options-less
// multi-select footer whose immediate history in expandedLines recovers
// continuous regular options above the current prompt, it returns expandedLines
// for recording; otherwise it keeps screenLines for blocking without borrowing
// any unrelated older turn's question.
func agySelectAskLines(screenLines, expandedLines []string) ([]string, bool) {
	if agyLinesCanMatchTranscript(screenLines) {
		return screenLines, true
	}
	if agyLinesHaveAsk(screenLines) {
		if agyLinesCanMatchTranscript(expandedLines) {
			return expandedLines, true
		}
		return screenLines, true
	}
	if agyLinesHaveAsk(expandedLines) {
		return expandedLines, true
	}
	return nil, false
}

// agyScreenAskSnapshot captures screenLines, expandedLines, OutputRevision,
// and capturedAt under ONE pane.mu lock via ReadScreenPromptSnapshot (P1-3).
func agyScreenAskSnapshot(pane *runtime.Pane) (askLines, screenLines []string, capturedAt time.Time, rev uint64, hasAsk bool) {
	if pane == nil || pane.Snapshot().Dead {
		return nil, nil, time.Time{}, 0, false
	}
	_, screenLines, expandedLines, rev, capturedAt := pane.ReadScreenPromptSnapshot()
	askLines, hasAsk = agySelectAskLines(screenLines, expandedLines)
	return askLines, screenLines, capturedAt, rev, hasAsk
}

// agyScreenHasAskLines captures the exact matching ask lines, pre-read
// capturedAt, and OutputRevision under a single pane.mu lock (P1-1 / P1-3).
func agyScreenHasAskLines(pane *runtime.Pane) ([]string, time.Time, uint64, bool) {
	askLines, _, capturedAt, rev, ok := agyScreenAskSnapshot(pane)
	return askLines, capturedAt, rev, ok
}

// agyLinesHaveAskFragment reports whether screenLines still contain structural
// fragments of an agy ask prompt (heading, Write-in input, checked/cursor
// option row, or partial footer) so a spinner during partial redraw never
// clears the active ask episode (P1-4).
func agyLinesHaveAskFragment(lines []string) bool {
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if strings.Contains(t, "Your answer:") ||
			agyMultiHeaderRe.MatchString(t) ||
			agyMultiCheckFirstRow.MatchString(line) ||
			strings.Contains(t, "↑/↓ Navigate") ||
			strings.Contains(t, "esc Skip") ||
			strings.Contains(t, "esc Back") {
			return true
		}
		if m := agyview.OptionRow.FindStringSubmatch(line); m != nil {
			val := strings.TrimSpace(m[3])
			if val == "Write-in..." || m[1] != "" || strings.HasPrefix(val, "[") {
				return true
			}
		}
	}
	return false
}

// agyAskVisualSignature returns the question-and-options-only normalized
// signature of lines (P1-B).
func agyAskVisualSignature(lines []string) string {
	_, sig := agyAnalyzeLines(lines)
	return sig
}

// agyScreenLinesClearlyNonAsk reports whether screenLines unambiguously show a
// non-ask state (strict idle prompt, or active working state with NO remaining
// ask structural fragments), so partial redraws or Write-in frames never clear
// an active ask episode (P1-2 / P1-4).
func agyScreenLinesClearlyNonAsk(screenLines []string) bool {
	if len(screenLines) == 0 || agyLinesHaveAsk(screenLines) {
		return false
	}
	screen := strings.Join(screenLines, "\n")
	if agyTextIsStrictlyIdle(screen) {
		return true
	}
	if agyLinesHaveAskFragment(screenLines) {
		return false
	}
	d := detect.Detect("agy", detect.Input{Screen: screen})
	return d.State == detect.Working
}

func agyTextIsStrictlyIdle(screen string) bool {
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

// agyScreenIsStrictlyIdle returns true only when agy's idle prompt is detected
// AND the screen ends cleanly at "? for shortcuts..." (with optional quota rows
// only, no subsequent prompt/question lines beginning below it).
func agyScreenIsStrictlyIdle(pane *runtime.Pane) bool {
	if pane == nil || pane.Snapshot().Dead {
		return false
	}
	return agyTextIsStrictlyIdle(pane.ScreenText())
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
// slice, pre-read capture timestamp, OutputRevision, and known in-memory agy
// session ID. It clears the active ask episode ONLY when no unresolved
// AgyQuestion watch exists and the screen unambiguously shows a non-ask state
// (P1-2 / P1-3).
func (s *Server) agyMailBlockedOnLoop(pid int, pane *runtime.Pane) (bool, []string, time.Time, uint64, string) {
	if pane == nil || pane.Snapshot().Dead {
		return false, nil, time.Time{}, 0, ""
	}
	if s.screenPromptAgent(pid, pane.Snapshot()) != "agy" {
		return false, nil, time.Time{}, 0, ""
	}
	askLines, screenLines, capturedAt, rev, ok := agyScreenAskSnapshot(pane)
	if ok {
		return true, askLines, capturedAt, rev, s.knownAgySessionOnLoop(pid)
	}
	if w := s.screenPrompts.watches[pid]; w != nil && !w.resolved && w.prompt != nil && w.prompt.AgyQuestion {
		return true, nil, time.Time{}, 0, ""
	}
	if agyScreenLinesClearlyNonAsk(screenLines) {
		s.noteAgyAskCleared(pid)
	}
	return false, nil, time.Time{}, 0, ""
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
	st.screenAskSess = ""
	st.screenAskSessFirstAt = time.Time{}
	st.screenAskVisual = ""
	st.pendingVisual = ""
	st.pendingVisualFirstAt = time.Time{}
	st.recMu.Unlock()
}

// observeVisibleAgyAsk is the single entry point for recording visible agy ask
// episodes across mail, decision scanning, and pre-write guards (P1-A..P1-E).
// It acquires ONLY the lightweight memory-only recMu (zero I/O, never st.mu):
//   - A new episode (episode++, firstAt=capturedAt) starts ONLY on a non-ask ->
//     ask transition (!st.screenAskActive), never inheriting a prior episode's
//     recRecordedSess (P1-1).
//   - While an earlier conversation A is already recorded in this episode
//     (sameEpisodeRecorded):
//   - Same-session early returns never mutate recRecordedRev/recRecordedVisual,
//     and if a visually distinct unverified prompt appears (SessionRecord lag
//     for B), its first capture time is pinned in pendingVisualFirstAt (P1-A).
//   - Conversation switches require BOTH an OutputRevision advance AND a
//     question/options-only visual signature change (excluding Write-in text,
//     unrelated upper output, OSC/graphics/cursor/checkbox/quota noise, P1-B),
//     reusing pendingVisualFirstAt when the frame was first seen under lag.
//   - Before any recording succeeds in the current episode (!sameEpisodeRecorded),
//     screenAskSess is unverified so switching from lagged A to B proceeds
//     against the episode's pinned screenAskFirstAt without stale-frame blocking
//     (P1-A).
//   - A queued transcript-matchable snapshot is never overwritten by an
//     unmatchable footer-only/clipped snapshot in the same episode, including
//     across empty-vs-known capturedSess (P1-E).
func (s *Server) observeVisibleAgyAsk(pid int, pane *runtime.Pane, lines []string, capturedAt time.Time, capturedRev uint64, capturedSess string) {
	if pane == nil || pane.Snapshot().Dead || len(lines) == 0 || !agyLinesHaveAsk(lines) {
		return
	}
	if capturedAt.IsZero() {
		capturedAt = time.Now()
	}
	snap := append([]string(nil), lines...)
	snapMatchable, snapVisual := agyAnalyzeLines(snap)
	st := s.mailAgyState(pid)
	st.recMu.Lock()
	var episode uint64
	var firstAt time.Time
	if !st.screenAskActive {
		st.screenAskActive = true
		st.screenAskEpisode++
		st.screenAskFirstAt = capturedAt
		st.screenAskRev = capturedRev
		st.screenAskVisual = snapVisual
		st.screenAskSess = capturedSess
		st.screenAskSessFirstAt = time.Time{}
		st.pendingVisual = ""
		st.pendingVisualFirstAt = time.Time{}
		episode = st.screenAskEpisode
		firstAt = st.screenAskFirstAt
	} else {
		episode = st.screenAskEpisode
		sameEpisodeRecorded := st.recRecordedEpisode == episode && st.recRecordedSess != ""
		if sameEpisodeRecorded {
			// Already recorded for this exact (episode, session): never mutate
			// recRecordedRev/recRecordedVisual, but pin the first observation
			// time of any visually distinct unverified frame (SessionRecord lag
			// for conversation B, P1-A).
			if capturedSess == "" || st.recRecordedSess == capturedSess {
				if snapVisual != "" && snapVisual != st.recRecordedVisual && capturedRev != st.recRecordedRev {
					if st.pendingVisual != snapVisual {
						st.pendingVisual = snapVisual
						st.pendingVisualFirstAt = capturedAt
					}
				}
				st.recMu.Unlock()
				return
			}
			// Conversation switched within an already-recorded episode without
			// an intervening non-ask screen: require BOTH an OutputRevision
			// advance AND a distinct question/options visual signature (P1-B).
			if capturedRev == st.recRecordedRev || snapVisual == "" || snapVisual == st.recRecordedVisual {
				st.recMu.Unlock()
				return
			}
			if st.screenAskSess != capturedSess || st.screenAskSessFirstAt.IsZero() {
				st.screenAskSess = capturedSess
				if st.pendingVisual == snapVisual && !st.pendingVisualFirstAt.IsZero() {
					st.screenAskSessFirstAt = st.pendingVisualFirstAt
				} else {
					st.screenAskSessFirstAt = capturedAt
				}
			}
			firstAt = st.screenAskSessFirstAt
		} else {
			// No conversation has been confirmed in this episode yet:
			// screenAskSess is an unverified hint, so allow lagged A -> B
			// updates to proceed while pinning the episode's screenAskFirstAt (P1-A).
			if capturedSess != "" {
				st.screenAskSess = capturedSess
			}
			firstAt = st.screenAskFirstAt
		}
	}
	// Preserve an already-queued transcript-matchable snapshot over an
	// unmatchable footer-only/clipped frame in the same episode (even when one
	// observation has an empty capturedSess and the other has a known ID, P1-E).
	samePendingSession := st.recPendingSess == capturedSess || st.recPendingSess == "" || capturedSess == ""
	if st.recHasPending && st.recPendingEpisode == episode && samePendingSession &&
		st.recPendingMatchable && !snapMatchable {
		st.recMu.Unlock()
		return
	}
	st.recPendingLines = snap
	st.recPendingMatchable = snapMatchable
	st.recPendingEpisode = episode
	st.recPendingFirstAt = firstAt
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
			curEpisode := st.recPendingEpisode
			curFirstAt := st.recPendingFirstAt
			curRev := st.recPendingRev
			curSess := st.recPendingSess
			st.recPendingLines = nil
			st.recPendingMatchable = false
			st.recPendingEpisode = 0
			st.recPendingFirstAt = time.Time{}
			st.recPendingRev = 0
			st.recPendingSess = ""
			st.recHasPending = false
			st.recMu.Unlock()

			s.recordVisibleAgyAskFromLines(pid, pane, curLines, curEpisode, curFirstAt, curRev, curSess)
		}
	}()
}

// agyVisibleScreenMatchesAnyQuestion reports whether lines match AT LEAST ONE
// question in questions (unlike agyVisibleScreenMatchesPendingLines, whose
// chooseAgyQuestion returns nil when 2+ questions match). Used to reject
// created_at-omitted GENERIC appends whenever any earlier question in the
// transcript is indistinguishable from lines (P1-1).
func agyVisibleScreenMatchesAnyQuestion(lines []string, questions []session.AgyQuestion) bool {
	if len(lines) == 0 || len(questions) == 0 {
		return false
	}
	for i := range questions {
		if agyVisibleScreenMatchesPendingLines(lines, questions[i:i+1]) {
			return true
		}
	}
	return false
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
		// Clipped screen with 0 regular options (only "> N. Write-in...") cannot
		// safely distinguish competing 2-option prompts (P1-D).
		if len(parsed.Params.Options) == 0 {
			return false
		}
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

// isMultiSelectTruncationRow reports whether a trimmed non-option line is a
// standalone overflow/truncation indicator (e.g. "...", "…", "↓ 2 more",
// "more", "more...") meaning additional options may be clipped below the
// viewport (P1-5). Callers MUST check parseMultiSelectOptionRow first so valid
// options like "3. [ ] Learn more" are never treated as truncation indicators.
func isMultiSelectTruncationRow(trim string) bool {
	return trim != "" && agyMultiTruncationRowRe.MatchString(trim)
}

type multiSelectAgyBlock struct {
	qIndex         int
	qTotal         int
	visibleHeading string
	visibleOpts    map[int]string
	writeInIdx     int
	maxIdx         int
}

// extractMultiSelectAgyBlock parses ONLY the active multi-select question block
// directly above the "↑/↓ Navigate · ... Toggle ... · esc Skip" footer,
// returning ok=false when no regular option rows are present or any standalone
// truncation indicator is encountered (P1-B / P1-E).
func extractMultiSelectAgyBlock(lines []string) (multiSelectAgyBlock, bool) {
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
		return multiSelectAgyBlock{}, false
	}
	// Walk upward from footerIdx to collect only the contiguous option rows of
	// this question block (option numbers strictly decreasing as we walk up).
	optEnd := footerIdx - 1
	for optEnd >= 0 && strings.TrimSpace(lines[optEnd]) == "" {
		optEnd--
	}
	if optEnd < 0 {
		return multiSelectAgyBlock{}, false
	}
	if _, _, isOpt := parseMultiSelectOptionRow(lines[optEnd]); !isOpt && isMultiSelectTruncationRow(strings.TrimSpace(lines[optEnd])) {
		return multiSelectAgyBlock{}, false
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
		if isMultiSelectTruncationRow(trim) {
			return multiSelectAgyBlock{}, false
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
		return multiSelectAgyBlock{}, false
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
		return multiSelectAgyBlock{}, false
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
	return multiSelectAgyBlock{
		qIndex:         qIndex,
		qTotal:         qTotal,
		visibleHeading: compactQuestion(strings.Join(headerParts, " ")),
		visibleOpts:    visibleOpts,
		writeInIdx:     writeInIdx,
		maxIdx:         maxIdx,
	}, true
}

// matchMultiSelectAgyBlock enforces heading/option-count agreement between the
// extracted active multi-select block and transcript questions (P1-3 / P1-5).
func matchMultiSelectAgyBlock(lines []string, questions []session.AgyQuestion) bool {
	blk, ok := extractMultiSelectAgyBlock(lines)
	if !ok {
		return false
	}
	for _, q := range questions {
		if !q.Multi {
			continue
		}
		if blk.qIndex > 0 && (q.Index != blk.qIndex || q.Total != blk.qTotal) {
			continue
		}
		if blk.writeInIdx > 0 && len(q.Options) != blk.writeInIdx-1 {
			continue
		}
		// Because only blank lines separate optEnd from footerIdx, maxIdx is
		// structurally the final option even when top options are clipped (P1-3).
		if blk.writeInIdx == 0 && len(q.Options) != blk.maxIdx {
			continue
		}
		if blk.visibleHeading != "" {
			if blk.qIndex > 0 {
				// Full header visible (no top clipping): require exact match,
				// allowing prefix match only when visibly truncated with …/... (P1-5).
				if !agyOptionLabelMatches(blk.visibleHeading, q.Question) {
					continue
				}
			} else if !strings.Contains(compactQuestion(q.Question), blk.visibleHeading) {
				continue
			}
		}
		allMatch := true
		for idx, lbl := range blk.visibleOpts {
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
func (s *Server) recordVisibleAgyAskFromLines(pid int, pane *runtime.Pane, snapLines []string, episode uint64, firstAt time.Time, capturedRev uint64, capturedSess string) {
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
	if episode != 0 && st.lastSessionID == sessionID && st.seenEpisode == episode && st.seenActiveKey != "" && st.seenActiveKey != key {
		return
	}
	if !firstAt.IsZero() {
		if !questions[0].CreatedAt.IsZero() {
			if questions[0].CreatedAt.After(firstAt) {
				return
			}
		} else if snapInfo != nil && snapInfo.ModTime().After(firstAt) {
			// created_at omitted: allow ONLY when trailing record is GENERIC AND
			// NO earlier ask_question in the transcript can match snapLines
			// (including 2+ prior matches, P1-1), OR cache already observed this
			// exact step before firstAt.
			sameStepGenericAppend := meta.LastNonEmptyType == "GENERIC" && !agyVisibleScreenMatchesAnyQuestion(snapLines, meta.PriorQuestions)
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
		st.recRecordedSess = sessionID
		st.recRecordedRev = capturedRev
		st.recRecordedVisual = agyAskVisualSignature(snapLines)
		st.pendingVisual = ""
		st.pendingVisualFirstAt = time.Time{}
		if st.screenAskActive && st.screenAskEpisode == episode && st.screenAskSess == "" {
			st.screenAskSess = sessionID
		}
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
	askLines, screenLines, capturedAt, revBefore, hasAsk := agyScreenAskSnapshot(pane)
	if hasAsk {
		s.observeVisibleAgyAsk(pid, pane, askLines, capturedAt, revBefore, wantSession)
		return "", true
	}
	strictIdle := agyTextIsStrictlyIdle(strings.Join(screenLines, "\n"))
	if strictIdle || agyScreenLinesClearlyNonAsk(screenLines) {
		s.noteAgyAskCleared(pid)
	}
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
		if askLines, capturedAt, revNow, hasAsk := agyScreenHasAskLines(pane); hasAsk {
			s.observeVisibleAgyAsk(pid, pane, askLines, capturedAt, revNow, wantSession)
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
		if askLines, capturedAt, revNow, hasAsk := agyScreenHasAskLines(pane); hasAsk {
			s.observeVisibleAgyAsk(pid, pane, askLines, capturedAt, revNow, wantSession)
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
	if askLines, capturedAt, revNow, hasAsk := agyScreenHasAskLines(pane); hasAsk {
		s.observeVisibleAgyAsk(pid, pane, askLines, capturedAt, revNow, sessionID)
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
