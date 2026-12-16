package render

import (
	"fmt"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/kazuph/ikesu/internal/layout"
	"github.com/kazuph/ikesu/internal/model"
)

// MobileSwitchWidth is the ≡ button at the header's left edge, with the
// blank cells around the icon (no divider line).
const MobileSwitchWidth = 4

func MobileSwitchRect(s *model.AppState) layout.Rect {
	// The ≡ button opens the space switcher from the top-left corner.
	return layout.Rect{X: 0, Y: 0, W: min(MobileSwitchWidth, s.Cols), H: min(2, s.Rows)}
}

func mobileTabLabel(w *model.Workspace) string {
	label := fmt.Sprintf(" tab %d", w.ActiveTab+1)
	if len(w.Tabs) > 1 {
		label += fmt.Sprintf(" · %d/%d", w.ActiveTab+1, len(w.Tabs))
	}
	return label
}

// MobileTabLabelRect is the header's " tab N · i/n" label while the switcher
// is closed; a tap on it moves to the next tab.
func MobileTabLabelRect(s *model.AppState) layout.Rect {
	w := s.ActiveWorkspace()
	if w == nil || s.Rows < 1 {
		return layout.Rect{}
	}
	label := mobileTabLabel(w)
	width := ansi.StringWidth(label)
	ox := MobileSwitchRect(s).X + MobileSwitchRect(s).W
	if x := s.Cols - width - 1; x > ox+1 {
		return layout.Rect{X: x, Y: 0, W: width, H: 1}
	}
	return layout.Rect{}
}

// MobileHeaderRows is the narrow layout's header above the panes and the switcher.
const MobileHeaderRows = 2

// MobileSwitcherRect is the screen the open switcher covers below the header.
func MobileSwitcherRect(s *model.AppState) layout.Rect {
	return layout.Rect{X: 0, Y: MobileHeaderRows, W: s.Cols, H: max(0, s.Rows-MobileHeaderRows)}
}

// UseSwitcherSidebar puts s into the geometry in which the open switcher
// draws and hit-tests the regular left sidebar, with every sidebar setting
// unchanged: the sidebar is the whole switcher, row 0 is the screen's row
// MobileHeaderRows, and its border column lies just past the right edge.
// panel is the left plugin block the sidebar keeps at its bottom. restore
// puts back the fields it changed.
func UseSwitcherSidebar(s *model.AppState, panel *SidebarPanel) (restore func()) {
	saved := *s
	restore = func() {
		s.Cols, s.Rows, s.MobileWidthThreshold = saved.Cols, saved.Rows, saved.MobileWidthThreshold
		s.SidebarVisible, s.SidebarHidden, s.SidebarCollapsedHidden = saved.SidebarVisible, saved.SidebarHidden, saved.SidebarCollapsedHidden
		s.SidebarSize, s.SidebarMin, s.SidebarMax = saved.SidebarSize, saved.SidebarMin, saved.SidebarMax
		s.SidebarPresetActive, s.RightSidebarMode, s.Portrait = saved.SidebarPresetActive, saved.RightSidebarMode, saved.Portrait
		s.SidebarPanelRows = saved.SidebarPanelRows
	}
	rect := MobileSwitcherRect(s)
	width := rect.W + 1 // the border column is not on screen
	lo, _, _ := s.SidebarBounds()
	s.Cols, s.Rows, s.MobileWidthThreshold = width, rect.H, 0
	s.SidebarVisible, s.SidebarHidden, s.SidebarCollapsedHidden = true, false, false
	s.SidebarSize, s.SidebarMin, s.SidebarMax = width, min(lo, width), width
	s.SidebarPresetActive, s.RightSidebarMode, s.Portrait = false, "hidden", false
	s.SidebarPanelRows = 0
	if panel != nil {
		s.SidebarPanelRows = SidebarPanelRows(panel, max(0, s.SidebarArea().H-5))
	}
	return restore
}

// MobileSwitcherInput is what the open switcher draws: the regular left
// sidebar with the user's sidebar settings, in UseSwitcherSidebar's
// coordinates.
func MobileSwitcherInput(in Input) Input {
	s := *in.State
	UseSwitcherSidebar(&s, in.SidebarPanel)
	in.State = &s
	return in
}

