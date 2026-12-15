package copybuf

import (
	"testing"

	uv "github.com/charmbracelet/ultraviolet"
)

// Motion accepts any column; one left of the row starts at its first cell.
func TestMotionNegativeColumn(t *testing.T) {
	t.Parallel()
	lines := [][]uv.Cell{{{Content: "0", Width: 1}, {Content: " ", Width: 1}, {Content: "a", Width: 1}}, {{Content: "b", Width: 1}}}
	for _, motion := range []string{MotionNextWordStart, MotionNextWordEnd, MotionPreviousWordStart, MotionLineEnd, MotionFirstNonBlank, MotionNextBigWordEnd, MotionNextParagraph} {
		for _, col := range []int{-1, -2, -39, -1 << 30} {
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("%s col %d: panic %v", motion, col, r)
					}
				}()
				p, _ := Motion(lines, motion, 0, col)
				if p.Row < 0 || p.Row >= len(lines) || p.Col < 0 {
					t.Fatalf("%s col %d: %+v", motion, col, p)
				}
			}()
		}
	}
}
