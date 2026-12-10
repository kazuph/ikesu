package runtime

import (
	"bytes"
	"net/url"
	"os"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/vt"

	"github.com/kazuph/ikesu/internal/weblink"
)

// PaneViewportTop is the first physical buffer row rendered in a pane.
func PaneViewportTop(e *vt.Emulator, off, height int, keepCursor bool) int {
	history, screen := e.ScrollbackLen(), e.Height()
	off = min(max(0, off), history)
	// Another viewer can have a taller shared PTY. Retain a quiet prompt
	// that would be cropped out of the shorter viewer’s bottom window.
	if keepCursor && off == 0 && e.CursorPosition().Y < screen-height {
		return history + max(0, e.CursorPosition().Y-height+1)
	}
	return history + screen - off - height
}

var webURL = regexp.MustCompile(`(?i)https?://[^\s\p{Z}<>"'\x60]+`)

// WebLinkAt takes pane-relative coordinates in the rendered viewport.
// Only the clicked logical line is examined, even in a large scrollback.
func (p *Pane) WebLinkAt(x, y, off, height int, keepCursor bool) string {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.webLinkAtLocked(x, PaneViewportTop(p.emu, off, height, keepCursor)+y)
}

func (p *Pane) WebLinkAtBufferRow(x, row int) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.webLinkAtLocked(x, row)
}

// WithViewport reads the grid and its menu links under the same emulator lock.
func (p *Pane) WithViewport(off, height, width int, keepCursor, menuLinks bool, read func(*vt.Emulator, int)) []weblink.Span {
	p.mu.Lock()
	defer p.mu.Unlock()
	top := PaneViewportTop(p.emu, off, height, keepCursor)
	read(p.emu, top)
	if !menuLinks {
		return nil
	}
	return p.webLinksLocked(top, height, width)
}

func (p *Pane) webLinkAtLocked(x, row int) string {
	if x < 0 || row < 0 {
		return ""
	}
	url := weblink.At(p.webLinksLocked(row, 1, x+1), x, 0)
	if !weblink.Valid(url) {
		return ""
	}
	return url
}

