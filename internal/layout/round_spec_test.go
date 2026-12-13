package layout

import (
	"math"
	"testing"
)

func TestSplitRectValidRatiosExhaustive(t *testing.T) {
	// Three explicit ratios plus the 17 values 0.10, 0.15, ..., 0.90.
	// Count the repeated values so every declared input is exercised.
	ratios := []float64{0.1, 0.5, 0.9}
	for hundredths := 10; hundredths <= 90; hundredths += 5 {
		ratios = append(ratios, float64(hundredths)/100)
	}
	const wantCases = 65536 * 20
	cases := 0
	for n := 0; n <= 65535; n++ {
		for _, ratio := range ratios {
			want := int(math.Round(float64(float32(n) * float32(ratio))))
			first, second := splitRect(Rect{X: -1, Y: 2, W: n, H: n}, Vertical, ratio)
			if first != (Rect{-1, 2, want, n}) || second != (Rect{want - 1, 2, n - want, n}) {
				t.Fatalf("vertical n=%d ratio=%g: first=%+v second=%+v cut=%d", n, ratio, first, second, want)
			}
			first, second = splitRect(Rect{X: -1, Y: 2, W: n, H: n}, Horizontal, ratio)
			if first != (Rect{-1, 2, n, want}) || second != (Rect{-1, 2 + want, n, n - want}) {
				t.Fatalf("horizontal n=%d ratio=%g: first=%+v second=%+v cut=%d", n, ratio, first, second, want)
			}
			cases++
		}
	}
	if cases != wantCases {
		t.Fatalf("checked %d inputs, want %d", cases, wantCases)
	}
	t.Logf("splitRect: %d length×ratio inputs, both axes (%d splits)", cases, 2*cases)
}

func TestSplitRectInvalidCut(t *testing.T) {
	area := Rect{X: 2, Y: -5, W: 7, H: 3}
	for _, tc := range []struct {
		ratio float64
		cut   int
	}{
		{math.NaN(), 0}, {math.Inf(1), 0}, {math.Inf(-1), 0},
		{math.MaxFloat32 / 2, 0}, {-0.5, 0}, {1.5, area.W},
	} {
		a, b := splitRect(area, Vertical, tc.ratio)
		if a.W != tc.cut || b.W != area.W-tc.cut || b.X != area.X+tc.cut {
			t.Errorf("ratio=%g: first=%+v second=%+v, want cut=%d", tc.ratio, a, b, tc.cut)
		}
	}
	if got := clampRatio(math.NaN()); got != 0.5 {
		t.Errorf("clampRatio(NaN)=%g, want 0.5", got)
	}
}
