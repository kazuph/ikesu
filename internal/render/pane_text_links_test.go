package render

import (
	"strconv"
	"testing"

	uv "github.com/charmbracelet/ultraviolet"

	"github.com/kazuph/ikesu/internal/weblink"
)

func TestLinkifyPaneTextMarksDetectedLinksOnly(t *testing.T) {
	old := LinkifyPaneText
	t.Cleanup(func() { LinkifyPaneText = old })
	const file = "file:///Users/a/%E7%AC%AC.html"
	snap := &PaneSnap{Viewport: PaneViewport{Links: &PaneLinks{Menu: []weblink.Span{
		{Row: 0, Start: 2, End: 6, URL: file},
		{Row: 1, Start: 0, End: 3, URL: file},
		{Row: 1, Start: 4, End: 6, URL: "https://own.test/"},
		{Row: 1, Start: 7, End: 8, URL: "javascript:alert(1)"},
	}}}}
	f := NewFrame(10, 3)
	f.Cells[1*10+1+4].Link = uv.NewLink("https://own.test/") // explicit OSC 8 from the pane

	LinkifyPaneText = false
	linkifyPaneText(f, snap, 1, 0, 8, 2, true)
	if f.Cells[3].Link.URL != "" {
		t.Fatal("linkified while disabled")
	}

	LinkifyPaneText = true
	// A remote machine's pane: its paths name remote files, web links stay.
	remote := NewFrame(10, 3)
	linkifyPaneText(remote, snap, 1, 0, 8, 2, false)
	if remote.Cells[3].Link.URL != "" || remote.Cells[1*10+5].Link.URL != "https://own.test/" {
		t.Fatalf("remote pane links: file=%+v web=%+v", remote.Cells[3].Link, remote.Cells[1*10+5].Link)
	}
	linkifyPaneText(f, snap, 1, 0, 8, 2, true)
	for _, at := range [][2]int{{3, 0}, {6, 0}, {1, 1}, {3, 1}} {
		id := "id=" + hostLinkID(file) + "-" + strconv.Itoa(at[1])
		if c := f.Cells[at[1]*10+at[0]]; c.Link.URL != file || c.Link.Params != id {
			t.Fatalf("cell %v link = %+v", at, c.Link)
		}
	}
	for _, at := range [][2]int{{2, 0}, {7, 0}, {4, 1}, {8, 1}} {
		if c := f.Cells[at[1]*10+at[0]]; c.Link.URL != "" {
			t.Fatalf("cell %v unexpectedly linked: %+v", at, c.Link)
		}
	}
	if c := f.Cells[1*10+5]; c.Link.Params != "" {
		t.Fatalf("explicit pane link was replaced: %+v", c.Link)
	}
}
