package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/x/vt"

	"github.com/kazuph/ikesu/internal/weblink"
)

// hardWrapSpans prints text in a pane and returns the links of the viewport
// and of each single row, as Ikesu.app and a hover would ask for them.
func hardWrapSpans(t *testing.T, text string) (all []weblink.Span, perRow map[int][]weblink.Span) {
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
	all = p.WithViewport(0, height, width, false, true, func(*vt.Emulator, int) {})
	perRow = map[int][]weblink.Span{}
	p.mu.Lock()
	top := PaneViewportTop(p.emu, 0, height, false)
	for row := range height {
		perRow[row] = p.webLinksLocked(top+row, 1, width)
	}
	p.mu.Unlock()
	return all, perRow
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

// Claude Code wraps its own output with a newline and an indent; the observed
// case broke a Japanese file name in the middle.
func TestHardWrappedPathJoinsWhenTheWholePathExists(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	name := "無味のスペシャリテ_全12P_3D背景版_v3.pdf"
	full := filepath.Join(dir, name)
	if err := os.WriteFile(full, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cut := strings.Index(full, "ャ")
	text := "  " + full[:cut] + "\r\n  " + full[cut:] + "\r\n\r\n  次の段落"
	all, perRow := hardWrapSpans(t, text)
	want := fileLink(full)
	if rows := linkRows(all, want); !rows[0] || !rows[1] || len(rows) != 2 {
		t.Fatalf("joined link rows = %v, want rows 0 and 1; spans %+v", rows, all)
	}
	for _, sp := range all {
		if strings.HasPrefix(sp.URL, "file://") && sp.URL != want {
			t.Fatalf("partial file link %q in %+v", sp.URL, all)
		}
	}
	// A single-row lookup (hover) on either half finds the whole path.
	for _, row := range []int{0, 1} {
		if rows := linkRows(perRow[row], want); !rows[0] {
			t.Fatalf("row %d alone: spans %+v, want %q", row, perRow[row], want)
		}
	}
}

func TestHardWrappedPathJoinsAcrossThreeLinesAndASlash(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sub := filepath.Join(dir, "深い階層の資料フォルダ")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	full := filepath.Join(sub, "とても長い名前の確認用ファイル_最終版.html")
	if err := os.WriteFile(full, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// Break right before a slash, then once more inside the file name.
	a := strings.LastIndex(full, "/")
	b := a + len("/とても長い名前の")
	text := "- " + full[:a] + "\r\n  " + full[a:b] + "\r\n  " + full[b:]
	all, _ := hardWrapSpans(t, text)
	want := fileLink(full)
	if rows := linkRows(all, want); len(rows) != 3 {
		t.Fatalf("joined link rows = %v, want 3 rows; spans %+v", rows, all)
	}
	for _, sp := range all {
		if strings.HasPrefix(sp.URL, "file://") && sp.URL != want {
			t.Fatalf("partial file link %q in %+v", sp.URL, all)
		}
	}
}

func TestHardWrappedPathStaysApartWithoutAnExistingWhole(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "report.txt")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct{ text, want string }{
		// The first line is a whole file: prose on the next line stays prose.
		"existing file": {file + "\r\nand then more", fileLink(file)},
		// Nothing exists either way: keep the old link on the first line.
		"missing": {dir + "/nothing/here\r\nnext", fileLink(dir + "/nothing/here")},
	}
	for name, c := range cases {
		all, _ := hardWrapSpans(t, c.text)
		rows := linkRows(all, c.want)
		if !rows[0] || rows[1] {
			t.Fatalf("%s: link rows = %v, want only row 0; spans %+v", name, rows, all)
		}
		for _, sp := range all {
			if sp.Row == 1 && strings.HasPrefix(sp.URL, "file://") {
				t.Fatalf("%s: next line linked: %+v", name, all)
			}
		}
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
