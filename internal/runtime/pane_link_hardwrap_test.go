package runtime

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/vt"

	"github.com/kazuph/ikesu/internal/weblink"
)

type hardWrapView struct {
	all    []weblink.Span
	perRow map[int][]weblink.Span
}

// hardWrapSpans prints text in a pane and waits until its links satisfy
// done (file lookups finish in the background), returning the links of the
// viewport and of each single row, as Ikesu.app and a hover ask for them.
func hardWrapSpans(t *testing.T, text string, done func(hardWrapView) bool) hardWrapView {
	return hardWrapSpansWithin(t, text, done, 3*time.Second)
}

func hardWrapSpansWithin(t *testing.T, text string, done func(hardWrapView) bool, wait time.Duration) hardWrapView {
	t.Helper()
	s := NewSupervisor()
	t.Cleanup(s.KillAll)
	// Wide enough that the long temporary paths never soft-wrap.
	const width, height = 240, 8
	p, err := s.SpawnWith(1, t.TempDir(), width, height, nil, []string{"/bin/sh", "-c",
		`printf '%s\r\nREADY' "$1"; exec /bin/cat`, "test", text,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitReadMarker(t, p, "READY")
	var v hardWrapView
	for deadline := time.Now().Add(wait); ; time.Sleep(10 * time.Millisecond) {
		v.all = p.WithViewport(0, height, width, false, true, func(*vt.Emulator, int) {})
		v.perRow = map[int][]weblink.Span{}
		p.mu.Lock()
		top := PaneViewportTop(p.emu, 0, height, false)
		for row := range height {
			v.perRow[row] = p.webLinksLocked(top+row, 1, width)
		}
		p.mu.Unlock()
		if done(v) || time.Now().After(deadline) {
			return v
		}
	}
}

func linkRows(spans []weblink.Span, url string) map[int]bool {
	rows := map[int]bool{}
	for _, sp := range spans {
		if sp.URL == url {
			rows[sp.Row] = true
		}
	}
	return rows
}

func onlyFileLink(t *testing.T, spans []weblink.Span, want string) {
	t.Helper()
	for _, sp := range spans {
		if strings.HasPrefix(sp.URL, "file://") && sp.URL != want {
			t.Fatalf("other file link %q in %+v", sp.URL, spans)
		}
	}
}

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Claude Code wraps its own output with a newline and an indent; the observed
// case broke a Japanese file name in the middle.
func TestHardWrappedPathJoinsWhenTheWholePathExists(t *testing.T) {
	t.Parallel()
	full := filepath.Join(t.TempDir(), "無味のスペシャリテ_全12P_3D背景版_v3.pdf")
	touch(t, full)
	cut := strings.Index(full, "ャ")
	want := fileLink(full)
	v := hardWrapSpans(t, "  "+full[:cut]+"\r\n  "+full[cut:]+"\r\n\r\n  次の段落", func(v hardWrapView) bool {
		return len(linkRows(v.all, want)) == 2 && linkRows(v.perRow[1], want)[0]
	})
	if rows := linkRows(v.all, want); !rows[0] || !rows[1] || len(rows) != 2 {
		t.Fatalf("joined link rows = %v, want rows 0 and 1; spans %+v", rows, v.all)
	}
	onlyFileLink(t, v.all, want)
	// A single-row lookup (hover) on either half finds the whole path.
	for _, row := range []int{0, 1} {
		if !linkRows(v.perRow[row], want)[0] {
			t.Fatalf("row %d alone: spans %+v, want %q", row, v.perRow[row], want)
		}
	}
}

// Codex and agy start the rest of a long path flush under a flush first line,
// as agy did with a video path in a list of files.
func TestHardWrappedPathJoinsAFlushContinuation(t *testing.T) {
	t.Parallel()
	full := filepath.Join(t.TempDir(), "long", "2026-12-16-isucon-spinoff", "thumb", "thumb_A.png")
	touch(t, full)
	cut := strings.Index(full, "12-16-")
	want := fileLink(full)
	v := hardWrapSpans(t, full[:cut]+"\r\n"+full[cut:]+"\r\n/tmp", func(v hardWrapView) bool {
		return len(linkRows(v.all, want)) == 2 && linkRows(v.perRow[1], want)[0]
	})
	if rows := linkRows(v.all, want); !rows[0] || !rows[1] || len(rows) != 2 {
		t.Fatalf("joined link rows = %v, want rows 0 and 1; spans %+v", rows, v.all)
	}
	// The flush path on the next line keeps its own link.
	if rows := linkRows(v.all, fileLink("/tmp")); !rows[2] || len(rows) != 1 {
		t.Fatalf("/tmp link rows = %v, want row 2; spans %+v", rows, v.all)
	}
}

// One paint asks for every path a join needs, so the first answers settle
// the link in a single repaint instead of one repaint per line.
func TestHardWrappedPathAsksEveryLookupInOnePaint(t *testing.T) {
	t.Parallel()
	head, mid, tail := "  /w/very/long/dir", "  ectory/of/the", "  /file.html"
	full := "/w/very/long/directory/of/the/file.html"
	build := func() []linkLine {
		var lines []linkLine
		for _, text := range []string{head, mid, tail} {
			b := []byte(text)
			lines = append(lines, linkLine{text: b, matches: appendFilePathLinks(nil, b)})
		}
		return lines
	}
	asked := map[string]bool{}
	joinHardWrappedPaths(build(), func(path string) (bool, bool, bool) {
		asked[path] = true
		return false, false, false
	})
	for _, p := range []string{"/w/very/long/dir", "/w/very/long/directory/of/the", full} {
		if !asked[p] {
			t.Fatalf("first paint did not ask for %q; asked %v", p, asked)
		}
	}
	lines := build()
	joinHardWrappedPaths(lines, func(path string) (bool, bool, bool) {
		switch path {
		case full:
			return true, true, false
		case "/w/very/long/directory/of/the":
			return true, true, true
		}
		return true, false, false
	})
	for i, line := range lines {
		if len(line.matches) == 0 || line.matches[0].URL != fileLink(full) {
			t.Fatalf("line %d matches %+v, want the whole path", i, line.matches)
		}
	}
}

// A directory part way through (/work/as + sets = /work/assets) keeps the
// search going to the file on the next line.
func TestHardWrappedPathGoesPastADirectoryToTheFile(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "assets")
	full := filepath.Join(dir, "とても長い名前の確認用ファイル_最終版.html")
	touch(t, full)
	cut := len(dir) - len("sets")
	slash := len(dir)
	inName := slash + len("/とても長い名前の")
	want := fileLink(full)
	v := hardWrapSpans(t, "- "+full[:cut]+"\r\n  "+full[cut:slash]+"\r\n  "+full[slash:inName]+"\r\n  "+full[inName:], func(v hardWrapView) bool {
		return len(linkRows(v.all, want)) == 4
	})
	if rows := linkRows(v.all, want); len(rows) != 4 {
		t.Fatalf("joined link rows = %v, want 4 rows; spans %+v", rows, v.all)
	}
	onlyFileLink(t, v.all, want)
}

// "/work/report." with "pdf" on the next line is report.pdf, even when a file
// named report exists too.
func TestHardWrappedPathJudgesTheFirstLineAsShown(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	touch(t, filepath.Join(dir, "report"))
	touch(t, filepath.Join(dir, "report.pdf"))
	want := fileLink(filepath.Join(dir, "report.pdf"))
	v := hardWrapSpans(t, "  "+dir+"/report.\r\n  pdf", func(v hardWrapView) bool {
		return len(linkRows(v.all, want)) == 2
	})
	if rows := linkRows(v.all, want); len(rows) != 2 {
		t.Fatalf("joined link rows = %v, want 2; spans %+v", rows, v.all)
	}
	onlyFileLink(t, v.all, want)
}

func TestHardWrappedPathStaysApart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "report.txt")
	touch(t, file)
	// A path that exists on its own on the next line stays its own link,
	// even when gluing it on would name an existing file too.
	work := filepath.Join(dir, "work")
	touch(t, filepath.Join(work, "etc", "hosts"))
	if _, err := os.Stat("/etc/hosts"); err != nil {
		t.Skip("needs /etc/hosts")
	}
	full := filepath.Join(dir, "無味のスペシャリテ.pdf")
	touch(t, full)
	cut := strings.Index(full, "ャ")
	cases := map[string]struct {
		text       string
		row0, row1 string // the link expected on each row ("" for none)
	}{
		"existing file":   {"  " + file + "\r\n  and then more", fileLink(file), ""},
		"missing":         {"  " + dir + "/nothing/here\r\n  next", fileLink(dir + "/nothing/here"), ""},
		"list of paths":   {"  " + work + "\r\n  /etc/hosts", fileLink(work), fileLink("/etc/hosts")},
		"flush next line": {"  " + full[:cut] + "\r\n" + full[cut:], fileLink(full[:cut]), ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// Let the background lookups (local, fast) settle, then check
			// the rows stay apart.
			v := hardWrapSpansWithin(t, c.text, func(hardWrapView) bool { return false }, 500*time.Millisecond)
			for row, want := range []string{c.row0, c.row1} {
				var got []string
				for _, sp := range v.all {
					if sp.Row == row && strings.HasPrefix(sp.URL, "file://") {
						got = append(got, sp.URL)
					}
				}
				if want == "" && len(got) != 0 || want != "" && (len(got) == 0 || got[0] != want || len(linkRows(v.all, want)) != 1) {
					t.Fatalf("row %d links %q, want %q; spans %+v", row, got, want, v.all)
				}
			}
		})
	}
}