func drawMobile(f *Frame, in Input, out *Output, machines *MachineSidebar) {
	s := in.State
	header := uv.Style{Bg: f.Palette.PopupBG}
	if in.ServerUI {
		header.Fg = f.Palette.Text
	}
	f.Fill(0, 0, s.Cols, min(2, s.Rows), " ", header)
	switcher := MobileSwitchRect(s)
	switchFill := uv.Style{Bg: f.Palette.Surface}
	if in.ServerUI {
		switchFill.Fg = f.Palette.Text
	}
	f.Fill(switcher.X, 0, switcher.W, min(2, s.Rows), " ", switchFill)
	// The button's last column stays blank: it separates the icon from the
	// header text without a vertical line.
	divider := switcher.X + switcher.W - 1
	// The header text starts at ox, right after the button.
	ox := switcher.X + switcher.W
	name := "spaces"
	if w := s.ActiveWorkspace(); w != nil {
		name = in.WorkspaceNames[s.Active]
		if name == "" || w.CustomName {
			name = WorkspaceDisplayName(w, in.Panes)
		}
	}
	icon := "≡"
	if in.MobileSwitcher {
		// The same button closes the open switcher.
		icon = "×"
	}
	f.Text(switcher.X+1, 0, icon, uv.Style{Fg: f.Palette.Text, Bg: f.Palette.Surface, Attrs: uv.AttrBold}, divider)
	if in.MobileSwitcher {
		if in.ServerUI {
			f.Fill(ox, 1, max(0, s.Cols-ox), 1, " ", uv.Style{Bg: f.Palette.PopupBG})
		}
		f.Fill(ox, 0, max(0, s.Cols-ox), 1, " ", uv.Style{Fg: f.Palette.Text, Bg: f.Palette.PopupBG, Attrs: uv.AttrBold})
		f.Text(ox, 0, " switch", uv.Style{Fg: f.Palette.Text, Bg: f.Palette.PopupBG, Attrs: uv.AttrBold}, s.Cols)
		f.Text(ox, 1, " × close", uv.Style{Fg: f.Palette.Overlay1, Bg: f.Palette.PopupBG}, s.Cols)
	} else {
		glyph := wsGlyph(s, s.Active, in)
		if glyph.Rune == " " {
			glyph.Rune = "·"
		}
		f.Text(ox+1, 0, glyph.Rune, uv.Style{Fg: f.ThemeColor(glyph.Color), Bg: f.Palette.PopupBG}, s.Cols)
		nameEnd := s.Cols
		if r := MobileTabLabelRect(s); r.W > 0 {
			nameEnd = r.X - 1
			f.Text(r.X, 0, mobileTabLabel(s.ActiveWorkspace()), uv.Style{Fg: f.Palette.Overlay1, Bg: f.Palette.PopupBG}, s.Cols)
		}
		f.Text(ox+3, 0, truncate(name, max(0, nameEnd-ox-3)), uv.Style{Fg: f.Palette.Text, Bg: f.Palette.PopupBG, Attrs: uv.AttrBold}, max(ox, nameEnd))
		counts := map[string]int{}
		for _, pane := range in.Panes {
			if pane != nil && pane.Status.Key != "" && pane.Status.Key != "unknown" {
				counts[pane.Status.Key]++
			}
		}
		summary := "no agents"
		primary := ""
		style := uv.Style{Fg: f.Palette.Overlay1, Bg: f.Palette.PopupBG}
		switch {
		case counts["blocked"] > 0:
			primary = "blocked"
			summary = fmt.Sprintf("◉ %d blocked", counts["blocked"])
			style.Fg, style.Attrs = f.Palette.Red, uv.AttrBold
		case counts["working"] > 0:
			primary = "working"
			summary = fmt.Sprintf("%d working", counts["working"])
			style.Fg, style.Attrs = f.Palette.Yellow, uv.AttrBold
		case counts["done"] > 0:
			primary = "done"
			summary = fmt.Sprintf("● %d", counts["done"])
			style.Fg, style.Attrs = f.Palette.Green, uv.AttrBold
			if in.ServerUI {
				summary += " done"
				style.Fg = f.Palette.Accent
			}
		case counts["idle"] > 0:
			primary = "idle"
			summary = "all idle"
		}
		summaryX := ox + 1
		if primary == "" && ansi.StringWidth(summary) > max(0, s.Cols-ox-2) {
			f.Set(ox+1, 1, " ", uv.Style{Fg: f.Palette.Dim, Bg: f.Palette.PopupBG})
			summary, summaryX = "…", ox+2
			style.Fg = f.Palette.Dim
		}
		x := f.Text(summaryX, 1, summary, style, s.Cols)
		if in.ServerUI {
			for _, key := range []string{"blocked", "working", "done", "idle"} {
				if key == primary || counts[key] == 0 {
					continue
				}
				x = f.Text(x, 1, " · ", uv.Style{Fg: f.Palette.Dim, Bg: f.Palette.PopupBG}, s.Cols)
				x = f.Text(x, 1, fmt.Sprintf("%d %s", counts[key], key), uv.Style{Fg: f.Palette.Overlay1, Bg: f.Palette.PopupBG}, s.Cols)
			}
			if counts["blocked"] > 0 && divider-1 > switcher.X+1 {
				// A badge in the button's top-right corner, beside ≡.
				f.Set(divider-1, 0, "●", uv.Style{Fg: f.Palette.Red, Bg: f.Palette.Surface})
			}
		}
	}
	if !in.MobileSwitcher {
		return
	}
	out.AnchorVisible = false
	drawSwitcherSidebar(f, in, machines)
}

// drawSwitcherSidebar draws the regular left sidebar (or the composed
// machine list) into the switcher, the same rows and styles the wide
// layout shows. Machine hit areas move with it.
func drawSwitcherSidebar(f *Frame, in Input, machines *MachineSidebar) {
	rect := MobileSwitcherRect(in.State)
	if rect.W <= 0 || rect.H <= 0 {
		return
	}
	sw := MobileSwitcherInput(in)
	sub := NewFrame(sw.State.Cols, sw.State.Rows)
	sub.Palette = f.Palette
	drawSidebar(sub, sw.State, sw)
	if machines != nil {
		machines.draw(sub, sw)
		for i := range machines.Hits {
			h := &machines.Hits[i]
			h.Rect.Y += rect.Y
			if h.SectionNew.W > 0 {
				h.SectionNew.Y += rect.Y
			}
			if h.koiLane.W > 0 {
				h.koiLane.Y += rect.Y
			}
		}
	}
	if !sw.LegacySidebarControls {
		drawSidebarMenu(sub, sw.State, sw.ServerUI, sw.SidebarMenuRight)
	}
	for y := 0; y < rect.H; y++ {
		for x := 0; x < rect.W; x++ {
			cell := *sub.Cell(x, y)
			if cell.Width == 2 && x+1 >= rect.W {
				// A wide glyph cut by the screen edge leaves its ground.
				cell = uv.Cell{Content: " ", Width: 1, Style: uv.Style{Bg: cell.Style.Bg}}
			}
			*f.Cell(rect.X+x, rect.Y+y) = cell
		}
	}
}
