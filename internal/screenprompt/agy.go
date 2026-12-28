package screenprompt

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/kazuph/ikesu/internal/agyview"
	"github.com/kazuph/ikesu/internal/api"
)

var agyFinalFooter = regexp.MustCompile(`(?:^|·)\s*enter (?:Submit All|Submit)\s*(?:·|$)`)
var agyHeader = regexp.MustCompile(`^Question ([1-9][0-9]*)/([1-9][0-9]*):\s*(.*)$`)

// Parse only the observed Question form, including its navigation footer.
// Review screens are intentionally not actionable.
func parseAgy(screen []string) *Prompt {
	return parseAgyScreen(screen, false)
}

// ParseAgyTranscriptCandidate recognizes an active agy Question form whose body
// or leading options scrolled completely off a narrow viewport. Because it lacks
// visible body text or complete options, callers must verify and recover the full
// prompt from a pending agy transcript before creating a decision.
func ParseAgyTranscriptCandidate(screen []string) *Prompt {
	return parseAgyScreen(screen, true)
}

func parseAgyScreen(screen []string, allowTranscriptOnly bool) *Prompt {
	footerIdx, footerTrim, editor := findActiveAgyFooter(screen)
	if footerIdx < 0 {
		return nil
	}

	var editorLines []string
	optionsEnd := footerIdx
	if editor {
		yourAnswerIdx := -1
		for i := footerIdx - 1; i >= 0; i-- {
			unindented := !strings.HasPrefix(screen[i], " ") && !strings.HasPrefix(screen[i], "\t")
			trim := strings.TrimSpace(screen[i])
			if unindented && isAgyEditorTurnBoundary(trim) {
				break
			}
			if trim != "Your answer:" {
				continue
			}
			if allowTranscriptOnly {
				if _, _, _, ok := agyview.HasClippedWriteInOptionBlock(screen[:i]); ok {
					yourAnswerIdx = i
					break
				}
			} else if _, ok := agyview.HasWriteInOptionBlock(screen[:i]); ok {
				yourAnswerIdx = i
				break
			}
			// A top-level unindented "Your answer:" whose immediate lines above
			// are not a Write-in option block marks the current narrow editor's
			// own label — never walk past it to an older turn's "Your answer:" (P1-D / P2-2).
			if unindented {
				break
			}
		}
		if yourAnswerIdx < 0 {
			return nil
		}
		editorLines = screen[yourAnswerIdx+1 : footerIdx]
		optionsEnd = yourAnswerIdx
	}

	optStart, firstID, totalItems, ok := agyview.HasClippedWriteInOptionBlock(screen[:optionsEnd])
	if !ok || totalItems < 2 || totalItems > 64 || (!allowTranscriptOnly && firstID != 1) {
		return nil
	}
	lastOptIdx := optionsEnd - 1
	for lastOptIdx >= optStart && strings.TrimSpace(screen[lastOptIdx]) == "" {
		lastOptIdx--
	}

	headerRegion := screen[:optStart]
	headerIdx := -1
	var headerMatch []string
	if firstID == 1 {
		for i := len(headerRegion) - 1; i >= 0; i-- {
			if m := agyHeader.FindStringSubmatch(strings.TrimSpace(headerRegion[i])); m != nil {
				headerIdx = i
				headerMatch = m
				break
			}
		}
	}

	var index, total int
	var questionLabel *string
	var title string
	truncated := false
	transcriptOnly := firstID > 1
	columns := screenColumns(screen)

	if headerIdx >= 0 {
		if !validAgyRuleAboveHeader(headerRegion[:headerIdx]) {
			return nil
		}
		for _, line := range headerRegion[headerIdx+1:] {
			if isAgyBoundary(strings.TrimSpace(line)) {
				return nil
			}
		}
		index, _ = strconv.Atoi(headerMatch[1])
		total, _ = strconv.Atoi(headerMatch[2])
		if index > total {
			return nil
		}
		if editor {
			if footerTrim != "enter Submit · esc Back" && !(index == total && footerTrim == "enter Submit All · esc Back") {
				return nil
			}
		} else if !agyFooter(footerTrim, index == total) && !(total == 1 && agySingleFooter(footerTrim)) {
			return nil
		}
		lbl := "Question " + headerMatch[1] + "/" + headerMatch[2]
		questionLabel = &lbl

		bodyLines := trimTrailingBlanks(headerRegion[headerIdx+1:])
		var titleLines []string
		if firstLine := strings.TrimSpace(headerMatch[3]); firstLine != "" {
			titleLines = append(titleLines, firstLine)
		}
		titleLines = append(titleLines, bodyLines...)
		title = joinAgyTitle(titleLines, columns)
		if title == "" {
			return nil
		}
	} else {
		if hasBrokenAgyHeader(headerRegion) {
			return nil
		}
		if editor {
			if footerTrim != "enter Submit · esc Back" && footerTrim != "enter Submit All · esc Back" {
				return nil
			}
			index, total = 1, 1
		} else if strings.Contains(footerTrim, "→ Next") {
			if !agyFooter(footerTrim, false) {
				return nil
			}
			index, total = 1, 2
		} else if agySingleFooter(footerTrim) || agyFooter(footerTrim, true) {
			index, total = 1, 1
		} else {
			return nil
		}
		truncated = true
		visibleBody := joinAgyTitle(extractClippedAgyBody(headerRegion), columns)
		if visibleBody == "" {
			if !allowTranscriptOnly {
				return nil
			}
			transcriptOnly = true
		} else {
			title = TruncatedNotice + "\n\n" + visibleBody
		}
	}

	p := &Prompt{
		AgyQuestion:       true,
		AgyTranscriptOnly: transcriptOnly,
		AgyFirstOption:    firstID,
		Truncated:         truncated,
		TextOpen:          editor,
		editorSubmitAll:   editor && footerTrim == "enter Submit All · esc Back",
		Cursor:            -1,
		Progress:          -1,
		Keys:              map[string]string{},
		Checked:           map[string]bool{},
		Question:          index,
		Total:             total,
	}
	if editor {
		var text strings.Builder
		for _, line := range editorLines {
			text.WriteString(strings.TrimSpace(line))
			text.WriteByte('\n')
		}
		p.TextValue = text.String()
	}

	p.Params.Kind = "agent_prompt"
	p.Params.QuestionLabel = questionLabel
	p.Params.Title = title
	p.Params.AllowText = true
	for idNum := 1; idNum <= totalItems; idNum++ {
		p.Items = append(p.Items, strconv.Itoa(idNum))
	}

	selected := 0
	writeIn := false
	nextID := firstID
	prevOptionLine := ""
	for _, line := range screen[optStart : lastOptIdx+1] {
		row := agyview.OptionRow.FindStringSubmatch(line)
		if row == nil {
			if len(p.Params.Options) > 0 && !writeIn {
				last := &p.Params.Options[len(p.Params.Options)-1]
				last.Label += wrappedSeparator(prevOptionLine, line, columns) + strings.TrimSpace(line)
				prevOptionLine = line
				continue
			}
			return nil
		}
		prevOptionLine = line
		id, value := row[2], strings.TrimSpace(row[3])
		if id != strconv.Itoa(nextID) || value == "" {
			return nil
		}
		if row[1] != "" {
			selected++
			p.Cursor = nextID - 1
		}
		nextID++
		if value == "Write-in..." {
			if writeIn {
				return nil
			}
			writeIn = true
			p.TextID = id
			continue
		}
		if writeIn || checkbox.MatchString(value) {
			return nil
		}
		p.Params.Options = append(p.Params.Options, api.DecisionOption{ID: id, Label: value, Role: "other"})
	}
	if !writeIn || nextID != totalItems+1 {
		return nil
	}
	if firstID == 1 && (selected != 1 || len(p.Params.Options) == 0) {
		return nil
	}
	if firstID > 1 && selected > 1 {
		return nil
	}
	if editor && p.Cursor != len(p.Items)-1 {
		return nil
	}
	presentQuestion(p)
	return p
}

