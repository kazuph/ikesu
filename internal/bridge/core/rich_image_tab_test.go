package core

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// The panel gives every image source a tab; an image the service will not
// show must end with a rich_error naming that source, or its tab stays empty.
func TestRichServiceEndsEveryImageSourceItWillNotShow(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	missing := filepath.Join(dir, "無い画像.png")
	titleImage := "https://example.com/only-in-title.png"
	rs := NewRichService("test", "", filepath.Join(dir, "state"), nil)
	var mu sync.Mutex
	ended := map[string]bool{}
	spec := DialogSpec{Title: "確認 " + titleImage, Body: "画像: " + missing}
	rs.Load(context.Background(), spec, "local", func(msg map[string]any) {
		if msg["status"] != "rich_error" {
			return
		}
		source, _ := msg["source"].(string)
		mu.Lock()
		ended[source] = true
		mu.Unlock()
	})
	mu.Lock()
	defer mu.Unlock()
	for _, source := range []string{missing, titleImage} {
		if !ended[source] {
			t.Errorf("no rich_error for %q; ended %v", source, ended)
		}
	}
}

// The copy of an image keeps its real extension, so the default app (Preview
// for a PNG) opens it from the panel's "open in another app".
func TestRichServiceCachesImagesWithTheirExtension(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 3))); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "拡張子の無い名前")
	if err := os.WriteFile(src+".png", buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	rs := NewRichService("test", "", filepath.Join(dir, "state"), nil)
	var mu sync.Mutex
	var path string
	rs.Load(context.Background(), DialogSpec{Title: "確認", Body: "画像: " + src + ".png"}, "local", func(msg map[string]any) {
		if msg["status"] == "rich_image" {
			mu.Lock()
			path, _ = msg["path"].(string)
			mu.Unlock()
		}
	})
	mu.Lock()
	defer mu.Unlock()
	if !strings.HasSuffix(path, ".png") {
		t.Fatalf("cached image path = %q, want a .png copy", path)
	}
}
