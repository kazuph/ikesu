package render

import (
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/kazuph/ikesu/internal/layout"
	"github.com/kazuph/ikesu/internal/model"
)

// CommandHints are the ⌘ keys drawn over the left sidebar while ⌘ is held:
// on each space card the key that jumps to it (⌘1…⌘9), and ⌘J / ⌘K on the
// stop the next / previous press moves to.
type CommandHints struct {
	// Workspaces is keyed by the index in State.Workspaces.
	Workspaces map[int]string
	Sections   map[model.Section]string
	// Panels is keyed by the plugin Key.
	Panels map[string]string
}

// AddCommandHint appends label to what a hint map already holds for key.
func AddCommandHint[K comparable](m map[K]string, key K, label string) {
	if label == "" {
		return
	}
	if prev := m[key]; prev != "" {
		label = prev + " " + label
	}
	m[key] = label
}

// drawCommandHint puts label at the right end of a row, in a chip that
// stands out from the sidebar. A row too narrow for it keeps its content.
func drawCommandHint(f *Frame, x, y, width int, label string) {
	w := ansi.StringWidth(label) + 2
	if label == "" || width < w+4 {
		return
	}
	style := uv.Style{Fg: f.Palette.Accent, Attrs: uv.AttrReverse | uv.AttrBold}
	f.Text(x+width-w, y, " "+label+" ", style, x+width)
}

// beforeButton is the width of a row from x up to one column before the
// button at its right end (the whole row when there is none).
func beforeButton(button layout.Rect, x, width int) int {
	if button.W <= 0 {
		return width
	}
	return max(0, button.X-1-x)
}

// drawCommandHints draws in.CommandHints over the left sidebar rows.
func drawCommandHints(f *Frame, s *model.AppState, in Input, view SidebarView, ix, iw int) {
	hints := in.CommandHints
	if hints == nil {
		return
	}
	for _, pos := range view.Rows {
		if pos.Right {
			continue
		}
		switch pos.Row.Kind {
		case RowWorkspace:
			drawCommandHint(f, ix, pos.Y, iw, hints.Workspaces[pos.Row.Ws])
		case RowSection:
			// Left of the heading's [new], which stays readable.
			drawCommandHint(f, ix, pos.Y, beforeButton(SectionNewRect(ix, pos.Y, iw), ix, iw), hints.Sections[pos.Row.Section])
		case RowAgent, RowSep, RowTitle, RowRule, RowBlank, RowGit, RowCardBlank, RowJob,
			RowMobileSpaces, RowMobileNewWorkspace, RowMobileTabs, RowMobileNewTab,
			RowMobileTab, RowMobileMenu, RowMobileMenuItem, RowMobileOyagoi, RowMobileForeignOyagoi:
		}
	}
}

// hintStop is the stop a hint on this row belongs to: a heading, or the
// first line of a space card.
func (r machineRow) hintStop(groups []MachineGroup) (SidebarStop, bool) {
	if stop, ok := r.headingStop(groups); ok {
		return stop, true
	}
	if r.offline || r.gap || r.statusLine != "" || r.header || r.oyagoi || r.row.Kind != RowWorkspace {
		return SidebarStop{}, false
	}
	group := groups[r.group]
	if group.Input == nil || group.Input.State == nil || r.row.Ws < 0 || r.row.Ws >= len(group.Input.State.Workspaces) {
		return SidebarStop{}, false
	}
	return SidebarStop{Kind: StopWorkspace, Machine: group.ID, Workspace: group.Input.State.Workspaces[r.row.Ws].ID, Oyagoi: r.hqWorkspace}, true
}
