package render

import (
	"testing"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"
	"github.com/kazuph/ikesu/internal/cellwidth"
)

// widthCases are the clusters where scalar sums, rune-by-rune drawing and
// grapheme widths used to disagree.
var widthCases = []string{
	"a", "abc", "あ", "全角", "⚠️", "❤️", "⚠", "❤", "☕︎", "👩‍💻", "👨‍👩‍👧",
	"é", "が", "がX", "🇯🇵", "1️⃣", "👍🏽", "กำ", "ｱ", "　", "€", "x⚠️y👩‍💻z",
}

// The renderer, the screen-text width (cellwidth) and the emulator that
// draws pane screens and the host agree on every width.
func TestWidthAgreesWithEmulator(t *testing.T) {
	t.Parallel()
	for _, s := range widthCases {
		e := vt.NewEmulator(40, 2)
		_, _ = e.WriteString(s)
		emulator := e.CursorPosition().X
		f := NewFrame(40, 1)
		frame := f.Text(0, 0, s, uv.Style{})
		if c, a := cellwidth.String(s), ansi.StringWidth(s); c != emulator || a != emulator || frame != emulator {
			t.Errorf("%q: cellwidth=%d ansi=%d Frame.Text=%d emulator=%d", s, c, a, frame, emulator)
		}
	}
}

// Text drawn into a frame lands on the host terminal cell for cell, so the
// text after a combining mark, ZWJ sequence or VS16 emoji is not shifted.
func TestFrameTextMatchesHostCells(t *testing.T) {
	t.Parallel()
	for _, s := range widthCases {
		f := NewFrame(30, 1)
		f.Text(0, 0, s+"END", uv.Style{})
		host := vt.NewEmulator(30, 1)
		_, _ = host.Write((&Encoder{}).Frame(f, 0, 0, false))
		for x := range f.W {
			want, got := f.Cell(x, 0), host.CellAt(x, 0)
			if got.Content != want.Content || got.Width != want.Width {
				t.Fatalf("%q: host (%d) = %q/%d, frame %q/%d", s, x, got.Content, got.Width, want.Content, want.Width)
			}
		}
		host.Close()
	}
}

// Control characters in text (a workspace name renamed through the API) are
// shown as U+FFFD and never reach the host as a terminal sequence.
func TestTextControlCharactersNeverReachTheHost(t *testing.T) {
	t.Parallel()
	name := "ws\x1b]52;c;cHduZWQ=\x07\x9b2J\u009b31m\x7fend"
	f := NewFrame(40, 1)
	f.Text(0, 0, name, uv.Style{})
	out := (&Encoder{}).Frame(f, 0, 0, false)
	body := out[len(syncStart):]
	for i, c := range body {
		if c == 0x07 {
			t.Fatalf("BEL in host output at %d: %q", i, body)
		}
	}
	// Only the encoder's own sequences carry ESC: none may be OSC 52.
	if containsBytes(body, "\x1b]52") || containsBytes(body, "\u009b") {
		t.Fatalf("injected sequence in host output: %q", body)
	}
	host := vt.NewEmulator(40, 1)
	defer host.Close()
	_, _ = host.Write(out)
	if got := host.CellAt(0, 0).Content + host.CellAt(1, 0).Content + host.CellAt(2, 0).Content; got != "ws�" {
		t.Fatalf("host shows %q", got)
	}
	// A control written straight into a cell is replaced at encoding too.
	g := NewFrame(4, 1)
	g.Cells[0] = uv.Cell{Content: "\x1b]52;c;eA==\x07", Width: 1}
	if enc := (&Encoder{}).Frame(g, 0, 0, false); containsBytes(enc, "\x1b]52") || containsBytes(enc, "\x07") {
		t.Fatalf("cell content reached the host: %q", enc)
	}
}

func containsBytes(b []byte, s string) bool {
	for i := 0; i+len(s) <= len(b); i++ {
		if string(b[i:i+len(s)]) == s {
			return true
		}
	}
	return false
}
