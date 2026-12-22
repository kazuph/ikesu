package render

import (
	"strings"
	"testing"

	"github.com/kazuph/ikesu/internal/config"
)

func TestBrowserPlaybackSpeaker(t *testing.T) {
	in := continuousInput(t, true, false)
	ws := in.State.Workspaces[0]
	ws.Name, ws.CustomName = strings.Repeat("長", 30), true
	for _, configured := range []bool{false, true} {
		if configured {
			in.SidebarConfig.UI.Sidebar.Spaces.Rows = [][]config.SidebarToken{{{Token: "workspace"}}}
		}
		for _, playing := range []bool{true, false} {
			in.BrowserPlaying = map[int]bool{ws.ID: playing, ws.ID + 1: true}
			f := NewFrame(21, 1)
			drawSidebarRowContent(f, in.State, in, SidebarRow{Kind: RowWorkspace}, 0, 0, 20, false, sidebarSpaceNumber{value: 1})
			if got := f.Cell(18, 0).Content == "🔊"; got != playing || f.Cell(20, 0).Content == "🔊" {
				t.Fatalf("configured=%v playing=%v speaker=%v", configured, playing, got)
			}
		}
	}
}