func findActiveAgyFooter(screen []string) (idx int, trim string, editor bool) {
	for i := len(screen) - 1; i >= 0; i-- {
		t := strings.TrimSpace(screen[i])
		isEditor := t == "enter Submit · esc Back" || t == "enter Submit All · esc Back"
		isChoice := strings.Contains(t, "↑/↓ Navigate") && strings.Contains(t, "enter ") && !strings.Contains(t, "Toggle")
		if !isEditor && !isChoice {
			continue
		}
		if agyview.Tail(screen[i+1:]) {
			return i, t, isEditor
		}
		return -1, "", false
	}
	return -1, "", false
}

func validAgyRuleAboveHeader(aboveHeader []string) bool {
	j := len(aboveHeader) - 1
	for j >= 0 && strings.TrimSpace(aboveHeader[j]) == "" {
		j--
	}
	if j < 0 || !solidRule(aboveHeader[j]) {
		// Header sat at the very top of the viewport with its top rule already scrolled off.
		return j < 0
	}
	k := j - 1
	for k >= 0 && strings.TrimSpace(aboveHeader[k]) == "" {
		k--
	}
	return k < 0 || strings.TrimSpace(aboveHeader[k]) == "Question"
}

func hasBrokenAgyHeader(lines []string) bool {
	for i, line := range lines {
		if strings.TrimSpace(line) != "Question" || i+1 >= len(lines) || !solidRule(lines[i+1]) {
			continue
		}
		j := i + 2
		for j < len(lines) && strings.TrimSpace(lines[j]) == "" {
			j++
		}
		if j < len(lines) && !agyHeader.MatchString(strings.TrimSpace(lines[j])) {
			return true
		}
	}
	return false
}