func (p *Pane) webLinksLocked(top, height, width int) []weblink.Span {
	e := p.emu
	history := e.ScrollbackLen()
	end := history + e.Height()
	first, last := max(top, 0), min(top+height, end)
	if first >= last || width <= 0 {
		return nil
	}
	cellAt := func(x, y int) *uv.Cell {
		if y < history {
			return e.ScrollbackCellAt(x, y)
		}
		return e.CellAt(x, y-history)
	}
	refAt := func(y int) rowRef {
		if p.read == nil {
			return rowRef{}
		}
		if y < history {
			return p.read.historyRef(y)
		}
		rows := p.read.rows(p.altScreen)
		if y-history < len(rows) {
			return rows[y-history]
		}
		return rowRef{}
	}
	rowWidth := func(y int) int {
		if y < history {
			return len(e.Scrollback().Line(y))
		}
		return e.Width()
	}
	textWidth := func(y int) int {
		width := rowWidth(y)
		if recorded := refAt(y).width; recorded > 0 {
			width = min(width, recorded)
		}
		return width
	}
	continued := func(y int) bool {
		return y > 0 && y < end && !(p.altScreen && y == history) && refAt(y).continued
	}
	var explicit, plain []weblink.Span

	// Inspect whole soft-wrapped lines touching the viewport so a visible
	// continuation still resolves to the complete URL.
	// Stop at a bound so a program printing one huge wrapped line does not
	// make every paint read that whole line under the pane lock.
	lo, hi := linkScanBounds(first, last, e.Width())
	lo, hi = max(lo, 0), min(hi, end)
	lineStart := func(y int) int {
		for y > lo && continued(y) {
			y--
		}
		return y
	}
	// A program that wraps its own output (Claude Code in a narrow pane)
	// breaks a long path with a newline and an indent instead of a soft
	// wrap. Read a few lines on both sides of the viewport so either half of
	// such a path can resolve to the whole path.
	start := lineStart(first)
	for range hardWrapLines {
		if start <= lo {
			break
		}
		start = lineStart(start - 1)
	}
	var lines []linkLine
	for after := 0; start < hi; {
		if start >= last {
			if after == hardWrapLines {
				break
			}
			after++
		}
		stop := start + 1
		for stop < hi && continued(stop) {
			stop++
		}
		var text []byte
		for y := start; y < stop; y++ {
			n := textWidth(y)
			visibleCols := 0
			if y >= first && y < last {
				visibleCols = min(width, rowWidth(y))
			}
			for x := 0; x < max(n, visibleCols); x++ {
				c := cellAt(x, y)
				if x < visibleCols && c != nil && c.Width > 0 && c.Link.URL != "" {
					explicit = weblink.AppendSpan(explicit, weblink.Span{Row: y - top, Start: x, End: min(x+c.Width, visibleCols), URL: c.Link.URL})
				}
				if x >= n || c != nil && c.Width == 0 {
					continue
				}
				if c == nil || c.Content == "" {
					text = append(text, ' ')
				} else {
					text = append(text, c.Content...)
				}
			}
		}
		line := linkLine{start: start, stop: stop, text: text}
		if bytes.IndexByte(text, '/') >= 0 {
			if bytes.Contains(text, []byte("://")) {
				for _, match := range webURL.FindAllIndex(text, -1) {
					if url := trimWebURL(string(text[match[0]:match[1]])); weblink.Valid(url) {
						line.matches = append(line.matches, weblink.Span{Start: match[0], End: match[0] + len(url), URL: url})
					}
				}
			}
			line.matches = appendFilePathLinks(line.matches, text)
		}
		lines = append(lines, line)
		start = stop
	}
	joinHardWrappedPaths(lines, func(path string) (bool, bool, bool) { return pathKindAsync(path, p.notifyChanged) })
	for _, line := range lines {
		matches := line.matches // Start and End are byte offsets in line.text.
		offset, match := 0, 0
		for y := line.start; y < line.stop && match < len(matches); y++ {
			for x, n := 0, textWidth(y); x < n && match < len(matches); x++ {
				c := cellAt(x, y)
				if c != nil && c.Width == 0 {
					continue
				}
				for match < len(matches) && offset >= matches[match].End {
					match++
				}
				if match < len(matches) && offset >= matches[match].Start && y >= first && y < last && x < width {
					end := x + 1
					if c != nil {
						end = min(x+c.Width, width)
					}
					plain = weblink.AppendSpan(plain, weblink.Span{Row: y - top, Start: x, End: end, URL: matches[match].URL})
				}
				if c == nil || c.Content == "" {
					offset++
				} else {
					offset += len(c.Content)
				}
			}
		}
	}
	return append(explicit, plain...)
}

// maxLinkBytes is the longest URL a wrapped row outside the viewport can
// contribute to; browsers and servers commonly reject longer ones.
const maxLinkBytes = 4096

// linkScanBounds returns the rows [lo, hi) a scan of [first, last) may read
// while following wrapped continuations of a visible row.
func linkScanBounds(first, last, cols int) (lo, hi int) {
	extra := (maxLinkBytes+max(cols, 1)-1)/max(cols, 1) + 1
	return first - extra, last + extra
}

// Preserve paired delimiters in URLs while trimming trailing prose punctuation.
func trimWebURL(raw string) string {
	for len(raw) > 0 {
		last := raw[len(raw)-1]
		opening := strings.IndexByte(")]}", last)
		if opening < 0 || strings.Count(raw, string(last)) <= strings.Count(raw, "([{"[opening:opening+1]) {
			break
		}
		raw = raw[:len(raw)-1]
	}
	return raw
}

