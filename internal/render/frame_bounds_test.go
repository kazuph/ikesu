package render

import (
	"testing"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/vt"
)

// A wide glyph never lands in the last column, where the host would wrap it
// onto the next row, and overwriting a wide head never leaves its tail as a
// continuation cell without a head.
func TestFrameSetKeepsWideCellsWhole(t *testing.T) {
	t.Parallel()
	f := NewFrame(4, 2)
	f.Text(0, 1, "abcd", uv.Style{})
	f.Set(3, 0, "あ", uv.Style{})
	f.Set(3, 1, "あ", uv.Style{})
	if c := f.Cell(3, 0); c.Width != 1 || c.Content != " " {
		t.Fatalf("last column holds %+v", c)
	}
	emu := vt.NewEmulator(4, 2)
	defer emu.Close()
	_, _ = emu.Write((&Encoder{}).Frame(f, 0, 0, false))
	for y := range 2 {
		for x := range 4 {
			if got, want := emu.CellAt(x, y), f.Cell(x, y); got.Content != want.Content || got.Width != want.Width {
				t.Fatalf("host (%d,%d) = %+v, frame %+v", x, y, got, want)
			}
		}
	}
	g := NewFrame(6, 1)
	g.Text(0, 0, "かき", uv.Style{})
	g.Set(1, 0, "あ", uv.Style{})
	for x := range g.W {
		if c := g.Cell(x, 0); c.Width == 0 && (x == 0 || g.Cell(x-1, 0).Width != 2) {
			t.Fatalf("cell %d is a continuation without a wide head: %+v", x, g.Cells)
		}
	}
}

// clipGrid accepts any height, including a negative one during a resize.
func TestClipGridNegativeHeight(t *testing.T) {
	t.Parallel()
	g := [][]uv.Cell{{{Content: "a", Width: 1}}, {{Content: "b", Width: 1}}}
	for _, h := range []int{-3, -1, 0, 1} {
		if got := clipGrid(g, 1, h); len(got) != max(h, 0) {
			t.Fatalf("h=%d: %d rows", h, len(got))
		}
	}
}
