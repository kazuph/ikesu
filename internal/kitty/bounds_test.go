package kitty

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/png"
	"runtime"
	"strings"
	"testing"
)

// c/r beyond any screen are clamped, so the runtime never advances the cursor
// billions of rows for one APC.
func TestPlacementSizeIsBounded(t *testing.T) {
	t.Parallel()
	var store Store
	_, cols, rows, _ := store.Handle([]byte("Ga=T,f=24,s=1,v=1,i=1,c=4294967295,r=4294967295;AQID"), 0, 0, 0, 0, false)
	if cols > 4096 || rows > 4096 || cols <= 0 || rows <= 0 {
		t.Fatalf("placement %dx%d cells", cols, rows)
	}
	if p := store.Placements[0]; p.Cols > 4096 || p.Rows > 4096 {
		t.Fatalf("stored placement %dx%d cells", p.Cols, p.Rows)
	}
	// One side derived from the image aspect ratio is bounded too.
	_, cols, rows, _ = store.Handle([]byte("Ga=T,f=24,s=1,v=1,i=2,c=4294967295;AQID"), 0, 0, 8, 16, false)
	if cols > 4096 || rows > 4096 {
		t.Fatalf("derived placement %dx%d cells", cols, rows)
	}
}

// Raw pixels declared larger than MaxImageBytes are refused before any
// inflation, and a zlib bomb behind small declared dimensions inflates only
// up to the declared size.
func TestCompressedImageIsBounded(t *testing.T) {
	// Not parallel: it measures this goroutine's allocations.
	var store Store
	response, _, _, _ := store.Handle([]byte("Ga=t,f=32,s=4096,v=4160,o=z,i=7;eJwDAAAAAAE="), 0, 0, 0, 0, false)
	if !strings.Contains(response, "EFBIG") || len(store.Images) != 0 {
		t.Fatalf("oversized declaration: response %q, %d images", response, len(store.Images))
	}
	var compressed bytes.Buffer
	zw, _ := zlib.NewWriterLevel(&compressed, zlib.BestSpeed)
	_, _ = zw.Write(make([]byte, 8<<20))
	_ = zw.Close()
	apc := []byte("Ga=t,f=32,s=2,v=2,o=z,i=8;" + base64.StdEncoding.EncodeToString(compressed.Bytes()))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	response, _, _, _ = store.Handle(apc, 0, 0, 0, 0, false)
	runtime.ReadMemStats(&after)
	if !strings.Contains(response, "EINVAL") || len(store.Images) != 0 {
		t.Fatalf("bomb: response %q, %d images", response, len(store.Images))
	}
	if grown := after.TotalAlloc - before.TotalAlloc; grown > 4<<20 {
		t.Fatalf("a 2x2 image inflated %d bytes", grown)
	}
}

// A PNG declaring huge dimensions is refused from its header, before the
// decoder allocates the pixels.
func TestPNGDimensionsAreCheckedBeforeDecoding(t *testing.T) {
	t.Parallel()
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewNRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	b := data.Bytes()
	// IHDR follows the 8-byte signature: length(4) "IHDR"(4) width(4) height(4).
	binary.BigEndian.PutUint32(b[16:], 20000)
	binary.BigEndian.PutUint32(b[20:], 20000)
	binary.BigEndian.PutUint32(b[29:], crc32.ChecksumIEEE(b[12:29]))
	var store Store
	response, _, _, _ := store.Handle([]byte("Ga=t,f=100,i=9;"+base64.StdEncoding.EncodeToString(b)), 0, 0, 0, 0, false)
	if !strings.Contains(response, "EFBIG") {
		t.Fatalf("response %q", response)
	}
}

// A pane that keeps showing new images and scrolling them away cannot grow
// the store without bound: the oldest placements and least recently used
// images (with their placements) are evicted, and the newest stay. Small
// limits keep the test fast; the defaults are checked separately.
func TestStoreEvictsOldImagesAndPlacements(t *testing.T) {
	t.Parallel()
	if MaxImages <= 0 || MaxPlacements <= 0 || MaxStoreBytes <= MaxImageBytes {
		t.Fatal("default bounds are not set")
	}
	store := Store{limits: &storeLimits{images: 16, placements: 24, bytes: 40}}
	show := func(i int) {
		store.Handle([]byte(fmt.Sprintf("Ga=T,f=24,s=1,v=1,i=%d,c=1,r=1;AQID", i)), 0, 23, 0, 0, false)
		store.Scroll(false, 0, 0, 80, 24, -1)
	}
	for i := 1; i <= 100; i++ {
		show(i)
		total := 0
		for _, image := range store.Images {
			total += len(image.Data)
		}
		if len(store.Images) > 16 || len(store.Placements) > 24 || total > 40 {
			t.Fatalf("after %d: %d images (%d bytes), %d placements", i, len(store.Images), total, len(store.Placements))
		}
	}
	if store.Images[100].Width == 0 || store.Placements[len(store.Placements)-1].Image.ID != 100 {
		t.Fatal("newest image was evicted")
	}
	for _, p := range store.Placements {
		if store.Images[p.Image.ID].Width == 0 {
			t.Fatalf("placement of evicted image %d kept", p.Image.ID)
		}
	}
	// Using an old image again makes it recent, so it survives later images.
	keep := uint32(100 - 13 + 1)
	store.Handle([]byte(fmt.Sprintf("Ga=p,i=%d,c=1,r=1;", keep)), 0, 0, 0, 0, false)
	for i := 101; i <= 110; i++ {
		show(i)
	}
	if store.Images[keep].Width == 0 {
		t.Fatal("recently placed image was evicted before older ones")
	}
}
