// Package render turns application state and pane snapshots into a frame of
// styled cells, and diffs frames into terminal byte output. It never touches
// PTYs, files, or OS APIs.
package render

import (
	"unicode/utf8"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// Frame is a grid of styled cells covering the whole screen.
type Frame struct {
	KoiScene          KoiScene `json:"-"`
	KoiActive         bool     `json:"-"`
	hideKoiPond       bool
	Graphics          []Graphic
	GraphicsSources   []Graphic `json:"-"`
	Placeholders      []Placeholder
	GraphicsNamespace string
	RetainGraphics    bool `json:"-"` // Wait for the producer's new dimensions without changing terminal images.
	Palette           Palette
	W, H              int
	Cells             []uv.Cell
}

// NewFrame allocates an empty frame.
func NewFrame(w, h int) *Frame {
	f := &Frame{}
	f.reset(w, h)
	return f
}

func (f *Frame) reset(w, h int) {
	if w < 0 {
		w = 0
	}
	if h < 0 {
		h = 0
	}
	cells := f.Cells
	if cap(cells) < w*h {
		cells = make([]uv.Cell, w*h)
	} else {
		if w*h < len(cells) {
			clear(cells[w*h:])
		}
		cells = cells[:w*h]
	}
	for i := range cells {
		cells[i] = uv.Cell{Content: " ", Width: 1}
	}
	*f = Frame{W: w, H: h, Cells: cells, Palette: ThemePalette("catppuccin")}
}

// Cell returns the cell at (x, y) or nil when out of bounds.
func (f *Frame) Cell(x, y int) *uv.Cell {
	if x < 0 || y < 0 || x >= f.W || y >= f.H {
		return nil
	}
	return &f.Cells[y*f.W+x]
}

// Set writes one cell. Wide content marks the following cell as a
// placeholder (width 0); overwriting either half of an existing wide cell
// clears the other half.
func (f *Frame) Set(x, y int, content string, style uv.Style) {
	c := f.Cell(x, y)
	if c == nil {
		return
	}
	// Overwriting the second half of a wide glyph: clear its head.
	if c.Width == 0 {
		if prev := f.Cell(x-1, y); prev != nil && prev.Width == 2 {
			*prev = uv.Cell{Content: " ", Width: 1}
		}
	}
	// Overwriting a wide head: clear its tail so it doesn't stay stale.
	if c.Width == 2 {
		if n := f.Cell(x+1, y); n != nil && n.Width == 0 {
			*n = uv.Cell{Content: " ", Width: 1}
		}
	}
	w := ansi.StringWidth(content)
	if w < 1 {
		w = 1
	}
	if w >= 2 && x == f.W-1 {
		// A wide glyph in the last column would make the host terminal wrap
		// it onto the next row (or scroll the whole screen in the bottom
		// right corner), shifting every later cell. Show a space instead.
		content, w = " ", 1
	}
	*c = uv.Cell{Content: content, Style: style, Width: w}
	if w == 2 {
		if n := f.Cell(x+1, y); n != nil {
			// The covered cell may be the head of another wide glyph; its
			// tail must not stay behind as a continuation without a head.
			if n.Width == 2 {
				if t := f.Cell(x+2, y); t != nil && t.Width == 0 {
					*t = uv.Cell{Content: " ", Width: 1}
				}
			}
			*n = uv.Cell{Width: 0}
		}
	}
}

// Text draws a string starting at (x, y); returns the next x. Stops at the
// frame edge and at stopX (exclusive) when stopX > x.
//
// Each grapheme cluster takes one cell (two when wide), measured with the
// width the terminal emulator gives it, so combining marks (NFD names), ZWJ
// sequences and VS16 emoji advance the host cursor exactly as far as the
// frame does. Zero-width clusters are dropped, and control characters and
// invalid UTF-8 become U+FFFD so text (a workspace name, a title) can never
// smuggle a terminal sequence into the host output.
func (f *Frame) Text(x, y int, s string, style uv.Style, stopX ...int) int {
	limit := f.W
	if len(stopX) > 0 && stopX[0] < limit {
		limit = stopX[0]
	}
	for s != "" {
		cluster, w := ansi.FirstGraphemeCluster(s, ansi.GraphemeWidth)
		if cluster == "" {
			cluster, w = s[:1], 0
		}
		s = s[len(cluster):]
		cluster, w = SafeCluster(cluster, w)
		if w == 0 {
			continue
		}
		if x+w > limit {
			break
		}
		f.Set(x, y, cluster, style)
		x += w
	}
	return x
}

// SafeCluster returns a grapheme cluster that is safe to put in a cell and
// its width: one holding a control character (C0, DEL, C1) or invalid UTF-8
// becomes U+FFFD, one cell wide.
func SafeCluster(cluster string, width int) (string, int) {
	if hasControl(cluster) || !utf8.ValidString(cluster) {
		return "\uFFFD", 1
	}
	return cluster, width
}

// hasControl reports whether s holds a C0 control, DEL or a UTF-8 encoded C1
// control.
func hasControl(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f || c == 0xc2 && i+1 < len(s) && s[i+1] >= 0x80 && s[i+1] <= 0x9f {
			return true
		}
	}
	return false
}

// Fill paints every cell of rect with content+style.
func (f *Frame) Fill(x, y, w, h int, content string, style uv.Style) {
	for yy := y; yy < y+h; yy++ {
		for xx := x; xx < x+w; xx++ {
			f.Set(xx, yy, content, style)
		}
	}
}

// Box draws a single-line border around rect and returns the interior rect
// (x+1, y+1, w-2, h-2).
func (f *Frame) Box(x, y, w, h int, style uv.Style) (ix, iy, iw, ih int) {
	if w < 2 || h < 2 {
		return x, y, w, h
	}
	for xx := x; xx < x+w; xx++ {
		f.Set(xx, y, "─", style)
		f.Set(xx, y+h-1, "─", style)
	}
	for yy := y; yy < y+h; yy++ {
		f.Set(x, yy, "│", style)
		f.Set(x+w-1, yy, "│", style)
	}
	f.Set(x, y, "┌", style)
	f.Set(x+w-1, y, "┐", style)
	f.Set(x, y+h-1, "└", style)
	f.Set(x+w-1, y+h-1, "┘", style)
	return x + 1, y + 1, w - 2, h - 2
}

// CopyGrid copies a grid of cells ([row][col]) into the frame at (x, y),
// clipping to the frame and the grid.
func (f *Frame) CopyGrid(x, y int, grid [][]uv.Cell) {
	for gy, row := range grid {
		if y+gy < 0 || y+gy >= f.H {
			continue
		}
		for gx, c := range row {
			if x+gx < 0 || x+gx >= f.W {
				continue
			}
			if c.Width == 0 {
				continue
			}
			f.Set(x+gx, y+gy, c.Content, c.Style)
			// Keep the pane's OSC 8 hyperlink so the host terminal can open it.
			f.Cells[(y+gy)*f.W+x+gx].Link = c.Link
		}
	}
}
