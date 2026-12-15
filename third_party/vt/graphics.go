package vt

// Graphics placement follows kitty's cursor policy; movement beyond the
// scroll area uses the terminal's existing index operation.
func (e *Emulator) AdvanceImageCursor(cols, rows int) {
	x, y := e.scr.CursorPosition()
	// Two screen heights move the cursor to the bottom and scroll every
	// row it held out of view; further indexes only add blank history, so
	// the bound keeps a pane-supplied row count (up to 2^32) from looping
	// for minutes.
	rows = min(rows, 2*e.Height())
	for i := 0; i < rows; i++ {
		e.index()
	}
	_, y = e.scr.CursorPosition()
	e.setCursor(min(x+cols, e.Width()-1), y)
}
