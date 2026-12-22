package render

import (
	"image/color"
	"strconv"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/kazuph/ikesu/internal/layout"
	"github.com/kazuph/ikesu/internal/model"
)

// SidebarCheck is the "↓ check ● ●" line at the edge of the space list: one
// status glyph per space that waits for the human but is scrolled or clipped
// out of the list. A click sets the list's scroll to Scroll, which brings the
// first of those spaces into view.
type SidebarCheck struct {
	Rect   layout.Rect
	Glyphs []StatusGlyph
	Scroll int
}

// Visible reports whether the line is drawn.
func (c SidebarCheck) Visible() bool {
	return len(c.Glyphs) > 0 && c.Rect.W > 0 && c.Rect.H > 0
}

// sidebarCheckMinRows keeps the line out of lists too short to give up a row.
const sidebarCheckMinRows = 4

// spaceNeedsAttention is a space glyph that asks for the human: blocked, a
// sudo prompt (◆, ranked with blocked above working) or done but not yet seen.
func spaceNeedsAttention(g StatusGlyph) bool {
	return g.Key == "blocked" || g.Rune == "◆" || g.Key == "done"
}

// sidebarCheckFit is how many of n glyphs, cell wide each with their
// separator, fit in room cells, leaving space for a count of the rest
// (plus wide, " +N" or "+N").
func sidebarCheckFit(n, room, cell, plus int) int {
	if cell*n <= room {
		return n
	}
	for k := n - 1; k > 0; k-- {
		if cell*k+plus+len(strconv.Itoa(n-k)) <= room {
			return k
		}
	}
	return 0
}

func drawSidebarCheck(f *Frame, c SidebarCheck, arrow string, bg color.Color) {
	if !c.Visible() {
		return
	}
	y, end := c.Rect.Y, c.Rect.X+c.Rect.W
	f.Fill(c.Rect.X, y, c.Rect.W, 1, " ", uv.Style{Bg: bg})
	label := uv.Style{Fg: f.Palette.Accent, Bg: bg, Attrs: uv.AttrBold}
	if c.Rect.W < 3 {
		// A one-column strip keeps the arrow in the first space's color.
		label.Fg = f.ThemeColor(c.Glyphs[0].Color)
		f.Text(c.Rect.X, y, arrow, label, end)
		return
	}
	sep, plus := " ", " +"
	x := c.Rect.X
	if c.Rect.W < 1+ansi.StringWidth(arrow+" check")+2 {
		// Narrow lists keep the arrow and pack the glyphs.
		sep, plus = "", "+"
		x = f.Text(x, y, arrow, label, end)
	} else {
		// The arrow lines up with the glyph column of the space rows.
		x = f.Text(x+1, y, arrow+" check", label, end)
	}
	shown := sidebarCheckFit(len(c.Glyphs), end-x, 1+len(sep), len(plus))
	for _, g := range c.Glyphs[:shown] {
		x = f.Text(x, y, sep, uv.Style{Bg: bg}, end)
		x = f.Text(x, y, g.Rune, uv.Style{Fg: f.ThemeColor(g.Color), Bg: bg}, end)
	}
	if rest := len(c.Glyphs) - shown; rest > 0 {
		f.Text(x, y, plus+strconv.Itoa(rest), uv.Style{Fg: f.Palette.Dim, Bg: bg}, end)
	}
}

// SpaceNeedsAttention reports whether the space at index ws asks for the
// human, as the "↑ check" and "↓ check" lines count it.
func SpaceNeedsAttention(s *model.AppState, ws int, panes map[int]*PaneSnap) bool {
	if ws < 0 || ws >= len(s.Workspaces) {
		return false
	}
	return spaceNeedsAttention(wsGlyph(s, ws, Input{Panes: panes}))
}