func TestReplaceSpansKeepsOrder(t *testing.T) {
	t.Parallel()
	spans := []weblink.Span{{Start: 0, End: 2, URL: "a"}, {Start: 4, End: 8, URL: "b"}, {Start: 10, End: 12, URL: "c"}}
	got := replaceSpans(spans, weblink.Span{Start: 3, End: 9, URL: "x"})
	if len(got) != 3 || got[0].URL != "a" || got[1].URL != "x" || got[2].URL != "c" {
		t.Fatalf("replaceSpans = %+v", got)
	}
}

// A paint never waits on the file system: a hung lookup leaves the answer
// unknown, and the pane is told to repaint once it arrives.
// swapPathStat sets the stat the lookups use and returns the one it replaced.
// Lookups started by earlier tests may still be running, so it takes the lock.
func swapPathStat(stat func(string) (fs.FileInfo, error)) func(string) (fs.FileInfo, error) {
	pathKindMu.Lock()
	defer pathKindMu.Unlock()
	old := pathStat
	pathStat = stat
	return old
}

func TestPathKindAsyncDoesNotWaitForAHungLookup(t *testing.T) {
	release := make(chan struct{})
	var old func(string) (fs.FileInfo, error)
	old = swapPathStat(func(name string) (fs.FileInfo, error) {
		<-release
		return old(name)
	})
	defer func() { swapPathStat(old) }()
	path := filepath.Join(t.TempDir(), "slow")
	changed := make(chan struct{}, 1)
	begin := time.Now()
	known, _, _ := pathKindAsync(path, func() { changed <- struct{}{} })
	if known || time.Since(begin) > 100*time.Millisecond {
		t.Fatalf("known=%v after %v, want an immediate unknown", known, time.Since(begin))
	}
	close(release)
	select {
	case <-changed:
	case <-time.After(3 * time.Second):
		t.Fatal("no repaint after the lookup finished")
	}
	if known, exists, _ := pathKindAsync(path, nil); !known || exists {
		t.Fatalf("after lookup: known=%v exists=%v", known, exists)
	}
}

