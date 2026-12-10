package core

import (
	"context"
	"path/filepath"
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