// filePath finds absolute (or home-relative) paths in plain text, including
// non-ASCII file names. A host that opens file:// links (Ikesu.app) can then
// treat the whole path as one link, even across a soft wrap.
var filePath = regexp.MustCompile(`(?:~/|/)` + filePathChars + `+`)

const filePathChars = `[\p{L}\p{M}\p{N}_\-.~/+@%=#&$*:,!()\[\]（）]`

// appendFilePathLinks adds file:// spans for paths that do not overlap the
// web links already in spans, keeping the result ordered by Start.
func appendFilePathLinks(spans []weblink.Span, text []byte) []weblink.Span {
	webs := len(spans)
	// Search only the text outside web links: a long URL is full of path
	// characters, and scanning it again would slow every paint.
	var matches [][]int // each holds the match and the end of its non-web segment
	from := 0
	for i := 0; i <= webs; i++ {
		to := len(text)
		if i < webs {
			to = spans[i].Start
		}
		if to > from && bytes.IndexByte(text[from:to], '/') >= 0 {
			for _, m := range filePath.FindAllIndex(text[from:to], -1) {
				matches = append(matches, []int{from + m[0], from + m[1], to})
			}
		}
		if i < webs {
			from = max(from, spans[i].End)
		}
	}
	for _, match := range matches {
		start := match[0]
		var opener rune
		if start > 0 {
			prev, _ := utf8.DecodeLastRune(text[:start])
			// A path starts the text, follows a space, or opens a bracket or quote.
			if !unicode.IsSpace(prev) && !strings.ContainsRune(pathOpeners, prev) {
				continue
			}
			opener = prev
		}
		raw := string(text[start:match[1]])
		quoted := false
		if closer, ok := pathQuotes[opener]; ok {
			// A quoted path may contain spaces: take it up to the closing quote,
			// within the same stretch of text between web links.
			if i := strings.IndexRune(string(text[start:match[2]]), closer); i > 0 && !bytes.ContainsAny(text[start:start+i], "\r\n") {
				raw, quoted = string(text[start:start+i]), true
			}
		}
		if !quoted {
			raw = trimPath(raw)
		}
		if len(raw) < 2 || strings.HasPrefix(raw, "//") || raw == "~/" {
			continue
		}
		if link := fileLink(raw); link != "" {
			spans = append(spans, weblink.Span{Start: start, End: start + len(raw), URL: link})
		}
	}
	if len(spans) > webs {
		// Merge by Start so the cell walk can advance through one list.
		merged := make([]weblink.Span, 0, len(spans))
		a, b := spans[:webs], spans[webs:]
		for len(a) > 0 || len(b) > 0 {
			if len(b) == 0 || len(a) > 0 && a[0].Start < b[0].Start {
				merged, a = append(merged, a[0]), a[1:]
			} else {
				merged, b = append(merged, b[0]), b[1:]
			}
		}
		spans = merged
	}
	return spans
}

// pathOpeners may directly precede a path; pathQuotes close a quoted path.
const pathOpeners = "\"'`([{<「『（【="

var pathQuotes = map[rune]rune{'"': '"', '\'': '\'', '`': '`', '「': '」', '『': '』'}

// trimPath drops sentence punctuation and unpaired closing brackets
// (ASCII or full-width) from the end of a detected path.
func trimPath(raw string) string {
	for {
		before := raw
		raw = strings.TrimRight(trimWebURL(raw), ".,:!")
		if strings.HasSuffix(raw, "）") && strings.Count(raw, "）") > strings.Count(raw, "（") {
			raw = strings.TrimSuffix(raw, "）")
		}
		if raw == before {
			return raw
		}
	}
}

// fileLink returns the percent-encoded file:// URL for a path.
func fileLink(path string) string {
	path = expandHome(path)
	if path == "" {
		return ""
	}
	return (&url.URL{Scheme: "file", Path: path}).String()
}

// expandHome resolves a leading "~/"; it returns "" when the home directory
// is unknown.
func expandHome(path string) string {
	if !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return strings.TrimRight(home, "/") + path[1:]
}