// More first-time lookups than workers are queued, not dropped, and every
// pane that asked is told when its answer arrives.
func TestPathKindAsyncQueuesAndTellsEveryPane(t *testing.T) {
	release := make(chan struct{})
	var old func(string) (fs.FileInfo, error)
	old = swapPathStat(func(name string) (fs.FileInfo, error) {
		<-release
		return old(name)
	})
	defer func() { swapPathStat(old) }()
	dir := t.TempDir()
	const n = pathKindWorkers + 3
	told := make(chan string, 2*n)
	for i := range n {
		path := filepath.Join(dir, "q", string(rune('a'+i)))
		for _, pane := range []string{"p1", "p2"} {
			if known, _, _ := pathKindAsync(path, func() { told <- pane + path }); known {
				t.Fatalf("%s known before lookup", path)
			}
		}
	}
	close(release)
	seen := map[string]bool{}
	for len(seen) < 2*n {
		select {
		case s := <-told:
			seen[s] = true
		case <-time.After(3 * time.Second):
			t.Fatalf("only %d of %d panes told: %v", len(seen), 2*n, seen)
		}
	}
	for i := range n {
		if known, _, _ := pathKindAsync(filepath.Join(dir, "q", string(rune('a'+i))), nil); !known {
			t.Fatalf("path %d still unknown", i)
		}
	}
}
