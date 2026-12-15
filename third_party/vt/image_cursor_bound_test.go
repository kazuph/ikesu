package vt

import (
	"testing"
	"time"
)

// A huge image row count scrolls the screen out once instead of looping
// index() for every requested row.
func TestAdvanceImageCursorBoundsRows(t *testing.T) {
	t.Parallel()
	e := NewEmulator(10, 4)
	_, _ = e.WriteString("a\r\nb\r\nc\r\nd")
	start := time.Now()
	e.AdvanceImageCursor(1, 5_000_000)
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("AdvanceImageCursor took %v", d)
	}
	cursorInside(t, e, "advance")
	for y := range 4 {
		if c := e.CellAt(0, y); c != nil && c.Content != "" && c.Content != " " {
			t.Fatalf("row %d still shows %q after scrolling past the screen", y, c.Content)
		}
	}
}
