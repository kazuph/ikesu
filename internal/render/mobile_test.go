package render

import (
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/kazuph/ikesu/internal/model"
	"reflect"
	"strings"
	"testing"
)

func TestMobileEmptySummaryUsesObservedNarrowHeaderPadding(t *testing.T) {
	for _, server := range []bool{false, true} {
		for _, tc := range []struct {
			width int
			label string
		}{{14, "  …       "}, {15, " no agents "}} {
			s := model.New(t.TempDir(), tc.width, 25)
			s.MobileWidthThreshold = 64
			f := Compose(Input{State: s, ServerUI: server}).Frame
			// The summary starts after the ≡ button at the left edge.
			sw := MobileSwitchRect(s)
			ox := sw.X + sw.W
			if tc.width == 14 && f.Cell(ox+1, 1).Style.Fg != f.Palette.Dim {
				t.Fatal("collapsed agent summary changed the preceding blank's color")
			}
			if tc.width == 14 && f.Cell(ox+2, 1).Style.Fg != f.Palette.Dim {
				t.Fatal("collapsed agent summary changed the ellipsis color")
			}
			for x, ch := range []rune(tc.label) {
				if f.Cell(ox+x, 1).Content != string(ch) {
					t.Fatalf("width %d server=%t: summary at %d", tc.width, server, x)
				}
			}
		}
	}
}

func TestMobileNarrowHeaderReservesGapBeforeTabCount(t *testing.T) {
	for _, tc := range []struct {
		width int
		name  string
	}{{18, "pa…"}, {19, "par…"}, {20, "pari…"}, {21, "parity"}} {
		s := model.New(t.TempDir(), tc.width, 25)
		s.MobileWidthThreshold = 64
		f := Compose(Input{State: s, ServerUI: true, WorkspaceNames: map[int]string{0: "parity"}}).Frame
		sw := MobileSwitchRect(s)
		start := sw.X + sw.W + 3
		end := start + len([]rune(tc.name))
		for i, ch := range []rune(tc.name) {
			if f.Cell(start+i, 0).Content != string(ch) {
				t.Fatalf("width %d: workspace name differs at %d", tc.width, i)
			}
		}
		if c := f.Cell(end, 0); c.Content != " " || c.Style.Attrs&uv.AttrBold != 0 {
			t.Fatalf("width %d: name touches tab count", tc.width)
		}
	}
}

func TestG2MobileSectionRowsNumberNameGitPriorityAndStyles(t *testing.T) {
	s := model.New("/tmp/name", 24, 30)
	s.MobileWidthThreshold = 64
	s.Apply(model.CmdSetSection{Index: 0, Section: model.SectionWork})
	s.Apply(model.CmdNewWorkspace{Cwd: "/tmp/other", Section: model.SectionPersonal})
	s.Apply(model.CmdSelectWorkspace{Index: 0})
	in := Input{State: s, MobileSwitcher: true, WorkspaceNames: map[int]string{0: "a-very-long-workspace-name"}, Git: map[int]GitStatus{0: {Branch: "a-long-branch-name", Ahead: 2, Behind: 1, Added: 42, Deleted: 3}}}
	rows := MobileRows(s, nil)
	if len(rows) != 12 || rows[0].Kind != RowMobileSpaces || rows[1].Kind != RowMobileNewWorkspace || rows[2].Kind != RowSection || rows[3].Kind != RowWorkspace || rows[4].Kind != RowGit {
		t.Fatal(rows)
	}
	out := Compose(in)
	line := func(y int) string {
		var b strings.Builder
		for x := 0; x < s.Cols; x++ {
			if c := out.Frame.Cell(x, y); c != nil {
				b.WriteString(c.Content)
			}
		}
		return b.String()
	}
	if strings.TrimRight(line(3), " ") != "  spaces" || strings.TrimRight(line(5), " ") != "  ▾ 💼 work" {
		t.Fatalf("header/blank: %q / %q", line(3), line(5))
	}
	if !strings.HasPrefix(line(6), "   · ") || !strings.HasSuffix(line(6), "…") {
		t.Fatal(line(6))
	}
	for _, cell := range []struct {
		x, y   int
		fg, bg any
		bold   bool
	}{{3, 6, Dim, nil, false}, {5, 6, Text, nil, true}, {2, 5, out.Frame.Palette.Overlay1, nil, true}} {
		c := out.Frame.Cell(cell.x, cell.y)
		if !reflect.DeepEqual(c.Style.Fg, cell.fg) || (c.Style.Attrs&uv.AttrBold != 0) != cell.bold || !reflect.DeepEqual(c.Style.Bg, cell.bg) {
			t.Fatalf("cell %d/%d %+v", cell.x, cell.y, c)
		}
	}
	if !strings.HasPrefix(line(7), "   a-long-branch-name") || !strings.HasSuffix(line(7), "…") {
		t.Fatal(line(7))
	}
	if !reflect.DeepEqual(out.Frame.Cell(3, 7).Style.Fg, Dim) || !strings.Contains(line(10), "shell · tab 1") || !reflect.DeepEqual(out.Frame.Cell(3, 10).Style.Fg, Dim) {
		t.Fatal("branch and shell detail style")
	}
	s.Apply(model.CmdToggleSection{Section: model.SectionWork})
	for _, r := range MobileRows(s, nil) {
		if (r.Kind == RowWorkspace || r.Kind == RowGit) && r.Ws == 0 {
			t.Fatal("collapsed workspace survived")
		}
	}
	if !strings.HasPrefix(func() string { f := Compose(in).Frame; return f.Cell(2, 5).Content }(), "▸") {
		t.Fatal("collapsed arrow")
	}
	s.Cols = 65
	if s.Mobile() || s.PanesArea().X == 0 {
		t.Fatal("threshold boundary")
	}
	s.Cols = 64
	if !s.Mobile() || s.PanesArea().X != 0 || s.PanesArea().Y != 2 || s.SidebarArea().W != 0 {
		t.Fatal("mobile geometry")
	}
}

