package model

// The display preference is independent of temporary adaptation to a narrow terminal.
const MinimumPaneAreaWidth = 40

// Preset selections reserve at least 20 cells for the center pane.
const MinimumPresetPaneAreaWidth = 20

type CmdToggleRightSidebar struct{}

func (CmdToggleRightSidebar) isCommand() {}

func (s *AppState) ToggleSidebar() {
	if s.SidebarVisible {
		s.SidebarVisible = false
		s.SidebarHidden = false
	} else if s.SidebarCollapsedHidden || s.SidebarHidden {
		s.SidebarVisible = true
		s.SidebarSize = s.ExpandedSidebarWidth()
		s.SidebarHidden = false
	} else {
		s.SidebarHidden = true
	}
}

// PortraitScreen judges a screen taller than wide. Pixel geometry wins when
// both sides are known; otherwise two rows count as one column's height.
func PortraitScreen(cols, rows, xpixel, ypixel int) bool {
	if xpixel > 0 && ypixel > 0 {
		return ypixel > xpixel
	}
	return rows*2 > cols
}

// SetBrowserOpen replaces the spaces whose desktop browser is open and
// reports whether anything changed.
func (s *AppState) SetBrowserOpen(open map[WorkspaceID]bool) bool {
	if len(open) == 0 {
		open = nil
	}
	if len(open) == len(s.BrowserOpen) {
		same := true
		for id, on := range open {
			if s.BrowserOpen[id] != on {
				same = false
				break
			}
		}
		if same {
			return false
		}
	}
	s.BrowserOpen = open
	s.BrowserGeneration++
	return true
}

// BrowserShown reports whether this screen has the desktop browser of the
// displayed space beside it.
func (s *AppState) BrowserShown() bool {
	ws := s.ActiveWorkspace()
	return s.BrowserBeside && ws != nil && s.BrowserOpen[ws.ID]
}

// BrowserHidesRightSidebar is the default while the browser is shown: the
// right sidebar gives its columns to the panes. The toggle shows it again
// until the browser opens or closes somewhere.
func (s *AppState) BrowserHidesRightSidebar() bool {
	return s.BrowserShown() && s.RightSidebarMode != "hidden" &&
		(s.RightSidebarBrowserShown == 0 || s.RightSidebarBrowserShown != s.BrowserGeneration)
}

// RightSidebarShown reports whether the right sidebar takes columns now.
func (s *AppState) RightSidebarShown() bool {
	return !s.Portrait && s.RightSidebarMode != "hidden" && !s.BrowserHidesRightSidebar()
}

// ToggleRightSidebarVisible closes a shown right sidebar, or opens a hidden
// one in openMode ("" for the full width, "compact"). Unlike
// ToggleRightSidebar it never stops at compact on the way.
func (s *AppState) ToggleRightSidebarVisible(openMode string) {
	if s.Portrait {
		return
	}
	if s.RightSidebarShown() {
		if s.BrowserShown() {
			s.RightSidebarBrowserShown = s.BrowserGeneration
		}
		s.RightSidebarMode = "hidden"
		return
	}
	if s.BrowserShown() {
		s.RightSidebarBrowserShown = s.BrowserGeneration
	}
	if s.RightSidebarMode != "hidden" {
		// Hidden by the browser: showing it keeps the mode the user chose.
		return
	}
	if openMode != "compact" {
		openMode = ""
		s.RightSidebarSize = s.ExpandedRightSidebarWidth()
	}
	s.RightSidebarMode = openMode
}

