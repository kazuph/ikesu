package render

import (
	"hash/fnv"
	"os"
	"strconv"
	"strings"

	uv "github.com/charmbracelet/ultraviolet"
)

// LinkifyPaneText marks the URLs and file paths ikesu found in pane text as
// OSC 8 hyperlinks in the host frame. Ikesu.app sets IKESU_DESKTOP_APP=1:
// its terminal underlines an OSC 8 link cell by cell, so a path with wide
// (Japanese) characters and a link that wraps onto the next row both open
// and highlight as one link. Other host terminals keep their own detection.
var LinkifyPaneText = os.Getenv("IKESU_DESKTOP_APP") == "1"

// linkifyPaneText applies the pane's detected link spans to cells that have
// no hyperlink of their own. x, y, w, h is the pane's inner area in f.
// files allows file:// links, which name files on the machine running ikesu.
func linkifyPaneText(f *Frame, snap *PaneSnap, x, y, w, h int, files bool) {
	if !LinkifyPaneText || snap == nil || snap.Viewport.Links == nil {
		return
	}
	for _, span := range snap.Viewport.Links.Menu {
		if span.Row < 0 || span.Row >= h || !hostLinkTarget(span.URL, files) {
			continue
		}
		fy := y + span.Row
		if fy < 0 || fy >= f.H {
			continue
		}
		link := uv.Link{URL: span.URL, Params: "id=" + hostLinkID(span.URL) + "-" + strconv.Itoa(span.Row)}
		for cx := max(span.Start, 0); cx < min(span.End, w); cx++ {
			fx := x + cx
			if fx < 0 || fx >= f.W {
				continue
			}
			if c := &f.Cells[fy*f.W+fx]; c.Link.URL == "" {
				c.Link = link
			}
		}
	}
}

func hostLinkTarget(url string, files bool) bool {
	return strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "http://") || files && strings.HasPrefix(url, "file:///")
}

// hostLinkID names the link in OSC 8 ids. Each row gets its own id (the
// row number is appended): with explicit ids the host underlines every cell
// of the link on the hovered row, wide characters included. One id shared
// across a wrapped link's rows made Ikesu.app's libghostty draw a stray
// glyph outside the pane while hovering, so rows stay separate; clicking any
// row still opens the whole link.
func hostLinkID(url string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(url))
	return "ik" + strconv.FormatUint(h.Sum64(), 36)
}