func trimTrailingBlanks(lines []string) []string {
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	return lines[:end]
}

func isAgyEditorTurnBoundary(trim string) bool {
	return trim != "Question" && isClippedBodyStop(trim)
}

func isClippedBodyStop(trim string) bool {
	if isAgyBoundary(trim) ||
		strings.HasPrefix(trim, "⚠ ") ||
		strings.HasPrefix(trim, "⎿ ") ||
		strings.HasPrefix(trim, "╭─") ||
		strings.HasPrefix(trim, "╰─") ||
		strings.Contains(trim, "Antigravity CLI ") ||
		strings.HasPrefix(trim, "○ Thought for ") ||
		strings.HasPrefix(trim, "○ Running ") {
		return true
	}
	for _, prefix := range []string{"● Ran ", "● Explored ", "● Read ", "● Edited ", "● Used ", "● Created ", "● Updated ", "● Searched "} {
		if strings.HasPrefix(trim, prefix) {
			return true
		}
	}
	return false
}

func extractClippedAgyBody(lines []string) []string {
	trimmed := trimTrailingBlanks(lines)
	start := 0
	for i := len(trimmed) - 1; i >= 0; i-- {
		t := strings.TrimSpace(trimmed[i])
		if !isClippedBodyStop(t) {
			continue
		}
		start = i + 1
		if strings.HasPrefix(t, "○ Thought for ") && !strings.HasSuffix(t, ")") {
			for j := start; j < len(trimmed); j++ {
				jt := strings.TrimSpace(trimmed[j])
				if jt == "" {
					break
				}
				if strings.HasSuffix(jt, ")") {
					start = j + 1
					break
				}
			}
		}
		break
	}
	for start < len(trimmed) && strings.TrimSpace(trimmed[start]) == "" {
		start++
	}
	return trimmed[start:]
}

// NormalizeAgyExactText collapses only wrapped line breaks (trimming leading
// and trailing ASCII spaces/tabs per line and joining non-empty lines with a
// single ASCII space) while preserving internal consecutive ASCII spaces and
// full-width spaces verbatim (R18 P1-3).
func NormalizeAgyExactText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	parts := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.Trim(line, " \t")
		if trimmed == "" {
			continue
		}
		parts = append(parts, trimmed)
	}
	return strings.Join(parts, " ")
}

