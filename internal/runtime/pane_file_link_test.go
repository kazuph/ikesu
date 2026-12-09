package runtime

import (
	"net/url"
	"strings"
	"testing"

	"github.com/charmbracelet/x/vt"

	"github.com/kazuph/ikesu/internal/weblink"
)

func TestAppendFilePathLinks(t *testing.T) {
	t.Parallel()
	const jp = "/Users/me/Downloads/ISUCON13第3弾の宣伝ショート4本の確認資料.html"
	cases := []struct {
		text string
		want []string // paths, in order
	}{
		{"  " + jp, []string{jp}},
		{"資料は " + jp + "。", []string{jp}},
		{"(" + jp + ")", []string{jp}},
		{"see /tmp/a.txt, then /var/log.", []string{"/tmp/a.txt", "/var/log"}},
		{"https://example.com/a/b and /etc/hosts", []string{"/etc/hosts"}},
		{"relative a/b and ./c and http:/x", nil},
		{"just / alone and //double", nil},
		{"open \"/tmp/確認 資料.html\" now", []string{"/tmp/確認 資料.html"}},
		{"「/tmp/a b.txt」を見て", []string{"/tmp/a b.txt"}},
		{"/tmp/報告（最終）.pdf と （/tmp/x.txt）", []string{"/tmp/報告（最終）.pdf", "/tmp/x.txt"}},
		{"dir!/child and a:/b", nil},
		{"\"/tmp/完成!\" と OUT=/tmp/資料.html --output=/tmp/b.txt", []string{"/tmp/完成!", "/tmp/資料.html", "/tmp/b.txt"}},
	}
	for _, c := range cases {
		web := []weblink.Span(nil)
		if i := strings.Index(c.text, "https://"); i >= 0 {
			web = append(web, weblink.Span{Start: i, End: i + len("https://example.com/a/b"), URL: "https://example.com/a/b"})
		}
		got := appendFilePathLinks(web, []byte(c.text))
		var paths []string
		for i, s := range got {
			if i > 0 && got[i-1].Start > s.Start {
				t.Fatalf("%q: spans not ordered: %+v", c.text, got)
			}
			if !strings.HasPrefix(s.URL, "file://") {
				continue
			}
			u, err := url.Parse(s.URL)
			if err != nil {
				t.Fatalf("%q: bad url %q: %v", c.text, s.URL, err)
			}
			if c.text[s.Start:s.End] != u.Path {
				t.Fatalf("%q: span text %q != url path %q", c.text, c.text[s.Start:s.End], u.Path)
			}
			paths = append(paths, u.Path)
		}
		if strings.Join(paths, "|") != strings.Join(c.want, "|") {
			t.Fatalf("%q: paths = %q, want %q", c.text, paths, c.want)
		}
	}
	// A quote that closes after a web link must not swallow it.
	text := "「/tmp/a と https://example.org/x を参照」"
	at := strings.Index(text, "https://")
	web := weblink.Span{Start: at, End: at + len("https://example.org/x"), URL: "https://example.org/x"}
	got := appendFilePathLinks([]weblink.Span{web}, []byte(text))
	if len(got) != 2 || got[0].URL != fileLink("/tmp/a") || got[1] != web {
		t.Fatalf("quoted path across a web link: %+v", got)
	}
	if got := fileLink(jp); !strings.HasPrefix(got, "file:///Users/me/Downloads/ISUCON13%E7%AC%AC") {
		t.Fatalf("fileLink not percent-encoded: %q", got)
	}
}

// A path with wide characters that soft-wraps resolves to one file link on
// every row it covers.
func TestPaneWrappedFilePathIsOneLink(t *testing.T) {
	s := NewSupervisor()
	defer s.KillAll()
	const width, height = 30, 6
	const path = "/Users/me/Downloads/ISUCON13第3弾の宣伝ショート4本の確認資料.html"
	p, err := s.SpawnWith(1, t.TempDir(), width, height, nil, []string{"/bin/sh", "-c",
		`printf '%s\r\nREADY' "$1"; exec /bin/cat`, "test", path,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitReadMarker(t, p, "READY")
	spans := p.WithViewport(0, height, width, false, true, func(*vt.Emulator, int) {})
	want := fileLink(path)
	rows := map[int]bool{}
	for _, sp := range spans {
		if sp.URL == want {
			rows[sp.Row] = true
		} else if strings.HasPrefix(sp.URL, "file://") {
			t.Fatalf("partial file link %q", sp.URL)
		}
	}
	if len(rows) < 2 {
		t.Fatalf("wrapped path covers rows %v, want at least 2; spans %+v", rows, spans)
	}
	// The menu lookup keeps ignoring non-web links.
	if got := p.WebLinkAt(1, 0, 0, height, false); got != "" {
		t.Fatalf("menu link at path = %q, want none", got)
	}
}
