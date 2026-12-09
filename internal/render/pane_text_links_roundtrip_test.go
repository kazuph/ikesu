package render

import (
	"testing"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/vt"

	"github.com/kazuph/ikesu/internal/weblink"
)

// Linked wide glyphs at the start of a wrapped pane row must not be drawn
// outside the pane.
func TestLinkifiedWideRowsRoundTrip(t *testing.T) {
	old := LinkifyPaneText
	t.Cleanup(func() { LinkifyPaneText = old })
	LinkifyPaneText = true
	const W, H = 16, 3
	row := func(s string) []uv.Cell {
		var cells []uv.Cell
		for _, r := range s {
			w := 1
			if r > 0x2000 {
				w = 2
			}
			cells = append(cells, uv.Cell{Content: string(r), Width: w})
			if w == 2 {
				cells = append(cells, uv.Cell{Width: 0})
			}
		}
		return cells
	}
	link := "file:///a/%E7%A2%BA"
	snap := &PaneSnap{Grid: [][]uv.Cell{row("/a/第3弾の"), row("確認資料.h")}, Viewport: PaneViewport{Links: &PaneLinks{Menu: []weblink.Span{
		{Row: 0, Start: 0, End: 10, URL: link}, {Row: 1, Start: 0, End: 10, URL: link},
	}}}}
	build := func() *Frame {
		f := NewFrame(W, H)
		for y := 0; y < H; y++ {
			f.Text(0, y, "───│", uv.Style{})
		}
		f.CopyGrid(4, 0, snap.Grid)
		linkifyPaneText(f, snap, 4, 0, 10, 2, true)
		return f
	}
	e := &Encoder{}
	emu := vt.NewEmulator(W, H)
	defer emu.Close()
	for i := 0; i < 2; i++ {
		f := build()
		if i == 1 {
			f.Cells[2*W+5].Content = "x"
		}
		if _, err := emu.Write(e.Frame(f, 0, 0, false)); err != nil {
			t.Fatal(err)
		}
		for y := 0; y < 2; y++ {
			for x := 0; x < 4; x++ {
				if c := emu.CellAt(x, y); c == nil || c.Content != string([]rune("───│")[x]) {
					t.Fatalf("frame %d: sidebar cell (%d,%d) = %+v", i, x, y, c)
				}
			}
		}
		if c := emu.CellAt(4, 1); c == nil || c.Content != "確" || c.Link.URL != link {
			t.Fatalf("frame %d: pane head = %+v", i, c)
		}
	}
}
