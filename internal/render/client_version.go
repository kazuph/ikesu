package render

import (
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/kazuph/ikesu/internal/layout"
)

// clientVersionRect returns the free cells beside [menu] on the sidebar's last
// row, keeping one blank cell next to each control.
func clientVersionRect(in Input) layout.Rect {
	s := in.State
	area := s.SidebarArea()
	if !s.SidebarVisible || s.Mobile() || area.H < 4 {
		return layout.Rect{}
	}
	start, end := area.X, area.X+area.W-1 // divider
	if !in.ServerUI {
		end -= 2 // blank cell and collapse button
	}
	// Older servers put their own controls elsewhere on this row.
	control := sidebarMenuRect(s, in.ServerUI, in.SidebarMenuRight)
	if in.LegacySidebarControls {
		control = LegacySidebarPresetRect(s)
	}
	if control.W == 0 {
		return layout.Rect{}
	}
	if in.SidebarMenuRight && !in.LegacySidebarControls {
		end = control.X - 1
	} else {
		start = control.X + control.W + 1
	}
	return layout.Rect{X: start, Y: area.Y + area.H - 1, W: max(0, end-start), H: 1}
}

// drawClientVersion right-aligns the running version on the [menu] row. A
// narrow sidebar drops the name, then the whole label.
func drawClientVersion(f *Frame, in Input, version string, notice bool) {
	// Copy feedback uses this row, and so do notices without a [menu] on it.
	if version == "" || in.Copied != "" || notice && in.LegacySidebarControls {
		return
	}
	r := clientVersionRect(in)
	label := "ikesu v" + version
	if ansi.StringWidth(label) > r.W {
		label = "v" + version
	}
	width := ansi.StringWidth(label)
	if width > r.W {
		return
	}
	style := uv.Style{Fg: f.Palette.Dim}
	if in.ServerUI {
		style.Bg = f.Palette.PopupBG
	}
	f.Text(r.X+r.W-width, r.Y, label, style, r.X+r.W)
}
