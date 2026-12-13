package render

import (
	"regexp"
	"testing"

	"github.com/kazuph/ikesu/internal/kitty"
)

func TestKoiEncoderRecoversFromCorruptLRUTail(t *testing.T) {
	for _, tc := range []struct {
		name    string
		corrupt any
	}{
		{name: "wrong type", corrupt: "not an image use"},
		{name: "typed nil", corrupt: (*koiImageUse)(nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const nativeID = 10000
			const imageSize = 8 // One RGBA pixel in memory and four upload bytes.
			e := Encoder{nativeImages: map[uint32]bool{nativeID: true}}
			terminal := kitty.Store{Images: map[uint32]kitty.Image{nativeID: {ID: nativeID}}}
			commands := regexp.MustCompile("\x1b_(G[^\x1b]*)\x1b\\\\")
			draw := func(id int) {
				t.Helper()
				img := kitty.Image{ID: uint32(id), Width: 1, Height: 1, Format: 32, Data: []byte{255, 0, 0, 255}}
				f := &Frame{Graphics: []Graphic{{Koi: true, Pane: koiRipplePane, Placement: kitty.Placement{Image: img}}}}
				for _, command := range commands.FindAllSubmatch(e.KoiFrame(f, 0, 0, false), -1) {
					if _, _, _, handled := terminal.Handle(command[1], 0, 0, 1, 1, false); !handled {
						t.Fatalf("unhandled Kitty command: %q", command[1])
					}
				}
			}
			for id := 1; id <= koiRingEntries; id++ {
				draw(id)
			}
			old := e.koi.images[koiImageKey{Pane: koiRipplePane, ID: 1, W: 1, H: 1}]
			e.koi.pools[1].order.Back().Value = tc.corrupt
			draw(koiRingEntries + 1)
			if _, exists := terminal.Images[old]; exists || len(terminal.Images) != 2 || len(terminal.Placements) != 1 {
				t.Fatalf("terminal did not replace corrupt cache: %d images, %d placements, old retained=%t", len(terminal.Images), len(terminal.Placements), exists)
			}
			if _, exists := terminal.Images[nativeID]; !exists {
				t.Fatal("recovery removed a native image")
			}
			for id := koiRingEntries + 2; id <= 3*koiRingEntries; id++ {
				draw(id)
				pool := &e.koi.pools[1]
				size := len(e.koi.images)
				if size > koiRingEntries || len(e.koi.used) != size || pool.order.Len() != size || pool.bytes != size*imageSize || e.koi.bytes != pool.bytes || len(terminal.Images) != size+1 || len(terminal.Placements) != 1 {
					t.Fatalf("frame %d: images=%d uses=%d LRU=%d bytes=%d/%d terminal=%d placements=%d", id, size, len(e.koi.used), pool.order.Len(), pool.bytes, e.koi.bytes, len(terminal.Images), len(terminal.Placements))
				}
			}
		})
	}
}
