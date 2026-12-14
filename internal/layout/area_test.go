package layout

import (
	"math/rand/v2"
	"testing"
)

// TestTilingHoldsForTinyAndEmptyAreas replays random operation scripts and
// checks the tiling invariant (exact cover, no overlap, nonnegative sizes,
// one focus) on every area from 0×0 to 12×12, plus areas offset from the
// origin. The fixed 120×40 fuzz area never exercises panes rounded down to
// zero cells.
func TestTilingHoldsForTinyAndEmptyAreas(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(7, 11))
	for range 200 {
		script := make([]byte, 2+rng.IntN(40))
		for i := range script {
			script[i] = byte(rng.IntN(256))
		}
		l := New(1)
		if err := replayLayoutScript(l, fuzzLayoutArea, script, false, func(layoutOp) error { return nil }); err != nil {
			t.Fatal(err)
		}
		for w := 0; w <= 12; w++ {
			for h := 0; h <= 12; h++ {
				for _, area := range []Rect{{W: w, H: h}, {X: 7, Y: 3, W: w, H: h}} {
					if err := checkLayoutTiles(l, area); err != nil {
						t.Fatalf("script %v area %+v: %v", script, area, err)
					}
				}
			}
		}
	}
}

// A negative size reaches Panes only through a caller bug; it is treated as
// an empty area instead of producing negative pane sizes.
func TestNegativeAreaIsEmpty(t *testing.T) {
	l := New(1)
	l.SplitFocused(Vertical, 2)
	l.SplitFocused(Horizontal, 3)
	for _, area := range []Rect{{W: -5, H: 10}, {W: 10, H: -1}, {W: -3, H: -3}} {
		for _, p := range l.Panes(area) {
			if p.Rect.W < 0 || p.Rect.H < 0 {
				t.Fatalf("area %+v gives pane %d rect %+v", area, p.ID, p.Rect)
			}
		}
		for _, s := range l.Splits(area) {
			if s.Area.W < 0 || s.Area.H < 0 {
				t.Fatalf("area %+v gives split area %+v", area, s.Area)
			}
		}
	}
}
