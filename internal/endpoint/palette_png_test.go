package endpoint

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"

	"github.com/kazuph/ikesu/internal/kitty"
	"github.com/kazuph/ikesu/internal/render"
)

func TestPalettePNGGraphicsPreservesTransparentRGB(t *testing.T) {
	const width, height = 512, 256
	palette := color.Palette{
		color.NRGBA{R: 200, G: 80, B: 40},
		color.NRGBA{R: 240, G: 90, B: 10, A: 3},
	}
	img := image.NewPaletted(image.Rect(0, 0, width, height), palette)
	img.SetColorIndex(1, 0, 1)
	var data bytes.Buffer
	if err := png.Encode(&data, img); err != nil {
		t.Fatal(err)
	}
	source := kitty.Image{ID: 42, Format: 100, Width: width, Height: height, Data: data.Bytes()}
	want := []byte{200, 80, 40, 0, 240, 90, 10, 3}
	decoded := &SnapshotDecoder{GraphicsPatches: true}
	pane := &render.PaneSnap{Graphics: []kitty.Placement{{Image: source}}}
	if err := decoded.restoreGraphics(&render.Input{Panes: map[int]*render.PaneSnap{1: pane}}); err != nil {
		t.Fatal(err)
	}
	got := pane.Graphics[0].Image
	if got.Format != 32 || len(got.Data) != width*height*4 || !bytes.HasPrefix(got.Data, want) {
		t.Fatalf("restored bytes prefix = %v, format = %d, want %v in RGBA", got.Data[:min(len(got.Data), len(want))], got.Format, want)
	}
}