func agyComparableLabel(s string) string {
	return NormalizeAgyExactText(s)
}

func agyComparableBody(p *Prompt) string {
	text := p.Params.Title
	if text != "" && p.Params.Body != nil && questionHeading(*p.Params.Body) == text && len([]rune(*p.Params.Body)) > questionBodyThreshold {
		text = *p.Params.Body
	}
	text = strings.TrimSpace(strings.TrimPrefix(text, TruncatedNotice))
	return NormalizeAgyExactText(text)
}

// MatchesAgyExactView verifies that two agy prompts represent the exact same
// question view — checking finality (Question / Total / editorSubmitAll),
// Truncated, raw unstripped body text (preserving meaningful numbers like
// "(5s)" vs "(30s)"), AllowText / MultiSelect / TextID, and option labels
// verbatim rather than relying on the generic Signature() (R16 P1-4).
func (p *Prompt) MatchesAgyExactView(current *Prompt) bool {
	if p == nil || current == nil || !p.AgyQuestion || !current.AgyQuestion {
		return false
	}
	if p.Params.AllowText != current.Params.AllowText ||
		p.Params.MultiSelect != current.Params.MultiSelect ||
		p.TextID != current.TextID ||
		p.Question != current.Question ||
		p.Total != current.Total ||
		p.Truncated != current.Truncated {
		return false
	}
	if p.TextOpen && current.TextOpen {
		if p.editorSubmitAll != current.editorSubmitAll {
			return false
		}
	} else if p.TextOpen && !current.TextOpen {
		// Never treat a temporary Write-in editor view as an exact match for a
		// choice list (prevents losing the choice list's finality, R18 P1-1).
		return false
	} else if !p.TextOpen && current.TextOpen {
		if current.editorSubmitAll && (p.Total == 0 || p.Question < p.Total) {
			return false
		}
	}
	if len(p.Params.Options) != len(current.Params.Options) {
		return false
	}
	for i, o := range p.Params.Options {
		co := current.Params.Options[i]
		if o.ID != co.ID || agyComparableLabel(o.Label) != agyComparableLabel(co.Label) {
			return false
		}
	}
	return agyComparableBody(p) == agyComparableBody(current)
}

// MatchesClippedAgyEdit verifies that a newly opened/expanded Write-in editor view
// whose top scrolled further off-screen still belongs to the same agy prompt
// (matching options verbatim and requiring the visible body to be a suffix of orig).
func (p *Prompt) MatchesClippedAgyEdit(current *Prompt) bool {
	if p == nil || current == nil || !p.AgyQuestion || !current.AgyQuestion || !current.TextOpen || !current.Truncated {
		return false
	}
	if current.editorSubmitAll && p.Total > 1 && p.Question < p.Total {
		return false
	}
	if p.Params.AllowText != current.Params.AllowText ||
		p.Params.MultiSelect != current.Params.MultiSelect ||
		p.TextID != current.TextID ||
		len(p.Params.Options) != len(current.Params.Options) {
		return false
	}
	for i, o := range p.Params.Options {
		co := current.Params.Options[i]
		if o.ID != co.ID || agyComparableLabel(o.Label) != agyComparableLabel(co.Label) {
			return false
		}
	}
	origBody := agyComparableBody(p)
	currBody := agyComparableBody(current)
	if currBody == "" {
		return false
	}
	return origBody != "" && strings.HasSuffix(origBody, currBody)
}

// IsEditorSubmitAll reports whether the Write-in editor footer explicitly
// declares "enter Submit All · esc Back" (final question of a set).
func (p *Prompt) IsEditorSubmitAll() bool { return p != nil && p.editorSubmitAll }

