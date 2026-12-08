package render

import (
	"image"
	"testing"
	"time"
)

// koiPixelBounds returns the terminal pixels a koi graphic paints.
func koiPixelBounds(g Graphic, cw, ch int) image.Rectangle {
	p := g.Placement
	if !g.Natural {
		return image.Rect(p.X*cw, p.Y*ch, (p.X+p.Cols)*cw, (p.Y+p.Rows)*ch)
	}
	w, h := p.Image.Width, p.Image.Height
	if !g.Source.Empty() {
		w, h = g.Source.Dx(), g.Source.Dy()
	}
	x, y := p.X*cw+p.OffsetX, p.Y*ch+p.OffsetY
	return image.Rect(x, y, x+w, y+h)
}

func koiOverlapping(gs []Graphic, r image.Rectangle, cw, ch int) int {
	n := 0
	for _, g := range gs {
		if g.Koi && !koiPixelBounds(g, cw, ch).Intersect(r).Empty() {
			n++
		}
	}
	return n
}

// A toast over the pond must hide the same koi pixels in full compositions
// and in koi-only animation frames, or the fish flickers through the toast.
func TestKoiAnimationFramesStayOutOfToast(t *testing.T) {
	t.Parallel()
	for _, serverUI := range []bool{true, false} {
		in := koiFixture(t, 5)
		in.ServerUI = serverUI
		in.KoiCellW, in.KoiCellH = 8, 16
		in.KoiKitty = true
		in.Toast = &Toast{Title: "notification title here", Body: "body text"}
		cw, ch := in.KoiCellW, in.KoiCellH
		var clock KoiAnimation
		now := time.Unix(100, 0)
		var scene KoiScene
		var toast image.Rectangle
		exercised := 0
		// Like a presenter: an occasional full composition between koi-only
		// frames, each accepted as the next motion state.
		for tick := 0; tick < 1200; tick++ {
			clock.Apply(&in, nil, now.Add(time.Duration(tick)*KoiInterval), time.Minute)
			var frame *Frame
			if tick%40 == 0 {
				out := Compose(in)
				tr := out.ToastRect
				if tr.W == 0 || tr.H == 0 {
					t.Fatal("toast was not drawn")
				}
				toast = image.Rect(tr.X*cw, tr.Y*ch, (tr.X+tr.W)*cw, (tr.Y+tr.H)*ch)
				frame = out.Frame
			} else {
				uncovered := scene
				uncovered.covers = nil
				exercised += koiOverlapping(AnimateKoi(uncovered, in).Graphics, toast, cw, ch)
				frame = AnimateKoi(scene, in)
			}
			if n := koiOverlapping(frame.Graphics, toast, cw, ch); n != 0 {
				t.Fatalf("serverUI=%v tick %d: %d koi graphics drawn over the toast", serverUI, tick, n)
			}
			scene = frame.KoiScene
			clock.AcceptFrame(scene)
		}
		if exercised == 0 {
			t.Fatalf("serverUI=%v: no fish swam under the toast; the fixture does not exercise the cover", serverUI)
		}
	}
}

func TestSubtractRectsLeavesOnlyUncoveredPixels(t *testing.T) {
	t.Parallel()
	r := image.Rect(0, 0, 10, 10)
	parts := subtractRects(r, []image.Rectangle{image.Rect(5, 0, 20, 4), image.Rect(-3, 8, 2, 20)})
	area := 0
	for _, p := range parts {
		area += p.Dx() * p.Dy()
		if !p.Intersect(image.Rect(5, 0, 20, 4)).Empty() || !p.Intersect(image.Rect(-3, 8, 2, 20)).Empty() {
			t.Fatalf("part %v overlaps a cover", p)
		}
		for _, q := range parts {
			if p != q && !p.Intersect(q).Empty() {
				t.Fatalf("parts %v and %v overlap", p, q)
			}
		}
	}
	if want := 100 - 5*4 - 2*2; area != want {
		t.Fatalf("uncovered area = %d, want %d", area, want)
	}
}
