package tui

import (
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/kazuph/ikesu/internal/input"
	"github.com/kazuph/ikesu/internal/render"
	"github.com/kazuph/ikesu/internal/sidebarplugin"
)

func (a *App) mobileMouse(ev input.Event) bool {
	if !a.st.Mobile() {
		return false
	}
	m := ev.Mouse
	if a.mobileSwitcher && (a.sidebarGesture != nil || a.sidebarBar != nil) {
		// A press in the switcher keeps its motion and release.
		a.switcherSidebarMouse(ev)
		return true
	}
	if pointIn(m.X, m.Y, render.MobileSwitchRect(a.st)) {
		if ev.Kind == input.KindMouseClick && m.Button == uv.MouseLeft {
			a.mobileSwitcher = !a.mobileSwitcher
			if a.mobileSwitcher {
				a.mobileScroll = 0
			}
		}
		return true
	}
	if !a.mobileSwitcher {
		if ev.Kind == input.KindMouseClick && m.Button == uv.MouseLeft && pointIn(m.X, m.Y, render.MobileTabLabelRect(a.st)) {
			// The header has no tab strip: its tab label moves to the next tab.
			a.cycleTab(1)
		}
		return m.Y < render.MobileHeaderRows
	}
	if m.Y < render.MobileHeaderRows {
		// The open switcher's header reads "switch / × close": a tap closes it.
		if ev.Kind == input.KindMouseClick && m.Button == uv.MouseLeft {
			a.mobileSwitcher = false
		}
		return true
	}
	a.switcherSidebarMouse(ev)
	return true
}

// switcherSidebarMouse hands the open switcher's mouse to the regular left
// sidebar's handlers, in the geometry the switcher draws it with. Choosing a
// space or pane, or opening a menu or dialog, closes the switcher.
func (a *App) switcherSidebarMouse(ev input.Event) {
	rect := render.MobileSwitcherRect(a.st)
	ev.Mouse.Y -= rect.Y
	active, pane, menu, dialog := a.st.Active, a.focusedPane(), a.menu, a.dialog
	deferred := a.deferResize
	a.deferResize = true
	a.switcherGeometry = true
	restore := render.UseSwitcherSidebar(a.st, a.sidebarPanel(sidebarplugin.Left))
	switch {
	case a.sidebarBar != nil:
		a.sidebarScrollbarMouse(ev)
	case a.sidebarGesture != nil:
		a.sidebarGestureMouse(ev)
	default:
		switch ev.Kind {
		case input.KindMouseClick:
			a.sidebarClick(ev.Mouse)
		case input.KindMouseWheel:
			a.wheel(ev.Mouse)
		case input.KindKey, input.KindMouseRelease, input.KindMouseMotion, input.KindPaste, input.KindFocus,
			input.KindBlur, input.KindUnknown, input.KindTerminalReport, input.KindKeyRelease:
		}
	}
	restore()
	a.switcherGeometry = false
	a.deferResize = deferred
	if !deferred {
		a.flushResize()
	}
	if a.switcherPreferences {
		a.switcherPreferences = false
		a.saveViewPreferences()
	}
	if a.menu != nil && a.menu != menu {
		// Menus open where the press was on screen.
		a.menu.m.Y += rect.Y
	}
	if a.st.Active != active || a.focusedPane() != pane || a.menu != nil && a.menu != menu || a.dialog != nil && a.dialog != dialog {
		a.mobileSwitcher = false
	}
}
