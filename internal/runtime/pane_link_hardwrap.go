package runtime

import (
	"bytes"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/kazuph/ikesu/internal/weblink"
)

// hardWrapLines is how many lines a path broken by a newline may continue on,
// and how many lines past the viewport a scan reads to find its other half.
const hardWrapLines = 3

// linkLine is one logical (soft-wrapped) line and the links found in its text.
type linkLine struct {
	start, stop int // buffer rows [start, stop)
	text        []byte
	matches     []weblink.Span // byte offsets in text, ordered by Start
}

// pathRun is the path text that starts a continuation line.
var pathRun = regexp.MustCompile(`^` + filePathChars + `+`)

// joinHardWrappedPaths joins a file path that reaches the end of its line with
// the path text that starts the next lines (after their indent), when the
// joined path exists and the path on the first line alone does not (or is a
// directory). Only an existing file decides the join, so prose that happens
// to follow a path on the next line is never glued to it.
func joinHardWrappedPaths(lines []linkLine) {
	continuation := map[[2]int]bool{}
	for i := range lines {
		for k := 0; k < len(lines[i].matches); k++ {
			m := lines[i].matches[k]
			if !strings.HasPrefix(m.URL, "file://") || continuation[[2]int{i, m.Start}] {
				continue
			}
			text := lines[i].text
			loc := filePath.FindIndex(text[m.Start:])
			if loc == nil || loc[0] != 0 {
				continue
			}
			headEnd := m.Start + loc[1]
			if headEnd < m.End || len(bytes.TrimRight(text[headEnd:], " ")) != 0 {
				continue
			}
			head := string(text[m.Start:m.End])
			joined := string(text[m.Start:headEnd])
			type part struct{ line, start, end int }
			var parts []part
			for j := i + 1; j < len(lines) && j <= i+hardWrapLines; j++ {
				next := lines[j].text
				indent := len(next) - len(bytes.TrimLeft(next, " "))
				run := pathRun.Find(next[indent:])
				if len(run) == 0 {
					break
				}
				joined += string(run)
				parts = append(parts, part{j, indent, indent + len(run)})
				candidate := trimPath(joined)
				if rest := len(candidate) - (headEnd - m.Start); rest > 0 && joinedPathWins(head, candidate) {
					url := fileLink(candidate)
					lines[i].matches[k] = weblink.Span{Start: m.Start, End: headEnd, URL: url}
					for _, p := range parts[:len(parts)-1] {
						rest -= p.end - p.start
					}
					for n, p := range parts {
						end := p.end
						if n == len(parts)-1 {
							end = p.start + rest
						}
						lines[p.line].matches = replaceSpans(lines[p.line].matches, weblink.Span{Start: p.start, End: end, URL: url})
						continuation[[2]int{p.line, p.start}] = true
					}
					break
				}
				if len(bytes.TrimRight(next[indent+len(run):], " ")) != 0 {
					break
				}
			}
		}
	}
}

// replaceSpans puts span in spans, dropping the spans it overlaps.
func replaceSpans(spans []weblink.Span, span weblink.Span) []weblink.Span {
	out := make([]weblink.Span, 0, len(spans)+1)
	placed := false
	for _, s := range spans {
		if s.End > span.Start && s.Start < span.End {
			continue
		}
		if !placed && s.Start >= span.End {
			out, placed = append(out, span), true
		}
		out = append(out, s)
	}
	if !placed {
		out = append(out, span)
	}
	return out
}

func joinedPathWins(head, joined string) bool {
	if exists, _ := pathKind(joined); !exists {
		return false
	}
	exists, dir := pathKind(head)
	return !exists || dir
}

// pathKind reports whether path exists and is a directory. Results are kept
// briefly because a paint can ask about the same few paths many times.
func pathKind(path string) (exists, dir bool) {
	path = expandHome(path)
	if path == "" {
		return false, false
	}
	now := time.Now()
	pathKindMu.Lock()
	r, ok := pathKindCache[path]
	pathKindMu.Unlock()
	if ok && now.Sub(r.at) < pathKindTTL {
		return r.exists, r.dir
	}
	info, err := os.Stat(path)
	r = pathKindResult{exists: err == nil, dir: err == nil && info.IsDir(), at: now}
	pathKindMu.Lock()
	if len(pathKindCache) >= 512 {
		clear(pathKindCache)
	}
	pathKindCache[path] = r
	pathKindMu.Unlock()
	return r.exists, r.dir
}

const pathKindTTL = 2 * time.Second

type pathKindResult struct {
	exists, dir bool
	at          time.Time
}

var (
	pathKindMu    sync.Mutex
	pathKindCache = map[string]pathKindResult{}
)
