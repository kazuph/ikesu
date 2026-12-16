package render

import (
	"testing"

	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/model"
)

// switcherReference is the same input on a wide screen whose left sidebar
// has the switcher's size: the switcher must draw exactly these rows.
func switcherReference(in Input) Input {
	s := *in.State
	width := in.State.Cols + 1
	s.MobileWidthThreshold = 0
	s.Rows = in.State.Rows - MobileHeaderRows
	s.SidebarVisible, s.SidebarHidden, s.SidebarCollapsedHidden, s.SidebarPresetActive = true, false, false, false
	s.SidebarSize, s.SidebarMax = width, width
	s.RightSidebarMode = "hidden"
	s.Cols = width + model.MinimumPaneAreaWidth
	in.State = &s
	in.MobileSwitcher = false
	return in
}

// switcherLines returns the switcher's rows and the reference sidebar's rows.
func switcherLines(t *testing.T, in Input, machines func() *MachineSidebar) (got, want []string) {
	t.Helper()
	in.MobileSwitcher = true
	var m *MachineSidebar
	if machines != nil {
		m = machines()
	}
	f := ComposeMachines(in, m).Frame
	ref := switcherReference(in)
	if machines != nil {
		m = machines()
		if len(m.Groups) > 0 && m.Groups[0].ID == "local" {
			m.Groups[0].Input = &ref
		}
	}
	rf := ComposeMachines(ref, m).Frame
	for y := 0; y < in.State.Rows-MobileHeaderRows; y++ {
		got = append(got, cropLine(f, y+MobileHeaderRows, in.State.Cols))
		want = append(want, cropLine(rf, y, in.State.Cols))
	}
	return got, want
}

func cropLine(f *Frame, y, w int) string {
	s := ""
	for x := 0; x < w && x < f.W; x++ {
		if c := f.Cell(x, y); c != nil && c.Width > 0 {
			s += c.Content
		}
	}
	return s
}

func sameLines(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("rows %d, want %d", len(got), len(want))
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("switcher row %d = %q\nsidebar row %d = %q\nswitcher:\n%s\nsidebar:\n%s", i, got[i], i, want[i], joinLines(got), joinLines(want))
		}
	}
}

func joinLines(lines []string) string {
	s := ""
	for _, l := range lines {
		s += "|" + l + "|\n"
	}
	return s
}

// The open switcher is the regular left sidebar: section headings, space
// cards with their status and pane rows, the user's density and the footer.
func TestMobileSwitcherDrawsTheRegularSidebar(t *testing.T) {
	for _, density := range []string{"", "slim", "full"} {
		t.Run(density, func(t *testing.T) {
			s := model.New(t.TempDir(), 40, 30)
			s.MobileWidthThreshold = 64
			s.Apply(model.CmdSetSection{Index: 0, Section: model.SectionWork})
			s.Apply(model.CmdNewWorkspace{Cwd: t.TempDir(), Section: model.SectionFavorite})
			s.Apply(model.CmdSelectWorkspace{Index: 0})
			c := config.Config{}
			c.UI.WorkspacePanelDensity = density
			c.UI.TransparentSidebarCards = density == "full"
			s.WorkspaceDensity = c.WorkspaceDensity()
			in := Input{State: s, ServerUI: true, SidebarConfig: c, WorkspaceNames: map[int]string{0: "alpha", 1: "beta"}}
			got, want := switcherLines(t, in, nil)
			sameLines(t, got, want)
			text := joinLines(got)
			for _, part := range []string{"work", "favorite", "alpha", "beta", "[menu]"} {
				if !contains(text, part) {
					t.Fatalf("switcher lacks %q:\n%s", part, text)
				}
			}
		})
	}
}

func contains(s, part string) bool {
	for i := 0; i+len(part) <= len(s); i++ {
		if s[i:i+len(part)] == part {
			return true
		}
	}
	return false
}

// With several machines the switcher is the composed machine list, in the
// machine_sidebar_style the user chose, and its hit areas are on screen.
func TestMobileSwitcherComposesMachinesInTheChosenStyle(t *testing.T) {
	var lines [2][]string
	for i, style := range []string{config.MachineSidebarRules, config.MachineSidebarBands} {
		c := config.Config{}
		c.UI.MachineSidebarStyle = style
		s := model.New(t.TempDir(), 40, 30)
		s.MobileWidthThreshold = 64
		remote := Input{ServerUI: true, SidebarConfig: c, State: model.New(t.TempDir(), 160, 30)}
		remote.State.Workspaces[0].Name, remote.State.Workspaces[0].CustomName = "far-space", true
		in := Input{ServerUI: true, SidebarConfig: c, State: s, WorkspaceNames: map[int]string{0: "near-space"}}
		var composed *MachineSidebar
		got, want := switcherLines(t, in, func() *MachineSidebar {
			local := in
			local.MobileSwitcher = true
			m := &MachineSidebar{Active: "local", Groups: []MachineGroup{{ID: "local", Label: "Local", Status: "online", Input: &local}, {ID: "remote", Label: "Remote", Status: "online", Input: &remote}}}
			if composed == nil {
				composed = m
			}
			return m
		})
		sameLines(t, got, want)
		for _, part := range []string{"Remote", "near-space", "far-space"} {
			if lineIndex(got, part) < 0 {
				t.Fatalf("%s: switcher lacks %q:\n%s", style, part, joinLines(got))
			}
		}
		far := lineIndex(got, "far-space") + MobileHeaderRows
		hit := false
		for _, h := range composed.Hits {
			if h.Rect.Y < MobileHeaderRows {
				t.Fatalf("%s: hit above the switcher: %+v", style, h)
			}
			if h.Machine == "remote" && h.Row.Kind == RowWorkspace && h.Rect.Y == far {
				hit = true
			}
		}
		if !hit {
			t.Fatalf("%s: no hit on the remote space's row %d: %+v", style, far, composed.Hits)
		}
		lines[i] = got
	}
	if joinLines(lines[0]) == joinLines(lines[1]) {
		t.Fatal("machine_sidebar_style made no difference in the switcher")
	}
}