func agyTextMatchesEllipsis(a, b string) bool {
	if a == b {
		return true
	}
	for _, ell := range []string{"…", "..."} {
		if strings.HasSuffix(a, ell) {
			if prefix := strings.TrimSuffix(a, ell); prefix != "" && strings.HasPrefix(b, prefix) {
				return true
			}
		}
		if strings.HasSuffix(b, ell) {
			if prefix := strings.TrimSuffix(b, ell); prefix != "" && strings.HasPrefix(a, prefix) {
				return true
			}
		}
	}
	return false
}

// agyBodiesMatch enforces exact (or explicit ellipsis) agreement when both
// prompts carry complete "Question X/Y:" headers, and directional suffix
// matching ONLY for an actually top-clipped (Truncated) side (R15 P1-2).
func agyBodiesMatch(orig, current *Prompt) bool {
	origBody, currBody := agyComparableBody(orig), agyComparableBody(current)
	if origBody == "" || currBody == "" {
		return true
	}
	if agyTextMatchesEllipsis(origBody, currBody) {
		return true
	}
	switch {
	case !orig.Truncated && !current.Truncated:
		return false
	case orig.Truncated && !current.Truncated:
		return strings.HasSuffix(currBody, origBody)
	case !orig.Truncated && current.Truncated:
		return strings.HasSuffix(origBody, currBody)
	default:
		return strings.HasSuffix(origBody, currBody) || strings.HasSuffix(currBody, origBody)
	}
}

// MatchesTranscriptAgyEdit verifies that a Write-in editor view parsed as a
// transcript-only candidate (empty body or top-clipped options) still matches
// the original agy prompt's option suffix, visible header/body (when present),
// allow-text/multi-select flags, and finality before sending editor keys.
func (p *Prompt) MatchesTranscriptAgyEdit(current *Prompt) bool {
	if p == nil || current == nil || !p.AgyQuestion || !current.AgyQuestion || !current.TextOpen {
		return false
	}
	if !p.AgyTranscriptOnly && !current.AgyTranscriptOnly {
		return false
	}
	if current.editorSubmitAll && p.Total > 1 && p.Question < p.Total {
		return false
	}
	if !p.Truncated && !current.Truncated && p.Total > 0 && current.Total > 0 && (p.Question != current.Question || p.Total != current.Total) {
		return false
	}
	if p.Params.AllowText != current.Params.AllowText ||
		p.Params.MultiSelect != current.Params.MultiSelect ||
		p.TextID != current.TextID {
		return false
	}
	if !agyBodiesMatch(p, current) {
		return false
	}
	// Never let a 0-regular-option clipped Write-in pass via an empty option
	// loop (Fail Closed when history cannot recover any regular options, P1-4).
	if len(current.Params.Options) == 0 {
		return false
	}
	origByID := make(map[string]string, len(p.Params.Options))
	for _, o := range p.Params.Options {
		origByID[o.ID] = agyComparableLabel(o.Label)
	}
	for _, co := range current.Params.Options {
		want, ok := origByID[co.ID]
		if !ok || want != agyComparableLabel(co.Label) {
			return false
		}
	}
	return true
}

// agyPromptIsFinal reports whether a choice/editor prompt represents the final
// question of an agy ask flow (exact Question == Total when unclipped, or
// footer-derived Total == 1 / editorSubmitAll when top-clipped) (R17 P2-F).
func agyPromptIsFinal(p *Prompt) (bool, bool) {
	if p == nil || !p.AgyQuestion {
		return false, false
	}
	if !p.Truncated && p.Total > 0 && p.Question > 0 {
		return p.Question == p.Total, true
	}
	if p.TextOpen {
		return p.editorSubmitAll, true
	}
	if p.Total > 0 {
		return p.Total == 1, true
	}
	return false, false
}

// MatchesTranscriptAgyView verifies that a scrolled agy prompt view still belongs
// to the same transcript-backed prompt (matching allow-text/multi-select/TextID,
// visible question numbering/finality/body when present, and every visible option
// against the recovered full option list).
func (p *Prompt) MatchesTranscriptAgyView(current *Prompt, fullOptions []api.DecisionOption) bool {
	return p.matchesAgyTruncatedView(current, fullOptions, false)
}

