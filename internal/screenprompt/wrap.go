package screenprompt

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kazuph/ikesu/internal/cellwidth"
)

func screenColumns(lines []string) int {
	width, ruleWidth := 0, 0
	for _, line := range lines {
		width = max(width, cellwidth.String(line))
		if solidRule(line) {
			ruleWidth = max(ruleWidth, cellwidth.String(line))
		}
	}
	if ruleWidth > 0 {
		return ruleWidth
	}
	return width
}

// ScreenColumns returns the inferred terminal width for a screen snapshot.
func ScreenColumns(lines []string) int { return screenColumns(lines) }

// WrappedSeparator returns the separator ("", or " ") between two physically
// consecutive wrapped rows using the same CJK/ASCII rules as single-choice
// parsing while preserving spaces internal to each row (R20 P2-3).
func WrappedSeparator(previous, next string, columns int) string {
	return wrappedSeparator(previous, next, columns)
}

func cjk(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

// Claude wraps prose at word boundaries, but splits CJK and oversized tokens
// at the screen edge. Keep the physical previous row when deciding that edge.
func wrappedSeparator(previous, next string, columns int) string {
	left, right := strings.TrimSpace(previous), strings.TrimSpace(next)
	if left == "" || right == "" {
		return " "
	}
	a, _ := utf8.DecodeLastRuneInString(left)
	b, _ := utf8.DecodeRuneInString(right)
	if (cjk(a) || a > unicode.MaxASCII && unicode.IsPunct(a)) && (cjk(b) || b > unicode.MaxASCII && unicode.IsPunct(b)) {
		return ""
	}
	fragment := func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("/\\_.-", r)
	}
	if !fragment(a) || !fragment(b) {
		return " "
	}
	tokenBreak := func(r rune) bool { return unicode.IsSpace(r) || cjk(r) || r > unicode.MaxASCII && unicode.IsPunct(r) }
	last := left
	if i := strings.LastIndexFunc(left, tokenBreak); i >= 0 {
		_, size := utf8.DecodeRuneInString(left[i:])
		last = left[i+size:]
	}
	first := right
	if i := strings.IndexFunc(first, tokenBreak); i >= 0 {
		first = first[:i]
	}
	base := last[strings.LastIndexAny(last, "/\\")+1:]
	pathPrefix := strings.ContainsAny(last, "/\\_-") && !strings.Contains(base, ".")
	pathSuffix := strings.ContainsAny(first, "/\\_-") || strings.Contains(strings.TrimRight(first, ".,;:!?"), ".")
	if pathPrefix && pathSuffix || strings.ContainsRune("/\\_-", a) || strings.ContainsRune("/\\_.-", b) {
		return ""
	}
	indent := cellwidth.String(previous) - cellwidth.String(strings.TrimLeftFunc(previous, unicode.IsSpace))
	if columns > indent && cellwidth.String(last+first) > columns-indent {
		return ""
	}
	if columns > 0 && cellwidth.String(previous) >= columns-1 && strings.ContainsFunc(previous, cjk) {
		return ""
	}
	return " "
}

func joinWrapped(lines []string, columns int) string {
	var out strings.Builder
	for i, line := range lines {
		if i > 0 {
			out.WriteString(wrappedSeparator(lines[i-1], line, columns))
		}
		out.WriteString(strings.TrimSpace(line))
	}
	return out.String()
}

// After a resize, the previous width is unknown. Claude may have split
// a number or a token next to Japanese text even on a now-short row.
// Never remove a space that appeared within a physical row.
func askSplitToken(previous, next string) bool {
	left, _ := utf8.DecodeLastRuneInString(strings.TrimSpace(previous))
	right, _ := utf8.DecodeRuneInString(strings.TrimSpace(next))
	return unicode.IsDigit(left) && unicode.IsDigit(right) ||
		(left == '-' || left < unicode.MaxASCII && (unicode.IsLetter(left) || unicode.IsDigit(left))) && cjk(right)
}

// joinBoxRows joins the rows of Claude's left-bordered box (a question or a
// command). Claude wraps the box text itself, moving a whole word to the
// next row only when it does not fit; a row that ends while the next row's
// first word would still have fit ended at a line break in the text, which
// is kept as "\n" (bullets, a command on its own line).
func joinBoxRows(lines []string, columns int, ask bool) string {
	var out strings.Builder
	for i, line := range lines {
		if i > 0 && !(ask && askSplitToken(lines[i-1], line)) {
			if hardRowBreak(lines[i-1], line, columns) {
				out.WriteString("\n")
			} else {
				out.WriteString(wrappedSeparator(lines[i-1], line, columns))
			}
		}
		out.WriteString(strings.TrimSpace(line))
	}
	return out.String()
}

var listMarker = regexp.MustCompile(`^(?:[・•●○■□◆◇▶▸→※★☆✓✔✗✘①②③④⑤⑥⑦⑧⑨⑩]|[-*+] |\d{1,3}[.)、] |[（(]\d{1,3}[)）])`)

func hardRowBreak(previous, next string, columns int) bool {
	if columns <= 0 {
		return false
	}
	left := strings.TrimRightFunc(previous, unicode.IsSpace)
	right := strings.TrimSpace(next)
	if left == "" || right == "" {
		return false
	}
	width := cellwidth.String(left)
	word := right
	if i := strings.IndexByte(word, ' '); i >= 0 {
		word = word[:i]
	}
	// Claude moves a whole word down only when it does not fit; a row that
	// ends while the next word still fits ended at a line break.
	if width+1+cellwidth.String(word) <= columns {
		a, _ := utf8.DecodeLastRuneInString(left)
		b, _ := utf8.DecodeRuneInString(right)
		// A token split across rows (a long path or name) is a wrap.
		return !(a <= unicode.MaxASCII && b <= unicode.MaxASCII && wrappedSeparator(previous, next, columns) == "" && !listMarker.MatchString(right))
	}
	// Claude wraps only at spaces and splits a space-less run only at the
	// screen edge. A row that stops short of the edge before a list marker
	// or between two Japanese characters therefore ended at a line break.
	first, _ := utf8.DecodeRuneInString(right)
	if width+cellwidth.String(string(first)) > columns {
		return false
	}
	if listMarker.MatchString(right) {
		return true
	}
	// Between Japanese characters, a row that ends a sentence or a label
	// short of the edge ended at a line break. A row cut mid-word is left
	// joined: a resize can leave such rows behind.
	a, _ := utf8.DecodeLastRuneInString(left)
	b, _ := utf8.DecodeRuneInString(right)
	wide := func(r rune) bool { return cjk(r) || r > unicode.MaxASCII && unicode.IsPunct(r) }
	return strings.ContainsRune("。：！？", a) && wide(b)
}