// The switcher button sits at the top-left as a ≡ icon; the open switcher
// shows × in the same place and "× close" under the title.
func TestMobileSwitchButtonIsLeftHamburger(t *testing.T) {
	for _, server := range []bool{false, true} {
		s := model.New(t.TempDir(), 40, 25)
		s.MobileWidthThreshold = 64
		sw := MobileSwitchRect(s)
		if sw.X != 0 || sw.Y != 0 || sw.W != MobileSwitchWidth || sw.H != 2 {
			t.Fatalf("switch rect %+v", sw)
		}
		in := Input{State: s, ServerUI: server, WorkspaceNames: map[int]string{0: "parity"}}
		f := Compose(in).Frame
		if got := frameLine(f, 0); !strings.HasPrefix(got, " ≡   · parity") || !strings.HasSuffix(strings.TrimRight(got, " "), "tab 1") {
			t.Fatalf("closed header row 0 = %q", got)
		}
		if got := frameLine(f, 1); !strings.HasPrefix(got, "     no agents") {
			t.Fatalf("closed header row 1 = %q", got)
		}
		if strings.Contains(frameLine(f, 0)+frameLine(f, 1), "switch") {
			t.Fatal("the closed header must show the ≡ icon, not the word switch")
		}
		for y := 0; y < 2; y++ {
			for x := sw.X; x < sw.X+sw.W; x++ {
				if got := f.Cell(x, y).Content; got == "│" {
					t.Fatalf("vertical line beside ≡ at %d,%d", x, y)
				}
			}
		}
		// The button's surface0 ground is covered by the custom theme test.
		in.MobileSwitcher = true
		f = Compose(in).Frame
		if got := frameLine(f, 0); !strings.HasPrefix(got, " ×   switch") {
			t.Fatalf("open header row 0 = %q", got)
		}
		if got := frameLine(f, 1); !strings.HasPrefix(got, "     × close") {
			t.Fatalf("open header row 1 = %q", got)
		}
	}
}

func TestMobileBlockedBadgeSitsBesideHamburger(t *testing.T) {
	s := model.New(t.TempDir(), 40, 25)
	s.MobileWidthThreshold = 64
	pid := s.Workspaces[0].Tabs[0].Layout.Focused()
	snap := &PaneSnap{Status: StatusGlyph{Key: "blocked", Rune: "●", Color: Red}}
	f := Compose(Input{State: s, ServerUI: true, Panes: map[int]*PaneSnap{pid: snap}}).Frame
	sw := MobileSwitchRect(s)
	badge := f.Cell(sw.X+sw.W-2, 0)
	if f.Cell(sw.X+1, 0).Content != "≡" || badge.Content != "●" || badge.Style.Fg != f.Palette.Red {
		t.Fatalf("blocked badge %q next to %q", badge.Content, f.Cell(sw.X+1, 0).Content)
	}
}
