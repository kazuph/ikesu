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
// Six lines hold a path of several hundred characters in a narrow pane.
const hardWrapLines = 6

// linkLine is one logical (soft-wrapped) line and the links found in its text.
type linkLine struct {
	start, stop int // buffer rows [start, stop)
	text        []byte
	matches     []weblink.Span // byte offsets in text, ordered by Start
}

// pathRun is the path text that starts a continuation line.
var pathRun = regexp.MustCompile(`^` + filePathChars + `+`)

// pathKindFunc reports whether a path is known yet, and if so whether it
// exists and is a directory.
type pathKindFunc func(path string) (known, exists, dir bool)

// joinHardWrappedPaths joins a file path that reaches the end of its line with
// the path text that starts the next lines, when the joined path exists and
// the first line alone does not (or is a directory). A continuation line is
// indented at least as far as the line the path starts on: Claude Code
// indents it, agy keeps the indent of the first line, and Codex and plain
// output start it flush under a flush first line. Only an existing file
// decides the join, so prose that follows a path on the next line is never
// glued to it, and a path that starts a line and exists on its own stays its
// own link. A path whose existence is not known yet is left apart; every
// lookup the join needs is asked for in the same paint, so one repaint (kind
// arranges it) settles the link.
func joinHardWrappedPaths(lines []linkLine, kind pathKindFunc) {
	type part struct{ line, start, end int }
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
			// Judge the first line by what it shows: "/a/report." is not
			// "/a/report" when the next line continues it with "pdf".
			joined := string(text[m.Start:headEnd])
			headIndent := len(text) - len(bytes.TrimLeft(text, " "))
			if i+1 >= len(lines) || !startsContinuation(lines[i+1].text, headIndent) {
				continue
			}
			known, exists, dir := kind(joined)
			if known && exists && !dir {
				continue
			}
			// pending: an answer is missing, so nothing is joined in this
			// paint, but the loop still asks for every path it would need.
			pending := !known
			var parts, bestParts []part
			best := ""
			for j := i + 1; j < len(lines) && j <= i+hardWrapLines; j++ {
				next := lines[j].text
				indent := len(next) - len(bytes.TrimLeft(next, " "))
				if indent < headIndent {
					break // a line left of the path's own line starts something new
				}
				run := pathRun.Find(next[indent:])
				if len(run) == 0 {
					break
				}
				if run[0] == '/' || bytes.HasPrefix(run, []byte("~/")) {
					// A line that starts with a path of its own (a list of
					// paths) keeps it, unless that path does not exist.
					known, exists, _ := kind(trimPath(string(run)))
					if !known {
						pending = true
					} else if exists {
						break
					}
				}
				joined += string(run)
				parts = append(parts, part{j, indent, indent + len(run)})
				candidate := trimPath(joined)
				known, exists, dir := kind(candidate)
				if !known {
					pending = true
				} else if exists {
					best, bestParts = candidate, append([]part(nil), parts...)
					if !dir {
						break
					}
				}
				if len(bytes.TrimRight(next[indent+len(run):], " ")) != 0 {
					break
				}
			}
			if pending || len(bestParts) == 0 {
				continue
			}
			rest := len(best) - (headEnd - m.Start)
			for _, p := range bestParts[:len(bestParts)-1] {
				rest -= p.end - p.start
			}
			if last := bestParts[len(bestParts)-1]; rest <= 0 || rest > last.end-last.start {
				continue
			}
			url := fileLink(best)
			lines[i].matches[k] = weblink.Span{Start: m.Start, End: headEnd, URL: url}
			for n, p := range bestParts {
				end := p.end
				if n == len(bestParts)-1 {
					end = p.start + rest
				}
				lines[p.line].matches = replaceSpans(lines[p.line].matches, weblink.Span{Start: p.start, End: end, URL: url})
				continuation[[2]int{p.line, p.start}] = true
			}
		}
	}
}

// startsContinuation reports whether a line could continue a wrapped path
// that starts on a line indented by headIndent: it is indented at least as
// far and its text starts with path characters.
func startsContinuation(line []byte, headIndent int) bool {
	rest := bytes.TrimLeft(line, " ")
	return len(line)-len(rest) >= headIndent && pathRun.Match(rest)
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

// pathKindAsync answers from a cache and never touches the file system
// itself: a paint holds the pane lock, and a stat on a hung network mount
// would stall it. A missing or stale entry is looked up in the background, a
// few at a time with the rest queued, and every pane that got no answer is
// told when one arrives (changed), so it repaints with the joined link.
func pathKindAsync(path string, changed func()) (known, exists, dir bool) {
	path = expandHome(path)
	if path == "" {
		return true, false, false
	}
	pathKindMu.Lock()
	defer pathKindMu.Unlock()
	r, ok := pathKindCache[path]
	if ok && time.Since(r.at) < pathKindTTL {
		return true, r.exists, r.dir
	}
	q, queued := pathKindPending[path]
	if !queued {
		q = &pathKindQuery{path: path, had: ok, old: r}
		pathKindPending[path] = q
		if pathKindActive < pathKindWorkers {
			pathKindActive++
			go lookUpPathKind(q)
		} else {
			pathKindQueue = append(pathKindQueue, q)
		}
	}
	if !ok && changed != nil && len(q.waiters) < 64 {
		q.waiters = append(q.waiters, changed)
	}
	return ok, r.exists, r.dir
}

type pathKindQuery struct {
	path    string
	had     bool // a stale answer was handed out meanwhile
	old     pathKindResult
	waiters []func()
}

// lookUpPathKind answers q, then keeps its worker going through the queue.
func lookUpPathKind(q *pathKindQuery) {
	for q != nil {
		pathKindMu.Lock()
		stat := pathStat // a test swaps it while earlier lookups still run
		pathKindMu.Unlock()
		info, err := stat(q.path)
		r := pathKindResult{exists: err == nil, dir: err == nil && info.IsDir(), at: time.Now()}
		pathKindMu.Lock()
		if len(pathKindCache) >= pathKindCacheSize {
			// Drop the answers a paint would look up again anyway; clear
			// all only when every one is fresh.
			for p, old := range pathKindCache {
				if time.Since(old.at) >= pathKindTTL {
					delete(pathKindCache, p)
				}
			}
			if len(pathKindCache) >= pathKindCacheSize {
				clear(pathKindCache)
			}
		}
		pathKindCache[q.path] = r
		delete(pathKindPending, q.path)
		var notify []func()
		if !q.had || q.old.exists != r.exists || q.old.dir != r.dir {
			notify = q.waiters
		}
		q = nil
		if len(pathKindQueue) > 0 {
			q, pathKindQueue = pathKindQueue[0], pathKindQueue[1:]
		} else {
			pathKindActive--
		}
		pathKindMu.Unlock()
		for _, f := range notify {
			f()
		}
	}
}

const (
	pathKindTTL     = 2 * time.Second
	pathKindWorkers = 4
	// pathKindCacheSize holds every path several busy panes show at once,
	// so a paint finds its answers instead of starting the lookups over.
	pathKindCacheSize = 4096
)

type pathKindResult struct {
	exists, dir bool
	at          time.Time // when the lookup finished
}

var (
	pathStat        = os.Stat // guarded by pathKindMu
	pathKindMu      sync.Mutex
	pathKindCache   = map[string]pathKindResult{}
	pathKindPending = map[string]*pathKindQuery{}
	pathKindQueue   []*pathKindQuery
	pathKindActive  int
)
