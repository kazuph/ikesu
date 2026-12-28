package server

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kazuph/ikesu/internal/agyview"
	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/detect"
	"github.com/kazuph/ikesu/internal/platform"
	"github.com/kazuph/ikesu/internal/runtime"
	"github.com/kazuph/ikesu/internal/screenprompt"
	"github.com/kazuph/ikesu/internal/session"
)

var agyMultiHeaderRe = regexp.MustCompile(`^Question ([1-9][0-9]*)/([1-9][0-9]*):\s*(.*)$`)

// Matches check-first multi-select rows such as "> [ ] 1. Web" or "  [✓] 2. API".
var agyMultiCheckFirstRow = regexp.MustCompile(`^(?:[ \t]+|[ \t]*[>❯›▶▸][ \t]+)\[[^\[\]]+\][ \t]+([1-9][0-9]*)\.[ \t]+(.+)$`)

// Matches numbered option rows in scrollback history across all 5 cursor markers
// (❯, ›, >, ▶, ▸) without widening visible-screen parsing (R15 P1-4).
var agyHistoryOptionRowRe = regexp.MustCompile(`^(?:\s*([❯›>▶▸])\s*|\s+)([1-9][0-9]*)\.\s+(.*)$`)

// Matches standalone overflow/truncation rows (never numbered options or
// ordinary wrapped English sentences) indicating more options may be clipped
// below the viewport (P1-5).
var agyMultiTruncationRowRe = regexp.MustCompile(`(?i)^(?:\.{3,}|…|[↓▼▾].*|(?:[0-9]+[ \t]+)?more(?:[ \t]+options?)?(?:\.{3,}|…)?)$`)

const (
	maxAgyPendingConstraints = 4
	maxAgyPendingQueue       = 8
	maxAgyLaggedSwitchObs    = 8
	maxAgyStepTimeRefs       = 8
	maxAgyQuestionStates     = 8
	maxAgyEpisodeObs         = 16
	maxAgyRevokedKeys        = 16
	maxAgyEvictedRevs        = 64
)

type agyStepTimeRef struct {
	sourceRev  uint64
	earliestAt time.Time
}

type agyLaggedSwitchObs struct {
	rev              uint64
	firstAt          time.Time
	visual           agyVisualPrompt
	lines            []string
	matchesRecordedA bool
}

type agyPendingRecordJob struct {
	lines             []string
	matchable         bool
	visual            agyVisualPrompt
	strongVisual      agyVisualPrompt
	strongLines       []string
	constraints       [][]string
	overflowed        bool
	questionID        uint64
	questionGen       uint64
	episode           uint64
	firstAt           time.Time
	firstAtPinned     bool
	observedAt        time.Time
	rev               uint64
	sess              string
	allowAnyHint      bool
	allowedHints      []string
	boundaryBeforeRev uint64
}

type agyInheritedFloorSource struct {
	sourceRev  uint64
	isFooter   bool
	footer     agyEpisodeObs
	observedAt time.Time
	lines      []string
}

type agyRevFloor struct {
	earliestAt           time.Time
	visual               agyVisualPrompt
	lines                [][]string
	overflowed           bool
	boundaryBeforeRev    uint64
	boundaryAfterRev     uint64
	inheritedSources     []agyInheritedFloorSource
	inheritedOverflowed  bool
	footerObs            *agyEpisodeObs
	observedLiveSess     string
	observedLiveConflict bool
	maxEpisode           uint64
	stepTimeRefs         []agyStepTimeRef
}

func (f *agyRevFloor) isSourceSeparatedByBoundary(sourceRev uint64) bool {
	if sourceRev == 0 {
		return false
	}
	if f.boundaryBeforeRev != 0 && sourceRev <= f.boundaryBeforeRev {
		return true
	}
	if f.boundaryAfterRev != 0 && sourceRev >= f.boundaryAfterRev {
		return true
	}
	return false
}

// hasBoundaryStrictlyBetween reports whether f records a persisted incompatible
// boundary strictly between otherRev and selfRev (matching agyHasBoundaryBetweenLocked,
// so an incompatible observation at otherRev itself splits st.pending cleanly
// instead of being mistaken for a pre-existing intermediate boundary, R35/R37).
func (f *agyRevFloor) hasBoundaryStrictlyBetween(otherRev, selfRev uint64) bool {
	if f == nil || otherRev == 0 || selfRev == 0 || otherRev == selfRev {
		return false
	}
	if otherRev < selfRev {
		return f.boundaryBeforeRev != 0 && otherRev < f.boundaryBeforeRev && f.boundaryBeforeRev < selfRev
	}
	return f.boundaryAfterRev != 0 && selfRev < f.boundaryAfterRev && f.boundaryAfterRev < otherRev
}

type agyRecordedBasis struct {
	episode           uint64
	key               string
	sessionID         string
	rev               uint64
	inheritedRevs     []uint64
	boundaryBeforeRev uint64
	boundaryAfterRev  uint64
	questionID        uint64
	capturedAt        time.Time
	visual            agyVisualPrompt
	allQuestions      []session.AgyQuestion
	questions         []session.AgyQuestion
	sectionFooters    []agyEpisodeObs
	createdAt         time.Time
	hasModTime        bool
	modTime           time.Time
	sameStepGeneric   bool
	firstObservedAt   time.Time
}

type agyEpisodeObs struct {
	episode       uint64
	rev           uint64
	isFooter      bool
	hintSess      string
	hintConflict  bool
	seenEmptyHint bool
	liveSess      string
	liveConflict  bool
	visual        agyVisualPrompt
	lines         []string
	observedAt    time.Time
}

type agyVisualConstraint struct {
	visual agyVisualPrompt
	lines  []string
}

type agyQuestionGroupState struct {
	episode           uint64
	gen               uint64
	overflowed        bool
	revoked           bool
	lines             [][]string
	firstAt           time.Time
	pinnedFirstAt     time.Time
	inheritedRevs     []uint64
	frozenFooters     []agyEpisodeObs
	recomputed        bool
	recomputedFirstAt time.Time
}

type agyEpisodeSessionKey struct {
	episode   uint64
	sessionID string
}

type agyEpisodeSessionFirstSource struct {
	rev        uint64
	questionID uint64
	firstAt    time.Time
}

type agyEpisodeSessionFirstAtEntry struct {
	entries []agyEpisodeSessionFirstSource
}

type agyPendingObservation struct {
	episode       uint64
	questionID    uint64
	gen           uint64
	anchorRev     uint64
	anchorVisual  agyVisualPrompt
	anchorLines   []string
	anchorAt      time.Time
	inheritedRevs []uint64
	hintSess      string
	recomputed    bool
	visual        agyVisualPrompt
	lines         []string
	constraints   []agyVisualConstraint
	overflowed    bool
	firstAt       time.Time
}