func (s *AppState) ToggleRightSidebar() {
	if s.Portrait {
		return
	}
	if s.BrowserHidesRightSidebar() {
		// The first press brings back the mode the user chose.
		s.RightSidebarBrowserShown = s.BrowserGeneration
		return
	}
	if s.BrowserShown() {
		s.RightSidebarBrowserShown = s.BrowserGeneration
	}
	switch s.RightSidebarMode {
	case "":
		s.RightSidebarMode = "compact"
	case "compact":
		s.RightSidebarMode = "hidden"
	default:
		s.RightSidebarMode = ""
		s.RightSidebarSize = s.ExpandedRightSidebarWidth()
	}
}
func (s *AppState) ExpandedRightSidebarWidth() int {
	if s.RightSidebarSize <= 0 {
		_, _, normal := s.SidebarBounds()
		return normal
	}
	lo, hi, _ := s.SidebarBounds()
	return max(lo, min(hi, s.RightSidebarSize))
}
func (s *AppState) leftSidebarWidth() int {
	if s.Mobile() {
		return 0
	}
	if s.SidebarVisible {
		return s.presetSidebarWidth(s.ExpandedSidebarWidth())
	}
	if s.SidebarHidden {
		return 0
	}
	lo, _, _ := s.SidebarBounds()
	if s.SidebarSize >= SidebarCollapsedWidth && s.SidebarSize < lo {
		return s.SidebarSize
	}
	if s.SidebarCollapsedHidden {
		return 0
	}
	return SidebarCollapsedWidth
}

// LandscapeRightSidebarWidth is the width the right sidebar takes once the
// screen returns to landscape.
func (s *AppState) LandscapeRightSidebarWidth() int {
	landscape := *s
	landscape.Portrait = false
	return landscape.rightSidebarWidth()
}

func (s *AppState) rightSidebarWidth() int {
	if s.Mobile() || s.Portrait || s.RightSidebarMode == "hidden" || s.BrowserHidesRightSidebar() {
		return 0
	}
	w := s.ExpandedRightSidebarWidth()
	if s.RightSidebarMode == "compact" {
		w = SidebarCollapsedWidth
		lo, _, _ := s.SidebarBounds()
		if s.RightSidebarSize >= SidebarCollapsedWidth && s.RightSidebarSize < lo {
			w = s.RightSidebarSize
		}
	}
	if s.SidebarPresetActive {
		return s.presetSidebarWidth(w)
	}
	available := s.Cols - s.leftSidebarWidth() - MinimumPaneAreaWidth
	if w > available {
		w = SidebarCollapsedWidth
	}
	if w > available {
		w = 0
	}
	return w
}
func (s *AppState) RightSidebarArea() Rect {
	w := s.rightSidebarWidth()
	return Rect{X: max(0, s.Cols-w), W: w, H: max0(s.Rows)}
}

// RightSidebarCompact includes both the user's compact mode and narrow-screen adaptation.
func (s *AppState) RightSidebarCompact() bool {
	return s.RightSidebarMode == "compact" || s.RightSidebarArea().W == SidebarCollapsedWidth
}

// Equal caps keep narrow <= normal <= wide even when the configured left and
// right defaults differ. The requested widths remain intact for larger screens.
func (s *AppState) presetSidebarWidth(width int) int {
	if !s.SidebarPresetActive {
		return width
	}
	return min(width, max(0, (s.Cols-MinimumPresetPaneAreaWidth)/2))
}

// endStrayZooms ends the zoom of a tab whose focus moved off the zoomed
// pane (a split that takes focus, a focus move): a zoomed tab shows only
// that pane, so keys must not go to another one. It reports a change.
func (s *AppState) endStrayZooms() bool {
	changed := false
	for _, ws := range s.Workspaces {
		for _, t := range ws.Tabs {
			if t.Zoomed != 0 && t.Layout != nil && (t.Layout.PaneCount() <= 1 || !t.Layout.HasPane(t.Zoomed) || t.Layout.Focused() != t.Zoomed) {
				t.Zoomed = 0
				changed = true
			}
		}
	}
	return changed
}

// ToggleSidebarVisible opens or closes the left sidebar: shown at any
// width it is hidden; hidden it opens expanded, or collapsed when
// openCollapsed.
func (s *AppState) ToggleSidebarVisible(openCollapsed bool) {
	if s.SidebarArea().W > 0 {
		s.SidebarVisible, s.SidebarHidden = false, true
		return
	}
	s.SidebarHidden = false
	s.SidebarVisible = !openCollapsed
	if s.SidebarVisible {
		s.SidebarSize = s.ExpandedSidebarWidth()
	}
}
