package android

import (
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/bridge/core"
)

// The Android app knows images, videos and pages. An audio file is not added
// to its media list (it stays as text in the body), so the app sees what it
// saw before audio was recognized.
func TestMediaCatalogLeavesAudioOut(t *testing.T) {
	body := "音声: /tmp/demo/voice.m4a\n動画: /tmp/demo/clip.mp4"
	dec := api.Decision{DecisionID: "d1", Kind: "agent_prompt", Title: "確認", Body: &body}
	spec := core.BuildDialogSpec(dec, core.Machine{ID: "local"}, 0, core.DefaultLaterDuration, time.Now())
	catalog := buildMediaCatalog(spec, dec.Title, body, nil)
	if len(catalog) != 1 || catalog[0].Kind != "video" || catalog[0].Source != "/tmp/demo/clip.mp4" {
		t.Fatalf("catalog = %+v", catalog)
	}
}