type agyMailPaneState struct {
	mu            sync.Mutex
	cache         session.AgyQuestionCache
	lastSessionID string
	seenActiveKey string
	seenEpisode   uint64
	cancelledKey  string

	// Lightweight pure-memory mutex serializing screen snapshot capture
	// (pane.mu) through observation registration/clear (recMu) per pane so
	// concurrent screen scans and delivery guards cannot reorder capture vs
	// registration. Strict one-way lock order:
	//   st.mu -> st.obsMu -> pane.mu / st.recMu (R30 Layer 1).
	obsMu sync.Mutex

	// Lightweight memory-only mutex used by observeVisibleAgyAsk and
	// noteAgyAskCleared so the app loop never blocks on slow st.mu
	// transcript/FD I/O. Strict one-way lock order: st.mu -> st.recMu.
	recMu                      sync.Mutex
	obsSeq                     uint64
	screenAskActive            bool
	screenAskEpisode           uint64
	screenAskFirstAt           time.Time
	screenAskRev               uint64
	screenAskVisual            agyVisualPrompt
	screenAskSess              string
	screenAskSessFirstAt       time.Time
	laggedSwitchByEpisode      map[uint64][]agyLaggedSwitchObs
	frozenStepObsByEpisode     map[uint64][]agyStepRevObs
	frozenStepFootersByEpisode map[uint64][]agyEpisodeObs
	laggedSwitchOverflow       map[uint64]bool
	revFloorVer                uint64
	recRecordedEpisode         uint64
	recRecordedSess            string
	recRecordedRev             uint64
	recRecordedVisual          agyVisualPrompt
	recRecordedBasis           agyRecordedBasis
	// Bounded revocation map (key -> max revoked rev) published solely under
	// recMu (never cleared by noteAgyAskCleared) so late-arriving earlier or
	// contradicting captures revoke stale release keys without ever acquiring
	// st.mu and prevent same-rev resurrection (R30 Layer 2 / R31 B).
	recRevokedKeys  map[string]uint64
	recRevokedOrder []string
	// Bounded per-rev floor retained across noteAgyAskCleared so even a
	// pre-commit first rejection or read failure preserves that rev's own
	// direct earliest timestamp and lines against same-rev resurrection.
	// Evicted revs <= revFloorEvictedMaxRev fail closed (R32 3.2 / R33 C,D,F).
	revFloors                     map[uint64]*agyRevFloor
	revFloorsOrder                []uint64
	revFloorEvictedMaxRev         uint64
	revFloorEvictedRevs           []uint64
	revFloorEvictedOverflowMaxRev uint64
	// Active in-flight recording target tracked under recMu so a post-clear
	// late arrival for the same rev or a compatible adjacent rev strictly after
	// its frozen boundary still updates its questionState (R31 A / R32 3.3 / R33 A).
	recActiveEpisode           uint64
	recActiveRev               uint64
	recActiveQuestionID        uint64
	recActiveAt                time.Time
	recActiveVisual            agyVisualPrompt
	recActiveBoundaryBeforeRev uint64
	// Live-FD-confirmed session/frame guard decoupled from seenActiveKey so
	// an unrecorded or aborted A observation still blocks same-frame B reuse
	// without granting mail release authority (R22 P1③).
	recObservedEpisode uint64
	recObservedSess    string
	recObservedRev     uint64
	recObservedVisual  agyVisualPrompt
	// Earliest per-(episode, sessionID) switch timestamp captured when a live
	// conversation switch occurs within an episode, along with its switched
	// questionIDs so late earlier captures for Q1 immediately tighten Q2's upper
	// bound across clears and recomputations (R38 Product P2-1 / R39 Pillar 1).
	recEpisodeSessionFirstAt map[agyEpisodeSessionKey]agyEpisodeSessionFirstAtEntry
	// Per-question-group state history retained across noteAgyAskCleared so
	// in-flight reads and FD waits still see late constraints/overflow for
	// their own questionID without interfering with distinct new questions
	// (R22 P1② / P2①).
	questionSeq    uint64
	questionStates map[uint64]*agyQuestionGroupState
	// Strongest unverified visual observations retained for the current episode
	// (scoped by pending.episode and pending.questionID, R14 P1-A / R19 P1-B /
	// R20 P1 / R21 P1-B,C / R22 P1②,P2①).
	pending agyPendingObservation
	// Bounded chronological observation history for the current active episode
	// (cleared on !screenAskActive and noteAgyAskCleared) used to carry over
	// compatible trailing observations across non-transitive 3-screen transitions
	// (A ~ t1 ~ t2, A !~ t2) for both unrecorded and recorded A paths (R26 P1).
	episodeObs         []agyEpisodeObs
	episodeObsOverflow bool
	recRunning         bool
	recPendingQueue    []agyPendingRecordJob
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

// withAgyObsLock serializes pane screen capture (pane.mu) through observation
// registration/clear (recMu) for pid using pure-memory obsMu (never st.mu or
// file I/O inside fn, R30 Layer 1).
func (s *Server) withAgyObsLock(pid int, fn func()) {
	st := s.mailAgyState(pid)
	st.obsMu.Lock()
	defer st.obsMu.Unlock()
	fn()
}

// observeAgyScreenAskLocked captures visible agy ask lines and registers them
// under one obsMu critical section (R30 Layer 1).
func (s *Server) observeAgyScreenAskLocked(pid int, pane *runtime.Pane, sess string) bool {
	var hasAsk bool
	s.withAgyObsLock(pid, func() {
		if askLines, capturedAt, revNow, ok := agyScreenHasAskLines(pane); ok {
			s.observeVisibleAgyAsk(pid, pane, askLines, capturedAt, revNow, sess)
			hasAsk = true
		}
	})
	return hasAsk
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

// agyVisualPrompt is a structured, normalized representation of ONLY the active
// question's heading/full body text (via agyVisibleQuestionText) and numbered
// option labels — excluding unrelated output above the question, Write-in
// "Your answer:" / typed text, footers, status/quota rows, cursor markers, and
// checkbox states (P1-1 / P1-3).
type agyVisualPrompt struct {
	kind            string         // "Q" (single/write-in) or "M" (multi-select)
	hasHeader       bool           // true when full "Question X/Y:" header is present
	qIndex          int            // 0 when clipped/unknown
	qTotal          int            // 0 when clipped/unknown
	finality        int8           // 0 = unknown, 1 = non-final ("→ Next"), 2 = final (single/Submit All)
	text            string         // normalized full visible question text (Title + Body)
	textID          string         // Write-in option ID when present
	options         map[int]string // 1-based option index -> normalized label
	minOptIdx       int            // smallest visible 1-based regular option index
	maxOptIdx       int            // largest 1-based option index (exact total for multi-select)
	regularOptCount int            // exact regular option count for multi-select (writeInIdx-1 or maxIdx, R24 P2-B)
}

func (v agyVisualPrompt) valid() bool {
	return v.kind != "" && len(v.options) > 0
}

func (v agyVisualPrompt) clipped() bool {
	return !v.hasHeader || v.minOptIdx > 1
}

type agyTextLangKind uint8

const (
	agyLangExact agyTextLangKind = iota
	agyLangPrefix
	agyLangSuffix
	agyLangSubstr
)

type agyTextLang struct {
	kind agyTextLangKind
	val  string
}

func agyTextLanguage(kind string, hasHeader bool, text string) agyTextLang {
	prefix, ell := agyStripEllipsis(text)
	if hasHeader {
		if ell && prefix != "" {
			return agyTextLang{kind: agyLangPrefix, val: prefix}
		}
		return agyTextLang{kind: agyLangExact, val: text}
	}
	if ell && prefix != "" {
		// Top-clipped AND tail-ellipsized text can originate from any full
		// question text containing prefix as a substring (covering both
		// single-choice and multi-select headerless ellipsis -> full header
		// transitions such as "更新…" -> "更新対象の確認" where literal
		// multi-select matching stays fail-closed — R22 P1① / R25 P1).
		return agyTextLang{kind: agyLangSubstr, val: prefix}
	}
	if kind == "M" {
		return agyTextLang{kind: agyLangSubstr, val: text}
	}
	return agyTextLang{kind: agyLangSuffix, val: text}
}

func agyTextLangsIntersect(a, b agyTextLang) bool {
	if a.kind > b.kind {
		a, b = b, a
	}
	switch a.kind {
	case agyLangExact:
		switch b.kind {
		case agyLangExact:
			return a.val == b.val
		case agyLangPrefix:
			return strings.HasPrefix(a.val, b.val)
		case agyLangSuffix:
			return strings.HasSuffix(a.val, b.val)
		case agyLangSubstr:
			return strings.Contains(a.val, b.val)
		}
	case agyLangPrefix:
		if b.kind == agyLangPrefix {
			return strings.HasPrefix(a.val, b.val) || strings.HasPrefix(b.val, a.val)
		}
		return true
	case agyLangSuffix:
		if b.kind == agyLangSuffix {
			return strings.HasSuffix(a.val, b.val) || strings.HasSuffix(b.val, a.val)
		}
		return true
	case agyLangSubstr:
		return true
	}
	return false
}

// agyVisualTextsCompatible reports whether two visual observations (kind,
// aHasHeader, aText) and (kind, bHasHeader, bText) can represent the same
// question text without contradiction. Full-header and non-ellipsized views
// use exact language intersection matching agyQuestionTextMatches /
// matchMultiSelectAgyBlock / agyOptionLabelMatches, while top-clipped +
// tail-ellipsized views (!hasHeader && ell && prefix != "") intentionally use
// the conservative superset Substr(prefix) so transitions such as headerless
// multi-select "更新…" -> full header "更新対象の確認" keep fail-closed
// initial constraints in the same questionID (R22 P1① / R25 P1 / R26).
func agyVisualTextsCompatible(kind string, aHasHeader bool, aText string, bHasHeader bool, bText string) bool {
	if aText == "" || bText == "" {
		return true
	}
	return agyTextLangsIntersect(
		agyTextLanguage(kind, aHasHeader, aText),
		agyTextLanguage(kind, bHasHeader, bText),
	)
}

// agyVisualCompatible reports whether a and b describe the same question
// without contradiction, using text-language intersection (conservative
// superset on top-clipped + tail-ellipsized text) for body text and option
// labels while rejecting distinct numbering, finality, multi-select regular
// option counts, or incompatible shared options (P1-1 / P1-3 / R24 P2-B / R25 P1).
func agyVisualCompatible(a, b agyVisualPrompt) bool {
	if !a.valid() || !b.valid() || a.kind != b.kind {
		return false
	}
	if a.qIndex > 0 && b.qIndex > 0 && (a.qIndex != b.qIndex || a.qTotal != b.qTotal) {
		return false
	}
	if a.finality != 0 && b.finality != 0 && a.finality != b.finality {
		return false
	}
	if a.textID != "" && b.textID != "" && a.textID != b.textID {
		return false
	}
	if a.kind == "M" {
		if a.regularOptCount > 0 && b.regularOptCount > 0 && a.regularOptCount != b.regularOptCount {
			return false
		}
		if a.maxOptIdx > 0 && b.maxOptIdx > 0 && a.maxOptIdx != b.maxOptIdx {
			return false
		}
	}
	if a.text != "" && b.text != "" && !agyVisualTextsCompatible(a.kind, a.hasHeader, a.text, b.hasHeader, b.text) {
		return false
	}
	shared := 0
	for idx, albl := range a.options {
		if blbl, ok := b.options[idx]; ok {
			if !agyVisualTextsCompatible("Q", true, albl, true, blbl) {
				return false
			}
			shared++
		}
	}
	return shared > 0
}

// agyVisualIsDistinct reports whether cur is a valid visual prompt that
// genuinely contradicts prior (as opposed to a clipped/information-reduced
// view of the same question), serving as evidence of a newly rendered prompt
// across a same-episode conversation switch (P1-1 / P1-3).
func agyVisualIsDistinct(prior, cur agyVisualPrompt) bool {
	if !cur.valid() {
		return false
	}
	if !prior.valid() {
		return true
	}
	return !agyVisualCompatible(prior, cur)
}

func agyStripEllipsis(s string) (string, bool) {
	if strings.HasSuffix(s, "…") {
		return strings.TrimSuffix(s, "…"), true
	}
	if strings.HasSuffix(s, "...") {
		return strings.TrimSuffix(s, "..."), true
	}
	return s, false
}

func agyTextHasEllipsis(s string) bool {
	_, ok := agyStripEllipsis(s)
	return ok
}

// agyEllipsisPrefixSubsumes reports whether stronger's mandatory prefix
// guarantees weaker's mandatory prefix when weaker is ellipsized: when BOTH
// end with an ellipsis ("…" / "..."), strip each ellipsis once before checking
// strings.HasPrefix so "v1..." (mandatory "v1") NEVER subsumes "v1...."
// (mandatory "v1.") (R24 P1).
func agyEllipsisPrefixSubsumes(stronger, weaker string) bool {
	wPrefix, wEll := agyStripEllipsis(weaker)
	if !wEll || wPrefix == "" {
		return false
	}
	sPrefix, sEll := agyStripEllipsis(stronger)
	if sEll {
		return strings.HasPrefix(sPrefix, wPrefix)
	}
	return strings.HasPrefix(stronger, wPrefix)
}

func agyVisualTextSubsumes(stronger string, strongerHasHeader, strongerIsMulti bool, weaker string, weakerHasHeader bool) bool {
	if weaker == "" {
		return true
	}
	if stronger == "" {
		return false
	}
	wEll := agyTextHasEllipsis(weaker)
	sEll := agyTextHasEllipsis(stronger)
	// Multi-select headerless matching uses literal substring (strings.Contains),
	// whereas full-header multi-select uses prefix matching (agyOptionLabelMatches);
	// even identical ellipsized text ("更新…") MUST NOT be subsumed when moving
	// from headerless to full-header multi-select (R23 P1-A).
	if strongerIsMulti && wEll && !weakerHasHeader && strongerHasHeader {
		return false
	}
	if stronger == weaker {
		return true
	}
	if wEll {
		// An ellipsized weaker body is guaranteed to be satisfied by every
		// transcript matching stronger ONLY for a single-choice full-header
		// (prefix-anchored, !isMulti) stronger body whose stripped mandatory
		// prefix starts with weaker's stripped prefix (R21 P1-A / R22 P1① / R23 P1-A / R24 P1).
		return strongerHasHeader && !strongerIsMulti && agyEllipsisPrefixSubsumes(stronger, weaker)
	}
	if sEll {
		// Never let an ellipsized prefix constraint subsume a non-ellipsized
		// exact/suffix/substring constraint (R21 P1-A).
		return false
	}
	if strongerIsMulti {
		return strings.Contains(stronger, weaker)
	}
	return len(stronger) > len(weaker) && strings.HasSuffix(stronger, weaker)
}

// agyVisualSubsumes reports whether stronger preserves EVERY piece of
// distinguishing information carried by weaker (header, question numbering,
// footer-derived finality, body text, and every visible option label — R20 P1 /
// R21 P1-A / R22 P1① / R23 P1-A,B / R24 P1).
func agyVisualSubsumes(stronger, weaker agyVisualPrompt) bool {
	if !stronger.valid() || !weaker.valid() || !agyVisualCompatible(stronger, weaker) {
		return false
	}
	if weaker.hasHeader && !stronger.hasHeader {
		return false
	}
	if weaker.qTotal > 0 && (stronger.qIndex != weaker.qIndex || stronger.qTotal != weaker.qTotal) {
		return false
	}
	if weaker.finality != 0 && stronger.finality != weaker.finality {
		return false
	}
	if !agyVisualTextSubsumes(stronger.text, stronger.hasHeader, stronger.kind == "M", weaker.text, weaker.hasHeader) {
		return false
	}
	for idx, wlbl := range weaker.options {
		slbl, ok := stronger.options[idx]
		if !ok {
			return false
		}
		if slbl != wlbl && !agyEllipsisPrefixSubsumes(slbl, wlbl) {
			return false
		}
	}
	return true
}

func (st *agyMailPaneState) syncQuestionStateLocked() {
	qid := st.pending.questionID
	if qid == 0 {
		return
	}
	if st.questionStates == nil {
		st.questionStates = map[uint64]*agyQuestionGroupState{}
	}
	var prevPinned time.Time
	var prevRevoked bool
	var prevRecomputed bool
	var prevRecomputedFirstAt time.Time
	var prevFrozenFooters []agyEpisodeObs
	if prev := st.questionStates[qid]; prev != nil {
		prevPinned = prev.pinnedFirstAt
		prevRevoked = prev.revoked
		prevRecomputed = prev.recomputed
		prevRecomputedFirstAt = prev.recomputedFirstAt
		prevFrozenFooters = prev.frozenFooters
	}
	if st.pending.recomputed {
		prevRecomputed = true
		if !st.pending.firstAt.IsZero() {
			prevRecomputedFirstAt = st.pending.firstAt
			if !prevPinned.IsZero() {
				prevPinned = st.pending.firstAt
			}
		}
	} else {
		if !prevPinned.IsZero() && !st.pending.firstAt.IsZero() && st.pending.firstAt.Before(prevPinned) {
			prevPinned = st.pending.firstAt
		}
		if !prevRecomputedFirstAt.IsZero() && !st.pending.firstAt.IsZero() && st.pending.firstAt.Before(prevRecomputedFirstAt) {
			prevRecomputedFirstAt = st.pending.firstAt
		}
	}
	lines := make([][]string, 0, len(st.pending.constraints))
	for _, c := range st.pending.constraints {
		if len(c.lines) > 0 {
			lines = append(lines, c.lines)
		}
	}
	st.questionStates[qid] = &agyQuestionGroupState{
		episode:           st.pending.episode,
		gen:               st.pending.gen,
		overflowed:        st.pending.overflowed,
		revoked:           prevRevoked,
		lines:             lines,
		firstAt:           st.pending.firstAt,
		pinnedFirstAt:     prevPinned,
		inheritedRevs:     append([]uint64(nil), st.pending.inheritedRevs...),
		frozenFooters:     prevFrozenFooters,
		recomputed:        prevRecomputed,
		recomputedFirstAt: prevRecomputedFirstAt,
	}
	for len(st.questionStates) > maxAgyQuestionStates {
		var oldest uint64
		for id := range st.questionStates {
			if id == qid {
				continue
			}
			if oldest == 0 || id < oldest {
				oldest = id
			}
		}
		if oldest == 0 {
			break
		}
		delete(st.questionStates, oldest)
	}
}

// agyPriorOtherSessionBlocksLocked reports whether this rev or episode already
// live-observed or recorded a different agy session whose frame is NOT clearly
// distinct (same OutputRevision or visually compatible), blocking same-frame
// reuse across session switches even across clears (P1-2 / R22 P1③ / R37 P1-3).
func (st *agyMailPaneState) agyPriorOtherSessionBlocksLocked(episode uint64, sessionID string, capturedRev uint64, vis agyVisualPrompt) bool {
	if sessionID == "" {
		return false
	}
	if capturedRev != 0 {
		if f := st.revFloors[capturedRev]; f != nil {
			if f.observedLiveConflict || (f.observedLiveSess != "" && f.observedLiveSess != sessionID) {
				return true
			}
		}
	}
	if episode == 0 {
		return false
	}
	if st.recRecordedEpisode == episode && st.recRecordedSess != "" && st.recRecordedSess != sessionID {
		if capturedRev == st.recRecordedRev || !agyVisualIsDistinct(st.recRecordedVisual, vis) {
			return true
		}
	}
	if st.recObservedEpisode == episode && st.recObservedSess != "" && st.recObservedSess != sessionID {
		if capturedRev == st.recObservedRev || !agyVisualIsDistinct(st.recObservedVisual, vis) {
			return true
		}
	}
	return false
}

func (st *agyMailPaneState) hasPriorOtherSessionLocked(episode uint64, sessionID string) bool {
	if episode == 0 || sessionID == "" {
		return false
	}
	return (st.recRecordedEpisode == episode && st.recRecordedSess != "" && st.recRecordedSess != sessionID) ||
		(st.recObservedEpisode == episode && st.recObservedSess != "" && st.recObservedSess != sessionID)
}

// recordRevFloorLiveSessionLocked records the live-FD-confirmed sessionID
// directly onto revFloors[capturedRev] unconditionally (even when an episode-
// level prior session blocks adoption), preventing a later cross-clear same-rev
// claim by a different session (R37 P1-3 / R38 Layer-2 P1-2).
func (st *agyMailPaneState) recordRevFloorLiveSessionLocked(capturedRev uint64, sessionID string, vis agyVisualPrompt) {
	if capturedRev == 0 || sessionID == "" || !vis.valid() {
		return
	}
	f := st.revFloors[capturedRev]
	if f == nil && capturedRev > st.revFloorEvictedMaxRev {
		st.recordRevFloorLocked(capturedRev, time.Time{}, "", vis, nil, false)
		f = st.revFloors[capturedRev]
	}
	if f != nil {
		if f.observedLiveSess == "" {
			f.observedLiveSess = sessionID
			st.revFloorVer++
		} else if f.observedLiveSess != sessionID && !f.observedLiveConflict {
			f.observedLiveConflict = true
			st.revFloorVer++
		}
	}
}

func (st *agyMailPaneState) episodeInUseLocked(ep uint64) bool {
	if ep == 0 {
		return false
	}
	if st.screenAskActive && st.screenAskEpisode == ep {
		return true
	}
	if st.recActiveEpisode == ep {
		return true
	}
	for i := range st.recPendingQueue {
		if st.recPendingQueue[i].episode == ep {
			return true
		}
	}
	return false
}

func (st *agyMailPaneState) episodeHasTrackedJobAfterLocked(ep, rev uint64) bool {
	if ep == 0 || rev == 0 {
		return false
	}
	if st.recActiveEpisode == ep && rev < st.recActiveRev {
		return true
	}
	for i := range st.recPendingQueue {
		if st.recPendingQueue[i].episode == ep && rev < st.recPendingQueue[i].rev {
			return true
		}
	}
	return false
}

func (st *agyMailPaneState) markEpisodeStepOverflowLocked(ep uint64) {
	if ep == 0 {
		return
	}
	if st.laggedSwitchOverflow == nil {
		st.laggedSwitchOverflow = map[uint64]bool{}
	}
	if !st.laggedSwitchOverflow[ep] {
		st.laggedSwitchOverflow[ep] = true
		st.revFloorVer++
	}
}

func (st *agyMailPaneState) gcInactiveEpisodesLocked() {
	for ep := range st.laggedSwitchByEpisode {
		if !st.episodeInUseLocked(ep) {
			delete(st.laggedSwitchByEpisode, ep)
		}
	}
	for ep := range st.frozenStepObsByEpisode {
		if !st.episodeInUseLocked(ep) {
			delete(st.frozenStepObsByEpisode, ep)
		}
	}
	for ep := range st.frozenStepFootersByEpisode {
		if !st.episodeInUseLocked(ep) {
			delete(st.frozenStepFootersByEpisode, ep)
		}
	}
	for ep := range st.laggedSwitchOverflow {
		if !st.episodeInUseLocked(ep) {
			delete(st.laggedSwitchOverflow, ep)
		}
	}
}

func (st *agyMailPaneState) freezeEvictedRevFloorForEpisodeLocked(ep, rev uint64, f *agyRevFloor) {
	if ep == 0 || rev == 0 || f == nil {
		return
	}
	st.gcInactiveEpisodesLocked()
	if f.visual.valid() {
		if st.frozenStepObsByEpisode == nil {
			st.frozenStepObsByEpisode = map[uint64][]agyStepRevObs{}
		}
		if _, exists := st.frozenStepObsByEpisode[ep]; !exists && len(st.frozenStepObsByEpisode) >= maxAgyLaggedSwitchObs {
			var oldestEp uint64
			for cand := range st.frozenStepObsByEpisode {
				if cand != ep && (oldestEp == 0 || cand < oldestEp) {
					oldestEp = cand
				}
			}
			if oldestEp != 0 {
				delete(st.frozenStepObsByEpisode, oldestEp)
				if st.episodeInUseLocked(oldestEp) {
					st.markEpisodeStepOverflowLocked(oldestEp)
				}
			}
		}
		list := st.frozenStepObsByEpisode[ep]
		var copiedLines [][]string
		if len(f.lines) > 0 {
			copiedLines = append([][]string(nil), f.lines...)
		}
		merged := false
		for i := range list {
			if list[i].rev != rev {
				continue
			}
			list[i].earliestAt = agyMinNonZeroTime(list[i].earliestAt, f.earliestAt)
			if !list[i].visual.valid() || agyVisualMoreComplete(list[i].visual, f.visual) {
				list[i].visual = f.visual
			}
			if len(copiedLines) > 0 {
				list[i].lines = append(list[i].lines, copiedLines...)
			}
			if f.observedLiveSess != "" {
				if list[i].observedLiveSess == "" {
					list[i].observedLiveSess = f.observedLiveSess
				} else if list[i].observedLiveSess != f.observedLiveSess {
					list[i].observedLiveConflict = true
				}
			}
			if f.observedLiveConflict {
				list[i].observedLiveConflict = true
			}
			merged = true
			break
		}
		if !merged {
			if len(list) >= maxAgyLaggedSwitchObs {
				st.markEpisodeStepOverflowLocked(ep)
			} else {
				list = append(list, agyStepRevObs{
					rev:                  rev,
					earliestAt:           f.earliestAt,
					visual:               f.visual,
					lines:                copiedLines,
					observedLiveSess:     f.observedLiveSess,
					observedLiveConflict: f.observedLiveConflict,
					maxEpisode:           ep,
				})
			}
		}
		st.frozenStepObsByEpisode[ep] = list
	}
	if f.footerObs != nil {
		if st.frozenStepFootersByEpisode == nil {
			st.frozenStepFootersByEpisode = map[uint64][]agyEpisodeObs{}
		}
		if _, exists := st.frozenStepFootersByEpisode[ep]; !exists && len(st.frozenStepFootersByEpisode) >= maxAgyLaggedSwitchObs {
			var oldestEp uint64
			for cand := range st.frozenStepFootersByEpisode {
				if cand != ep && (oldestEp == 0 || cand < oldestEp) {
					oldestEp = cand
				}
			}
			if oldestEp != 0 {
				delete(st.frozenStepFootersByEpisode, oldestEp)
				if st.episodeInUseLocked(oldestEp) {
					st.markEpisodeStepOverflowLocked(oldestEp)
				}
			}
		}
		eff := st.effectiveFooterObsLocked(*f.footerObs)
		eff.episode = ep
		list := st.frozenStepFootersByEpisode[ep]
		prevLen := len(list)
		if prevLen >= maxAgyLaggedSwitchObs {
			found := false
			for i := range list {
				if list[i].rev == eff.rev {
					mergeFooterObsFullLocked(&list[i], eff)
					found = true
					break
				}
			}
			if !found {
				st.markEpisodeStepOverflowLocked(ep)
			}
		} else {
			list = mergeFooterListEntryLocked(list, eff)
		}
		st.frozenStepFootersByEpisode[ep] = list
	}
}

func (st *agyMailPaneState) recordEvictedRevLocked(rev uint64) {
	if rev == 0 {
		return
	}
	if rev > st.revFloorEvictedMaxRev {
		st.revFloorEvictedMaxRev = rev
	}
	if slices.Contains(st.revFloorEvictedRevs, rev) {
		return
	}
	if len(st.revFloorEvictedRevs) >= maxAgyEvictedRevs {
		dropped := st.revFloorEvictedRevs[0]
		st.revFloorEvictedRevs = st.revFloorEvictedRevs[1:]
		if dropped > st.revFloorEvictedOverflowMaxRev {
			st.revFloorEvictedOverflowMaxRev = dropped
		}
	}
	st.revFloorEvictedRevs = append(st.revFloorEvictedRevs, rev)
}

func (st *agyMailPaneState) hasEvictedRevStrictlyBetweenLocked(lo, hi uint64) bool {
	if lo >= hi {
		return false
	}
	if st.revFloorEvictedOverflowMaxRev > lo {
		return true
	}
	for _, ev := range st.revFloorEvictedRevs {
		if ev > lo && ev < hi {
			return true
		}
	}
	return false
}

func (st *agyMailPaneState) recordRevFloorStepTimeRefLocked(rev, sourceRev uint64, earliestAt time.Time) {
	if rev == 0 || sourceRev == 0 || sourceRev == rev || earliestAt.IsZero() {
		return
	}
	f := st.revFloors[rev]
	if f == nil {
		return
	}
	for i := range f.stepTimeRefs {
		if f.stepTimeRefs[i].sourceRev == sourceRev {
			if next := agyMinNonZeroTime(f.stepTimeRefs[i].earliestAt, earliestAt); !next.Equal(f.stepTimeRefs[i].earliestAt) {
				f.stepTimeRefs[i].earliestAt = next
				st.revFloorVer++
			}
			return
		}
	}
	if len(f.stepTimeRefs) >= maxAgyStepTimeRefs {
		// Preserve the earliest timestamp bound by replacing the newest entry.
		newestIdx := 0
		for i := 1; i < len(f.stepTimeRefs); i++ {
			if f.stepTimeRefs[i].earliestAt.After(f.stepTimeRefs[newestIdx].earliestAt) {
				newestIdx = i
			}
		}
		if earliestAt.Before(f.stepTimeRefs[newestIdx].earliestAt) {
			f.stepTimeRefs[newestIdx] = agyStepTimeRef{sourceRev: sourceRev, earliestAt: earliestAt}
			st.revFloorVer++
		}
		return
	}
	f.stepTimeRefs = append(f.stepTimeRefs, agyStepTimeRef{sourceRev: sourceRev, earliestAt: earliestAt})
	st.revFloorVer++
}

func (st *agyMailPaneState) findEarliestRevForQuestionLocked(episode, curQuestionID, capturedRev uint64, target time.Time) uint64 {
	if target.IsZero() {
		return capturedRev
	}
	var candRevs []uint64
	addCand := func(r uint64) {
		if r != 0 && !slices.Contains(candRevs, r) {
			candRevs = append(candRevs, r)
		}
	}
	if curQuestionID != 0 {
		if qs := st.questionStates[curQuestionID]; qs != nil && (episode == 0 || qs.episode == episode) {
			for _, r := range qs.inheritedRevs {
				addCand(r)
			}
		}
	}
	if episode != 0 && st.pending.episode == episode && (curQuestionID == 0 || st.pending.questionID == curQuestionID) {
		addCand(st.pending.anchorRev)
		for _, r := range st.pending.inheritedRevs {
			addCand(r)
		}
	}
	addCand(capturedRev)
	var bestRev uint64
	for _, r := range candRevs {
		var obsAt time.Time
		if f := st.revFloors[r]; f != nil && !f.earliestAt.IsZero() {
			obsAt = agyMinNonZeroTime(obsAt, f.earliestAt)
		}
		if episode != 0 && st.screenAskActive && st.screenAskEpisode == episode {
			for _, o := range st.episodeObs {
				if o.episode == episode && o.rev == r && !o.isFooter && !o.observedAt.IsZero() {
					obsAt = agyMinNonZeroTime(obsAt, o.observedAt)
				}
			}
		}
		if !obsAt.IsZero() && !obsAt.After(target) {
			if bestRev == 0 || r < bestRev {
				bestRev = r
			}
		}
	}
	if bestRev != 0 {
		return bestRev
	}
	return capturedRev
}

func (st *agyMailPaneState) recordLaggedSwitchObsLocked(episode, rev uint64, firstAt time.Time, vis agyVisualPrompt, lines []string) {
	if episode == 0 || rev == 0 || firstAt.IsZero() || !vis.valid() {
		return
	}
	st.gcInactiveEpisodesLocked()
	if st.laggedSwitchByEpisode == nil {
		st.laggedSwitchByEpisode = map[uint64][]agyLaggedSwitchObs{}
	}
	if _, exists := st.laggedSwitchByEpisode[episode]; !exists && len(st.laggedSwitchByEpisode) >= maxAgyLaggedSwitchObs {
		var oldestEp uint64
		for cand := range st.laggedSwitchByEpisode {
			if cand != episode && (oldestEp == 0 || cand < oldestEp) {
				oldestEp = cand
			}
		}
		if oldestEp != 0 {
			delete(st.laggedSwitchByEpisode, oldestEp)
			if st.episodeInUseLocked(oldestEp) {
				st.markEpisodeStepOverflowLocked(oldestEp)
			}
		}
	}
	matchesA := len(lines) > 0 && len(st.recRecordedBasis.allQuestions) > 0 &&
		agyVisibleScreenMatchesAnyQuestion(lines, st.recRecordedBasis.allQuestions)
	list := st.laggedSwitchByEpisode[episode]
	for i := range list {
		obs := &list[i]
		if obs.rev != rev {
			continue
		}
		obs.firstAt = agyMinNonZeroTime(obs.firstAt, firstAt)
		if agyVisualMoreComplete(obs.visual, vis) || len(obs.lines) == 0 {
			obs.visual = vis
			obs.lines = lines
		}
		obs.matchesRecordedA = obs.matchesRecordedA && matchesA
		st.laggedSwitchByEpisode[episode] = list
		st.revFloorVer++
		return
	}
	if len(list) >= maxAgyLaggedSwitchObs {
		evictIdx := -1
		for i := range list {
			if list[i].matchesRecordedA {
				evictIdx = i
				break
			}
		}
		if evictIdx >= 0 {
			copy(list[evictIdx:], list[evictIdx+1:])
			list = list[:len(list)-1]
		} else {
			// Exceeded per-episode lagged-switch cap with non-A candidates:
			// fail closed for this episode while preserving earliest bound.
			st.markEpisodeStepOverflowLocked(episode)
			st.revFloorVer++
			return
		}
	}
	list = append(list, agyLaggedSwitchObs{
		rev:              rev,
		firstAt:          firstAt,
		visual:           vis,
		lines:            lines,
		matchesRecordedA: matchesA,
	})
	st.laggedSwitchByEpisode[episode] = list
	st.revFloorVer++
}

func (st *agyMailPaneState) recordEpisodeSessionFirstAtLocked(episode uint64, sessionID string, rev, qid uint64, t time.Time) {
	if episode == 0 || sessionID == "" || (t.IsZero() && qid == 0) {
		return
	}
	if st.recEpisodeSessionFirstAt == nil {
		st.recEpisodeSessionFirstAt = map[agyEpisodeSessionKey]agyEpisodeSessionFirstAtEntry{}
	}
	k := agyEpisodeSessionKey{episode: episode, sessionID: sessionID}
	entry := st.recEpisodeSessionFirstAt[k]
	updated := false
	for i := range entry.entries {
		e := &entry.entries[i]
		if (rev != 0 && e.rev == rev) || (rev == 0 && qid != 0 && e.questionID == qid) {
			e.firstAt = agyMinNonZeroTime(e.firstAt, t)
			if e.questionID == 0 && qid != 0 {
				e.questionID = qid
			}
			updated = true
			break
		}
	}
	if !updated {
		if len(entry.entries) >= maxAgyQuestionStates {
			// Fold the two oldest rev entries together so the earliest bound is never lost.
			minIdx := 0
			for i := 1; i < len(entry.entries); i++ {
				if entry.entries[i].rev < entry.entries[minIdx].rev {
					minIdx = i
				}
			}
			folded := entry.entries[minIdx]
			copy(entry.entries[minIdx:], entry.entries[minIdx+1:])
			entry.entries = entry.entries[:len(entry.entries)-1]
			if len(entry.entries) > 0 {
				entry.entries[0].firstAt = agyMinNonZeroTime(entry.entries[0].firstAt, folded.firstAt)
			}
		}
		entry.entries = append(entry.entries, agyEpisodeSessionFirstSource{
			rev:        rev,
			questionID: qid,
			firstAt:    t,
		})
	}
	st.recEpisodeSessionFirstAt[k] = entry
	st.revFloorVer++
	for len(st.recEpisodeSessionFirstAt) > maxAgyQuestionStates {
		var oldestKey agyEpisodeSessionKey
		first := true
		for cand := range st.recEpisodeSessionFirstAt {
			if cand == k {
				continue
			}
			if first || cand.episode < oldestKey.episode || (cand.episode == oldestKey.episode && cand.sessionID < oldestKey.sessionID) {
				oldestKey = cand
				first = false
			}
		}
		if first {
			break
		}
		delete(st.recEpisodeSessionFirstAt, oldestKey)
	}
}

// episodeSessionFirstAtRawLocked returns the earliest recorded switch time for
// (episode, sessionID) without step-question filtering (used solely when
// lifting an unpinned 2nd question off a prior session's episode start time
// before transcript questions are read; post-read boundary enforcement always
// runs through computeSameStepEarliestAt, R38 Product P2-1 / R40 Pillar 1-2).
func (st *agyMailPaneState) episodeSessionFirstAtRawLocked(episode uint64, sessionID string) time.Time {
	if episode == 0 || sessionID == "" || len(st.recEpisodeSessionFirstAt) == 0 {
		return time.Time{}
	}
	entry, ok := st.recEpisodeSessionFirstAt[agyEpisodeSessionKey{episode: episode, sessionID: sessionID}]
	if !ok {
		return time.Time{}
	}
	var best time.Time
	for _, e := range entry.entries {
		t := e.firstAt
		if e.questionID != 0 {
			if qs := st.questionStates[e.questionID]; qs != nil && qs.episode == episode {
				t = agyMinNonZeroTime(t, agyQuestionFirstAtLimit(qs))
			}
		}
		best = agyMinNonZeroTime(best, t)
	}
	return best
}

type agyStepRevObs struct {
	rev                  uint64
	earliestAt           time.Time
	visual               agyVisualPrompt
	lines                [][]string
	observedLiveSess     string
	observedLiveConflict bool
	maxEpisode           uint64
}

type agyStepTimeSnapshot struct {
	episode               uint64
	sessionID             string
	capturedRev           uint64
	curStrongVisual       agyVisualPrompt
	revFloorEvictedMaxRev uint64
	recBasisEpisode       uint64
	recBasisSessionID     string
	recBasisRev           uint64
	recBasisVisual        agyVisualPrompt
	overflowed            bool
	revObs                []agyStepRevObs
	footerObs             []agyEpisodeObs
	laggedSwitchObs       []agyLaggedSwitchObs
	sessionFirstEntries   []agyEpisodeSessionFirstSource
	stepTimeRefs          []agyStepTimeRef
}

// snapshotStepTimeLocked captures a lightweight pure-memory snapshot under
// recMu so computeSameStepEarliestAt can run screen-vs-transcript matching
// completely outside recMu (R40 Pillar 1-3 / R41 Pillars 1, 2, 4).
func (st *agyMailPaneState) snapshotStepTimeLocked(episode uint64, sessionID string, capturedRev uint64, curStrongVisual agyVisualPrompt, qs *agyQuestionGroupState) agyStepTimeSnapshot {
	snap := agyStepTimeSnapshot{
		episode:               episode,
		sessionID:             sessionID,
		capturedRev:           capturedRev,
		curStrongVisual:       curStrongVisual,
		revFloorEvictedMaxRev: st.revFloorEvictedMaxRev,
		recBasisEpisode:       st.recRecordedBasis.episode,
		recBasisSessionID:     st.recRecordedBasis.sessionID,
		recBasisRev:           st.recRecordedBasis.rev,
		recBasisVisual:        st.recRecordedBasis.visual,
		overflowed:            st.laggedSwitchOverflow[episode],
	}
	byRev := make(map[uint64]int, len(st.revFloors)+len(st.episodeObs))
	addRevObs := func(o agyStepRevObs) {
		if o.rev == 0 {
			return
		}
		if idx, ok := byRev[o.rev]; ok {
			dst := &snap.revObs[idx]
			dst.earliestAt = agyMinNonZeroTime(dst.earliestAt, o.earliestAt)
			if !dst.visual.valid() || agyVisualMoreComplete(dst.visual, o.visual) {
				dst.visual = o.visual
			}
			if o.maxEpisode > dst.maxEpisode {
				dst.maxEpisode = o.maxEpisode
			}
			if o.observedLiveSess != "" {
				if dst.observedLiveSess == "" {
					dst.observedLiveSess = o.observedLiveSess
				} else if dst.observedLiveSess != o.observedLiveSess {
					dst.observedLiveConflict = true
				}
			}
			if o.observedLiveConflict {
				dst.observedLiveConflict = true
			}
			if len(o.lines) > 0 {
				dst.lines = append(dst.lines, o.lines...)
			}
			return
		}
		byRev[o.rev] = len(snap.revObs)
		snap.revObs = append(snap.revObs, o)
	}
	addFooter := func(fo agyEpisodeObs) {
		if !fo.isFooter || fo.rev == 0 {
			return
		}
		eff := st.effectiveFooterObsLocked(fo)
		eff.episode = episode
		snap.footerObs = mergeFooterListEntryLocked(snap.footerObs, eff)
	}
	for rev, f := range st.revFloors {
		if f == nil || rev == 0 {
			continue
		}
		var copiedLines [][]string
		if len(f.lines) > 0 {
			copiedLines = append([][]string(nil), f.lines...)
		}
		addRevObs(agyStepRevObs{
			rev:                  rev,
			earliestAt:           f.earliestAt,
			visual:               f.visual,
			lines:                copiedLines,
			observedLiveSess:     f.observedLiveSess,
			observedLiveConflict: f.observedLiveConflict,
			maxEpisode:           f.maxEpisode,
		})
		if f.footerObs != nil && (f.maxEpisode == episode || (f.maxEpisode > episode && rev < capturedRev)) {
			addFooter(*f.footerObs)
		}
	}
	if frozenObs := st.frozenStepObsByEpisode[episode]; len(frozenObs) > 0 {
		for _, fo := range frozenObs {
			copied := fo
			if len(fo.lines) > 0 {
				copied.lines = append([][]string(nil), fo.lines...)
			}
			addRevObs(copied)
		}
	}
	if frozenFooters := st.frozenStepFootersByEpisode[episode]; len(frozenFooters) > 0 {
		for _, ff := range frozenFooters {
			addFooter(ff)
		}
	}
	if st.screenAskActive && st.screenAskEpisode == episode {
		for _, o := range st.episodeObs {
			if o.episode != episode || o.rev == 0 {
				continue
			}
			if o.isFooter {
				addFooter(o)
				continue
			}
			if !o.visual.valid() {
				continue
			}
			var lines [][]string
			if len(o.lines) > 0 {
				lines = [][]string{o.lines}
			}
			addRevObs(agyStepRevObs{
				rev:        o.rev,
				earliestAt: o.observedAt,
				visual:     o.visual,
				lines:      lines,
				maxEpisode: episode,
			})
		}
	}
	if qs != nil && len(qs.frozenFooters) > 0 {
		for _, ff := range qs.frozenFooters {
			addFooter(ff)
		}
	}
	if lagged := st.laggedSwitchByEpisode[episode]; len(lagged) > 0 {
		snap.laggedSwitchObs = append([]agyLaggedSwitchObs(nil), lagged...)
	}
	if entry, ok := st.recEpisodeSessionFirstAt[agyEpisodeSessionKey{episode: episode, sessionID: sessionID}]; ok && len(entry.entries) > 0 {
		snap.sessionFirstEntries = make([]agyEpisodeSessionFirstSource, 0, len(entry.entries))
		for _, e := range entry.entries {
			eff := e
			if eff.questionID != 0 {
				if eqs := st.questionStates[eff.questionID]; eqs != nil && eqs.episode == episode {
					eff.firstAt = agyMinNonZeroTime(eff.firstAt, agyQuestionFirstAtLimit(eqs))
				}
			}
			snap.sessionFirstEntries = append(snap.sessionFirstEntries, eff)
		}
	}
	if f := st.revFloors[capturedRev]; f != nil && len(f.stepTimeRefs) > 0 {
		snap.stepTimeRefs = append([]agyStepTimeRef(nil), f.stepTimeRefs...)
	}
	return snap
}

func agyVisualIsClearNonClipped(v agyVisualPrompt) bool {
	if !v.valid() || !v.hasHeader || v.text == "" || agyTextHasEllipsis(v.text) || len(v.options) == 0 {
		return false
	}
	nonWriteIn := 0
	for idx, lbl := range v.options {
		if v.textID != "" && strconv.Itoa(idx) == v.textID {
			continue
		}
		trimmed := strings.TrimSpace(lbl)
		if strings.EqualFold(trimmed, "Write-in...") || strings.EqualFold(trimmed, "Write-in…") {
			continue
		}
		if lbl == "" || agyTextHasEllipsis(lbl) {
			return false
		}
		nonWriteIn++
	}
	return nonWriteIn > 0
}

// computeSameStepEarliestAt computes the earliest visual/footer capture time
// within the contiguous multi-question step interval containing snap.capturedRev,
// along with its sourceRev and whether a clear external step boundary precedes
// snap.capturedRev, purely from snap and questions (outside recMu, zero I/O,
// R40 Pillar 1-3 / R41 Pillars 1-4).
func computeSameStepEarliestAt(snap agyStepTimeSnapshot, questions []session.AgyQuestion) (time.Time, uint64, bool) {
	if snap.episode == 0 || snap.sessionID == "" || snap.capturedRev == 0 || len(questions) == 0 {
		return time.Time{}, 0, false
	}
	matchesAny := func(lines [][]string) bool {
		for _, l := range lines {
			if len(l) > 0 && agyVisibleScreenMatchesAnyQuestion(l, questions) {
				return true
			}
		}
		return false
	}
	// Precompute match status, external-step-boundary status, and clear
	// non-clipped external-step status per observed rev.
	revMatches := make([]bool, len(snap.revObs))
	revExternal := make([]bool, len(snap.revObs))
	revClearExternal := make([]bool, len(snap.revObs))
	var maxClearExtBefore uint64
	for i, o := range snap.revObs {
		m := matchesAny(o.lines)
		revMatches[i] = m
		isRecOther := snap.recBasisEpisode == snap.episode && snap.recBasisSessionID != "" && snap.recBasisSessionID != snap.sessionID && o.rev == snap.recBasisRev
		isLiveOther := o.observedLiveSess != "" && !o.observedLiveConflict && o.observedLiveSess != snap.sessionID
		switch {
		case isRecOther:
			revExternal[i] = true
			revClearExternal[i] = true
		case isLiveOther:
			revExternal[i] = true
			revClearExternal[i] = true
		case !o.visual.valid():
			revExternal[i] = false
		case m:
			revExternal[i] = false
		case len(o.lines) > 0:
			revExternal[i] = true
			if agyVisualIsClearNonClipped(o.visual) {
				revClearExternal[i] = true
			}
		default:
			revExternal[i] = snap.curStrongVisual.valid() && !agyVisualCompatible(snap.curStrongVisual, o.visual)
		}
		if revClearExternal[i] && o.rev != 0 && o.rev < snap.capturedRev && o.rev > maxClearExtBefore {
			maxClearExtBefore = o.rev
		}
	}
	isRevClearExternal := func(r uint64) bool {
		if r == 0 {
			return false
		}
		for i, o := range snap.revObs {
			if o.rev == r && revClearExternal[i] {
				return true
			}
		}
		return false
	}
	hasExternalBetween := func(candRev uint64) bool {
		if candRev == 0 || candRev == snap.capturedRev {
			return false
		}
		lo, hi := candRev, snap.capturedRev
		if lo > hi {
			lo, hi = hi, lo
		}
		for i, o := range snap.revObs {
			if o.rev > lo && o.rev < hi && revExternal[i] {
				return true
			}
		}
		return false
	}
	var earliest time.Time
	var earliestSourceRev uint64
	consider := func(t time.Time, rev uint64) {
		if t.IsZero() {
			return
		}
		if earliest.IsZero() || t.Before(earliest) {
			earliest = t
			earliestSourceRev = rev
		}
	}
	// 1. Visual observations in this episode (or post-clear earlier late arrivals)
	//    matching any question of this step without an external boundary in between.
	for i, o := range snap.revObs {
		if o.rev == 0 || o.earliestAt.IsZero() || !revMatches[i] {
			continue
		}
		if o.maxEpisode < snap.episode {
			continue
		}
		if o.maxEpisode > snap.episode && o.rev >= snap.capturedRev {
			continue
		}
		if snap.recBasisEpisode == snap.episode && snap.recBasisSessionID != "" && snap.recBasisSessionID != snap.sessionID && o.rev == snap.recBasisRev {
			continue
		}
		if o.observedLiveSess != "" && !o.observedLiveConflict && o.observedLiveSess != snap.sessionID {
			continue
		}
		if hasExternalBetween(o.rev) {
			continue
		}
		consider(o.earliestAt, o.rev)
	}
	// 2. Lagged switch observations recorded while SessionRecord lagged on the
	//    prior recorded session: exclude ONLY frames proven to belong to recorded
	//    A's step and not matching any question of this step (R40 Product P2-1),
	//    fail-closed on everything else without an external boundary in between
	//    (R40 Product P1-1 / P1-2 / R41 Pillar 1).
	for _, c := range snap.laggedSwitchObs {
		if c.rev == 0 || c.firstAt.IsZero() {
			continue
		}
		if hasExternalBetween(c.rev) {
			continue
		}
		matchesB := len(c.lines) > 0 && agyVisibleScreenMatchesAnyQuestion(c.lines, questions)
		if c.matchesRecordedA && !matchesB {
			continue
		}
		consider(c.firstAt, c.rev)
	}
	// 3. Per-(episode, sessionID) switch sources without an external step
	//    boundary between source rev and capturedRev AND whose source rev itself
	//    is not a clear external step (R40 Layer-2 P2-2 / R41 Pillar 3-2).
	for _, e := range snap.sessionFirstEntries {
		if e.firstAt.IsZero() {
			continue
		}
		if e.rev != 0 && (isRevClearExternal(e.rev) || (e.rev > snap.revFloorEvictedMaxRev && hasExternalBetween(e.rev))) {
			continue
		}
		consider(e.firstAt, e.rev)
	}
	// 4. Same-step valid footers (excluding pure other-session footers and
	//    footers separated by an external step boundary, R41 Pillar 2).
	for _, fo := range snap.footerObs {
		if fo.rev == 0 || fo.rev > snap.capturedRev || fo.observedAt.IsZero() {
			continue
		}
		if agyFooterIsPureOtherSession(fo, snap.sessionID) {
			continue
		}
		if hasExternalBetween(fo.rev) {
			continue
		}
		consider(fo.observedAt, fo.rev)
	}
	// 5. Persisted same-step time rejection refs for post-clear same-rev retries
	//    (time-only; never merges sibling option lines, R41 Pillar 4-2).
	for _, ref := range snap.stepTimeRefs {
		if ref.sourceRev == 0 || ref.earliestAt.IsZero() {
			continue
		}
		if isRevClearExternal(ref.sourceRev) || hasExternalBetween(ref.sourceRev) {
			continue
		}
		consider(ref.earliestAt, ref.sourceRev)
	}
	// Suppress lifting firstAt across maxClearExtBefore if an unattributed
	// clipped visual frame (neither matching this step nor clearly external nor
	// compatible with recorded other-session A) lies between maxClearExtBefore
	// and capturedRev (fail closed, R41 Pillar 3-2).
	canLiftAfterClearExt := maxClearExtBefore != 0
	if canLiftAfterClearExt {
		hasRecOtherVis := snap.recBasisEpisode == snap.episode && snap.recBasisSessionID != "" &&
			snap.recBasisSessionID != snap.sessionID && snap.recBasisVisual.valid()
		for i, o := range snap.revObs {
			if o.rev <= maxClearExtBefore || o.rev >= snap.capturedRev || !o.visual.valid() || revMatches[i] || revClearExternal[i] {
				continue
			}
			if o.maxEpisode != snap.episode {
				continue
			}
			if hasRecOtherVis && agyVisualCompatible(snap.recBasisVisual, o.visual) {
				continue
			}
			canLiftAfterClearExt = false
			break
		}
	}
	return earliest, earliestSourceRev, canLiftAfterClearExt
}

func (st *agyMailPaneState) recordObservedSessionLocked(episode uint64, sessionID string, capturedRev uint64, vis agyVisualPrompt) {
	if sessionID == "" || !vis.valid() {
		return
	}
	st.recordRevFloorLiveSessionLocked(capturedRev, sessionID, vis)
	if episode == 0 {
		return
	}
	if st.recObservedEpisode != episode || st.recObservedSess != sessionID ||
		(capturedRev != st.recObservedRev && agyVisualIsDistinct(st.recObservedVisual, vis)) {
		st.recObservedEpisode = episode
		st.recObservedSess = sessionID
		st.recObservedRev = capturedRev
		st.recObservedVisual = vis
	} else if agyVisualMoreComplete(st.recObservedVisual, vis) {
		st.recObservedVisual = vis
	}
}

func agyVisualMoreComplete(base, cand agyVisualPrompt) bool {
	return agyVisualSubsumes(cand, base) && !agyVisualSubsumes(base, cand)
}

func (p *agyPendingObservation) compatibleWith(vis agyVisualPrompt) bool {
	if !p.visual.valid() || !vis.valid() {
		return false
	}
	if len(p.constraints) == 0 {
		return agyVisualCompatible(p.visual, vis)
	}
	for _, c := range p.constraints {
		if !agyVisualCompatible(c.visual, vis) {
			return false
		}
	}
	return true
}

func (p *agyPendingObservation) constraintLinesFor(vis agyVisualPrompt) [][]string {
	if len(p.constraints) == 0 {
		if p.visual.valid() && agyVisualCompatible(p.visual, vis) && len(p.lines) > 0 {
			return [][]string{p.lines}
		}
		return nil
	}
	out := make([][]string, 0, len(p.constraints))
	for _, c := range p.constraints {
		if agyVisualCompatible(c.visual, vis) && len(c.lines) > 0 {
			out = append(out, c.lines)
		}
	}
	return out
}

func agyMinNonZeroTime(a, b time.Time) time.Time {
	if a.IsZero() {
		return b
	}
	if b.IsZero() || !b.Before(a) {
		return a
	}
	return b
}

// agyQuestionFirstAtLimit returns the earliest non-zero capture timestamp
// bound stored on qs (used identically by initial state read and pre-commit
// gen re-verification, R28 P1-1).
func agyQuestionFirstAtLimit(qs *agyQuestionGroupState) time.Time {
	if qs == nil {
		return time.Time{}
	}
	return agyMinNonZeroTime(qs.pinnedFirstAt, qs.firstAt)
}

func newFooterEpisodeObs(episode, rev uint64, hintSess string, lines []string, obsAt time.Time) agyEpisodeObs {
	return agyEpisodeObs{
		episode:       episode,
		rev:           rev,
		isFooter:      true,
		hintSess:      hintSess,
		seenEmptyHint: hintSess == "",
		lines:         lines,
		observedAt:    obsAt,
	}
}

// mergeFooterObsMetaLocked monotonically widens a footer observation's capture
// metadata across rescan/frozen-footer paths (R34 P1-1, P1-2):
//   - preserves the first non-empty hintSess (never erased by an empty rescan);
//   - records hintConflict when two distinct non-empty hints appear on the same rev;
//   - records seenEmptyHint whenever an empty hint appears on that rev.
func mergeFooterObsMetaLocked(dst *agyEpisodeObs, hintSess string, obsAt time.Time) bool {
	changed := false
	if next := agyMinNonZeroTime(dst.observedAt, obsAt); !next.Equal(dst.observedAt) {
		dst.observedAt = next
		changed = true
	}
	if hintSess == "" {
		if !dst.seenEmptyHint {
			dst.seenEmptyHint = true
			changed = true
		}
	} else if dst.hintSess == "" {
		dst.hintSess = hintSess
		changed = true
	} else if dst.hintSess != hintSess {
		if !dst.hintConflict {
			dst.hintConflict = true
			changed = true
		}
	}
	return changed
}

// agyFooterIsPureOtherSession reports whether a footer-only observation can be
// proven to belong exclusively to a single OTHER conversation (!= sess).
// Anything short of a conflict-free, non-empty capture-time hint matching the
// same-rev live-FD sessionID fails closed (returns false) so delayed FD reads
// after a silent conversation switch (R34 P1-1), same-rev empty-hint rescans
// (R34 P1-2), and post-rev-advance unconfirmed footers (R33 P2-1: under
// non-blocking app-loop constraints, an unconfirmed footer after rev advance is
// indistinguishable from an unconfirmed B footer, so fail-closed hold is the
// intentional specification) never drop a valid earlier timestamp bound.
func agyFooterIsPureOtherSession(o agyEpisodeObs, sess string) bool {
	if sess == "" || !o.isFooter {
		return false
	}
	return !o.liveConflict && !o.hintConflict && !o.seenEmptyHint &&
		o.liveSess != "" && o.hintSess != "" &&
		o.hintSess == o.liveSess && o.liveSess != sess
}

// mergeFooterObsFullLocked monotonically merges all capture-time and live-FD
// metadata from src into dst for the same footer rev (R35 Pillars 3 & 4).
func mergeFooterObsFullLocked(dst *agyEpisodeObs, src agyEpisodeObs) bool {
	changed := false
	if next := agyMinNonZeroTime(dst.observedAt, src.observedAt); !next.Equal(dst.observedAt) {
		dst.observedAt = next
		changed = true
	}
	if src.seenEmptyHint && !dst.seenEmptyHint {
		dst.seenEmptyHint = true
		changed = true
	}
	if src.hintConflict && !dst.hintConflict {
		dst.hintConflict = true
		changed = true
	}
	if src.hintSess != "" {
		if dst.hintSess == "" {
			dst.hintSess = src.hintSess
			changed = true
		} else if dst.hintSess != src.hintSess && !dst.hintConflict {
			dst.hintConflict = true
			changed = true
		}
	}
	if src.liveConflict && !dst.liveConflict {
		dst.liveConflict = true
		changed = true
	}
	if src.liveSess != "" {
		if dst.liveSess == "" {
			dst.liveSess = src.liveSess
			changed = true
		} else if dst.liveSess != src.liveSess && !dst.liveConflict {
			dst.liveConflict = true
			changed = true
		}
	}
	return changed
}

func mergeFooterListEntryLocked(list []agyEpisodeObs, entry agyEpisodeObs) []agyEpisodeObs {
	if !entry.isFooter || entry.rev == 0 {
		return list
	}
	for i := range list {
		if list[i].episode == entry.episode && list[i].isFooter && list[i].rev == entry.rev {
			mergeFooterObsFullLocked(&list[i], entry)
			return list
		}
	}
	if len(list) >= maxAgyEpisodeObs {
		return list
	}
	entry.lines = nil
	return append(list, entry)
}

func mergeFooterListsLocked(dst, src []agyEpisodeObs) []agyEpisodeObs {
	out := append([]agyEpisodeObs(nil), dst...)
	for _, o := range src {
		out = mergeFooterListEntryLocked(out, o)
	}
	return out
}

func (st *agyMailPaneState) effectiveFooterObsLocked(o agyEpisodeObs) agyEpisodeObs {
	if !o.isFooter || o.rev == 0 {
		return o
	}
	merged := o
	if f := st.revFloors[o.rev]; f != nil && f.footerObs != nil {
		mergeFooterObsFullLocked(&merged, *f.footerObs)
	}
	if st.screenAskActive {
		for i := len(st.episodeObs) - 1; i >= 0; i-- {
			e := st.episodeObs[i]
			if e.isFooter && e.rev == o.rev {
				mergeFooterObsFullLocked(&merged, e)
				break
			}
		}
	}
	return merged
}

func (st *agyMailPaneState) syncRevFloorFooterMetaLocked(rev uint64, updated agyEpisodeObs) {
	if rev == 0 || len(st.revFloors) == 0 {
		return
	}
	for _, f := range st.revFloors {
		if f == nil || len(f.inheritedSources) == 0 {
			continue
		}
		for i := range f.inheritedSources {
			s := &f.inheritedSources[i]
			if s.isFooter && s.sourceRev == rev {
				mergeFooterObsFullLocked(&s.footer, updated)
				s.observedAt = agyMinNonZeroTime(s.observedAt, s.footer.observedAt)
			}
		}
	}
}

func (st *agyMailPaneState) episodeFooterLiveConfirmedLocked(episode, rev uint64) bool {
	if episode == 0 || rev == 0 {
		return false
	}
	for i := len(st.episodeObs) - 1; i >= 0; i-- {
		e := st.episodeObs[i]
		if e.episode == episode && e.isFooter && e.rev == rev {
			return e.liveSess != ""
		}
	}
	return false
}

// recordEpisodeObsLocked maintains a bounded rev-ordered observation history
// (both visual frames and footer-only frames) for the current episode so:
//   - non-transitive 3-screen transitions (A ~ t1 ~ t2, A !~ t2) carry over
//     t1's earliest capture timestamp and constraints onto t2's new questionID;
//   - footer-only observations share the exact same bounded chronological log
//     and overflow protection (maxAgyEpisodeObs=16) so empty hints, boundary-
//     separated footers, and 17th-entry overflows all fail closed (R32 P1-2..4);
//   - late-arriving incompatible boundaries recompute st.pending AND prune
//     pre-boundary entries from recRecordedBasis.inheritedRevs and
//     revFloors.inheritedSources (R30 P2-2 / R32 3.5 / R34 Layer-2 P1-1).
//
// Returns true when an entry was newly inserted or its metadata changed.
func (st *agyMailPaneState) recordEpisodeObsLocked(episode uint64, rev uint64, hintSess string, vis agyVisualPrompt, lines []string, obsAt time.Time) bool {
	if episode == 0 || len(lines) == 0 {
		return false
	}
	isFooter := !vis.valid()
	if st.recRecordedEpisode == episode && st.recRecordedSess != "" && rev == st.recRecordedRev {
		return false
	}
	// Check any existing entry with the same rev across episodeObs (not just
	// the tail), always retaining the earliest non-zero observedAt (R27 P1-2).
	if isFooter {
		for i := len(st.episodeObs) - 1; i >= 0; i-- {
			e := &st.episodeObs[i]
			if e.episode != episode || e.rev != rev {
				continue
			}
			if !e.isFooter {
				changed := false
				if next := agyMinNonZeroTime(e.observedAt, obsAt); !next.Equal(e.observedAt) {
					e.observedAt = next
					changed = true
					st.bumpEpisodeFooterListenersLocked(episode)
				}
				if e.hintSess == "" && hintSess != "" {
					e.hintSess = hintSess
					changed = true
				}
				if changed {
					st.revFloorVer++
				}
				return changed
			}
			changed := mergeFooterObsMetaLocked(e, hintSess, obsAt)
			if changed {
				st.syncRevFloorFooterMetaLocked(rev, *e)
				st.bumpEpisodeFooterListenersLocked(episode)
				st.revFloorVer++
			}
			st.recordRevFloorEpisodeLocked(rev, episode)
			return changed
		}
	} else {
		for i := len(st.episodeObs) - 1; i >= 0; i-- {
			e := &st.episodeObs[i]
			if e.episode != episode || e.rev != rev || e.isFooter {
				continue
			}
			if agyVisualSubsumes(e.visual, vis) {
				next := agyMinNonZeroTime(e.observedAt, obsAt)
				changed := !next.Equal(e.observedAt)
				e.observedAt = next
				st.recordRevFloorEpisodeLocked(rev, episode)
				if changed {
					st.revFloorVer++
				}
				return changed
			}
			if agyVisualMoreComplete(e.visual, vis) {
				e.visual = vis
				e.lines = lines
				e.observedAt = agyMinNonZeroTime(e.observedAt, obsAt)
				st.recordRevFloorEpisodeLocked(rev, episode)
				st.revFloorVer++
				return true
			}
		}
	}
	// Normalize chronological insertion position by ascending rev (and
	// ascending observedAt for identical rev, R27 P1-2). Distinct revs are
	// never elided as equivalent so out-of-order intermediate boundaries
	// (e.g. r0, r1, r3, r2, r4) cannot hide trailing constraints (R28 P1-2).
	ins := len(st.episodeObs)
	for ins > 0 && st.episodeObs[ins-1].episode == episode {
		prev := st.episodeObs[ins-1]
		if prev.rev < rev {
			break
		}
		if prev.rev == rev && !obsAt.IsZero() && !prev.observedAt.IsZero() && !obsAt.Before(prev.observedAt) {
			break
		}
		ins--
	}
	if len(st.episodeObs) >= maxAgyEpisodeObs {
		st.episodeObsOverflow = true
		if st.pending.episode == episode && st.pending.questionID != 0 && !st.pending.overflowed {
			st.pending.overflowed = true
			st.pending.gen++
			st.syncQuestionStateLocked()
		}
		if st.recActiveQuestionID != 0 {
			if qs := st.questionStates[st.recActiveQuestionID]; qs != nil && qs.episode == episode && !qs.overflowed {
				qs.overflowed = true
				qs.gen++
			}
		}
		return true
	}
	var entry agyEpisodeObs
	if isFooter {
		entry = newFooterEpisodeObs(episode, rev, hintSess, lines, obsAt)
		entry = st.effectiveFooterObsLocked(entry)
		entry.episode = episode
		entry.lines = lines
	} else {
		entry = agyEpisodeObs{
			episode:    episode,
			rev:        rev,
			isFooter:   false,
			hintSess:   hintSess,
			visual:     vis,
			lines:      lines,
			observedAt: obsAt,
		}
	}
	st.episodeObs = append(st.episodeObs, agyEpisodeObs{})
	copy(st.episodeObs[ins+1:], st.episodeObs[ins:])
	st.episodeObs[ins] = entry
	if isFooter {
		st.recordRevFloorEpisodeLocked(rev, episode)
		st.bumpEpisodeFooterListenersLocked(episode)
		st.revFloorVer++
		return true
	}
	st.recordRevFloorEpisodeLocked(rev, episode)
	// If a previously missing incompatible boundary arrived AFTER st.pending
	// already absorbed observations across that boundary (from either the past
	// OR future side), recompute st.pending and qs around st.pending.anchorRev
	// so cross-boundary timestamps/constraints are cleanly excised (R30 P2-2 / R35 Pillar 4-2).
	if st.pending.episode == episode && st.pending.questionID != 0 &&
		st.pending.anchorRev != 0 && rev != st.pending.anchorRev &&
		!st.pending.compatibleWith(vis) {
		st.recomputePendingFromEpisodeObsLocked(episode)
	}
	// If a previously missing incompatible boundary arrived AFTER a commit or
	// rejection, advance boundaryBeforeRev/boundaryAfterRev and prune
	// cross-boundary revs from recRecordedBasis.inheritedRevs AND
	// revFloors.inheritedSources (R32 3.5 / R34 Layer-2 P1-1 / R40 Pillar 2-2).
	st.pruneRecordedBasisByBoundaryLocked(rev, vis)
	st.pruneRevFloorsByBoundaryLocked(rev, vis)
	st.revFloorVer++
	return true
}

func (st *agyMailPaneState) bumpEpisodeFooterListenersLocked(episode uint64) {
	var bumpedQID uint64
	if st.pending.episode == episode && st.pending.questionID != 0 {
		st.pending.gen++
		st.syncQuestionStateLocked()
		bumpedQID = st.pending.questionID
	}
	if st.recActiveQuestionID != 0 && st.recActiveQuestionID != bumpedQID {
		if qs := st.questionStates[st.recActiveQuestionID]; qs != nil && qs.episode == episode {
			qs.gen++
		}
	}
}

func (st *agyMailPaneState) recordEpisodeFooterLiveSessionLocked(episode uint64, rev uint64, liveSess string) {
	if episode == 0 || liveSess == "" {
		return
	}
	updateList := func(list []agyEpisodeObs) bool {
		changed := false
		for i := len(list) - 1; i >= 0; i-- {
			e := &list[i]
			if e.episode != episode || !e.isFooter || e.rev != rev {
				continue
			}
			if e.liveSess == "" {
				e.liveSess = liveSess
				changed = true
			} else if e.liveSess != liveSess && !e.liveConflict {
				e.liveConflict = true
				changed = true
			}
		}
		return changed
	}
	if updateList(st.episodeObs) {
		st.bumpEpisodeFooterListenersLocked(episode)
	}
	for _, qs := range st.questionStates {
		if qs != nil && qs.episode == episode && len(qs.frozenFooters) > 0 {
			if updateList(qs.frozenFooters) {
				qs.gen++
			}
		}
	}
	if st.recRecordedBasis.key != "" && st.recRecordedBasis.episode == episode && len(st.recRecordedBasis.sectionFooters) > 0 {
		updateList(st.recRecordedBasis.sectionFooters)
	}
	if rev != 0 {
		if f := st.revFloors[rev]; f != nil {
			if f.footerObs == nil {
				f.footerObs = &agyEpisodeObs{
					rev:      rev,
					isFooter: true,
					liveSess: liveSess,
				}
				st.revFloorVer++
			} else if f.footerObs.liveSess == "" {
				f.footerObs.liveSess = liveSess
				st.revFloorVer++
			} else if f.footerObs.liveSess != liveSess && !f.footerObs.liveConflict {
				f.footerObs.liveConflict = true
				st.revFloorVer++
			}
		}
	}
	for _, f := range st.revFloors {
		if f == nil || len(f.inheritedSources) == 0 {
			continue
		}
		for i := range f.inheritedSources {
			s := &f.inheritedSources[i]
			if s.isFooter && s.sourceRev == rev {
				if s.footer.liveSess == "" {
					s.footer.liveSess = liveSess
					st.revFloorVer++
				} else if s.footer.liveSess != liveSess && !s.footer.liveConflict {
					s.footer.liveConflict = true
					st.revFloorVer++
				}
			}
		}
	}
}

func (st *agyMailPaneState) collectSectionFootersLocked(episode uint64, anchorRev uint64, anchorVis agyVisualPrompt) []agyEpisodeObs {
	if episode == 0 || !anchorVis.valid() {
		return nil
	}
	var anchorFloor *agyRevFloor
	if anchorRev != 0 {
		anchorFloor = st.revFloors[anchorRev]
	}
	isBoundary := func(o agyEpisodeObs) bool {
		if o.isFooter || !o.visual.valid() {
			return false
		}
		if st.recRecordedEpisode == episode && st.recRecordedSess != "" && o.rev == st.recRecordedRev && agyVisualIsDistinct(st.recRecordedVisual, anchorVis) {
			return true
		}
		if st.recObservedEpisode == episode && st.recObservedSess != "" && o.rev == st.recObservedRev && agyVisualIsDistinct(st.recObservedVisual, anchorVis) {
			return true
		}
		return !agyVisualCompatible(o.visual, anchorVis)
	}
	var out []agyEpisodeObs
	for i := len(st.episodeObs) - 1; i >= 0; i-- {
		o := st.episodeObs[i]
		if o.episode != episode {
			break
		}
		if anchorRev != 0 && o.rev > anchorRev {
			continue
		}
		if anchorFloor != nil && anchorFloor.isSourceSeparatedByBoundary(o.rev) {
			break
		}
		if isBoundary(o) {
			break
		}
		if o.isFooter {
			out = append(out, o)
		}
	}
	if anchorRev != 0 {
		for i := 0; i < len(st.episodeObs); i++ {
			o := st.episodeObs[i]
			if o.episode != episode || o.rev <= anchorRev {
				continue
			}
			if anchorFloor != nil && anchorFloor.isSourceSeparatedByBoundary(o.rev) {
				break
			}
			if isBoundary(o) {
				break
			}
			if o.isFooter {
				out = append(out, o)
			}
		}
	}
	return out
}

func (st *agyMailPaneState) episodeFooterFirstAtForSessionLocked(episode uint64, anchorRev uint64, anchorVis agyVisualPrompt, sess string, qs *agyQuestionGroupState) time.Time {
	if episode == 0 || sess == "" || !anchorVis.valid() {
		return time.Time{}
	}
	var anchorFloor *agyRevFloor
	if anchorRev != 0 {
		anchorFloor = st.revFloors[anchorRev]
	}
	var footers []agyEpisodeObs
	if st.screenAskActive && st.screenAskEpisode == episode {
		footers = st.collectSectionFootersLocked(episode, anchorRev, anchorVis)
	} else if qs != nil {
		footers = qs.frozenFooters
	}
	var earliest time.Time
	for _, o := range footers {
		if anchorFloor != nil && anchorFloor.isSourceSeparatedByBoundary(o.rev) {
			continue
		}
		eff := st.effectiveFooterObsLocked(o)
		if eff.observedAt.IsZero() {
			continue
		}
		// Strict footer attribution (R34 P1-1, P1-2, R33 P2-1, R37 Pillar 2-1, R38 Pillar 3-3):
		// Always evaluate against the revFloor-unified effective footer
		// metadata after excluding boundary-separated revs, excluding ONLY
		// conflict-free footers whose non-empty capture-time hint matches the
		// same-rev live-FD sessionID for a DIFFERENT conversation.
		if !agyFooterIsPureOtherSession(eff, sess) {
			earliest = agyMinNonZeroTime(earliest, eff.observedAt)
		}
	}
	return earliest
}

func (st *agyMailPaneState) recordRevFloorEpisodeLocked(rev, episode uint64) {
	if rev == 0 || episode == 0 {
		return
	}
	if f := st.revFloors[rev]; f != nil && episode > f.maxEpisode {
		f.maxEpisode = episode
		st.revFloorVer++
	}
}

func (st *agyMailPaneState) pruneRecordedBasisByBoundaryLocked(boundaryRev uint64, boundaryVis agyVisualPrompt) {
	rec := &st.recRecordedBasis
	if rec.key == "" || rec.rev == 0 || boundaryRev == 0 || boundaryRev == rec.rev || !boundaryVis.valid() {
		return
	}
	if agyVisualCompatible(rec.visual, boundaryVis) {
		return
	}
	if boundaryRev < rec.rev {
		if boundaryRev > rec.boundaryBeforeRev {
			rec.boundaryBeforeRev = boundaryRev
			st.revFloorVer++
		}
		if len(rec.inheritedRevs) > 0 {
			kept := rec.inheritedRevs[:0]
			for _, r := range rec.inheritedRevs {
				if r > boundaryRev {
					kept = append(kept, r)
				}
			}
			rec.inheritedRevs = kept
		}
	} else {
		if rec.boundaryAfterRev == 0 || boundaryRev < rec.boundaryAfterRev {
			rec.boundaryAfterRev = boundaryRev
			st.revFloorVer++
		}
		if len(rec.inheritedRevs) > 0 {
			kept := rec.inheritedRevs[:0]
			for _, r := range rec.inheritedRevs {
				if r < boundaryRev {
					kept = append(kept, r)
				}
			}
			rec.inheritedRevs = kept
		}
	}
}

func agyAppendUniqueRev(revs []uint64, rev uint64) []uint64 {
	if rev == 0 || len(revs) >= maxAgyEpisodeObs || slices.Contains(revs, rev) {
		return revs
	}
	return append(revs, rev)
}

func (st *agyMailPaneState) recordRevFloorLocked(rev uint64, obsAt time.Time, hintSess string, vis agyVisualPrompt, lines []string, overflowed bool) {
	if rev == 0 {
		return
	}
	if st.revFloors == nil {
		st.revFloors = map[uint64]*agyRevFloor{}
	}
	f := st.revFloors[rev]
	if f == nil {
		// Previously evicted rev (<= revFloorEvictedMaxRev): never re-create a
		// fresh clean floor entry; callers see revFloors[rev]==nil &&
		// rev<=revFloorEvictedMaxRev and fail closed (R33 Layer-2 D).
		if rev <= st.revFloorEvictedMaxRev {
			return
		}
		for len(st.revFloorsOrder) >= maxAgyRevokedKeys {
			oldest := st.revFloorsOrder[0]
			st.revFloorsOrder = st.revFloorsOrder[1:]
			evictedFloor := st.revFloors[oldest]
			if evictedFloor != nil && evictedFloor.maxEpisode != 0 && st.episodeHasTrackedJobAfterLocked(evictedFloor.maxEpisode, oldest) {
				st.freezeEvictedRevFloorForEpisodeLocked(evictedFloor.maxEpisode, oldest, evictedFloor)
			}
			delete(st.revFloors, oldest)
			st.recordEvictedRevLocked(oldest)
		}
		f = &agyRevFloor{}
		st.revFloors[rev] = f
		st.revFloorsOrder = append(st.revFloorsOrder, rev)
	}
	if !vis.valid() {
		fo := newFooterEpisodeObs(0, rev, hintSess, nil, obsAt)
		if f.footerObs == nil {
			f.footerObs = &fo
		} else {
			mergeFooterObsFullLocked(f.footerObs, fo)
		}
		st.syncRevFloorFooterMetaLocked(rev, *f.footerObs)
	} else {
		if !obsAt.IsZero() {
			f.earliestAt = agyMinNonZeroTime(f.earliestAt, obsAt)
		}
		if !f.visual.valid() || agyVisualMoreComplete(f.visual, vis) {
			f.visual = vis
			// Derive known past/future boundaries from already-recorded
			// incompatible revFloors so a boundary observed and cleared before
			// rev was first created still shields rev (R38 Layer-2 P2-4).
			for otherRev, other := range st.revFloors {
				if other == nil || otherRev == rev || !other.visual.valid() {
					continue
				}
				if agyVisualCompatible(f.visual, other.visual) {
					continue
				}
				if otherRev < rev {
					if otherRev > f.boundaryBeforeRev {
						f.boundaryBeforeRev = otherRev
					}
				} else if f.boundaryAfterRev == 0 || otherRev < f.boundaryAfterRev {
					f.boundaryAfterRev = otherRev
				}
			}
			f.pruneInheritedByKnownBoundariesLocked()
		}
	}
	if overflowed {
		f.overflowed = true
	}
	if vis.valid() && len(lines) > 0 && !f.overflowed {
		dup := false
		for _, prev := range f.lines {
			if agyParsedScreensEquivalent(prev, lines) {
				dup = true
				break
			}
		}
		if !dup {
			if len(f.lines) < maxAgyPendingConstraints {
				f.lines = append(f.lines, append([]string(nil), lines...))
			} else {
				f.overflowed = true
			}
		}
	}
	st.revFloorVer++
}

func (f *agyRevFloor) addInheritedSourceLocked(sourceRev uint64, obsAt time.Time, lines []string) {
	if sourceRev == 0 || (obsAt.IsZero() && len(lines) == 0) || f.inheritedOverflowed || f.isSourceSeparatedByBoundary(sourceRev) {
		return
	}
	for i := range f.inheritedSources {
		s := &f.inheritedSources[i]
		if s.isFooter || s.sourceRev != sourceRev {
			continue
		}
		if len(s.lines) == 0 && len(lines) == 0 {
			s.observedAt = agyMinNonZeroTime(s.observedAt, obsAt)
			return
		}
		if len(s.lines) > 0 && len(lines) > 0 && agyParsedScreensEquivalent(s.lines, lines) {
			s.observedAt = agyMinNonZeroTime(s.observedAt, obsAt)
			return
		}
	}
	if len(f.inheritedSources) >= maxAgyEpisodeObs {
		f.inheritedOverflowed = true
		return
	}
	var copied []string
	if len(lines) > 0 {
		copied = append([]string(nil), lines...)
	}
	f.inheritedSources = append(f.inheritedSources, agyInheritedFloorSource{
		sourceRev:  sourceRev,
		observedAt: obsAt,
		lines:      copied,
	})
}

func (f *agyRevFloor) addInheritedFooterSourceLocked(o agyEpisodeObs) {
	if !o.isFooter || o.rev == 0 || o.observedAt.IsZero() || f.inheritedOverflowed || f.isSourceSeparatedByBoundary(o.rev) {
		return
	}
	o.lines = nil
	for i := range f.inheritedSources {
		s := &f.inheritedSources[i]
		if s.isFooter && s.sourceRev == o.rev {
			mergeFooterObsFullLocked(&s.footer, o)
			s.observedAt = agyMinNonZeroTime(s.observedAt, s.footer.observedAt)
			return
		}
	}
	if len(f.inheritedSources) >= maxAgyEpisodeObs {
		f.inheritedOverflowed = true
		return
	}
	f.inheritedSources = append(f.inheritedSources, agyInheritedFloorSource{
		sourceRev:  o.rev,
		isFooter:   true,
		footer:     o,
		observedAt: o.observedAt,
	})
}

func (f *agyRevFloor) pruneInheritedByKnownBoundariesLocked() {
	if len(f.inheritedSources) == 0 {
		return
	}
	kept := f.inheritedSources[:0]
	for _, src := range f.inheritedSources {
		if !f.isSourceSeparatedByBoundary(src.sourceRev) {
			kept = append(kept, src)
		}
	}
	f.inheritedSources = kept
}

// applyRevFloorLocked computes the effective earliest timestamp, constraint
// lines, and overflow state for rev by combining its direct revFloor with
// live revFloor lookups of any remaining boundary-pruned inherited sources
// (filtering footer sources strictly via effectiveFooterObsLocked +
// agyFooterIsPureOtherSession — R35 Pillar 4-1 / R37 Pillar 2-1, 2-2).
func (st *agyMailPaneState) applyRevFloorLocked(rev uint64, sessionID string) (floorAt time.Time, floorLines [][]string, floorOverflow bool) {
	if rev == 0 {
		return time.Time{}, nil, false
	}
	f := st.revFloors[rev]
	if f == nil {
		if rev <= st.revFloorEvictedMaxRev {
			return time.Time{}, nil, true
		}
		return time.Time{}, nil, false
	}
	floorAt = f.earliestAt
	floorOverflow = f.overflowed || f.inheritedOverflowed
	if f.footerObs != nil {
		eff := st.effectiveFooterObsLocked(*f.footerObs)
		if !eff.observedAt.IsZero() && !agyFooterIsPureOtherSession(eff, sessionID) {
			floorAt = agyMinNonZeroTime(floorAt, eff.observedAt)
		}
	}
	if len(f.lines) > 0 {
		floorLines = append(floorLines, f.lines...)
	}
	for _, src := range f.inheritedSources {
		if f.isSourceSeparatedByBoundary(src.sourceRev) {
			continue
		}
		sf := st.revFloors[src.sourceRev]
		if sf == nil && src.sourceRev <= st.revFloorEvictedMaxRev {
			floorOverflow = true
		}
		if sf != nil && sf.overflowed {
			floorOverflow = true
		}
		if src.isFooter {
			eff := st.effectiveFooterObsLocked(src.footer)
			if !agyFooterIsPureOtherSession(eff, sessionID) {
				floorAt = agyMinNonZeroTime(floorAt, agyMinNonZeroTime(src.observedAt, eff.observedAt))
			}
			continue
		}
		floorAt = agyMinNonZeroTime(floorAt, src.observedAt)
		if len(src.lines) > 0 {
			floorLines = append(floorLines, src.lines)
		}
		if sf != nil {
			if !sf.earliestAt.IsZero() {
				floorAt = agyMinNonZeroTime(floorAt, sf.earliestAt)
			}
			if len(sf.lines) > 0 {
				floorLines = append(floorLines, sf.lines...)
			}
		}
	}
	return floorAt, floorLines, floorOverflow
}

// syncRevFloorInheritedForSectionLocked saves same-section inherited visual
// and footer sources from active episodeObs onto revFloors[targetRev] purely
// in memory (independent of FD/transcript I/O success), so post-clear same-rev
// retries preserve earlier constraints even after FD unknown or read failure
// (R35 Pillar 4-1).
func (st *agyMailPaneState) syncRevFloorInheritedForSectionLocked(episode uint64, targetRev uint64, targetVis agyVisualPrompt) {
	if episode == 0 || targetRev == 0 || !targetVis.valid() || !st.screenAskActive || st.screenAskEpisode != episode {
		return
	}
	f := st.revFloors[targetRev]
	if f == nil {
		return
	}
	if st.episodeObsOverflow {
		f.inheritedOverflowed = true
		return
	}
	seenVis := []agyVisualPrompt{targetVis}
	isBoundary := func(o agyEpisodeObs) bool {
		if o.isFooter || !o.visual.valid() {
			return false
		}
		if st.recRecordedEpisode == episode && st.recRecordedSess != "" && o.rev == st.recRecordedRev && agyVisualIsDistinct(st.recRecordedVisual, targetVis) {
			return true
		}
		if st.recObservedEpisode == episode && st.recObservedSess != "" && o.rev == st.recObservedRev && agyVisualIsDistinct(st.recObservedVisual, targetVis) {
			return true
		}
		// Any observation incompatible with an already-collected visual in this
		// contiguous section (e.g. revA before revFull when walking back from
		// a weaker clipped Write-in revClip) marks a prompt boundary and stops
		// cross-question leakage (R16 P1-2 / R35 Pillar 4-1).
		for _, sv := range seenVis {
			if !agyVisualCompatible(sv, o.visual) {
				return true
			}
		}
		return false
	}
	addObs := func(o agyEpisodeObs) {
		if o.rev == 0 || o.rev == targetRev {
			return
		}
		if o.isFooter {
			f.addInheritedFooterSourceLocked(o)
			return
		}
		if o.visual.valid() {
			seenVis = append(seenVis, o.visual)
			f.addInheritedSourceLocked(o.rev, o.observedAt, o.lines)
		}
	}
	for i := len(st.episodeObs) - 1; i >= 0; i-- {
		o := st.episodeObs[i]
		if o.episode != episode {
			break
		}
		if o.rev > targetRev {
			continue
		}
		if f.isSourceSeparatedByBoundary(o.rev) {
			break
		}
		if isBoundary(o) {
			if o.rev > f.boundaryBeforeRev {
				f.boundaryBeforeRev = o.rev
				f.pruneInheritedByKnownBoundariesLocked()
			}
			break
		}
		addObs(o)
	}
	for i := 0; i < len(st.episodeObs); i++ {
		o := st.episodeObs[i]
		if o.episode != episode || o.rev <= targetRev {
			continue
		}
		if f.isSourceSeparatedByBoundary(o.rev) {
			break
		}
		if isBoundary(o) {
			if f.boundaryAfterRev == 0 || o.rev < f.boundaryAfterRev {
				f.boundaryAfterRev = o.rev
				f.pruneInheritedByKnownBoundariesLocked()
			}
			break
		}
		addObs(o)
	}
	st.revFloorVer++
}

// applyQuestionInheritedRevFloorsLocked live-consults revFloors for every
// boundary-included visual rev in qs.inheritedRevs so a late-arriving rev whose
// direct revFloor already carries an earlier earliestAt/lines/overflow cannot
// bypass verification during in-flight reads or re-checks (R38 Layer-2 P1-1).
func (st *agyMailPaneState) applyQuestionInheritedRevFloorsLocked(qs *agyQuestionGroupState, targetRev uint64) (floorAt time.Time, floorLines [][]string, floorOverflow bool) {
	if qs == nil || len(qs.inheritedRevs) == 0 {
		return time.Time{}, nil, false
	}
	var targetFloor *agyRevFloor
	if targetRev != 0 {
		targetFloor = st.revFloors[targetRev]
	}
	for _, sRev := range qs.inheritedRevs {
		if sRev == 0 || sRev == targetRev {
			continue
		}
		if targetFloor != nil && targetFloor.isSourceSeparatedByBoundary(sRev) {
			continue
		}
		sf := st.revFloors[sRev]
		if sf == nil {
			if sRev <= st.revFloorEvictedMaxRev {
				floorOverflow = true
			}
			continue
		}
		if sf.overflowed {
			floorOverflow = true
		}
		if !sf.earliestAt.IsZero() {
			floorAt = agyMinNonZeroTime(floorAt, sf.earliestAt)
		}
		if len(sf.lines) > 0 {
			floorLines = append(floorLines, sf.lines...)
		}
	}
	return floorAt, floorLines, floorOverflow
}

// recomputeQuestionStateForRevLocked rebuilds an in-flight or queued
// questionState strictly within revFloors[targetRev]'s latest boundaries when
// a late-arriving incompatible boundary prunes cross-boundary constraints
// (R38 Layer-2 P2-3).
func (st *agyMailPaneState) recomputeQuestionStateForRevLocked(qid, episode, targetRev uint64, targetVis agyVisualPrompt) {
	if qid == 0 || targetRev == 0 {
		return
	}
	qs := st.questionStates[qid]
	f := st.revFloors[targetRev]
	if qs == nil || f == nil {
		return
	}
	newLines := make([][]string, 0, maxAgyPendingConstraints)
	newOverflow := f.overflowed || f.inheritedOverflowed
	addLine := func(lines []string) {
		if len(lines) == 0 || newOverflow {
			return
		}
		for _, prev := range newLines {
			if agyParsedScreensEquivalent(prev, lines) {
				return
			}
		}
		if len(newLines) < maxAgyPendingConstraints {
			newLines = append(newLines, lines)
		} else {
			newOverflow = true
		}
	}
	for _, fl := range f.lines {
		addLine(fl)
	}
	newInherited := agyAppendUniqueRev(nil, targetRev)
	newFirstAt := f.earliestAt
	for _, src := range f.inheritedSources {
		if src.isFooter || src.sourceRev == 0 || src.sourceRev == targetRev || f.isSourceSeparatedByBoundary(src.sourceRev) {
			continue
		}
		newInherited = agyAppendUniqueRev(newInherited, src.sourceRev)
		newFirstAt = agyMinNonZeroTime(newFirstAt, src.observedAt)
		addLine(src.lines)
		sf := st.revFloors[src.sourceRev]
		if sf == nil {
			if src.sourceRev <= st.revFloorEvictedMaxRev {
				newOverflow = true
			}
			continue
		}
		if sf.overflowed {
			newOverflow = true
		}
		newFirstAt = agyMinNonZeroTime(newFirstAt, sf.earliestAt)
		for _, sl := range sf.lines {
			addLine(sl)
		}
	}
	if episode != 0 && st.screenAskActive && st.screenAskEpisode == episode && targetVis.valid() {
		if st.episodeObsOverflow {
			newOverflow = true
		}
		for _, o := range st.episodeObs {
			if o.episode != episode || o.isFooter || !o.visual.valid() || o.rev == 0 || o.rev == targetRev {
				continue
			}
			if f.isSourceSeparatedByBoundary(o.rev) {
				continue
			}
			if !agyVisualCompatible(targetVis, o.visual) {
				continue
			}
			if st.agyHasBoundaryBetweenLocked(episode, o.rev, targetRev, func(v agyVisualPrompt) bool {
				return agyVisualCompatible(targetVis, v)
			}) {
				continue
			}
			newInherited = agyAppendUniqueRev(newInherited, o.rev)
			newFirstAt = agyMinNonZeroTime(newFirstAt, o.observedAt)
			addLine(o.lines)
			if sf := st.revFloors[o.rev]; sf != nil {
				if sf.overflowed {
					newOverflow = true
				}
				newFirstAt = agyMinNonZeroTime(newFirstAt, sf.earliestAt)
				for _, sl := range sf.lines {
					addLine(sl)
				}
			}
		}
	}
	if len(qs.frozenFooters) > 0 {
		keptFooters := qs.frozenFooters[:0]
		for _, ff := range qs.frozenFooters {
			if !f.isSourceSeparatedByBoundary(ff.rev) {
				keptFooters = append(keptFooters, ff)
			}
		}
		qs.frozenFooters = keptFooters
	}
	qs.lines = newLines
	qs.inheritedRevs = newInherited
	qs.firstAt = newFirstAt
	if !qs.pinnedFirstAt.IsZero() && !newFirstAt.IsZero() {
		qs.pinnedFirstAt = newFirstAt
	}
	qs.recomputed = true
	qs.recomputedFirstAt = newFirstAt
	qs.overflowed = newOverflow
	qs.gen++
}

func (st *agyMailPaneState) detachQuestionStateForRevLocked(oldQID, episode, targetRev uint64) uint64 {
	st.questionSeq++
	newQID := st.questionSeq
	if st.questionStates == nil {
		st.questionStates = map[uint64]*agyQuestionGroupState{}
	}
	var frozen []agyEpisodeObs
	if old := st.questionStates[oldQID]; old != nil && len(old.frozenFooters) > 0 {
		frozen = append([]agyEpisodeObs(nil), old.frozenFooters...)
	}
	st.questionStates[newQID] = &agyQuestionGroupState{
		episode:       episode,
		gen:           1,
		inheritedRevs: agyAppendUniqueRev(nil, targetRev),
		frozenFooters: frozen,
	}
	for len(st.questionStates) > maxAgyQuestionStates {
		var oldest uint64
		for id := range st.questionStates {
			if id == newQID || id == oldQID || id == st.recActiveQuestionID {
				continue
			}
			if oldest == 0 || id < oldest {
				oldest = id
			}
		}
		if oldest == 0 {
			break
		}
		delete(st.questionStates, oldest)
	}
	return newQID
}

// pruneRevFloorsByBoundaryLocked persists known incompatible boundaries on
// revFloors in BOTH directions (boundaryBeforeRev / boundaryAfterRev),
// removes cross-boundary inherited sources from any revFloor whose direct
// visual is incompatible with boundaryVis, and recomputes any in-flight or
// queued questionState anchored on an affected floorRev (R34 Layer-2 P1-1 /
// R35 Pillar 4-2 / R36 Pillar 2-1 / R38 Layer-2 P2-3).
func (st *agyMailPaneState) pruneRevFloorsByBoundaryLocked(boundaryRev uint64, boundaryVis agyVisualPrompt) {
	if boundaryRev == 0 || !boundaryVis.valid() || len(st.revFloors) == 0 {
		return
	}
	for floorRev, f := range st.revFloors {
		if f == nil || floorRev == boundaryRev {
			continue
		}
		if !f.visual.valid() || agyVisualCompatible(f.visual, boundaryVis) {
			continue
		}
		updated := false
		if floorRev > boundaryRev {
			if boundaryRev > f.boundaryBeforeRev {
				f.boundaryBeforeRev = boundaryRev
				updated = true
			}
		} else {
			if f.boundaryAfterRev == 0 || boundaryRev < f.boundaryAfterRev {
				f.boundaryAfterRev = boundaryRev
				updated = true
			}
		}
		f.pruneInheritedByKnownBoundariesLocked()
		if !updated {
			continue
		}
		st.revFloorVer++
		if st.recActiveQuestionID != 0 && st.recActiveRev == floorRev {
			if f.boundaryBeforeRev > st.recActiveBoundaryBeforeRev {
				st.recActiveBoundaryBeforeRev = f.boundaryBeforeRev
			}
			st.recomputeQuestionStateForRevLocked(st.recActiveQuestionID, st.recActiveEpisode, floorRev, st.recActiveVisual)
		}
		for i := range st.recPendingQueue {
			job := &st.recPendingQueue[i]
			if job.questionID == 0 || job.rev != floorRev {
				continue
			}
			if f.boundaryBeforeRev > job.boundaryBeforeRev {
				job.boundaryBeforeRev = f.boundaryBeforeRev
			}
			sharedAcrossBoundary := st.recActiveQuestionID == job.questionID && st.recActiveRev != floorRev && f.isSourceSeparatedByBoundary(st.recActiveRev)
			if !sharedAcrossBoundary {
				for j := range st.recPendingQueue {
					if i == j {
						continue
					}
					other := &st.recPendingQueue[j]
					if other.questionID == job.questionID && other.rev != floorRev && f.isSourceSeparatedByBoundary(other.rev) {
						sharedAcrossBoundary = true
						break
					}
				}
			}
			if sharedAcrossBoundary {
				job.questionID = st.detachQuestionStateForRevLocked(job.questionID, job.episode, floorRev)
				job.questionGen = 0
			}
			pVis := job.strongVisual
			if !pVis.valid() {
				pVis = job.visual
			}
			st.recomputeQuestionStateForRevLocked(job.questionID, job.episode, floorRev, pVis)
		}
	}
}

// recordRevFloorRejectionLocked records the cross-rev same-section evidence
// (sourceRev != capturedRev) that participated in rejecting capturedRev so a
// post-clear same-rev retry cannot shed that evidence unless a real
// incompatible boundary later prunes it (R34 Layer-2 P1-1 / R35 Pillar 4-1 / R36 Pillar 2-1, 2-3).
func (st *agyMailPaneState) recordRevFloorRejectionLocked(episode, capturedRev, curQuestionID uint64, anchorVis agyVisualPrompt) {
	if capturedRev == 0 || !anchorVis.valid() {
		return
	}
	f := st.revFloors[capturedRev]
	if f == nil {
		return
	}
	st.syncRevFloorInheritedForSectionLocked(episode, capturedRev, anchorVis)
	if curQuestionID != 0 {
		if qs := st.questionStates[curQuestionID]; qs != nil && (episode == 0 || qs.episode == episode) {
			for _, sRev := range qs.inheritedRevs {
				if sRev == 0 || sRev == capturedRev || f.isSourceSeparatedByBoundary(sRev) {
					continue
				}
				if episode != 0 && st.screenAskActive && st.screenAskEpisode == episode &&
					st.agyHasBoundaryBetweenLocked(episode, sRev, capturedRev, func(v agyVisualPrompt) bool {
						return agyVisualCompatible(anchorVis, v)
					}) {
					continue
				}
				sf := st.revFloors[sRev]
				if sf == nil {
					if sRev <= st.revFloorEvictedMaxRev {
						f.inheritedOverflowed = true
					}
					continue
				}
				if sf.overflowed {
					f.inheritedOverflowed = true
				}
				// Only copy genuine visual observations into non-footer
				// inheritedSources; footers are tracked solely via frozenFooters
				// with attribution metadata (R36 Pillar 2-3).
				if sf.visual.valid() {
					if len(sf.lines) == 0 {
						f.addInheritedSourceLocked(sRev, sf.earliestAt, nil)
					} else {
						for _, sl := range sf.lines {
							f.addInheritedSourceLocked(sRev, sf.earliestAt, sl)
						}
					}
				}
			}
			for _, ff := range qs.frozenFooters {
				if ff.rev == 0 || ff.rev == capturedRev || ff.observedAt.IsZero() {
					continue
				}
				f.addInheritedFooterSourceLocked(ff)
			}
		}
	}
	st.revFloorVer++
}

func (st *agyMailPaneState) computeBoundaryBeforeRevLocked(episode uint64, recRev uint64, recVis agyVisualPrompt) uint64 {
	if episode == 0 || recRev == 0 || !recVis.valid() {
		return 0
	}
	var maxBoundary uint64
	for _, o := range st.episodeObs {
		if o.episode != episode || o.rev >= recRev || o.isFooter || !o.visual.valid() {
			continue
		}
		if !agyVisualCompatible(recVis, o.visual) && o.rev > maxBoundary {
			maxBoundary = o.rev
		}
	}
	return maxBoundary
}

func (st *agyMailPaneState) carryEpisodeObsAroundAnchorLocked(episode uint64, anchorRev uint64, anchorVis agyVisualPrompt) {
	var anchorFloor *agyRevFloor
	if anchorRev != 0 {
		anchorFloor = st.revFloors[anchorRev]
	}
	var carryBack []agyEpisodeObs
	for i := len(st.episodeObs) - 1; i >= 0; i-- {
		o := st.episodeObs[i]
		if o.episode != episode {
			break
		}
		if anchorRev != 0 && o.rev > anchorRev {
			continue
		}
		if anchorFloor != nil && anchorFloor.isSourceSeparatedByBoundary(o.rev) {
			break
		}
		if o.isFooter || !o.visual.valid() {
			continue
		}
		if st.recRecordedEpisode == episode && st.recRecordedSess != "" && o.rev == st.recRecordedRev {
			break
		}
		if st.recObservedEpisode == episode && st.recObservedSess != "" && o.rev == st.recObservedRev && agyVisualIsDistinct(st.recObservedVisual, anchorVis) {
			break
		}
		if !agyVisualCompatible(o.visual, anchorVis) {
			break
		}
		carryBack = append(carryBack, o)
	}
	for i := len(carryBack) - 1; i >= 0; i-- {
		st.mergeConstraintIntoPendingLocked(carryBack[i].visual, carryBack[i].lines, carryBack[i].observedAt)
		st.pending.inheritedRevs = agyAppendUniqueRev(st.pending.inheritedRevs, carryBack[i].rev)
	}
	if anchorRev != 0 {
		for i := 0; i < len(st.episodeObs); i++ {
			o := st.episodeObs[i]
			if o.episode != episode || o.rev <= anchorRev {
				continue
			}
			if anchorFloor != nil && anchorFloor.isSourceSeparatedByBoundary(o.rev) {
				break
			}
			if o.isFooter || !o.visual.valid() {
				continue
			}
			if st.recRecordedEpisode == episode && st.recRecordedSess != "" && o.rev == st.recRecordedRev {
				break
			}
			if st.recObservedEpisode == episode && st.recObservedSess != "" && o.rev == st.recObservedRev && agyVisualIsDistinct(st.recObservedVisual, anchorVis) {
				break
			}
			if !agyVisualCompatible(o.visual, anchorVis) {
				break
			}
			st.mergeConstraintIntoPendingLocked(o.visual, o.lines, o.observedAt)
			st.pending.inheritedRevs = agyAppendUniqueRev(st.pending.inheritedRevs, o.rev)
		}
	}
}

func (st *agyMailPaneState) recomputePendingFromEpisodeObsLocked(episode uint64) {
	if st.pending.episode != episode || st.pending.questionID == 0 || !st.pending.anchorVisual.valid() || len(st.pending.anchorLines) == 0 {
		return
	}
	anchorRev := st.pending.anchorRev
	anchorVis := st.pending.anchorVisual
	anchorLines := st.pending.anchorLines
	anchorAt := st.pending.anchorAt
	st.pending.visual = anchorVis
	st.pending.lines = anchorLines
	st.pending.constraints = []agyVisualConstraint{{visual: anchorVis, lines: anchorLines}}
	st.pending.overflowed = st.episodeObsOverflow
	st.pending.firstAt = anchorAt
	st.pending.inheritedRevs = agyAppendUniqueRev(nil, anchorRev)
	st.carryEpisodeObsAroundAnchorLocked(episode, anchorRev, anchorVis)
	st.pending.gen++
	st.pending.recomputed = true
	st.syncQuestionStateLocked()
	st.pending.recomputed = false
	if !st.screenAskSessFirstAt.IsZero() &&
		st.recRecordedEpisode == episode && st.recRecordedSess != "" &&
		!st.pending.compatibleWith(st.recRecordedVisual) &&
		!st.pending.firstAt.IsZero() {
		st.screenAskSessFirstAt = st.pending.firstAt
	}
}

func agyTimeBasisAllows(createdAt time.Time, hasModTime bool, modTime time.Time, sameStepGeneric bool, firstObservedAt time.Time, limit time.Time) bool {
	if limit.IsZero() {
		return true
	}
	if !createdAt.IsZero() {
		return !createdAt.After(limit)
	}
	if hasModTime && modTime.After(limit) {
		alreadyObservedBefore := !firstObservedAt.IsZero() && !firstObservedAt.After(limit)
		return sameStepGeneric || alreadyObservedBefore
	}
	return true
}

func (st *agyMailPaneState) markKeyRevokedLocked(key string, rev uint64) {
	if key == "" {
		return
	}
	if st.recRevokedKeys == nil {
		st.recRevokedKeys = map[string]uint64{}
	}
	if prevRev, exists := st.recRevokedKeys[key]; exists {
		if rev > prevRev {
			st.recRevokedKeys[key] = rev
		}
		return
	}
	for len(st.recRevokedOrder) >= maxAgyRevokedKeys {
		oldest := st.recRevokedOrder[0]
		st.recRevokedOrder = st.recRevokedOrder[1:]
		delete(st.recRevokedKeys, oldest)
	}
	st.recRevokedKeys[key] = rev
	st.recRevokedOrder = append(st.recRevokedOrder, key)
}

func (st *agyMailPaneState) clearKeyRevokedLocked(key string) {
	if key == "" || len(st.recRevokedKeys) == 0 {
		return
	}
	if _, exists := st.recRevokedKeys[key]; !exists {
		return
	}
	delete(st.recRevokedKeys, key)
	for i, k := range st.recRevokedOrder {
		if k == key {
			st.recRevokedOrder = append(st.recRevokedOrder[:i], st.recRevokedOrder[i+1:]...)
			break
		}
	}
}

// agyHasBoundaryBetweenLocked reports whether st.episodeObs contains a
// recorded-A rev or an observation incompatible with check strictly between
// revA and revB within episode (R29 P2 / P1-1 / P1-3).
func (st *agyMailPaneState) agyHasBoundaryBetweenLocked(episode, revA, revB uint64, check func(agyVisualPrompt) bool) bool {
	if episode == 0 || revA == revB {
		return false
	}
	lo, hi := revA, revB
	if lo > hi {
		lo, hi = hi, lo
	}
	hasRec := st.recRecordedEpisode == episode && st.recRecordedSess != ""
	for _, o := range st.episodeObs {
		if o.episode != episode || o.rev <= lo || o.rev >= hi || o.isFooter || !o.visual.valid() {
			continue
		}
		if hasRec && o.rev == st.recRecordedRev {
			return true
		}
		if check != nil && !check(o.visual) {
			return true
		}
	}
	return false
}

// observeRecordedCompatLocked handles a new-rev observation that is compatible
// with recorded A: it never starts B's recording worker on its own, but if an
// already-pending distinct question B exists, is compatible with vis, and has
// no incompatible boundary between rev and B's anchorRev, it merges vis
// (constraints + earliest timestamp) into B's pending/questionState before
// recording into episodeObs (R27 P1-1,P1-2 / R29 P2).
func (st *agyMailPaneState) observeRecordedCompatLocked(episode uint64, rev uint64, hintSess string, vis agyVisualPrompt, lines []string, obsAt time.Time) bool {
	if st.pending.episode == episode && st.pending.visual.valid() &&
		!st.pending.compatibleWith(st.recRecordedVisual) &&
		st.pending.compatibleWith(vis) &&
		!(rev != 0 && st.pending.anchorRev != 0 && st.agyHasBoundaryBetweenLocked(episode, rev, st.pending.anchorRev, st.pending.compatibleWith)) {
		st.mergePendingObservation(episode, rev, hintSess, vis, lines, obsAt)
		if !st.screenAskSessFirstAt.IsZero() && !st.pending.firstAt.IsZero() && st.pending.firstAt.Before(st.screenAskSessFirstAt) {
			st.screenAskSessFirstAt = st.pending.firstAt
		}
	}
	return st.recordEpisodeObsLocked(episode, rev, hintSess, vis, lines, obsAt)
}

// checkLateAgainstRecordedLocked evaluates a late-arriving capture against the
// last committed recording purely under st.recMu (never acquiring st.mu).
//   - Checks exact committed rev, actual inheritedRevs set (never unobserved
//     boundaries in between, R31 E), or an adjacent uninherited rev strictly
//     after boundaryBeforeRev with compatible session/visual (R31 A).
//   - Checks BOTH the exact timestamp basis (agyTimeBasisAllows) and the
//     committed common-matching question subset (rec.questions, R31 P2-1,C).
//   - Marks rec.key revoked with max(rec.rev, capturedRev) (R31 B) and marks
//     qs.revoked=true (bounded, zero unbounded qs.lines append, R31 P2-2).
//
// hasExternalStepBoundaryBetweenLocked reports whether any observed rev
// strictly between revA and revB represents a true external boundary outside
// allQuestions (or an evicted gap), preventing cross-step revocation while
// allowing same-step sibling questions to enforce earlier capture times
// (R40 Layer-2 P1-1).
func (st *agyMailPaneState) hasExternalStepBoundaryBetweenLocked(recSess string, revA, revB uint64, allQuestions []session.AgyQuestion) bool {
	if revA == 0 || revB == 0 || revA == revB {
		return false
	}
	lo, hi := revA, revB
	if lo > hi {
		lo, hi = hi, lo
	}
	if st.hasEvictedRevStrictlyBetweenLocked(lo, hi) {
		return true
	}
	linesMatchStep := func(lines [][]string) bool {
		for _, l := range lines {
			if len(l) > 0 && agyVisibleScreenMatchesAnyQuestion(l, allQuestions) {
				return true
			}
		}
		return false
	}
	for r, f := range st.revFloors {
		if f == nil || r <= lo || r >= hi {
			continue
		}
		if f.observedLiveSess != "" && !f.observedLiveConflict && f.observedLiveSess != recSess {
			return true
		}
		if !f.visual.valid() {
			continue
		}
		if !linesMatchStep(f.lines) {
			return true
		}
	}
	for _, o := range st.episodeObs {
		if o.rev <= lo || o.rev >= hi || o.isFooter || !o.visual.valid() {
			continue
		}
		if len(o.lines) == 0 || !agyVisibleScreenMatchesAnyQuestion(o.lines, allQuestions) {
			return true
		}
	}
	return false
}

func (st *agyMailPaneState) checkLateAgainstRecordedLocked(episode uint64, capturedRev uint64, capturedSess string, snap []string, snapVisual agyVisualPrompt, capturedAt time.Time) bool {
	rec := st.recRecordedBasis
	if rec.key == "" || rec.episode == 0 || rec.episode != episode {
		return false
	}
	recFloor := st.revFloors[rec.rev]
	effectiveBoundaryBefore := rec.boundaryBeforeRev
	if recFloor != nil && recFloor.boundaryBeforeRev > effectiveBoundaryBefore {
		effectiveBoundaryBefore = recFloor.boundaryBeforeRev
	}
	effectiveBoundaryAfter := rec.boundaryAfterRev
	if recFloor != nil && recFloor.boundaryAfterRev != 0 && (effectiveBoundaryAfter == 0 || recFloor.boundaryAfterRev < effectiveBoundaryAfter) {
		effectiveBoundaryAfter = recFloor.boundaryAfterRev
	}
	separatedBefore := capturedRev != 0 && capturedRev < rec.rev && effectiveBoundaryBefore != 0 && capturedRev <= effectiveBoundaryBefore
	separatedAfter := capturedRev != 0 && capturedRev > rec.rev && effectiveBoundaryAfter != 0 && capturedRev >= effectiveBoundaryAfter
	sameRev := capturedRev != 0 && capturedRev == rec.rev
	inInherited := capturedRev != 0 && slices.Contains(rec.inheritedRevs, capturedRev)
	sessionAllowed := capturedSess == "" || capturedSess == rec.sessionID
	effectiveAt := capturedAt
	if !snapVisual.valid() && capturedRev != 0 {
		// Enforce persisted past AND future boundaries BEFORE footer checks.
		if separatedBefore || separatedAfter {
			return false
		}
		// Unify footer metadata through effectiveFooterObsLocked (revFloors +
		// active episodeObs) and post-clear recRecordedBasis.sectionFooters
		// (R35 Pillar 3 / R37 Pillar 2-1).
		merged := st.effectiveFooterObsLocked(newFooterEpisodeObs(episode, capturedRev, capturedSess, nil, capturedAt))
		merged.episode = episode
		for i := range st.recRecordedBasis.sectionFooters {
			o := st.recRecordedBasis.sectionFooters[i]
			if o.episode == episode && o.isFooter && o.rev == capturedRev {
				mergeFooterObsFullLocked(&merged, o)
				break
			}
		}
		inSection := capturedRev < rec.rev &&
			!separatedBefore &&
			!st.agyHasBoundaryBetweenLocked(episode, capturedRev, rec.rev, func(v agyVisualPrompt) bool {
				return agyVisualCompatible(rec.visual, v)
			})
		if sameRev || inInherited || inSection {
			st.recRecordedBasis.sectionFooters = mergeFooterListEntryLocked(st.recRecordedBasis.sectionFooters, merged)
		}
		if agyFooterIsPureOtherSession(merged, rec.sessionID) {
			// A proven pure-other-session footer MUST NEVER revoke rec.key
			// even if its rev appeared in any inherited set (R36 Pillar 2-3).
			return false
		}
		sessionAllowed = true
		effectiveAt = agyMinNonZeroTime(capturedAt, merged.observedAt)
	} else if snapVisual.valid() && capturedRev != 0 {
		// Unify visual rev earliest timestamp from revFloors so late visual
		// captures carrying a newer timestamp still evaluate against the rev's
		// persisted earliest observation (R38 Layer-2 P1-1).
		if rf := st.revFloors[capturedRev]; rf != nil && !rf.earliestAt.IsZero() {
			effectiveAt = agyMinNonZeroTime(effectiveAt, rf.earliestAt)
		}
	}
	olderSameQuestion := capturedRev != 0 && capturedRev < rec.rev &&
		!separatedBefore &&
		sessionAllowed &&
		(!snapVisual.valid() || agyVisualCompatible(rec.visual, snapVisual)) &&
		!st.agyHasBoundaryBetweenLocked(episode, capturedRev, rec.rev, func(v agyVisualPrompt) bool {
			return agyVisualCompatible(rec.visual, v)
		})
	sameQuestionMatch := !separatedBefore && !separatedAfter && (sameRev || inInherited || olderSameQuestion)
	sameStepOtherQuestion := false
	if !sameQuestionMatch {
		// Even when separated by a sibling question boundary of the SAME step
		// (e.g. Q1 r3 arriving after Q2 r5 committed), still enforce the step's
		// timestamp upper bound (NEVER optionFailed) when r3 matches rec.allQuestions
		// and no external step boundary lies between them (R40 Layer-2 P1-1).
		if snapVisual.valid() && capturedRev != 0 && capturedRev < rec.rev && len(rec.allQuestions) > 0 && len(snap) > 0 {
			rf := st.revFloors[capturedRev]
			otherLive := rf != nil && rf.observedLiveSess != "" && !rf.observedLiveConflict && rf.observedLiveSess != rec.sessionID
			if !otherLive && agyVisibleScreenMatchesAnyQuestion(snap, rec.allQuestions) &&
				!st.hasExternalStepBoundaryBetweenLocked(rec.sessionID, rec.rev, capturedRev, rec.allQuestions) {
				sameStepOtherQuestion = true
			}
		}
		if !sameStepOtherQuestion {
			return false
		}
	}
	overflowFailed := false
	if !sameStepOtherQuestion && snapVisual.valid() && capturedRev != 0 {
		rf := st.revFloors[capturedRev]
		if (rf == nil && capturedRev <= st.revFloorEvictedMaxRev) || (rf != nil && rf.overflowed) {
			overflowFailed = true
		}
	}
	timeFailed := !effectiveAt.IsZero() && !agyTimeBasisAllows(rec.createdAt, rec.hasModTime, rec.modTime, rec.sameStepGeneric, rec.firstObservedAt, effectiveAt)
	optionFailed := false
	if !sameStepOtherQuestion && snapVisual.valid() && len(snap) > 0 && len(rec.questions) > 0 {
		pool := rec.allQuestions
		if len(pool) == 0 {
			pool = rec.questions
		}
		checkSets := make([][]string, 0, 1+maxAgyPendingConstraints)
		checkSets = append(checkSets, snap)
		if capturedRev != 0 {
			if rf := st.revFloors[capturedRev]; rf != nil && len(rf.lines) > 0 {
				checkSets = append(checkSets, rf.lines...)
			}
		}
		matched := agyMatchingQuestionsWithPool(pool, rec.questions, checkSets...)
		if len(matched) == 0 {
			optionFailed = true
		} else if len(matched) < len(rec.questions) {
			st.recRecordedBasis.questions = matched
		}
	}
	if !overflowFailed && !timeFailed && !optionFailed {
		return false
	}
	revToMark := rec.rev
	if capturedRev > revToMark {
		revToMark = capturedRev
	}
	// Extend revocation through any in-flight or queued job in the same
	// episode so a trailing sibling question (e.g. r6 after r5 committed)
	// cannot re-commit the revoked key (R41 Layer-2 P1-1).
	if st.recActiveEpisode == rec.episode && st.recActiveRev > revToMark {
		revToMark = st.recActiveRev
	}
	for i := range st.recPendingQueue {
		if st.recPendingQueue[i].episode == rec.episode && st.recPendingQueue[i].rev > revToMark {
			revToMark = st.recPendingQueue[i].rev
		}
	}
	st.markKeyRevokedLocked(rec.key, revToMark)
	// Narrow current episode's visual screenAskFirstAt ONLY for visual captures
	// belonging to the currently active episode (R34 Layer-2 P2-1 / R35 Pillar 1-1).
	if snapVisual.valid() && !effectiveAt.IsZero() && st.screenAskActive && st.screenAskEpisode == episode {
		st.screenAskFirstAt = agyMinNonZeroTime(st.screenAskFirstAt, effectiveAt)
		if !st.screenAskSessFirstAt.IsZero() {
			st.screenAskSessFirstAt = agyMinNonZeroTime(st.screenAskSessFirstAt, effectiveAt)
		}
	}
	if rec.questionID != 0 {
		if qs := st.questionStates[rec.questionID]; qs != nil {
			changed := false
			if !effectiveAt.IsZero() {
				if next := agyMinNonZeroTime(qs.firstAt, effectiveAt); !next.Equal(qs.firstAt) {
					qs.firstAt = next
					changed = true
				}
				if !qs.pinnedFirstAt.IsZero() {
					if next := agyMinNonZeroTime(qs.pinnedFirstAt, effectiveAt); !next.Equal(qs.pinnedFirstAt) {
						qs.pinnedFirstAt = next
						changed = true
					}
				}
				if !qs.recomputedFirstAt.IsZero() {
					if next := agyMinNonZeroTime(qs.recomputedFirstAt, effectiveAt); !next.Equal(qs.recomputedFirstAt) {
						qs.recomputedFirstAt = next
						changed = true
					}
				}
			}
			if !qs.revoked {
				qs.revoked = true
				changed = true
			}
			if changed {
				qs.gen++
			}
		}
	}
	return true
}

func (st *agyMailPaneState) applyLateToInFlightQuestionLocked(qid uint64, capturedRev uint64, capturedSess string, snap []string, snapVisual agyVisualPrompt, capturedAt time.Time) {
	if qid == 0 {
		return
	}
	qs := st.questionStates[qid]
	if qs == nil {
		return
	}
	changed := false
	// Keep qs.inheritedRevs strictly for visual observations; footer-only
	// captures live exclusively in qs.frozenFooters with attribution metadata
	// (R36 Pillar 2-3).
	if capturedRev != 0 && snapVisual.valid() {
		prevLen := len(qs.inheritedRevs)
		qs.inheritedRevs = agyAppendUniqueRev(qs.inheritedRevs, capturedRev)
		if len(qs.inheritedRevs) != prevLen {
			changed = true
		}
	}
	if !snapVisual.valid() {
		if !capturedAt.IsZero() {
			merged := false
			for i := range qs.frozenFooters {
				f := &qs.frozenFooters[i]
				if f.rev == capturedRev {
					if mergeFooterObsMetaLocked(f, capturedSess, capturedAt) {
						changed = true
					}
					merged = true
					break
				}
			}
			if !merged {
				if len(qs.frozenFooters) < maxAgyEpisodeObs {
					qs.frozenFooters = append(qs.frozenFooters, newFooterEpisodeObs(qs.episode, capturedRev, capturedSess, nil, capturedAt))
				} else {
					qs.overflowed = true
				}
				changed = true
			}
		}
		if changed {
			qs.gen++
		}
		return
	}
	var rf *agyRevFloor
	if capturedRev != 0 {
		rf = st.revFloors[capturedRev]
		if rf != nil {
			if !rf.earliestAt.IsZero() {
				capturedAt = agyMinNonZeroTime(capturedAt, rf.earliestAt)
			}
			if rf.overflowed && !qs.overflowed {
				qs.overflowed = true
				changed = true
			}
		} else if capturedRev <= st.revFloorEvictedMaxRev && !qs.overflowed {
			qs.overflowed = true
			changed = true
		}
	}
	if !capturedAt.IsZero() {
		if next := agyMinNonZeroTime(qs.firstAt, capturedAt); !next.Equal(qs.firstAt) {
			qs.firstAt = next
			changed = true
		}
		if !qs.pinnedFirstAt.IsZero() {
			if next := agyMinNonZeroTime(qs.pinnedFirstAt, capturedAt); !next.Equal(qs.pinnedFirstAt) {
				qs.pinnedFirstAt = next
				changed = true
			}
		}
		if !qs.recomputedFirstAt.IsZero() {
			if next := agyMinNonZeroTime(qs.recomputedFirstAt, capturedAt); !next.Equal(qs.recomputedFirstAt) {
				qs.recomputedFirstAt = next
				changed = true
			}
		}
	}
	appendQSLines := func(lines []string) {
		if len(lines) == 0 || qs.overflowed {
			return
		}
		for _, prev := range qs.lines {
			if agyParsedScreensEquivalent(prev, lines) {
				return
			}
		}
		if len(qs.lines) < maxAgyPendingConstraints {
			qs.lines = append(qs.lines, lines)
		} else {
			qs.overflowed = true
		}
		changed = true
	}
	if snapVisual.valid() {
		appendQSLines(snap)
		if rf != nil {
			for _, fl := range rf.lines {
				appendQSLines(fl)
			}
		}
	}
	if changed {
		qs.gen++
	}
}

// agyParsedScreensEquivalent reports whether two captured screens produce the
// exact same matching-relevant parse result (ignoring non-matching tail status
// noise such as task-count updates, while preserving single-vs-edit mode,
// header/truncation flags, finality, normalized question text, and every
// visible option ID/label — R34 P2-3).
func agyParsedScreensEquivalent(aLines, bLines []string) bool {
	if agyStringSlicesEqual(aLines, bLines) {
		return true
	}
	pa := parseAgyScreenOnce(aLines)
	pb := parseAgyScreenOnce(bLines)
	if pa.parsed != nil && pa.parsed.AgyQuestion {
		if pb.parsed == nil || !pb.parsed.AgyQuestion {
			return false
		}
		a, b := pa.parsed, pb.parsed
		if a.TextOpen != b.TextOpen ||
			a.Truncated != b.Truncated ||
			a.AgyTranscriptOnly != b.AgyTranscriptOnly ||
			a.Question != b.Question ||
			a.Total != b.Total ||
			a.TextID != b.TextID ||
			a.Params.MultiSelect != b.Params.MultiSelect ||
			a.IsEditorSubmitAll() != b.IsEditorSubmitAll() {
			return false
		}
		if screenprompt.NormalizeAgyExactText(agyVisibleQuestionText(a)) != screenprompt.NormalizeAgyExactText(agyVisibleQuestionText(b)) {
			return false
		}
		if len(a.Params.Options) != len(b.Params.Options) {
			return false
		}
		for i := range a.Params.Options {
			if a.Params.Options[i].ID != b.Params.Options[i].ID ||
				screenprompt.NormalizeAgyExactText(a.Params.Options[i].Label) != screenprompt.NormalizeAgyExactText(b.Params.Options[i].Label) {
				return false
			}
		}
		return true
	}
	if pa.hasMulti {
		if !pb.hasMulti || (pb.parsed != nil && pb.parsed.AgyQuestion) {
			return false
		}
		a, b := pa.multiBlk, pb.multiBlk
		if a.qIndex != b.qIndex || a.qTotal != b.qTotal ||
			a.writeInIdx != b.writeInIdx || a.maxIdx != b.maxIdx ||
			a.visibleHeading != b.visibleHeading ||
			len(a.visibleOpts) != len(b.visibleOpts) {
			return false
		}
		for k, av := range a.visibleOpts {
			bv, ok := b.visibleOpts[k]
			if !ok || screenprompt.NormalizeAgyExactText(av) != screenprompt.NormalizeAgyExactText(bv) {
				return false
			}
		}
		return true
	}
	return false
}

func agySubsumesWithoutLosingAmbiguity(stronger, weaker agyVisualPrompt, strongerLines, weakerLines []string) bool {
	if !agyVisualSubsumes(stronger, weaker) {
		return false
	}
	// A headerless single-select screen ("Q", !hasHeader) can be ambiguous
	// across multiple identically worded questions in the same step even when a
	// stronger full-header screen visually subsumes it; retain it as an
	// independent constraint unless the parsed matching structure is identical
	// (e.g. only status-row task count changed, R33 Layer-2 E / R34 P2-3).
	if weaker.kind == "Q" && !weaker.hasHeader && !agyParsedScreensEquivalent(strongerLines, weakerLines) {
		return false
	}
	return true
}

func (st *agyMailPaneState) mergeConstraintIntoPendingLocked(vis agyVisualPrompt, lines []string, obsAt time.Time) bool {
	changed := false
	subsumedByExisting := false
	for _, c := range st.pending.constraints {
		if agyParsedScreensEquivalent(c.lines, lines) || agySubsumesWithoutLosingAmbiguity(c.visual, vis, c.lines, lines) {
			subsumedByExisting = true
			break
		}
	}
	if !subsumedByExisting {
		kept := make([]agyVisualConstraint, 0, len(st.pending.constraints)+1)
		for _, c := range st.pending.constraints {
			if agySubsumesWithoutLosingAmbiguity(vis, c.visual, lines, c.lines) {
				continue
			}
			kept = append(kept, c)
		}
		if len(kept) < maxAgyPendingConstraints {
			kept = append(kept, agyVisualConstraint{visual: vis, lines: lines})
			st.pending.constraints = kept
		} else {
			// Exceeding maxAgyPendingConstraints with a non-subsumed constraint
			// fails closed for this question group until cleared or replaced by
			// a distinct question (R21 P1-B / R22 P1②).
			st.pending.overflowed = true
		}
		changed = true
	}
	if agyVisualMoreComplete(st.pending.visual, vis) || len(st.pending.lines) == 0 {
		st.pending.visual = vis
		st.pending.lines = lines
	}
	if !obsAt.IsZero() && (st.pending.firstAt.IsZero() || obsAt.Before(st.pending.firstAt)) {
		st.pending.firstAt = obsAt
		changed = true
	}
	return changed
}

// mergePendingObservation retains a bounded antichain of non-subsumed visual
// constraints scoped to a monotonic questionID. Returns pastBoundaryIgnored=true
// when rev < st.pending.anchorRev is separated from st.pending by an
// incompatible boundary and therefore rejected from merging into st.pending
// (R29 P2 / R35 Pillar 4-4).
func (st *agyMailPaneState) mergePendingObservation(episode uint64, rev uint64, hintSess string, vis agyVisualPrompt, lines []string, obsAt time.Time) bool {
	if episode == 0 || !vis.valid() || len(lines) == 0 {
		return false
	}
	var revFloor *agyRevFloor
	if rev != 0 {
		revFloor = st.revFloors[rev]
		if revFloor != nil && !revFloor.earliestAt.IsZero() {
			obsAt = agyMinNonZeroTime(obsAt, revFloor.earliestAt)
		}
	}
	samePending := st.pending.episode == episode && st.pending.visual.valid()
	var anchorFloor *agyRevFloor
	if samePending && rev != 0 && st.pending.anchorRev != 0 {
		anchorFloor = st.revFloors[st.pending.anchorRev]
	}
	compatWithPending := samePending && st.pending.compatibleWith(vis)
	if samePending && rev != 0 && st.pending.anchorRev != 0 && rev < st.pending.anchorRev &&
		(anchorFloor.hasBoundaryStrictlyBetween(rev, st.pending.anchorRev) ||
			(compatWithPending && revFloor.hasBoundaryStrictlyBetween(st.pending.anchorRev, rev)) ||
			st.agyHasBoundaryBetweenLocked(episode, rev, st.pending.anchorRev, st.pending.compatibleWith)) {
		return true
	}
	forwardBoundary := samePending && rev != 0 && st.pending.anchorRev != 0 && rev > st.pending.anchorRev &&
		(anchorFloor.hasBoundaryStrictlyBetween(rev, st.pending.anchorRev) ||
			(compatWithPending && revFloor.hasBoundaryStrictlyBetween(st.pending.anchorRev, rev)) ||
			st.agyHasBoundaryBetweenLocked(episode, st.pending.anchorRev, rev, st.pending.compatibleWith))
	if !samePending || !st.pending.compatibleWith(vis) || forwardBoundary {
		st.questionSeq++
		st.pending = agyPendingObservation{
			episode:       episode,
			questionID:    st.questionSeq,
			gen:           1,
			anchorRev:     rev,
			anchorVisual:  vis,
			anchorLines:   lines,
			anchorAt:      obsAt,
			inheritedRevs: agyAppendUniqueRev(nil, rev),
			hintSess:      hintSess,
			visual:        vis,
			lines:         lines,
			constraints:   []agyVisualConstraint{{visual: vis, lines: lines}},
			overflowed:    st.episodeObsOverflow,
			firstAt:       obsAt,
		}
		st.carryEpisodeObsAroundAnchorLocked(episode, rev, vis)
		if revFloor != nil {
			if !revFloor.earliestAt.IsZero() && (st.pending.firstAt.IsZero() || revFloor.earliestAt.Before(st.pending.firstAt)) {
				st.pending.firstAt = revFloor.earliestAt
			}
			if revFloor.overflowed {
				st.pending.overflowed = true
			}
			for _, fl := range revFloor.lines {
				if _, fvis := agyAnalyzeLines(fl); fvis.valid() {
					st.mergeConstraintIntoPendingLocked(fvis, fl, revFloor.earliestAt)
				}
			}
		} else if rev != 0 && rev <= st.revFloorEvictedMaxRev {
			st.pending.overflowed = true
		}
		if forwardBoundary {
			// Crossing a known boundary into a new question group detaches
			// its timestamp lower bound from any pre-boundary episode start
			// (R38 Layer-2 P2-1).
			st.pending.recomputed = true
		}
		st.syncQuestionStateLocked()
		st.pending.recomputed = false
		return false
	}
	if rev > st.pending.anchorRev {
		st.pending.anchorRev = rev
		st.pending.anchorVisual = vis
		st.pending.anchorLines = lines
		st.pending.anchorAt = obsAt
	}
	prevInherited := len(st.pending.inheritedRevs)
	st.pending.inheritedRevs = agyAppendUniqueRev(st.pending.inheritedRevs, rev)
	revAdded := len(st.pending.inheritedRevs) != prevInherited
	if st.pending.hintSess == "" && hintSess != "" {
		st.pending.hintSess = hintSess
	}
	changed := st.mergeConstraintIntoPendingLocked(vis, lines, obsAt)
	if revFloor != nil {
		if revFloor.overflowed && !st.pending.overflowed {
			st.pending.overflowed = true
			changed = true
		}
		for _, fl := range revFloor.lines {
			if _, fvis := agyAnalyzeLines(fl); fvis.valid() {
				if st.mergeConstraintIntoPendingLocked(fvis, fl, revFloor.earliestAt) {
					changed = true
				}
			}
		}
	} else if rev != 0 && rev <= st.revFloorEvictedMaxRev && !st.pending.overflowed {
		st.pending.overflowed = true
		changed = true
	}
	if st.episodeObsOverflow && !st.pending.overflowed {
		st.pending.overflowed = true
		changed = true
	}
	if changed {
		st.pending.gen++
		st.syncQuestionStateLocked()
	} else if revAdded {
		st.syncQuestionStateLocked()
	}
	return false
}

// applyLateToTrackedWorkerLocked checks whether a late capture matches a
// tracked in-flight (recActive*) or queued (recPending*) worker target by
// that target's own (episode, rev, visual, boundary) and applies it to that
// target's questionState when compatible and boundary-free (R35 Pillar 4-3).
func (st *agyMailPaneState) applyLateToTrackedWorkerLocked(
	targetEp, targetRev, targetQID, targetBoundary uint64,
	targetVis agyVisualPrompt, targetAt time.Time,
	capturedRev uint64, capturedSess string, snap []string, snapVisual agyVisualPrompt, capturedAt time.Time,
) (matched, sameEp, pastRev, earlier bool) {
	if targetQID == 0 || targetRev == 0 || capturedRev == 0 {
		return false, false, false, false
	}
	if f := st.revFloors[targetRev]; f != nil && f.boundaryBeforeRev > targetBoundary {
		targetBoundary = f.boundaryBeforeRev
	}
	sameEp = st.screenAskActive && targetEp == st.screenAskEpisode
	sameRev := capturedRev == targetRev
	noBoundary := !sameEp || !st.agyHasBoundaryBetweenLocked(st.screenAskEpisode, capturedRev, targetRev, func(v agyVisualPrompt) bool {
		return !targetVis.valid() || agyVisualCompatible(targetVis, v)
	})
	adjRev := capturedRev < targetRev &&
		(targetBoundary == 0 || capturedRev > targetBoundary) &&
		(!snapVisual.valid() || (targetVis.valid() && agyVisualCompatible(targetVis, snapVisual))) &&
		noBoundary
	if !sameRev && !adjRev {
		return false, sameEp, false, false
	}
	st.applyLateToInFlightQuestionLocked(targetQID, capturedRev, capturedSess, snap, snapVisual, capturedAt)
	// Simultaneously persist this late evidence onto revFloors[targetRev] so
	// even if the in-flight worker later exits on unknown FD or read failure,
	// post-clear same-rev retries still retain it (R36 Pillar 2-2).
	if capturedRev != targetRev {
		if f := st.revFloors[targetRev]; f != nil {
			if snapVisual.valid() {
				f.addInheritedSourceLocked(capturedRev, capturedAt, snap)
			} else {
				merged := st.effectiveFooterObsLocked(newFooterEpisodeObs(targetEp, capturedRev, capturedSess, nil, capturedAt))
				merged.episode = targetEp
				if qs := st.questionStates[targetQID]; qs != nil {
					for i := range qs.frozenFooters {
						o := qs.frozenFooters[i]
						if o.isFooter && o.rev == capturedRev {
							mergeFooterObsFullLocked(&merged, o)
							break
						}
					}
				}
				f.addInheritedFooterSourceLocked(merged)
			}
		}
	}
	earlier = !capturedAt.IsZero() && !targetAt.IsZero() && capturedAt.Before(targetAt)
	return true, sameEp, adjRev, earlier
}

// mergePendingAndNotifySplitLocked invokes mergePendingObservation and, if the
// observation splits st.pending onto a new questionID (e.g. r3 compatible with
// in-flight r4 but incompatible with newer r5 that previously strengthened the
// same questionID), still delivers the late observation to any displaced
// in-flight/queued worker target using that target's own (rev, visual)
// (R35 Pillar 4-3).
func (st *agyMailPaneState) mergePendingAndNotifySplitLocked(episode uint64, capturedRev uint64, capturedSess string, snapVisual agyVisualPrompt, snap []string, capturedAt time.Time) bool {
	prevQID := st.pending.questionID
	pastBoundaryIgnored := st.mergePendingObservation(episode, capturedRev, capturedSess, snapVisual, snap, capturedAt)
	if prevQID != 0 && st.pending.questionID != prevQID && capturedRev != 0 {
		if st.recActiveQuestionID == prevQID && st.recActiveEpisode == episode {
			st.applyLateToTrackedWorkerLocked(
				st.recActiveEpisode, st.recActiveRev, st.recActiveQuestionID, st.recActiveBoundaryBeforeRev,
				st.recActiveVisual, st.recActiveAt,
				capturedRev, capturedSess, snap, snapVisual, capturedAt,
			)
		}
		for i := range st.recPendingQueue {
			job := &st.recPendingQueue[i]
			if job.questionID == prevQID && job.episode == episode {
				pVis := job.strongVisual
				if !pVis.valid() {
					pVis = job.visual
				}
				st.applyLateToTrackedWorkerLocked(
					job.episode, job.rev, job.questionID, job.boundaryBeforeRev,
					pVis, job.observedAt,
					capturedRev, capturedSess, snap, snapVisual, capturedAt,
				)
			}
		}
	}
	return pastBoundaryIgnored
}

// enrichWithPendingStrong upgrades a compatible weaker observation (e.g. a
// heading-less/clipped Write-in) with the episode's stronger retained visual
// signature, source lines, and earliest t1 (R18 P1-2 / R19 P1-B / R20 P1).
func (st *agyMailPaneState) enrichWithPendingStrong(episode uint64, vis agyVisualPrompt, lines []string, obsAt time.Time) (agyVisualPrompt, []string, time.Time) {
	if episode != 0 && st.pending.episode == episode && st.pending.visual.valid() && st.pending.compatibleWith(vis) && len(st.pending.lines) > 0 {
		if agyVisualMoreComplete(vis, st.pending.visual) {
			vis = st.pending.visual
			lines = st.pending.lines
		}
		if !st.pending.firstAt.IsZero() && (obsAt.IsZero() || st.pending.firstAt.Before(obsAt)) {
			obsAt = st.pending.firstAt
		}
	}
	return vis, lines, obsAt
}

// agyAnalyzeLines inspects lines ONCE and returns whether they carry enough
// substantive question/option structure for transcript matching (matchable)
// along with its structured agyVisualPrompt using full agyVisibleQuestionText
// (Title + Body) (P1-1 / P1-3 / P1-4 / P1-E).
func agyAnalyzeLines(lines []string) (matchable bool, visual agyVisualPrompt) {
	if len(lines) == 0 {
		return false, agyVisualPrompt{}
	}
	parsed := screenprompt.Parse("agy", lines)
	if parsed == nil {
		parsed = screenprompt.ParseAgyTranscriptCandidate(lines)
	}
	if parsed != nil && parsed.AgyQuestion {
		// Clipped screen showing only "> N. Write-in..." with 0 regular options
		// has no substantive content to distinguish competing 2-option prompts (P1-4).
		if len(parsed.Params.Options) == 0 {
			return false, agyVisualPrompt{}
		}
		opts := make(map[int]string, len(parsed.Params.Options))
		minIdx, maxIdx := 0, 0
		for _, opt := range parsed.Params.Options {
			idx, err := strconv.Atoi(opt.ID)
			if err != nil || idx < 1 {
				continue
			}
			opts[idx] = screenprompt.NormalizeAgyExactText(opt.Label)
			if minIdx == 0 || idx < minIdx {
				minIdx = idx
			}
			if idx > maxIdx {
				maxIdx = idx
			}
		}
		if len(opts) == 0 {
			return false, agyVisualPrompt{}
		}
		qIndex, qTotal := 0, 0
		hasHeader := !parsed.Truncated && parsed.Total > 0
		var finality int8
		if hasHeader {
			qIndex, qTotal = parsed.Question, parsed.Total
			if parsed.Question == parsed.Total {
				finality = 2
			} else {
				finality = 1
			}
		} else if !parsed.TextOpen && parsed.Total > 0 {
			// Headerless non-editor choice list carries footer-derived finality
			// ("→ Next" -> Total==2 -> non-final; single/Submit All -> Total==1 -> final, R23 P1-B).
			if parsed.Total == 1 {
				finality = 2
			} else {
				finality = 1
			}
		} else if parsed.TextOpen && parsed.IsEditorSubmitAll() {
			finality = 2
		}
		return true, agyVisualPrompt{
			kind:      "Q",
			hasHeader: hasHeader,
			qIndex:    qIndex,
			qTotal:    qTotal,
			finality:  finality,
			text:      screenprompt.NormalizeAgyExactText(agyVisibleQuestionText(parsed)),
			textID:    parsed.TextID,
			options:   opts,
			minOptIdx: minIdx,
			maxOptIdx: maxIdx,
		}
	}
	if blk, ok := extractMultiSelectAgyBlock(lines); ok {
		opts := make(map[int]string, len(blk.visibleOpts))
		minIdx := 0
		for idx, lbl := range blk.visibleOpts {
			opts[idx] = screenprompt.NormalizeAgyExactText(lbl)
			if minIdx == 0 || idx < minIdx {
				minIdx = idx
			}
		}
		textID := ""
		if blk.writeInIdx > 0 {
			textID = strconv.Itoa(blk.writeInIdx)
		}
		var finality int8
		if blk.qTotal > 0 {
			if blk.qIndex == blk.qTotal {
				finality = 2
			} else {
				finality = 1
			}
		}
		regCount := blk.maxIdx
		if blk.writeInIdx > 0 {
			regCount = blk.writeInIdx - 1
		}
		return true, agyVisualPrompt{
			kind:            "M",
			hasHeader:       blk.qTotal > 0,
			qIndex:          blk.qIndex,
			qTotal:          blk.qTotal,
			finality:        finality,
			text:            blk.visibleHeading,
			textID:          textID,
			options:         opts,
			minOptIdx:       minIdx,
			maxOptIdx:       blk.maxIdx,
			regularOptCount: regCount,
		}
	}
	return false, agyVisualPrompt{}
}

func stripVisibleAgyRowCursor(line string) (string, bool) {
	if m := agyview.OptionRow.FindStringSubmatchIndex(line); m != nil && m[2] >= 0 && m[3] > m[2] {
		return line[:m[2]] + " " + line[m[3]:], true
	}
	return line, false
}

// parseAgyHistoryOptionRow recognizes numbered option rows in scrollback
// history across all 5 cursor markers (❯, ›, >, ▶, ▸) (R15 P1-4).
func parseAgyHistoryOptionRow(line string) (idx, cursorStart, cursorEnd int, ok bool) {
	m := agyHistoryOptionRowRe.FindStringSubmatchIndex(line)
	if m == nil {
		return 0, -1, -1, false
	}
	n, err := strconv.Atoi(line[m[4]:m[5]])
	if err != nil || n < 1 {
		return 0, -1, -1, false
	}
	return n, m[2], m[3], true
}

func isAgyOptionBlockBoundary(trim string) bool {
	if trim == "" || trim == "Question" || agyMultiHeaderRe.MatchString(trim) ||
		strings.Contains(trim, "↑/↓ Navigate") || strings.HasPrefix(trim, "esc to cancel") {
		return true
	}
	return strings.HasPrefix(trim, "─") && strings.Trim(trim, "─") == ""
}

func agyHistoryPrefixLen(screenLines, expandedLines []string) int {
	if len(expandedLines) <= len(screenLines) || len(screenLines) == 0 {
		return 0
	}
	suffix := 0
	for suffix < len(screenLines) && suffix < len(expandedLines) &&
		expandedLines[len(expandedLines)-1-suffix] == screenLines[len(screenLines)-1-suffix] {
		suffix++
	}
	if suffix == 0 {
		return 0
	}
	return len(expandedLines) - suffix
}

// sanitizeAgyExpandedHistory normalizes stale leading cursor markers in the
// scrollback prefix ONLY (across all 5 markers ❯, ›, >, ▶, ▸; never modifying
// visible screenLines):
//   - when visible rows already have a live cursor, strip every history cursor
//     to a space so continuous heading/option recovery succeeds;
//   - when visible rows have no cursor, keep only the last historical cursor
//     (normalizing ▶/▸ to > so parser selection count stays 1) while live Cursor
//     still comes strictly from visible screenLines (-1) (R14 P1-E / R15 P1-4).
func sanitizeAgyExpandedHistory(screenLines, expandedLines []string) []string {
	histLen := agyHistoryPrefixLen(screenLines, expandedLines)
	if histLen <= 0 {
		return expandedLines
	}
	visibleHasCursor := false
	for _, line := range expandedLines[histLen:] {
		if _, has := stripVisibleAgyRowCursor(line); has {
			visibleHasCursor = true
			break
		}
	}
	type histCursor struct {
		lineIdx int
		start   int
		end     int
	}
	var histCursors []histCursor
	for i := 0; i < histLen; i++ {
		if _, cs, ce, ok := parseAgyHistoryOptionRow(expandedLines[i]); ok && cs >= 0 && ce > cs {
			histCursors = append(histCursors, histCursor{lineIdx: i, start: cs, end: ce})
		}
	}
	if len(histCursors) == 0 {
		return expandedLines
	}
	out := append([]string(nil), expandedLines...)
	stripEnd := len(histCursors)
	if !visibleHasCursor {
		last := histCursors[stripEnd-1]
		// Normalize ▶/▸ to > on the single retained history cursor so standard
		// OptionRow recovery succeeds while live Cursor stays -1.
		if marker := out[last.lineIdx][last.start:last.end]; marker == "▶" || marker == "▸" {
			out[last.lineIdx] = out[last.lineIdx][:last.start] + ">" + out[last.lineIdx][last.end:]
		}
		stripEnd--
	}
	for _, hc := range histCursors[:stripEnd] {
		out[hc.lineIdx] = out[hc.lineIdx][:hc.start] + " " + out[hc.lineIdx][hc.end:]
	}
	return out
}

// agyHistoryHasContiguousPriorOption reports whether the scrollback prefix
// immediately above visible screenLines contains the contiguous preceding
// option (firstVisibleOpt - 1) without crossing a blank line or prompt boundary
// (unified with agyview/trimAgyContiguousOptions, R15 P1-4 / P2-2).
func agyHistoryHasContiguousPriorOption(screenLines, expandedLines []string, firstVisibleOpt int) bool {
	if firstVisibleOpt <= 1 {
		return false
	}
	histLen := agyHistoryPrefixLen(screenLines, expandedLines)
	if histLen <= 0 {
		return false
	}
	// If visible rows themselves begin with a blank line or boundary before
	// firstVisibleOpt, the option block does not abut scrollback.
	foundFirst := false
	for _, line := range screenLines {
		t := strings.TrimSpace(line)
		if isAgyOptionBlockBoundary(t) {
			return false
		}
		if row := agyview.OptionRow.FindStringSubmatch(line); row != nil {
			if n, err := strconv.Atoi(row[2]); err == nil && n == firstVisibleOpt {
				foundFirst = true
				break
			}
			return false
		}
		if row := agyMultiCheckFirstRow.FindStringSubmatch(line); row != nil {
			if n, err := strconv.Atoi(row[1]); err == nil && n == firstVisibleOpt {
				foundFirst = true
				break
			}
			return false
		}
	}
	if !foundFirst {
		return false
	}
	want := firstVisibleOpt - 1
	for i := histLen - 1; i >= 0; i-- {
		t := strings.TrimSpace(expandedLines[i])
		if isAgyOptionBlockBoundary(t) {
			return false
		}
		if idx, _, _, ok := parseAgyHistoryOptionRow(expandedLines[i]); ok {
			return idx == want
		}
		if row := agyMultiCheckFirstRow.FindStringSubmatch(expandedLines[i]); row != nil {
			n, err := strconv.Atoi(row[1])
			return err == nil && n == want
		}
		// Wrapped continuation line of the preceding option (indented or
		// column-0 prose, matching agyview/tail.go): keep scanning upward until
		// blank line, prompt boundary, or option row.
	}
	return false
}

// extractVisibleAgyLiveState reads ONLY visible screenLines to recover live
// cursor position (0-based, or -1 if off-screen), whether an option row exists
// on screen, and live Write-in editor text — never trusting history rows for
// cursor or editor contents (R16 P2-1).
func extractVisibleAgyLiveState(screenLines []string, totalItems int, wantEditor bool) (cursor int, textVal string, ok bool) {
	cursor = -1
	selected := 0
	optRows := 0
	limit := len(screenLines)
	if wantEditor {
		footerIdx := -1
		for i := len(screenLines) - 1; i >= 0; i-- {
			t := strings.TrimSpace(screenLines[i])
			if (t == "enter Submit · esc Back" || t == "enter Submit All · esc Back") && agyview.Tail(screenLines[i+1:]) {
				footerIdx = i
				break
			}
		}
		if footerIdx < 0 {
			return -1, "", false
		}
		yourAnswerIdx := -1
		for i := footerIdx - 1; i >= 0; i-- {
			if !strings.HasPrefix(screenLines[i], " ") && !strings.HasPrefix(screenLines[i], "\t") && strings.TrimSpace(screenLines[i]) == "Your answer:" {
				yourAnswerIdx = i
				break
			}
		}
		if yourAnswerIdx < 0 {
			return -1, "", false
		}
		var b strings.Builder
		for _, line := range screenLines[yourAnswerIdx+1 : footerIdx] {
			b.WriteString(strings.TrimSpace(line))
			b.WriteByte('\n')
		}
		textVal = b.String()
		limit = yourAnswerIdx
	}
	for _, line := range screenLines[:limit] {
		row := agyview.OptionRow.FindStringSubmatch(line)
		if row == nil {
			continue
		}
		n, err := strconv.Atoi(row[2])
		if err != nil || n < 1 || (totalItems > 0 && n > totalItems) {
			continue
		}
		optRows++
		if row[1] != "" {
			selected++
			cursor = n - 1
		}
	}
	if selected > 1 {
		return -1, "", false
	}
	if !wantEditor && optRows == 0 {
		return -1, "", false
	}
	if wantEditor && cursor >= 0 && totalItems > 0 && cursor != totalItems-1 {
		return -1, "", false
	}
	return cursor, textVal, true
}

// parseAgyPromptFromSnapshot is the shared agy prompt parser for decision
// scanning (readScreenPromptObserved) and pre-write answer re-checks
// (parseLiveAgyPromptForPane). Whenever visible screenLines are top-clipped
// (empty body, leading options clipped, leading wrapped continuation line of
// option 1, or 0-option Write-in), it recovers continuous heading and regular
// options from sanitized expandedLines while ALWAYS preserving live cursor,
// editor text, and transcript-only requirement strictly from visible
// screenLines (P1-4 / P1-D / P1-E / R16 P2-1).
func parseAgyPromptFromSnapshot(visible, screenLines, expandedLines []string) *screenprompt.Prompt {
	footer := strings.ToLower(strings.Join(visible, " "))
	hasFooter := strings.Contains(footer, "↑/↓ navigate") || strings.Contains(footer, "esc back")
	direct := screenprompt.Parse("agy", screenLines)
	transcriptRequired := direct == nil || direct.AgyTranscriptOnly
	current := direct
	if current == nil && hasFooter {
		current = screenprompt.ParseAgyTranscriptCandidate(screenLines)
	}
	if current == nil {
		// R16 P2-1: when visible screenLines starts on a wrapped continuation
		// line of a preceding option (e.g. "補足" / "    詳細説明" above "> 2. 保留"),
		// visible-only parsing fails (optStart != 0), yet sanitized history
		// recovers the contiguous option block. Apply live cursor/text strictly
		// from visible screenLines and force AgyTranscriptOnly = true.
		histLen := agyHistoryPrefixLen(screenLines, expandedLines)
		if !hasFooter || histLen <= 0 {
			return nil
		}
		sanitized := sanitizeAgyExpandedHistory(screenLines, expandedLines)
		optBlock, hasOptBlock := trimAgyContiguousOptions(sanitized)
		// Intersect the active contiguous option block with the visible suffix
		// of expandedLines so a stale cursor above a blank line inside visible
		// rows can NEVER be picked up as the current prompt's cursor (R17 P1-D).
		visSuffix := len(expandedLines) - histLen
		visBlockSlice := func(block []string) []string {
			overlap := min(len(block), visSuffix)
			return screenLines[len(screenLines)-overlap:]
		}
		expanded := screenprompt.Parse("agy", sanitized)
		if expanded != nil && expanded.AgyQuestion && !expanded.Truncated && hasOptBlock {
			visCursor, visText, ok := extractVisibleAgyLiveState(visBlockSlice(optBlock), len(expanded.Items), expanded.TextOpen)
			if !ok {
				return nil
			}
			expanded.Cursor = visCursor
			if expanded.TextOpen {
				expanded.TextValue = visText
			}
			expanded.AgyTranscriptOnly = true
			return expanded
		}
		// Without a full "Question X/Y:" header, never promote unanchored
		// history prose into a heading: parse ONLY the contiguous option block.
		if !hasOptBlock {
			return nil
		}
		expanded = screenprompt.ParseAgyTranscriptCandidate(optBlock)
		if expanded == nil || !expanded.AgyQuestion || len(expanded.Params.Options) == 0 {
			return nil
		}
		visCursor, visText, ok := extractVisibleAgyLiveState(visBlockSlice(optBlock), len(expanded.Items), expanded.TextOpen)
		if !ok {
			return nil
		}
		expanded.Cursor = visCursor
		if expanded.TextOpen {
			expanded.TextValue = visText
		}
		expanded.AgyTranscriptOnly = true
		return expanded
	}
	needsExpand := current.Truncated || current.AgyTranscriptOnly || current.AgyFirstOption > 1 ||
		len(current.Params.Options) == 0
	if needsExpand && hasFooter {
		sanitized := sanitizeAgyExpandedHistory(screenLines, expandedLines)
		expanded := screenprompt.Parse("agy", sanitized)
		if expanded == nil {
			expanded = screenprompt.ParseAgyTranscriptCandidate(sanitized)
		}
		if expanded == nil {
			if optBlock, ok := trimAgyContiguousOptions(sanitized); ok {
				expanded = screenprompt.ParseAgyTranscriptCandidate(optBlock)
			}
		}
		if expanded != nil && expanded.AgyQuestion &&
			expanded.TextOpen == current.TextOpen &&
			len(expanded.Items) == len(current.Items) &&
			expanded.TextID == current.TextID &&
			agyPromptOptionsAgree(current, expanded) {
			if !expanded.Truncated {
				expanded.Cursor = current.Cursor
				expanded.TextValue = current.TextValue
				if transcriptRequired {
					expanded.AgyTranscriptOnly = true
				}
				return expanded
			}
			// Never promote unanchored history prose (e.g. prior shell output)
			// into a non-transcript heading; recover ONLY continuous leading
			// options while keeping current's Truncated/AgyTranscriptOnly/Title/
			// Body/Cursor/TextValue intact.
			if len(expanded.Params.Options) > len(current.Params.Options) {
				merged := *current
				merged.Params.Options = append([]api.DecisionOption(nil), expanded.Params.Options...)
				merged.AgyFirstOption = expanded.AgyFirstOption
				if transcriptRequired {
					merged.AgyTranscriptOnly = true
				}
				return &merged
			}
		}
		if current.AgyFirstOption > 1 && agyHistoryHasContiguousPriorOption(screenLines, expandedLines, current.AgyFirstOption) {
			return nil
		}
	}
	return current
}

func agyPromptOptionsAgree(visiblePrompt, expandedPrompt *screenprompt.Prompt) bool {
	if len(visiblePrompt.Params.Options) == 0 {
		return len(expandedPrompt.Params.Options) > 0
	}
	expByID := make(map[string]string, len(expandedPrompt.Params.Options))
	for _, o := range expandedPrompt.Params.Options {
		expByID[o.ID] = screenprompt.NormalizeAgyExactText(o.Label)
	}
	for _, vo := range visiblePrompt.Params.Options {
		want, ok := expByID[vo.ID]
		if !ok || want != screenprompt.NormalizeAgyExactText(vo.Label) {
			return false
		}
	}
	return true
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

// trimAgyContiguousOptions strips unanchored scrollback prose above the active
// contiguous numbered option block, anchored strictly to the active bottom
// footer and using the EXACT same boundary & continuation rules as
// agyview/tail.go (blank line or prompt boundary stops the block; wrapped
// column-0 or indented continuation lines within an option do not drop option 1)
// (R15 P1-5 / P2-2).
func trimAgyContiguousOptions(lines []string) ([]string, bool) {
	if len(lines) == 0 {
		return nil, false
	}
	footerIdx := -1
	isEditor := false
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		editorFooter := t == "enter Submit · esc Back" || t == "enter Submit All · esc Back"
		choiceFooter := strings.Contains(t, "↑/↓ Navigate") && strings.Contains(t, "enter ")
		multiFooter := strings.Contains(t, "Toggle") && strings.Contains(t, "Navigate")
		if (editorFooter || choiceFooter || multiFooter) && agyview.Tail(lines[i+1:]) {
			footerIdx = i
			isEditor = editorFooter
			break
		}
	}
	if footerIdx < 0 {
		return nil, false
	}
	limit := footerIdx
	if isEditor {
		for i := footerIdx - 1; i >= 0; i-- {
			if !strings.HasPrefix(lines[i], " ") && !strings.HasPrefix(lines[i], "\t") && strings.TrimSpace(lines[i]) == "Your answer:" {
				limit = i
				break
			}
		}
	}
	start := -1
	expected := -1
	for i := limit - 1; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if t == "" {
			if start >= 0 {
				break
			}
			continue
		}
		if isAgyOptionBlockBoundary(t) {
			break
		}
		idx := 0
		if n, _, _, ok := parseAgyHistoryOptionRow(lines[i]); ok {
			idx = n
		} else if row := agyMultiCheckFirstRow.FindStringSubmatch(lines[i]); row != nil {
			idx, _ = strconv.Atoi(row[1])
		}
		if idx >= 1 {
			if expected >= 0 && idx != expected {
				break
			}
			start = i
			expected = idx - 1
			if idx == 1 {
				break
			}
			continue
		}
		// Inside the option block (between options), allow wrapped continuation
		// lines (including column-0 wrapped lines like agyview/tail.go) until a
		// blank line, boundary, or option row is reached; before the first option
		// row is found, only indented wrapped continuation lines (multi-select
		// last option continuation) are tolerated.
		if start < 0 && !strings.HasPrefix(lines[i], " ") && !strings.HasPrefix(lines[i], "\t") {
			break
		}
	}
	if start < 0 {
		return nil, false
	}
	return lines[start:], true
}

// agySelectAskLines separates mail blocking (hasAsk) from transcript-matchable
// line selection (P1-1 / P1-4 / P1-E / P1-5 / P2-B / P2-2): the returned slice
// and the signature used to compare/adopt it are ALWAYS produced from the EXACT
// same slice so trimming can never drop recovered options.
func agySelectAskLines(screenLines, expandedLines []string) ([]string, bool) {
	sanitized := sanitizeAgyExpandedHistory(screenLines, expandedLines)
	analyzeExpanded := func() ([]string, agyVisualPrompt, bool) {
		if expMatch, expVis := agyAnalyzeLines(sanitized); expMatch {
			if expVis.hasHeader {
				return sanitized, expVis, true
			}
			if trimmed, ok := trimAgyContiguousOptions(sanitized); ok {
				if trimMatch, trimVis := agyAnalyzeLines(trimmed); trimMatch && len(trimVis.options) >= len(expVis.options) {
					return trimmed, trimVis, true
				}
			}
			return nil, agyVisualPrompt{}, false
		}
		if trimmed, ok := trimAgyContiguousOptions(sanitized); ok {
			if trimMatch, trimVis := agyAnalyzeLines(trimmed); trimMatch {
				return trimmed, trimVis, true
			}
		}
		return nil, agyVisualPrompt{}, false
	}
	if scrMatch, scrVis := agyAnalyzeLines(screenLines); scrMatch {
		if scrVis.clipped() {
			if expLines, expVis, ok := analyzeExpanded(); ok &&
				agyVisualCompatible(scrVis, expVis) && agyVisualMoreComplete(scrVis, expVis) {
				return expLines, true
			}
			if scrVis.minOptIdx > 1 && agyHistoryHasContiguousPriorOption(screenLines, expandedLines, scrVis.minOptIdx) {
				return sanitized, true
			}
		}
		return screenLines, true
	}
	if agyLinesHaveAsk(screenLines) {
		if expLines, _, ok := analyzeExpanded(); ok {
			return expLines, true
		}
		return screenLines, true
	}
	if agyLinesHaveAsk(sanitized) {
		return sanitized, true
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

// agyAskVisualSignature returns the structured question-and-options-only visual
// representation of lines (P1-1 / P1-3).
func agyAskVisualSignature(lines []string) agyVisualPrompt {
	_, vis := agyAnalyzeLines(lines)
	return vis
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
	if pane == nil {
		return false, nil, time.Time{}, 0, ""
	}
	sn, _, _, screenLines, expandedLines, rev, capturedAt := pane.ReadScreenPromptSnapshotWithStateIf(func(sn runtime.Snapshot) bool {
		return s.screenPromptAgent(pid, sn) == "agy"
	})
	if sn.Dead || s.screenPromptAgent(pid, sn) != "agy" {
		return false, nil, time.Time{}, 0, ""
	}
	if askLines, ok := agySelectAskLines(screenLines, expandedLines); ok {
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

func (st *agyMailPaneState) clearAskStateLocked() {
	// Freeze boundaryBeforeRev and frozenFooters ONLY on the active -> inactive
	// transition so repeated scans of the same non-ask screen never overwrite
	// frozenFooters (or post-clear late footers) with nil (R33 P1-1).
	if !st.screenAskActive {
		return
	}
	if st.recRecordedBasis.key != "" && st.recRecordedBasis.episode == st.screenAskEpisode && st.recRecordedBasis.rev != 0 {
		if b := st.computeBoundaryBeforeRevLocked(st.screenAskEpisode, st.recRecordedBasis.rev, st.recRecordedBasis.visual); b > st.recRecordedBasis.boundaryBeforeRev {
			st.recRecordedBasis.boundaryBeforeRev = b
		}
		// Preserve section footers (including confirmed pure-other-session A
		// footers) on recRecordedBasis across clear (R35 Pillar 3).
		st.recRecordedBasis.sectionFooters = mergeFooterListsLocked(
			st.recRecordedBasis.sectionFooters,
			st.collectSectionFootersLocked(st.screenAskEpisode, st.recRecordedBasis.rev, st.recRecordedBasis.visual),
		)
	}
	// Persist same-section inherited visual & footer sources onto every visual
	// revFloor observed in this episode BEFORE wiping episodeObs so post-clear
	// same-rev retries retain cross-rev constraints even if FD lookup or
	// transcript read failed before clear (R35 Pillar 4-1).
	for _, o := range st.episodeObs {
		if o.episode == st.screenAskEpisode && !o.isFooter && o.visual.valid() && o.rev != 0 {
			st.syncRevFloorInheritedForSectionLocked(st.screenAskEpisode, o.rev, o.visual)
		}
	}
	if st.recActiveQuestionID != 0 && st.recActiveRev != 0 && st.recActiveVisual.valid() {
		if b := st.computeBoundaryBeforeRevLocked(st.screenAskEpisode, st.recActiveRev, st.recActiveVisual); b > st.recActiveBoundaryBeforeRev {
			st.recActiveBoundaryBeforeRev = b
		}
		if qs := st.questionStates[st.recActiveQuestionID]; qs != nil && qs.episode == st.screenAskEpisode {
			qs.frozenFooters = mergeFooterListsLocked(qs.frozenFooters, st.collectSectionFootersLocked(st.screenAskEpisode, st.recActiveRev, st.recActiveVisual))
			if st.episodeObsOverflow && !qs.overflowed {
				qs.overflowed = true
				qs.gen++
			}
		}
	}
	for i := range st.recPendingQueue {
		job := &st.recPendingQueue[i]
		if job.episode != st.screenAskEpisode || job.rev == 0 {
			continue
		}
		pVis := job.strongVisual
		if !pVis.valid() {
			pVis = job.visual
		}
		if !pVis.valid() {
			continue
		}
		if b := st.computeBoundaryBeforeRevLocked(st.screenAskEpisode, job.rev, pVis); b > job.boundaryBeforeRev {
			job.boundaryBeforeRev = b
		}
		if job.questionID != 0 {
			if qs := st.questionStates[job.questionID]; qs != nil && qs.episode == st.screenAskEpisode {
				qs.frozenFooters = mergeFooterListsLocked(qs.frozenFooters, st.collectSectionFootersLocked(st.screenAskEpisode, job.rev, pVis))
				if st.episodeObsOverflow && !qs.overflowed {
					qs.overflowed = true
					qs.gen++
				}
			}
		}
	}
	st.screenAskActive = false
	st.screenAskSess = ""
	st.screenAskSessFirstAt = time.Time{}
	st.screenAskVisual = agyVisualPrompt{}
	st.pending = agyPendingObservation{}
	st.episodeObs = nil
	st.episodeObsOverflow = false
}

func (s *Server) agyObsSeq(pid int) uint64 {
	s.mailAgyMu.Lock()
	st := s.mailAgyCaches[pid]
	s.mailAgyMu.Unlock()
	if st == nil {
		return 0
	}
	st.recMu.Lock()
	seq := st.obsSeq
	st.recMu.Unlock()
	return seq
}

func (st *agyMailPaneState) hasNewerTrackedTargetLocked(episode, rev uint64) bool {
	if st.recActiveEpisode == episode && st.recActiveRev > rev {
		return true
	}
	for i := range st.recPendingQueue {
		if st.recPendingQueue[i].episode == episode && st.recPendingQueue[i].rev > rev {
			return true
		}
	}
	return false
}

func agySameHintGroup(aAllow bool, aHints []string, bAllow bool, bHints []string) bool {
	if aAllow != bAllow || len(aHints) != len(bHints) {
		return false
	}
	for _, h := range aHints {
		if !slices.Contains(bHints, h) {
			return false
		}
	}
	return true
}

func agyJobsEquivalentCandidate(a, b agyPendingRecordJob) bool {
	if a.episode != b.episode || !agySameHintGroup(a.allowAnyHint, a.allowedHints, b.allowAnyHint, b.allowedHints) {
		return false
	}
	// Never treat two jobs from distinct question groups (e.g. section X vs Z
	// separated by Y) as redundant merely because their raw frames look alike
	// (R39 Product P2-1).
	if a.questionID != 0 && b.questionID != 0 {
		return a.questionID == b.questionID
	}
	if a.questionID != 0 || b.questionID != 0 {
		return false
	}
	return a.matchable && b.matchable && agyParsedScreensEquivalent(a.lines, b.lines)
}

func (st *agyMailPaneState) evictOnePendingJobLocked(incoming agyPendingRecordJob) {
	if len(st.recPendingQueue) == 0 {
		return
	}
	evictIdx := -1
	// 1. Prefer evicting the oldest non-matchable job.
	for i := range st.recPendingQueue {
		if !st.recPendingQueue[i].matchable {
			evictIdx = i
			break
		}
	}
	// 2. Next, prefer evicting the oldest rev among redundant jobs sharing BOTH
	//    the same hint group AND the same questionID or parsed matching screen
	//    (e.g. repeated task-count updates on Q2), preserving a unique distinct
	//    question candidate such as Q1 (R38 Product P2-2).
	if evictIdx < 0 {
		var bestRev uint64
		for i := range st.recPendingQueue {
			ji := st.recPendingQueue[i]
			redundant := agyJobsEquivalentCandidate(ji, incoming)
			if !redundant {
				for j := range st.recPendingQueue {
					if i == j {
						continue
					}
					if agyJobsEquivalentCandidate(ji, st.recPendingQueue[j]) {
						redundant = true
						break
					}
				}
			}
			if redundant && (evictIdx < 0 || ji.rev < bestRev) {
				evictIdx = i
				bestRev = ji.rev
			}
		}
	}
	// 3. Next, prefer evicting the oldest rev among jobs sharing the same hint
	//    group (either matching incoming's hints or duplicated in the queue),
	//    preserving independent matchable screens with distinct hints (R37 Pillar 1).
	if evictIdx < 0 {
		var bestRev uint64
		for i := range st.recPendingQueue {
			ji := st.recPendingQueue[i]
			shared := agySameHintGroup(ji.allowAnyHint, ji.allowedHints, incoming.allowAnyHint, incoming.allowedHints)
			if !shared {
				for j := range st.recPendingQueue {
					if i == j {
						continue
					}
					jj := st.recPendingQueue[j]
					if agySameHintGroup(ji.allowAnyHint, ji.allowedHints, jj.allowAnyHint, jj.allowedHints) {
						shared = true
						break
					}
				}
			}
			if shared && (evictIdx < 0 || ji.rev < bestRev) {
				evictIdx = i
				bestRev = ji.rev
			}
		}
	}
	// 4. Fallback: evict the oldest job.
	if evictIdx < 0 {
		evictIdx = 0
	}
	copy(st.recPendingQueue[evictIdx:], st.recPendingQueue[evictIdx+1:])
	st.recPendingQueue[len(st.recPendingQueue)-1] = agyPendingRecordJob{}
	st.recPendingQueue = st.recPendingQueue[:len(st.recPendingQueue)-1]
}

// noteAgyAskCleared marks that no agy ask is currently visible on pid's screen.
// It acquires ONLY the lightweight memory-only recMu (zero I/O, never st.mu)
// and intentionally preserves any queued recPendingQueue snapshots so a rapid
// Esc right after capture still completes its async recording.
func (s *Server) noteAgyAskCleared(pid int) {
	s.mailAgyMu.Lock()
	st := s.mailAgyCaches[pid]
	s.mailAgyMu.Unlock()
	if st == nil {
		return
	}
	st.recMu.Lock()
	st.clearAskStateLocked()
	st.recMu.Unlock()
}

// noteAgyAskClearedIfUnchanged clears the active ask state ONLY if no newer
// observeVisibleAgyAsk ran since expectedObsSeq was captured (preventing a
// stale pre-cancel non-ask frame from wiping a newly registered prompt, R31 P1-1).
func (s *Server) noteAgyAskClearedIfUnchanged(pid int, expectedObsSeq uint64) {
	s.mailAgyMu.Lock()
	st := s.mailAgyCaches[pid]
	s.mailAgyMu.Unlock()
	if st == nil {
		return
	}
	st.recMu.Lock()
	if st.obsSeq == expectedObsSeq {
		st.clearAskStateLocked()
	}
	st.recMu.Unlock()
}

// observeVisibleAgyAsk is the single entry point for recording visible agy ask
// episodes across mail, decision scanning, and pre-write guards (P1-1..P1-4).
// It acquires ONLY the lightweight memory-only recMu (zero I/O, never st.mu):
//   - A new episode (episode++, firstAt=capturedAt) starts ONLY on a non-ask ->
//     ask transition (!st.screenAskActive), never inheriting a prior episode's
//     recRecordedSess.
//   - While an earlier conversation A is already recorded in this episode
//     (sameEpisodeRecorded):
//   - Same-session early returns never mutate recRecordedRev/recRecordedVisual,
//     and if a genuinely distinct unverified prompt appears (SessionRecord lag
//     for B), its first capture time is pinned in pendingVisualFirstAt without
//     being overwritten by clipped views of the same prompt (P1-1).
//   - Conversation switches require BOTH an OutputRevision advance AND a
//     genuinely distinct structured visual prompt (agyVisualIsDistinct —
//     treating clipped/information-reduced views as the same prompt while
//     recognizing full multi-paragraph Body changes, P1-1 / P1-3).
//   - Before any recording succeeds in the current episode (!sameEpisodeRecorded),
//     screenAskSess is unverified so lagged A -> B updates proceed using the
//     episode's pinned screenAskFirstAt; final race safety against an in-flight
//     A confirmation is enforced at commit time in recordVisibleAgyAskFromLines (P1-2).
//   - A queued transcript-matchable snapshot is never overwritten by an
//     unmatchable footer-only/clipped snapshot in the same episode.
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
	st.obsSeq++
	// Record this rev's own direct observation (and persist any incompatible
	// visual boundary onto revFloors and recRecordedBasis) unconditionally at
	// entry so read failures, unknown FD, or early returns never lose same-rev
	// earliest timestamp/lines/footer metadata/boundaries (R33 C, F / R37 Pillar 2 / R40 Pillar 2-2).
	if capturedRev != 0 {
		st.recordRevFloorLocked(capturedRev, capturedAt, capturedSess, snapVisual, snap, false)
		if snapVisual.valid() {
			st.pruneRevFloorsByBoundaryLocked(capturedRev, snapVisual)
			st.pruneRecordedBasisByBoundaryLocked(capturedRev, snapVisual)
		}
	}
	// Evaluate late arrivals against any prior-episode OR different-questionID
	// in-flight/queued target AND any committed recRecordedBasis regardless of
	// whether a new episode or new questionID has already started
	// (R31 A / R32 3.1, 3.3 / R33 A / R34 Layer-2 P1-3).
	shouldEarlyReturn := false
	if capturedRev != 0 {
		matchedInFlight := false
		earlierInFlight := false
		matchedSameEp := false
		matchedDiffEp := false
		matchedSameEpPastRev := false
		if st.recActiveQuestionID != 0 && st.recActiveRev != 0 &&
			(!st.screenAskActive || st.recActiveEpisode != st.screenAskEpisode || st.pending.questionID != st.recActiveQuestionID) {
			matched, sameEpActive, adjRev, earlier := st.applyLateToTrackedWorkerLocked(
				st.recActiveEpisode, st.recActiveRev, st.recActiveQuestionID, st.recActiveBoundaryBeforeRev,
				st.recActiveVisual, st.recActiveAt,
				capturedRev, capturedSess, snap, snapVisual, capturedAt,
			)
			if matched {
				matchedInFlight = true
				if sameEpActive {
					matchedSameEp = true
					if adjRev {
						matchedSameEpPastRev = true
					}
				} else {
					matchedDiffEp = true
				}
				if earlier {
					earlierInFlight = true
				}
			}
		}
		for i := range st.recPendingQueue {
			job := &st.recPendingQueue[i]
			if job.questionID == 0 || job.rev == 0 {
				continue
			}
			if st.screenAskActive && job.episode == st.screenAskEpisode && st.pending.questionID == job.questionID {
				continue
			}
			pVis := job.strongVisual
			if !pVis.valid() {
				pVis = job.visual
			}
			matched, sameEpPending, adjRev, earlier := st.applyLateToTrackedWorkerLocked(
				job.episode, job.rev, job.questionID, job.boundaryBeforeRev,
				pVis, job.observedAt,
				capturedRev, capturedSess, snap, snapVisual, capturedAt,
			)
			if matched {
				matchedInFlight = true
				if sameEpPending {
					matchedSameEp = true
					if adjRev {
						matchedSameEpPastRev = true
					}
				} else {
					matchedDiffEp = true
				}
				if earlier {
					earlierInFlight = true
				}
			}
		}
		if matchedInFlight && (earlierInFlight || (matchedSameEpPastRev && !matchedDiffEp)) {
			if matchedSameEp && !matchedDiffEp && st.screenAskActive {
				// Record into active episodeObs while preserving any incompatible
				// newer pending question waiting in the worker queue (R34 Layer-2 P1-3).
				st.recordEpisodeObsLocked(st.screenAskEpisode, capturedRev, capturedSess, snapVisual, snap, capturedAt)
				if snapVisual.valid() {
					st.syncRevFloorInheritedForSectionLocked(st.screenAskEpisode, capturedRev, snapVisual)
				}
				if !snapVisual.valid() || !st.pending.compatibleWith(snapVisual) {
					shouldEarlyReturn = true
				}
			} else if earlierInFlight {
				shouldEarlyReturn = true
			}
		}
	}
	if rec := st.recRecordedBasis; capturedRev != 0 && rec.key != "" &&
		(!st.screenAskActive || rec.episode != st.screenAskEpisode) {
		recFloor := st.revFloors[rec.rev]
		effectiveBoundaryBefore := rec.boundaryBeforeRev
		if recFloor != nil && recFloor.boundaryBeforeRev > effectiveBoundaryBefore {
			effectiveBoundaryBefore = recFloor.boundaryBeforeRev
		}
		effectiveBoundaryAfter := rec.boundaryAfterRev
		if recFloor != nil && recFloor.boundaryAfterRev != 0 && (effectiveBoundaryAfter == 0 || recFloor.boundaryAfterRev < effectiveBoundaryAfter) {
			effectiveBoundaryAfter = recFloor.boundaryAfterRev
		}
		separatedBefore := capturedRev < rec.rev && effectiveBoundaryBefore != 0 && capturedRev <= effectiveBoundaryBefore
		separatedAfter := capturedRev > rec.rev && effectiveBoundaryAfter != 0 && capturedRev >= effectiveBoundaryAfter
		sameRev := capturedRev == rec.rev
		inInherited := slices.Contains(rec.inheritedRevs, capturedRev)
		uninheritedAdjacent := capturedRev < rec.rev && !separatedBefore
		sameStepOtherCand := snapVisual.valid() && capturedRev < rec.rev && len(rec.allQuestions) > 0
		if (!separatedBefore && !separatedAfter && (sameRev || inInherited || uninheritedAdjacent)) || sameStepOtherCand {
			revoked := st.checkLateAgainstRecordedLocked(rec.episode, capturedRev, capturedSess, snap, snapVisual, capturedAt)
			if revoked || (sameStepOtherCand && agyVisibleScreenMatchesAnyQuestion(snap, rec.allQuestions)) {
				st.recordRevFloorEpisodeLocked(capturedRev, rec.episode)
				st.revFloorVer++
			}
			earlierPreClear := !capturedAt.IsZero() && !rec.capturedAt.IsZero() && capturedAt.Before(rec.capturedAt)
			if revoked || (earlierPreClear && !separatedBefore && !separatedAfter && (sameRev || inInherited)) {
				shouldEarlyReturn = true
			}
		}
	}
	if shouldEarlyReturn {
		// Never skip post-commit revocation checks on the active episode when
		// returning early after updating an in-flight target (R30 P1-2 / R34 Layer-2 P1-3).
		if st.screenAskActive && st.recRecordedEpisode == st.screenAskEpisode && st.recRecordedSess != "" {
			st.checkLateAgainstRecordedLocked(st.screenAskEpisode, capturedRev, capturedSess, snap, snapVisual, capturedAt)
		}
		st.recMu.Unlock()
		return
	}
	var episode uint64
	var firstAt time.Time
	var firstAtPinned bool
	var pastBoundaryIgnored bool
	if !st.screenAskActive {
		st.screenAskActive = true
		st.screenAskEpisode++
		// Keep screenAskFirstAt strictly for visual frames; footer-only
		// timestamps are owned exclusively by episodeObs / frozenFooters and
		// evaluated per conversation in episodeFooterFirstAtForSessionLocked
		// (R35 Pillar 1-1: prevents a leading pure-A footer from pinning B).
		if snapVisual.valid() {
			st.screenAskFirstAt = capturedAt
			if f := st.revFloors[capturedRev]; f != nil && !f.earliestAt.IsZero() {
				st.screenAskFirstAt = agyMinNonZeroTime(st.screenAskFirstAt, f.earliestAt)
			}
		} else {
			st.screenAskFirstAt = time.Time{}
		}
		st.screenAskRev = capturedRev
		st.screenAskVisual = snapVisual
		st.screenAskSess = capturedSess
		st.screenAskSessFirstAt = time.Time{}
		st.gcInactiveEpisodesLocked()
		st.pending = agyPendingObservation{}
		st.episodeObs = nil
		st.episodeObsOverflow = false
		episode = st.screenAskEpisode
		st.recordRevFloorEpisodeLocked(capturedRev, episode)
		st.mergePendingAndNotifySplitLocked(episode, capturedRev, capturedSess, snapVisual, snap, capturedAt)
		st.recordEpisodeObsLocked(episode, capturedRev, capturedSess, snapVisual, snap, capturedAt)
		if snapVisual.valid() {
			st.syncRevFloorInheritedForSectionLocked(episode, capturedRev, snapVisual)
		}
		firstAt = st.screenAskFirstAt
	} else {
		episode = st.screenAskEpisode
		st.recordRevFloorEpisodeLocked(capturedRev, episode)
		sameEpisodeRecorded := st.recRecordedEpisode == episode && st.recRecordedSess != ""
		if sameEpisodeRecorded {
			// Evaluate late-arriving captures against the committed basis
			// purely under recMu (zero st.mu blocking), revoking recRevokedKeys
			// and marking rec.questionID revoked if either timestamp or
			// option constraints fail (R30 P1-1..P1-5 / P2-3 / R31).
			if st.checkLateAgainstRecordedLocked(episode, capturedRev, capturedSess, snap, snapVisual, capturedAt) {
				if capturedRev != st.recRecordedRev {
					st.recordEpisodeObsLocked(episode, capturedRev, capturedSess, snapVisual, snap, capturedAt)
					if snapVisual.valid() {
						st.syncRevFloorInheritedForSectionLocked(episode, capturedRev, snapVisual)
					}
				}
				st.recMu.Unlock()
				return
			}
			// Already recorded for this exact (episode, session): never mutate
			// recRecordedRev/recRecordedVisual, but pin the first observation
			// time and strongest source lines of any genuinely distinct
			// unverified prompt (SessionRecord lag for conversation B), and
			// record any new-rev observation into episodeObs so a subsequent
			// distinct redraw (A ~ t1 ~ t2, A !~ t2) inherits t1's earliest
			// timestamp and candidate constraints (P1-1 / R17 P1-E / R18 P1-2 / R26 P1).
			// For footer-only frames (!snapVisual.valid()) on a new rev, fall
			// through to launch the lightweight live-FD attribution worker
			// without granting any mail release authority (R33 P1-2).
			if capturedSess == "" || st.recRecordedSess == capturedSess {
				if capturedRev != st.recRecordedRev {
					var obsChanged bool
					if agyVisualIsDistinct(st.recRecordedVisual, snapVisual) {
						st.mergePendingAndNotifySplitLocked(episode, capturedRev, capturedSess, snapVisual, snap, capturedAt)
						laggedAt := capturedAt
						if st.pending.episode == episode && st.pending.visual.valid() && !st.pending.firstAt.IsZero() {
							laggedAt = st.pending.firstAt
						}
						// Retain bounded lagged switch observations with their
						// lines and recorded-A match status for deferred
						// step-level evaluation in recordVisibleAgyAskFromLines
						// without baking A's own Q2 into screenAskSessFirstAt
						// (R40 Product P1-1 / P1-2 / P2-1).
						st.recordLaggedSwitchObsLocked(episode, capturedRev, laggedAt, snapVisual, snap)
						obsChanged = st.recordEpisodeObsLocked(episode, capturedRev, capturedSess, snapVisual, snap, capturedAt)
						if snapVisual.valid() {
							st.syncRevFloorInheritedForSectionLocked(episode, capturedRev, snapVisual)
						}
					} else {
						obsChanged = st.observeRecordedCompatLocked(episode, capturedRev, capturedSess, snapVisual, snap, capturedAt)
						if snapVisual.valid() {
							st.syncRevFloorInheritedForSectionLocked(episode, capturedRev, snapVisual)
						}
					}
					if !snapVisual.valid() {
						// Avoid relaunching live-FD attribution on unchanged rescans of
						// an already live-confirmed footer rev (R34 §5).
						if !obsChanged && st.episodeFooterLiveConfirmedLocked(episode, capturedRev) {
							st.recMu.Unlock()
							return
						}
						firstAt = st.screenAskFirstAt
						goto enqueueWorker
					}
				}
				st.recMu.Unlock()
				return
			}
			// Conversation switched within an already-recorded episode without
			// an intervening non-ask screen: require BOTH an OutputRevision
			// advance AND a genuinely distinct structured visual prompt (P1-1 / P1-3).
			// Even when compatible with recorded A, propagate constraints into
			// any already-pending distinct question B and retain new-rev
			// observations in episodeObs (R26 P1 / R27 P1-1).
			if capturedRev == st.recRecordedRev || !agyVisualIsDistinct(st.recRecordedVisual, snapVisual) {
				if capturedRev != st.recRecordedRev {
					obsChanged := st.observeRecordedCompatLocked(episode, capturedRev, capturedSess, snapVisual, snap, capturedAt)
					if snapVisual.valid() {
						st.syncRevFloorInheritedForSectionLocked(episode, capturedRev, snapVisual)
					}
					if !snapVisual.valid() {
						if !obsChanged && st.episodeFooterLiveConfirmedLocked(episode, capturedRev) {
							st.recMu.Unlock()
							return
						}
						firstAt = st.screenAskFirstAt
						goto enqueueWorker
					}
				}
				st.recMu.Unlock()
				return
			}
			pastBoundaryIgnored = st.mergePendingAndNotifySplitLocked(episode, capturedRev, capturedSess, snapVisual, snap, capturedAt)
			if !pastBoundaryIgnored {
				candFirstAt := capturedAt
				if st.pending.episode == episode && st.pending.visual.valid() && !st.pending.firstAt.IsZero() {
					candFirstAt = st.pending.firstAt
				}
				if st.screenAskSess != capturedSess || st.screenAskSessFirstAt.IsZero() {
					st.screenAskSess = capturedSess
					st.screenAskSessFirstAt = candFirstAt
				} else if !candFirstAt.IsZero() && candFirstAt.Before(st.screenAskSessFirstAt) {
					st.screenAskSessFirstAt = candFirstAt
				}
			}
			st.recordEpisodeObsLocked(episode, capturedRev, capturedSess, snapVisual, snap, capturedAt)
			if snapVisual.valid() {
				st.syncRevFloorInheritedForSectionLocked(episode, capturedRev, snapVisual)
			}
			if pastBoundaryIgnored && st.hasNewerTrackedTargetLocked(episode, capturedRev) && len(st.recPendingQueue) >= maxAgyPendingQueue {
				st.recMu.Unlock()
				return
			}
			firstAt = st.screenAskSessFirstAt
			firstAtPinned = true
		} else {
			// No conversation has been confirmed in this episode yet:
			// screenAskSess is an unverified hint, so allow lagged A -> B
			// updates to proceed while pinning the episode's visual-only
			// screenAskFirstAt and keeping the strongest compatible observation
			// across re-scans (R18 P1-2 / R35 Pillar 1-1).
			// Footer-only captures are stored chronologically in episodeObs
			// without polluting screenAskFirstAt or st.pending.firstAt.
			if capturedSess != "" && (snapVisual.valid() || st.screenAskSess == "") {
				st.screenAskSess = capturedSess
			}
			pastBoundaryIgnored = st.mergePendingAndNotifySplitLocked(episode, capturedRev, capturedSess, snapVisual, snap, capturedAt)
			if snapVisual.valid() && !pastBoundaryIgnored {
				if !capturedAt.IsZero() && (st.screenAskFirstAt.IsZero() || capturedAt.Before(st.screenAskFirstAt)) {
					st.screenAskFirstAt = capturedAt
				}
				if f := st.revFloors[capturedRev]; f != nil && !f.earliestAt.IsZero() {
					st.screenAskFirstAt = agyMinNonZeroTime(st.screenAskFirstAt, f.earliestAt)
				}
			}
			obsChanged := st.recordEpisodeObsLocked(episode, capturedRev, capturedSess, snapVisual, snap, capturedAt)
			if snapVisual.valid() {
				st.syncRevFloorInheritedForSectionLocked(episode, capturedRev, snapVisual)
			}
			// Suppress redundant live-FD worker relaunches on unchanged rescans
			// of an already live-confirmed footer rev in unrecorded episodes too
			// (R35 Pillar 1-2 / §4).
			if !snapVisual.valid() && !obsChanged && st.episodeFooterLiveConfirmedLocked(episode, capturedRev) {
				st.recMu.Unlock()
				return
			}
			// Only drop a boundary-rejected older capture when the pending
			// queue is already full; otherwise enqueue it as an independent
			// detached job behind newer tracked targets (R35 Pillar 4-4 /
			// R37 Pillar 1 / R40 Pillar 3).
			if pastBoundaryIgnored && st.hasNewerTrackedTargetLocked(episode, capturedRev) && len(st.recPendingQueue) >= maxAgyPendingQueue {
				st.recMu.Unlock()
				return
			}
			firstAt = st.screenAskFirstAt
		}
	}
enqueueWorker:
	// Preserve any already-queued transcript-matchable snapshot in this episode
	// against:
	//   - ANY footer-only frame (!snapVisual.valid()) in the same episode
	//     regardless of hint session (the footer is already stored fail-closed
	//     in episodeObs and revFloors and grants zero release authority, R34 P2-2);
	//   - an unmatchable clipped/Write-in frame matching an already-queued
	//     matchable job's hint session (or empty hint).
	hasPendingMatchable := false
	samePendingSession := false
	for i := range st.recPendingQueue {
		job := &st.recPendingQueue[i]
		if job.episode != episode || !job.matchable {
			continue
		}
		hasPendingMatchable = true
		if job.allowAnyHint || capturedSess == "" || job.sess == capturedSess || slices.Contains(job.allowedHints, capturedSess) {
			samePendingSession = true
		}
	}
	if hasPendingMatchable && (!snapVisual.valid() || (samePendingSession && !snapMatchable)) {
		st.recMu.Unlock()
		return
	}
	var pendingConstraints [][]string
	var pendingOverflowed bool
	var pendingQuestionID uint64
	var pendingQuestionGen uint64
	obsAt := capturedAt
	strongVis := snapVisual
	strongLines := snap
	if pastBoundaryIgnored && snapVisual.valid() && capturedRev != 0 {
		// This older capture is separated from st.pending by a known boundary:
		// never inherit st.pending's questionID or cross-boundary constraints;
		// build a dedicated boundary-scoped questionState for capturedRev alone
		// while preserving st.pending untouched (R39 Layer-2 P2-1).
		detachedQID := st.detachQuestionStateForRevLocked(0, episode, capturedRev)
		st.recomputeQuestionStateForRevLocked(detachedQID, episode, capturedRev, snapVisual)
		if qs := st.questionStates[detachedQID]; qs != nil {
			pendingQuestionID = detachedQID
			pendingQuestionGen = qs.gen
			pendingConstraints = append([][]string(nil), qs.lines...)
			pendingOverflowed = qs.overflowed
			if !qs.firstAt.IsZero() {
				firstAt = qs.firstAt
				obsAt = agyMinNonZeroTime(obsAt, qs.firstAt)
			}
		}
	} else {
		if st.pending.episode == episode {
			pendingQuestionID = st.pending.questionID
			pendingQuestionGen = st.pending.gen
			pendingOverflowed = st.pending.overflowed
		}
		// Keep the strongest compatible signature (and its source lines for
		// transcript consistency, R16 P1-2 / R17 P1-E / R18 P1-2) and earliest
		// observation time t1 separate from the latest raw frame — consulting BOTH
		// compatible queued items in the same question group AND episode-level
		// pending observation. Never promote a footer-only frame (!snapVisual.valid())
		// to a visual prompt so it always takes the dedicated zero-authority live-FD
		// attribution path (R33 P1-2).
		if snapVisual.valid() {
			for i := range st.recPendingQueue {
				job := &st.recPendingQueue[i]
				if job.episode != episode || !job.strongVisual.valid() {
					continue
				}
				if pendingQuestionID != 0 && job.questionID != 0 && job.questionID != pendingQuestionID {
					continue
				}
				if !agyVisualIsDistinct(job.strongVisual, snapVisual) {
					if agyVisualMoreComplete(strongVis, job.strongVisual) {
						strongVis = job.strongVisual
						strongLines = job.strongLines
					}
					if !job.observedAt.IsZero() && job.observedAt.Before(obsAt) {
						obsAt = job.observedAt
					}
				}
			}
			strongVis, strongLines, obsAt = st.enrichWithPendingStrong(episode, strongVis, strongLines, obsAt)
		}
		if st.pending.episode == episode {
			pendingConstraints = st.pending.constraintLinesFor(strongVis)
		}
	}
	// Bounded FIFO pending queue (R37 Pillar 1):
	//   - Identical (episode, rev) equivalent matchable screen merges hints
	//     in place (deduplicated without an arbitrary 4-hint cap, Layer-2 P2-4);
	//   - Identical (episode, rev) non-matchable frames coalesce in place;
	//   - Distinct rev or distinct question enqueues as an independent FIFO job
	//     without overwriting or leaking hints across revs (Product P2-1).
	mergedIdx := -1
	for i := range st.recPendingQueue {
		job := &st.recPendingQueue[i]
		if job.episode != episode || job.rev != capturedRev {
			continue
		}
		if job.matchable && snapMatchable && agyParsedScreensEquivalent(job.lines, snap) {
			mergedIdx = i
			break
		}
		if !job.matchable && !snapMatchable {
			mergedIdx = i
			break
		}
	}
	if mergedIdx >= 0 {
		job := &st.recPendingQueue[mergedIdx]
		if capturedSess == "" {
			job.allowAnyHint = true
		} else if !slices.Contains(job.allowedHints, capturedSess) {
			job.allowedHints = append(job.allowedHints, capturedSess)
		}
		if job.allowAnyHint {
			job.sess = ""
		} else if len(job.allowedHints) > 0 {
			job.sess = job.allowedHints[0]
		}
		job.lines = snap
		job.matchable = snapMatchable
		job.visual = snapVisual
		if !job.strongVisual.valid() || agyVisualMoreComplete(job.strongVisual, strongVis) {
			job.strongVisual = strongVis
			job.strongLines = strongLines
		}
		job.constraints = pendingConstraints
		job.overflowed = job.overflowed || pendingOverflowed
		if pendingQuestionID != 0 && (job.questionID == 0 || job.questionID == pendingQuestionID) {
			job.questionID = pendingQuestionID
			if pendingQuestionGen > job.questionGen {
				job.questionGen = pendingQuestionGen
			}
		}
		if !firstAt.IsZero() && (job.firstAt.IsZero() || firstAt.Before(job.firstAt)) {
			job.firstAt = firstAt
		}
		if firstAtPinned {
			job.firstAtPinned = true
		}
		if !obsAt.IsZero() && (job.observedAt.IsZero() || obsAt.Before(job.observedAt)) {
			job.observedAt = obsAt
		}
	} else {
		var nextAllowAnyHint bool
		var nextAllowedHints []string
		if capturedSess == "" {
			nextAllowAnyHint = true
		} else {
			nextAllowedHints = []string{capturedSess}
		}
		nextPendingSess := capturedSess
		if nextAllowAnyHint {
			nextPendingSess = ""
		}
		newJob := agyPendingRecordJob{
			lines:         snap,
			matchable:     snapMatchable,
			visual:        snapVisual,
			strongVisual:  strongVis,
			strongLines:   strongLines,
			constraints:   pendingConstraints,
			overflowed:    pendingOverflowed,
			questionID:    pendingQuestionID,
			questionGen:   pendingQuestionGen,
			episode:       episode,
			firstAt:       firstAt,
			firstAtPinned: firstAtPinned,
			observedAt:    obsAt,
			rev:           capturedRev,
			sess:          nextPendingSess,
			allowAnyHint:  nextAllowAnyHint,
			allowedHints:  nextAllowedHints,
		}
		if len(st.recPendingQueue) >= maxAgyPendingQueue {
			st.evictOnePendingJobLocked(newJob)
		}
		st.recPendingQueue = append(st.recPendingQueue, newJob)
	}
	if st.recRunning {
		st.recMu.Unlock()
		return
	}
	st.recRunning = true
	st.recMu.Unlock()
	go func() {
		for {
			st.recMu.Lock()
			if len(st.recPendingQueue) == 0 {
				st.recActiveEpisode = 0
				st.recActiveRev = 0
				st.recActiveQuestionID = 0
				st.recActiveAt = time.Time{}
				st.recActiveVisual = agyVisualPrompt{}
				st.recActiveBoundaryBeforeRev = 0
				st.gcInactiveEpisodesLocked()
				st.recRunning = false
				st.recMu.Unlock()
				return
			}
			st.recActiveEpisode = 0
			st.recActiveRev = 0
			st.recActiveQuestionID = 0
			st.gcInactiveEpisodesLocked()
			job := st.recPendingQueue[0]
			st.recPendingQueue[0] = agyPendingRecordJob{}
			st.recPendingQueue = st.recPendingQueue[1:]
			if len(st.recPendingQueue) == 0 {
				st.recPendingQueue = nil
			}
			activeVis := job.strongVisual
			if !activeVis.valid() {
				activeVis = job.visual
			}
			activeBoundary := job.boundaryBeforeRev
			if st.screenAskActive && st.screenAskEpisode == job.episode && job.rev != 0 && activeVis.valid() {
				if b := st.computeBoundaryBeforeRevLocked(job.episode, job.rev, activeVis); b > activeBoundary {
					activeBoundary = b
				}
			}
			if f := st.revFloors[job.rev]; f != nil && f.boundaryBeforeRev > activeBoundary {
				activeBoundary = f.boundaryBeforeRev
			}
			st.recActiveEpisode = job.episode
			st.recActiveRev = job.rev
			st.recActiveQuestionID = job.questionID
			st.recActiveAt = job.observedAt
			st.recActiveVisual = activeVis
			st.recActiveBoundaryBeforeRev = activeBoundary
			st.recMu.Unlock()

			s.recordVisibleAgyAskFromLines(pid, pane, job.lines, job.visual, job.strongVisual, job.strongLines, job.constraints, job.overflowed, job.questionID, job.questionGen, job.episode, job.firstAt, job.firstAtPinned, job.observedAt, job.rev, job.allowAnyHint, job.allowedHints)
		}
	}()
}

type agyParsedScreen struct {
	parsed   *screenprompt.Prompt
	multiBlk multiSelectAgyBlock
	hasMulti bool
}

func parseAgyScreenOnce(lines []string) agyParsedScreen {
	if len(lines) == 0 {
		return agyParsedScreen{}
	}
	parsed := screenprompt.Parse("agy", lines)
	if parsed == nil {
		parsed = screenprompt.ParseAgyTranscriptCandidate(lines)
	}
	if parsed != nil && parsed.AgyQuestion {
		return agyParsedScreen{parsed: parsed}
	}
	blk, ok := extractMultiSelectAgyBlock(lines)
	return agyParsedScreen{multiBlk: blk, hasMulti: ok}
}

func matchMultiSelectAgyBlockParsed(blk multiSelectAgyBlock, questions []session.AgyQuestion) bool {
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
			} else if !strings.Contains(screenprompt.NormalizeAgyExactText(q.Question), blk.visibleHeading) {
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

func matchAgyParsedScreen(ps agyParsedScreen, questions []session.AgyQuestion) bool {
	if len(questions) == 0 {
		return false
	}
	if ps.parsed != nil && ps.parsed.AgyQuestion {
		// Clipped screen with 0 regular options (only "> N. Write-in...") cannot
		// safely distinguish competing 2-option prompts (P1-D).
		if len(ps.parsed.Params.Options) == 0 {
			return false
		}
		if ps.parsed.TextOpen {
			for i := range questions {
				if matchAgyEditAgainstQuestion(ps.parsed, questions[i]) {
					return true
				}
			}
			return false
		}
		return chooseAgyQuestion(ps.parsed, questions) != nil
	}
	if !ps.hasMulti {
		return false
	}
	return matchMultiSelectAgyBlockParsed(ps.multiBlk, questions)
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
	ps := parseAgyScreenOnce(lines)
	for i := range questions {
		if matchAgyParsedScreen(ps, questions[i:i+1]) {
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
	return matchAgyParsedScreen(parseAgyScreenOnce(lines), questions)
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
	columns := screenprompt.ScreenColumns(lines)
	var revOpts []optEntry
	var contRawLines []string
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
			if len(contRawLines) > 0 {
				var b strings.Builder
				b.WriteString(lbl)
				prev := lines[i]
				for k := len(contRawLines) - 1; k >= 0; k-- {
					nextRaw := contRawLines[k]
					b.WriteString(screenprompt.WrappedSeparator(prev, nextRaw, columns))
					b.WriteString(strings.Trim(nextRaw, " \t"))
					prev = nextRaw
				}
				lbl = b.String()
				contRawLines = nil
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
		// directly above the footer): accumulate raw indented continuation lines
		// and join with the same CJK/ASCII wrap rules as single-choice (P1-5 / R20 P2-3).
		if !strings.HasPrefix(lines[i], " ") {
			break
		}
		contRawLines = append(contRawLines, lines[i])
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
	// header region above optStart (stopping at any rule/tool/boundary line),
	// joining wrapped lines with single-choice CJK/ASCII wrap rules while
	// preserving internal spaces and paragraph breaks (R20 P2-3).
	qIndex, qTotal := 0, 0
	var headerRaw []string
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
			if first := strings.Trim(m[3], " \t"); first != "" {
				headerRaw = append(headerRaw, first)
			}
			for j := i + 1; j < optStart; j++ {
				headerRaw = append(headerRaw, lines[j])
			}
			break
		}
	}
	if qIndex == 0 {
		for j := blockTop; j < optStart; j++ {
			headerRaw = append(headerRaw, lines[j])
		}
	}
	return multiSelectAgyBlock{
		qIndex:         qIndex,
		qTotal:         qTotal,
		visibleHeading: screenprompt.NormalizeAgyExactText(joinMultiSelectHeaderLines(headerRaw, columns)),
		visibleOpts:    visibleOpts,
		writeInIdx:     writeInIdx,
		maxIdx:         maxIdx,
	}, true
}

func joinMultiSelectHeaderLines(rawLines []string, columns int) string {
	var paragraphs []string
	var cur []string
	flush := func() {
		if len(cur) == 0 {
			return
		}
		var b strings.Builder
		for i, line := range cur {
			if i > 0 {
				b.WriteString(screenprompt.WrappedSeparator(cur[i-1], line, columns))
			}
			b.WriteString(strings.Trim(line, " \t"))
		}
		paragraphs = append(paragraphs, b.String())
		cur = nil
	}
	for _, line := range rawLines {
		if strings.Trim(line, " \t") == "" {
			flush()
			continue
		}
		cur = append(cur, line)
	}
	flush()
	return strings.Join(paragraphs, "\n")
}

func agyStringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// agyMatchingQuestionsWithPool parses each distinct snapshot ONCE (avoiding
// N+1 re-parsing) and returns the subset of candidates that simultaneously
// match EVERY non-empty snapshot while ALSO enforcing single-select uniqueness
// against the full step population allQuestions (R19 P1-A / R20 P1 / R31 P2-1,C
// / R32 3.4).
func agyMatchingQuestionsWithPool(allQuestions, candidates []session.AgyQuestion, sets ...[]string) []session.AgyQuestion {
	unique := make([][]string, 0, len(sets))
	for _, lines := range sets {
		if len(lines) == 0 {
			continue
		}
		dup := false
		for _, prev := range unique {
			if agyStringSlicesEqual(prev, lines) {
				dup = true
				break
			}
		}
		if !dup {
			unique = append(unique, lines)
		}
	}
	if len(unique) == 0 || len(allQuestions) == 0 || len(candidates) == 0 {
		return nil
	}
	parsedSet := make([]agyParsedScreen, len(unique))
	for i, lines := range unique {
		ps := parseAgyScreenOnce(lines)
		if !matchAgyParsedScreen(ps, allQuestions) {
			return nil
		}
		parsedSet[i] = ps
	}
	var matched []session.AgyQuestion
	for i := range candidates {
		qSlice := candidates[i : i+1]
		allMatch := true
		for _, ps := range parsedSet {
			if !matchAgyParsedScreen(ps, qSlice) {
				allMatch = false
				break
			}
		}
		if allMatch {
			matched = append(matched, candidates[i])
		}
	}
	return matched
}

func agyMatchingQuestions(questions []session.AgyQuestion, sets ...[]string) []session.AgyQuestion {
	return agyMatchingQuestionsWithPool(questions, questions, sets...)
}

func (s *Server) recordVisibleAgyAskFromLines(pid int, pane *runtime.Pane, snapLines []string, curVisual, curStrongVisual agyVisualPrompt, curStrongLines []string, curConstraints [][]string, curOverflowed bool, curQuestionID, curQuestionGen, episode uint64, firstAt time.Time, firstAtPinned bool, observedAt time.Time, capturedRev uint64, allowAnyHint bool, allowedHints []string) {
	if pane == nil || pane.Snapshot().Dead || !agyLinesHaveAsk(snapLines) {
		return
	}
	if !curStrongVisual.valid() {
		curStrongVisual = curVisual
	}
	if s.agyRecordFDHook != nil {
		s.agyRecordFDHook()
	}
	if !curStrongVisual.valid() {
		// Footer-only capture: attribute live FD sessionID ONLY when the pane's
		// OutputRevision still matches capturedRev both before and after FD lookup
		// so a delayed worker after a screen/conversation switch never misattributes
		// the old footer, while granting zero mail release authority (R32 P1-2 / R33 P1-3, P2-1).
		if capturedRev != 0 && pane.OutputRevision() != capturedRev {
			return
		}
		home, sessionID, _, ok := resolveAgyLiveHomeAndSessionState(pane)
		if !ok || home == "" || sessionID == "" {
			return
		}
		if capturedRev != 0 && pane.OutputRevision() != capturedRev {
			return
		}
		if episode != 0 {
			st := s.mailAgyState(pid)
			st.recMu.Lock()
			st.recordEpisodeFooterLiveSessionLocked(episode, capturedRev, sessionID)
			st.recMu.Unlock()
		}
		return
	}
	home, sessionID, _, ok := resolveAgyLiveHomeAndSessionState(pane)
	if !ok || home == "" || sessionID == "" {
		return
	}
	st := s.mailAgyState(pid)
	hintMatched := allowAnyHint || slices.Contains(allowedHints, sessionID)
	if !hintMatched {
		// Record the live-FD-confirmed (sessionID, rev, visual) in recObserved*
		// even on stored-hint mismatch so a subsequent same-rev switch to B
		// cannot reuse A's screen frame (never grants seenActiveKey, R23 P1-C).
		// Capture priorOther BEFORE updating recObserved* so a newly switched
		// distinct question B preserves its pinnedFirstAt=t1 across retries
		// after the stored hint catches up (R24 P2-A).
		// Also preserve t1 and strongest distinct signature under lagged
		// SessionRecord while this episode is still active (R14 P1-A / R19 P1-B).
		if episode != 0 && curStrongVisual.valid() {
			obs := observedAt
			if obs.IsZero() {
				obs = firstAt
			}
			st.recMu.Lock()
			// Unconditionally record the live-FD-confirmed sessionID on
			// revFloors[capturedRev] BEFORE checking episode-level prior
			// session blocking (R38 Layer-2 P1-2).
			st.recordRevFloorLiveSessionLocked(capturedRev, sessionID, curStrongVisual)
			if !st.agyPriorOtherSessionBlocksLocked(episode, sessionID, capturedRev, curStrongVisual) {
				priorOther := st.hasPriorOtherSessionLocked(episode, sessionID)
				st.recordObservedSessionLocked(episode, sessionID, capturedRev, curStrongVisual)
				if priorOther && !firstAtPinned {
					var qs *agyQuestionGroupState
					if curQuestionID != 0 {
						qs = st.questionStates[curQuestionID]
					}
					refined := agyQuestionFirstAtLimit(qs)
					if st.pending.episode == episode && st.pending.questionID == curQuestionID && st.pending.visual.valid() && !st.pending.firstAt.IsZero() {
						refined = agyMinNonZeroTime(refined, st.pending.firstAt)
					}
					if refined.IsZero() && !observedAt.IsZero() {
						refined = observedAt
					}
					if !refined.IsZero() {
						refinedRev := st.findEarliestRevForQuestionLocked(episode, curQuestionID, capturedRev, refined)
						st.recordEpisodeSessionFirstAtLocked(episode, sessionID, refinedRev, curQuestionID, refined)
						if qs != nil && (qs.pinnedFirstAt.IsZero() || refined.Before(qs.pinnedFirstAt)) {
							qs.pinnedFirstAt = refined
						}
					}
				}
			}
			if st.screenAskActive && st.screenAskEpisode == episode &&
				st.recRecordedEpisode == episode && st.recRecordedSess != "" && st.recRecordedSess != sessionID &&
				capturedRev != st.recRecordedRev && agyVisualIsDistinct(st.recRecordedVisual, curStrongVisual) {
				st.mergePendingObservation(episode, capturedRev, sessionID, curStrongVisual, curStrongLines, obs)
			}
			st.recMu.Unlock()
		}
		return
	}
	if s.agyRecordAfterFDHook != nil {
		s.agyRecordAfterFDHook()
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	var epConstraints [][]string
	var epOverflowed bool
	var epRecomputed bool
	var stepSnap agyStepTimeSnapshot
	var checkedRevFloorVer uint64
	var initOwnBaseAt time.Time
	var initFooterAt time.Time
	var initFloorCombinedAt time.Time
	checkedGen := curQuestionGen
	if episode != 0 {
		// Strict one-way lock order: st.mu -> st.recMu.
		// 1. Unconditionally record live-FD sessionID on revFloors[capturedRev],
		//    then block same-frame / same-rev reuse across a live session switch
		//    (consulting revFloors, recRecorded*, and recObserved*, R22 P1③ / R38 Layer-2 P1-2).
		// 2. Record this live-FD-confirmed (sessionID, rev, visual) in
		//    recObserved* without granting seenActiveKey authority (R22 P1③).
		// 3. Read the latest per-questionID state from st.questionStates (which
		//    survives noteAgyAskCleared, R22 P1②).
		// 4. ONLY when switching to a genuinely distinct new question in a
		//    different session (!firstAtPinned), refine firstAt to B's own t1
		//    and record per-(episode, sessionID) switch start time with its
		//    actual earliest source rev so a 2nd question of B inherits B's
		//    switch time rather than A's episode start while respecting
		//    step-external boundaries (R15 P2-1 / R22 P2① / R38 Product P2-1 /
		//    R40 Pillar 1-2 / R41 Pillar 3-1).
		st.recMu.Lock()
		st.recordRevFloorLiveSessionLocked(capturedRev, sessionID, curStrongVisual)
		if st.agyPriorOtherSessionBlocksLocked(episode, sessionID, capturedRev, curStrongVisual) {
			st.recMu.Unlock()
			return
		}
		priorOther := st.hasPriorOtherSessionLocked(episode, sessionID)
		st.recordObservedSessionLocked(episode, sessionID, capturedRev, curStrongVisual)
		var qs *agyQuestionGroupState
		if curQuestionID != 0 {
			qs = st.questionStates[curQuestionID]
			if qs == nil {
				st.recMu.Unlock()
				return
			}
			epConstraints = append([][]string(nil), qs.lines...)
			epOverflowed = qs.overflowed || qs.revoked
			epRecomputed = qs.recomputed
			checkedGen = qs.gen
		}
		if st.screenAskActive && st.screenAskEpisode == episode && st.episodeObsOverflow {
			epOverflowed = true
		}
		if st.screenAskActive && st.screenAskEpisode == episode && st.pending.episode == episode &&
			(curQuestionID == 0 || st.pending.questionID == curQuestionID) {
			curStrongVisual, curStrongLines, _ = st.enrichWithPendingStrong(episode, curStrongVisual, curStrongLines, time.Time{})
		}
		if qs != nil {
			if qs.recomputed && !qs.recomputedFirstAt.IsZero() {
				initOwnBaseAt = agyMinNonZeroTime(qs.recomputedFirstAt, agyQuestionFirstAtLimit(qs))
			} else {
				initOwnBaseAt = agyQuestionFirstAtLimit(qs)
			}
		}
		if initOwnBaseAt.IsZero() {
			initOwnBaseAt = observedAt
		}
		if priorOther && !firstAtPinned {
			refined := agyQuestionFirstAtLimit(qs)
			if st.pending.episode == episode && st.pending.questionID == curQuestionID && st.pending.visual.valid() && !st.pending.firstAt.IsZero() {
				refined = agyMinNonZeroTime(refined, st.pending.firstAt)
			}
			if refined.IsZero() {
				if !observedAt.IsZero() && (firstAt.IsZero() || observedAt.After(firstAt)) {
					refined = observedAt
				} else {
					refined = firstAt
				}
			}
			firstAt = refined
			if !refined.IsZero() {
				refinedRev := st.findEarliestRevForQuestionLocked(episode, curQuestionID, capturedRev, refined)
				st.recordEpisodeSessionFirstAtLocked(episode, sessionID, refinedRev, curQuestionID, refined)
				if qs != nil && (qs.pinnedFirstAt.IsZero() || refined.Before(qs.pinnedFirstAt)) {
					qs.pinnedFirstAt = refined
				}
			}
		} else if qs != nil {
			qsLimit := agyQuestionFirstAtLimit(qs)
			if qs.recomputed && !qs.recomputedFirstAt.IsZero() {
				firstAt = qs.recomputedFirstAt
			} else if !firstAtPinned && !qs.pinnedFirstAt.IsZero() {
				firstAt = qs.pinnedFirstAt
			} else if !firstAtPinned {
				if sessFirst := st.episodeSessionFirstAtRawLocked(episode, sessionID); !sessFirst.IsZero() {
					// Lift off an earlier session's episode start time to this
					// question's own first observation; same-session earlier
					// revs are enforced post-read by computeSameStepEarliestAt
					// so an intermediate external boundary (e.g. r11 between
					// r10 and fresh r12) cannot leak r10's time onto r12.
					if !qsLimit.IsZero() {
						if firstAt.IsZero() || qsLimit.After(firstAt) {
							firstAt = qsLimit
						}
					} else {
						firstAt = sessFirst
					}
				}
			}
			if !qsLimit.IsZero() && (firstAt.IsZero() || qsLimit.Before(firstAt)) {
				firstAt = qsLimit
			}
		}
		if ft := st.episodeFooterFirstAtForSessionLocked(episode, capturedRev, curStrongVisual, sessionID, qs); !ft.IsZero() {
			initFooterAt = ft
			firstAt = agyMinNonZeroTime(firstAt, ft)
		}
		if floorAt, floorLines, floorOverflow := st.applyRevFloorLocked(capturedRev, sessionID); true {
			if !floorAt.IsZero() {
				initFloorCombinedAt = agyMinNonZeroTime(initFloorCombinedAt, floorAt)
				firstAt = agyMinNonZeroTime(firstAt, floorAt)
			}
			if floorOverflow {
				epOverflowed = true
			}
			epConstraints = append(epConstraints, floorLines...)
		}
		if inhAt, inhLines, inhOverflow := st.applyQuestionInheritedRevFloorsLocked(qs, capturedRev); true {
			if !inhAt.IsZero() {
				initFloorCombinedAt = agyMinNonZeroTime(initFloorCombinedAt, inhAt)
				firstAt = agyMinNonZeroTime(firstAt, inhAt)
			}
			if inhOverflow {
				epOverflowed = true
			}
			epConstraints = append(epConstraints, inhLines...)
		}
		stepSnap = st.snapshotStepTimeLocked(episode, sessionID, capturedRev, curStrongVisual, qs)
		if stepSnap.overflowed {
			epOverflowed = true
		}
		checkedRevFloorVer = st.revFloorVer
		st.recMu.Unlock()
	}
	if epOverflowed || (curOverflowed && !epRecomputed) {
		// Bounded constraint list overflowed, evicted rev, or question revoked: cannot
		// verify all earlier visual observations, so fail closed (R21 P1-B / R22 P1② /
		// R31 P2-2 / R33 D). When a late boundary fully recomputed qs within the
		// rev's boundaries (epRecomputed), trust the recomputed epOverflowed state
		// (R39 Layer-2 P2-3).
		return
	}
	if s.agyRecordBeforeReadHook != nil {
		s.agyRecordBeforeReadHook()
	}
	questions, pending, snapInfo, _, meta, readOK := st.cache.ReadLatestSnapshotMeta(home, sessionID)
	if !readOK || !pending || len(questions) == 0 {
		return
	}
	key := fmt.Sprintf("%s:%d", sessionID, questions[0].StepIndex)
	if episode != 0 && st.lastSessionID == sessionID && st.seenEpisode == episode && st.seenActiveKey != "" && st.seenActiveKey != key {
		return
	}
	hasModTime := snapInfo != nil
	var modTime time.Time
	if snapInfo != nil {
		modTime = snapInfo.ModTime()
	}
	sameStepGeneric := false
	if questions[0].CreatedAt.IsZero() && meta.LastNonEmptyType == "GENERIC" {
		sameStepGeneric = !agyVisibleScreenMatchesAnyQuestion(snapLines, meta.PriorQuestions)
	}
	firstAtAllows := func(limit time.Time) bool {
		return agyTimeBasisAllows(questions[0].CreatedAt, hasModTime, modTime, sameStepGeneric, meta.FirstObservedAt, limit)
	}
	var bestStepTimeAt time.Time
	var bestStepTimeSourceRev uint64
	applyStepTimeResult := func(ownBaseAt, footerAt, floorCombinedAt, stAt time.Time, stSourceRev uint64, hasClearExtBefore bool) {
		if !stAt.IsZero() && stSourceRev != 0 && (bestStepTimeAt.IsZero() || stAt.Before(bestStepTimeAt)) {
			bestStepTimeAt = stAt
			bestStepTimeSourceRev = stSourceRev
		}
		if hasClearExtBefore {
			bounded := agyMinNonZeroTime(ownBaseAt, agyMinNonZeroTime(stAt, agyMinNonZeroTime(footerAt, floorCombinedAt)))
			if !bounded.IsZero() && (firstAt.IsZero() || bounded.After(firstAt)) {
				firstAt = bounded
			}
		}
		if !stAt.IsZero() {
			firstAt = agyMinNonZeroTime(firstAt, stAt)
		}
	}
	if episode != 0 {
		stAt, stSourceRev, hasClearExtBefore := computeSameStepEarliestAt(stepSnap, questions)
		applyStepTimeResult(initOwnBaseAt, initFooterAt, initFloorCombinedAt, stAt, stSourceRev, hasClearExtBefore)
	}
	recordRejection := func(timeRejected bool) {
		if capturedRev == 0 {
			return
		}
		st.recMu.Lock()
		st.recordRevFloorRejectionLocked(episode, capturedRev, curQuestionID, curStrongVisual)
		if timeRejected && !bestStepTimeAt.IsZero() && bestStepTimeSourceRev != 0 && bestStepTimeSourceRev != capturedRev && !firstAtAllows(bestStepTimeAt) {
			st.recordRevFloorStepTimeRefLocked(capturedRev, bestStepTimeSourceRev, bestStepTimeAt)
		}
		st.recMu.Unlock()
	}
	tryRefreshRecomputed := func() bool {
		if episode == 0 || curQuestionID == 0 {
			return false
		}
		st.recMu.Lock()
		qs := st.questionStates[curQuestionID]
		if qs == nil || qs.overflowed || qs.revoked || qs.gen == checkedGen || !qs.recomputed {
			st.recMu.Unlock()
			return false
		}
		latestLines := append([][]string(nil), qs.lines...)
		latestGen := qs.gen
		latestLimit := agyQuestionFirstAtLimit(qs)
		latestRecomputedAt := qs.recomputedFirstAt
		latestFooterAt := st.episodeFooterFirstAtForSessionLocked(episode, capturedRev, curStrongVisual, sessionID, qs)
		latestEpOverflow := st.screenAskActive && st.screenAskEpisode == episode && st.episodeObsOverflow
		floorAt, floorLines, floorOverflow := st.applyRevFloorLocked(capturedRev, sessionID)
		inhAt, inhLines, inhOverflow := st.applyQuestionInheritedRevFloorsLocked(qs, capturedRev)
		latestStepSnap := st.snapshotStepTimeLocked(episode, sessionID, capturedRev, curStrongVisual, qs)
		latestRevFloorVer := st.revFloorVer
		st.recMu.Unlock()
		if latestEpOverflow || floorOverflow || inhOverflow || latestStepSnap.overflowed {
			return false
		}
		latestOwnBase := agyMinNonZeroTime(latestRecomputedAt, latestLimit)
		if latestOwnBase.IsZero() {
			latestOwnBase = observedAt
		}
		if !latestRecomputedAt.IsZero() {
			firstAt = agyMinNonZeroTime(latestRecomputedAt, latestLimit)
		} else if !latestLimit.IsZero() {
			firstAt = latestLimit
		}
		latestFloorCombined := agyMinNonZeroTime(floorAt, inhAt)
		latestStepAt, latestStepSourceRev, hasClearExtBefore := computeSameStepEarliestAt(latestStepSnap, questions)
		applyStepTimeResult(latestOwnBase, latestFooterAt, latestFloorCombined, latestStepAt, latestStepSourceRev, hasClearExtBefore)
		if !latestFooterAt.IsZero() {
			firstAt = agyMinNonZeroTime(firstAt, latestFooterAt)
		}
		if !latestFloorCombined.IsZero() {
			firstAt = agyMinNonZeroTime(firstAt, latestFloorCombined)
		}
		epRecomputed = true
		epConstraints = append(append(latestLines, floorLines...), inhLines...)
		checkedGen = latestGen
		checkedRevFloorVer = latestRevFloorVer
		return true
	}
	if !firstAtAllows(firstAt) {
		if !tryRefreshRecomputed() || !firstAtAllows(firstAt) {
			recordRejection(true)
			return
		}
	}
	buildLineSets := func() [][]string {
		if epRecomputed {
			sets := make([][]string, 0, 1+len(epConstraints))
			sets = append(sets, snapLines)
			sets = append(sets, epConstraints...)
			return sets
		}
		sets := make([][]string, 0, 2+len(curConstraints)+len(epConstraints))
		sets = append(sets, snapLines, curStrongLines)
		sets = append(sets, curConstraints...)
		sets = append(sets, epConstraints...)
		return sets
	}
	allLineSets := buildLineSets()
	matchedQuestions := agyMatchingQuestions(questions, allLineSets...)
	if len(matchedQuestions) == 0 {
		if !tryRefreshRecomputed() {
			recordRejection(false)
			return
		}
		if !firstAtAllows(firstAt) {
			recordRejection(true)
			return
		}
		allLineSets = buildLineSets()
		matchedQuestions = agyMatchingQuestions(questions, allLineSets...)
		if len(matchedQuestions) == 0 {
			recordRejection(false)
			return
		}
	}
	if episode != 0 {
		// Strict one-way lock order: st.mu -> st.recMu.
		// Before committing, verify per-questionID state (which survives Esc /
		// noteAgyAskCleared, R22 P1②). If the SAME questionID received newer
		// constraints, boundary recomputation, or an earlier capture timestamp
		// while we read off recMu, release recMu and re-verify against the
		// already-read questions until stable; NEVER abort or clear a distinct
		// new questionID's pending observation (R19 P1-B / R22 P2① / R27 P1-2 / R30 P2-2 / R31).
		committed := false
		for attempt := 0; attempt < 8; attempt++ {
			st.recMu.Lock()
			if st.agyPriorOtherSessionBlocksLocked(episode, sessionID, capturedRev, curStrongVisual) {
				st.recMu.Unlock()
				return
			}
			if revokedRev, revoked := st.recRevokedKeys[key]; revoked && capturedRev <= revokedRev {
				st.recMu.Unlock()
				return
			}
			if (st.screenAskActive && st.screenAskEpisode == episode && st.episodeObsOverflow) || st.laggedSwitchOverflow[episode] {
				st.recMu.Unlock()
				return
			}
			var qs *agyQuestionGroupState
			if curQuestionID != 0 {
				qs = st.questionStates[curQuestionID]
				if qs == nil || qs.overflowed || qs.revoked {
					st.recMu.Unlock()
					return
				}
			}
			if ft := st.episodeFooterFirstAtForSessionLocked(episode, capturedRev, curStrongVisual, sessionID, qs); !ft.IsZero() && (firstAt.IsZero() || ft.Before(firstAt)) {
				firstAt = ft
				if !firstAtAllows(firstAt) {
					st.recordRevFloorRejectionLocked(episode, capturedRev, curQuestionID, curStrongVisual)
					st.recMu.Unlock()
					return
				}
			}
			floorAt, _, floorOverflow := st.applyRevFloorLocked(capturedRev, sessionID)
			inhAt, _, inhOverflow := st.applyQuestionInheritedRevFloorsLocked(qs, capturedRev)
			if floorOverflow || inhOverflow {
				st.recMu.Unlock()
				return
			}
			floorAt = agyMinNonZeroTime(floorAt, inhAt)
			if !floorAt.IsZero() && (firstAt.IsZero() || floorAt.Before(firstAt)) {
				firstAt = floorAt
				if !firstAtAllows(firstAt) {
					st.recordRevFloorRejectionLocked(episode, capturedRev, curQuestionID, curStrongVisual)
					st.recMu.Unlock()
					return
				}
			}
			if (qs != nil && qs.gen != checkedGen) || st.revFloorVer != checkedRevFloorVer {
				var latestLines [][]string
				latestGen := checkedGen
				var latestLimit time.Time
				var latestRecomputed bool
				var latestRecomputedAt time.Time
				if qs != nil {
					latestLines = append([][]string(nil), qs.lines...)
					latestGen = qs.gen
					latestLimit = agyQuestionFirstAtLimit(qs)
					latestRecomputed = qs.recomputed
					latestRecomputedAt = qs.recomputedFirstAt
				}
				latestFooterAt := st.episodeFooterFirstAtForSessionLocked(episode, capturedRev, curStrongVisual, sessionID, qs)
				latestFloorAt, latestFloorLines, latestFloorOverflow := st.applyRevFloorLocked(capturedRev, sessionID)
				latestInhAt, latestInhLines, latestInhOverflow := st.applyQuestionInheritedRevFloorsLocked(qs, capturedRev)
				latestStepSnap := st.snapshotStepTimeLocked(episode, sessionID, capturedRev, curStrongVisual, qs)
				latestRevFloorVer := st.revFloorVer
				st.recMu.Unlock()
				if latestFloorOverflow || latestInhOverflow || latestStepSnap.overflowed {
					return
				}
				latestFloorAt = agyMinNonZeroTime(latestFloorAt, latestInhAt)
				latestFloorLines = append(latestFloorLines, latestInhLines...)
				latestOwnBase := latestLimit
				if latestRecomputed && !latestRecomputedAt.IsZero() {
					latestOwnBase = agyMinNonZeroTime(latestRecomputedAt, latestLimit)
					firstAt = latestOwnBase
				} else if !latestLimit.IsZero() && (firstAt.IsZero() || latestLimit.Before(firstAt)) {
					firstAt = latestLimit
				}
				if latestOwnBase.IsZero() {
					latestOwnBase = observedAt
				}
				latestStepAt, latestStepSourceRev, hasClearExtBefore := computeSameStepEarliestAt(latestStepSnap, questions)
				applyStepTimeResult(latestOwnBase, latestFooterAt, latestFloorAt, latestStepAt, latestStepSourceRev, hasClearExtBefore)
				if !latestFooterAt.IsZero() {
					firstAt = agyMinNonZeroTime(firstAt, latestFooterAt)
				}
				if !latestFloorAt.IsZero() {
					firstAt = agyMinNonZeroTime(firstAt, latestFloorAt)
				}
				if !firstAtAllows(firstAt) {
					recordRejection(true)
					return
				}
				var recheckSets [][]string
				if latestRecomputed {
					recheckSets = make([][]string, 0, 1+len(latestLines)+len(latestFloorLines))
					recheckSets = append(recheckSets, snapLines)
					recheckSets = append(recheckSets, latestLines...)
					recheckSets = append(recheckSets, latestFloorLines...)
				} else {
					recheckSets = make([][]string, 0, 2+len(curConstraints)+len(latestLines)+len(latestFloorLines))
					recheckSets = append(recheckSets, snapLines, curStrongLines)
					recheckSets = append(recheckSets, curConstraints...)
					recheckSets = append(recheckSets, latestLines...)
					recheckSets = append(recheckSets, latestFloorLines...)
				}
				recheckMatched := agyMatchingQuestions(questions, recheckSets...)
				if len(recheckMatched) == 0 {
					recordRejection(false)
					return
				}
				matchedQuestions = recheckMatched
				checkedGen = latestGen
				checkedRevFloorVer = latestRevFloorVer
				continue
			}
			var inheritedRevs []uint64
			if qs != nil && len(qs.inheritedRevs) > 0 {
				inheritedRevs = append([]uint64(nil), qs.inheritedRevs...)
			}
			inheritedRevs = agyAppendUniqueRev(inheritedRevs, capturedRev)
			boundaryBefore := st.computeBoundaryBeforeRevLocked(episode, capturedRev, curStrongVisual)
			if st.recActiveQuestionID == curQuestionID && st.recActiveBoundaryBeforeRev > boundaryBefore {
				boundaryBefore = st.recActiveBoundaryBeforeRev
			}
			var capturedFloor *agyRevFloor
			if capturedRev != 0 {
				capturedFloor = st.revFloors[capturedRev]
			}
			var sectionFooters []agyEpisodeObs
			if st.screenAskActive && st.screenAskEpisode == episode {
				for _, o := range st.collectSectionFootersLocked(episode, capturedRev, curStrongVisual) {
					if capturedFloor != nil && capturedFloor.isSourceSeparatedByBoundary(o.rev) {
						continue
					}
					eff := st.effectiveFooterObsLocked(o)
					eff.episode = episode
					sectionFooters = mergeFooterListEntryLocked(sectionFooters, eff)
				}
			} else if qs != nil && len(qs.frozenFooters) > 0 {
				for _, o := range qs.frozenFooters {
					if capturedFloor != nil && capturedFloor.isSourceSeparatedByBoundary(o.rev) {
						continue
					}
					eff := st.effectiveFooterObsLocked(o)
					eff.episode = episode
					sectionFooters = mergeFooterListEntryLocked(sectionFooters, eff)
				}
			}
			// Carry forward revFloor's persisted past boundary AND its
			// remaining inherited visual sourceRevs / footer attribution so
			// post-clear retries share the exact same basis and boundary as
			// first-attempt commits (R36 Pillar 2-1, 2-3 / R37 Pillar 2-1).
			if f := st.revFloors[capturedRev]; f != nil {
				if f.boundaryBeforeRev > boundaryBefore {
					boundaryBefore = f.boundaryBeforeRev
				}
				for _, src := range f.inheritedSources {
					if f.isSourceSeparatedByBoundary(src.sourceRev) {
						continue
					}
					if src.isFooter {
						eff := st.effectiveFooterObsLocked(src.footer)
						eff.episode = episode
						sectionFooters = mergeFooterListEntryLocked(sectionFooters, eff)
					} else if src.sourceRev != 0 {
						inheritedRevs = agyAppendUniqueRev(inheritedRevs, src.sourceRev)
					}
				}
			}
			var boundaryAfter uint64
			if capturedFloor != nil {
				boundaryAfter = capturedFloor.boundaryAfterRev
			}
			prevRecEp, prevRecSess := st.recRecordedEpisode, st.recRecordedSess
			st.recRecordedEpisode = episode
			st.recRecordedSess = sessionID
			st.recRecordedRev = capturedRev
			st.recRecordedVisual = curStrongVisual
			if lagged := st.laggedSwitchByEpisode[episode]; len(lagged) > 0 {
				sameSessRecommit := prevRecEp == episode && prevRecSess == sessionID
				kept := lagged[:0]
				for _, obs := range lagged {
					if obs.rev > capturedRev {
						kept = append(kept, obs)
						continue
					}
					if sameSessRecommit {
						if len(obs.lines) > 0 && agyVisibleScreenMatchesAnyQuestion(obs.lines, questions) {
							continue
						}
						kept = append(kept, obs)
					}
				}
				if len(kept) == 0 {
					delete(st.laggedSwitchByEpisode, episode)
				} else {
					st.laggedSwitchByEpisode[episode] = kept
				}
			}
			st.recRecordedBasis = agyRecordedBasis{
				episode:           episode,
				key:               key,
				sessionID:         sessionID,
				rev:               capturedRev,
				inheritedRevs:     inheritedRevs,
				boundaryBeforeRev: boundaryBefore,
				boundaryAfterRev:  boundaryAfter,
				questionID:        curQuestionID,
				capturedAt:        observedAt,
				visual:            curStrongVisual,
				allQuestions:      append([]session.AgyQuestion(nil), questions...),
				questions:         append([]session.AgyQuestion(nil), matchedQuestions...),
				sectionFooters:    sectionFooters,
				createdAt:         questions[0].CreatedAt,
				hasModTime:        hasModTime,
				modTime:           modTime,
				sameStepGeneric:   sameStepGeneric,
				firstObservedAt:   meta.FirstObservedAt,
			}
			st.clearKeyRevokedLocked(key)
			if st.recActiveQuestionID == curQuestionID {
				st.recActiveEpisode = 0
				st.recActiveRev = 0
				st.recActiveQuestionID = 0
				st.recActiveAt = time.Time{}
				st.recActiveVisual = agyVisualPrompt{}
				st.recActiveBoundaryBeforeRev = 0
			}
			st.recObservedEpisode = episode
			st.recObservedSess = sessionID
			st.recObservedRev = capturedRev
			st.recObservedVisual = curStrongVisual
			samePendingGroup := st.pending.episode == episode && (curQuestionID == 0 || st.pending.questionID == curQuestionID)
			if st.screenAskActive && st.screenAskEpisode == episode {
				if samePendingGroup {
					restored := false
					for i := range st.recPendingQueue {
						job := &st.recPendingQueue[i]
						if job.episode != episode || job.rev == capturedRev {
							continue
						}
						queuedStrong := job.strongVisual
						queuedStrongLines := job.strongLines
						if !queuedStrong.valid() {
							queuedStrong = job.visual
							queuedStrongLines = job.lines
						}
						if !agyVisualIsDistinct(curStrongVisual, queuedStrong) {
							continue
						}
						if !restored {
							st.pending = agyPendingObservation{}
							restored = true
						}
						obs := job.observedAt
						if obs.IsZero() {
							obs = job.firstAt
						}
						st.mergePendingObservation(episode, job.rev, job.sess, queuedStrong, queuedStrongLines, obs)
					}
					if !restored {
						st.pending = agyPendingObservation{}
					}
				}
				if st.screenAskSess == "" {
					st.screenAskSess = sessionID
				}
			} else if samePendingGroup {
				st.pending = agyPendingObservation{}
			}
			st.recMu.Unlock()
			committed = true
			break
		}
		if !committed {
			return
		}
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
	var revBefore uint64
	var strictIdle bool
	var hasAsk bool
	s.withAgyObsLock(pid, func() {
		var askLines, screenLines []string
		var capturedAt time.Time
		askLines, screenLines, capturedAt, revBefore, hasAsk = agyScreenAskSnapshot(pane)
		if hasAsk {
			s.observeVisibleAgyAsk(pid, pane, askLines, capturedAt, revBefore, wantSession)
			return
		}
		strictIdle = agyTextIsStrictlyIdle(strings.Join(screenLines, "\n"))
		if strictIdle || agyScreenLinesClearlyNonAsk(screenLines) {
			s.noteAgyAskCleared(pid)
		}
	})
	if hasAsk {
		return "", true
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
		if s.observeAgyScreenAskLocked(pid, pane, wantSession) {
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
		if s.observeAgyScreenAskLocked(pid, pane, wantSession) {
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
		// Consult recMu-published revocation set under strict st.mu -> st.recMu
		// lock order so late-arriving contradicting captures block delivery
		// without ever blocking observeVisibleAgyAsk on st.mu (R30 P2-3).
		st.recMu.Lock()
		_, revoked := st.recRevokedKeys[key]
		st.recMu.Unlock()
		if revoked {
			if st.seenActiveKey == key {
				st.seenActiveKey = ""
				st.seenEpisode = 0
			}
			if st.cancelledKey == key {
				st.cancelledKey = ""
			}
			blocked = true
		} else if strictIdle && (st.seenActiveKey == key || st.cancelledKey == key) {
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
	if s.observeAgyScreenAskLocked(pid, pane, sessionID) {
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