// MatchesBoundTruncatedAgyView verifies that a shrunk/header-clipped view
// (Truncated=true, even when enough body and option 1 remain that
// AgyTranscriptOnly stays false) still matches a transcript-bound prompt
// (agyIdentity != "") in finality, body suffix, and visible options (R18 P2-2).
func (p *Prompt) MatchesBoundTruncatedAgyView(current *Prompt, fullOptions []api.DecisionOption) bool {
	return p.matchesAgyTruncatedView(current, fullOptions, true)
}

func (p *Prompt) matchesAgyTruncatedView(current *Prompt, fullOptions []api.DecisionOption, allowBoundTruncated bool) bool {
	if p == nil || current == nil || !p.AgyQuestion || !current.AgyQuestion {
		return false
	}
	if !p.AgyTranscriptOnly && !current.AgyTranscriptOnly {
		if !allowBoundTruncated || (!p.Truncated && !current.Truncated) {
			return false
		}
	}
	if p.Params.AllowText != current.Params.AllowText ||
		p.Params.MultiSelect != current.Params.MultiSelect ||
		p.TextID != current.TextID {
		return false
	}
	if p.TextOpen && !current.TextOpen {
		return false
	}
	if current.TextOpen && current.editorSubmitAll && p.Total > 1 && p.Question < p.Total {
		return false
	}
	if !p.Truncated && !current.Truncated && p.Total > 0 && current.Total > 0 {
		if p.Question != current.Question || p.Total != current.Total {
			return false
		}
	} else if !p.TextOpen && !current.TextOpen {
		if pf, pok := agyPromptIsFinal(p); pok {
			if cf, cok := agyPromptIsFinal(current); cok && pf != cf {
				return false
			}
		}
	}
	if !agyBodiesMatch(p, current) {
		return false
	}
	source := fullOptions
	if len(source) == 0 {
		source = p.Params.Options
	}
	byID := make(map[string]string, len(source))
	for _, o := range source {
		byID[o.ID] = agyComparableLabel(o.Label)
	}
	// Never let a 0-regular-option clipped view pass via an empty option loop
	// when history cannot recover any regular options (Fail Closed, P1-4).
	if len(current.Params.Options) == 0 {
		return false
	}
	for _, co := range current.Params.Options {
		want, ok := byID[co.ID]
		if !ok || want != agyComparableLabel(co.Label) {
			return false
		}
	}
	return true
}

func joinAgyTitle(lines []string, columns int) string {
	var paragraphs []string
	var current []string
	for _, line := range lines {
		if line == "" {
			if len(current) > 0 {
				paragraphs = append(paragraphs, joinWrapped(current, columns))
				current = nil
			}
			continue
		}
		current = append(current, line)
	}
	if len(current) > 0 {
		paragraphs = append(paragraphs, joinWrapped(current, columns))
	}
	return strings.Join(paragraphs, "\n\n")
}

func isAgyBoundary(trim string) bool {
	return solidRule(trim) || strings.Contains(trim, "↑/↓ Navigate") || strings.HasPrefix(trim, "esc to cancel") || trim == "Question" || agyHeader.MatchString(trim)
}

// A lone question (1/1, observed in agy 1.5.17 on 2026-11-26) has no Next and no
// Submit: "↑/↓ Navigate · enter Select · esc Skip", and enter answers it. The
// caller checks 1/1; detection uses the same footer rule (agyview.ShortFooter).
func agySingleFooter(line string) bool { return agyview.ShortFooter(line) }

// The final question submits its answer directly; no separate submit key is sent.
func agyFooter(line string, final bool) bool {
	if !strings.Contains(line, "↑/↓ Navigate") || strings.Contains(line, "Toggle") {
		return false
	}
	if final {
		return agyFinalFooter.MatchString(line) || strings.Contains(line, "enter Write-in")
	}
	return strings.Contains(line, "→ Next") && (strings.Contains(line, "enter Select") || strings.Contains(line, "enter Write-in")) && strings.Contains(line, "esc Skip")
}
