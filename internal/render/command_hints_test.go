package render

import (
	"strings"
	"testing"

	"github.com/kazuph/ikesu/internal/model"
)

// sidebarText is the left sidebar of a frame, one line per row.
func sidebarText(f *Frame, s *model.AppState) []string {
	a := s.SidebarArea()
	var lines []string
	for y := a.Y; y < a.Y+a.H; y++ {
		var b strings.Builder
		for x := a.X; x < a.X+a.W; x++ {
			if c := f.Cell(x, y); c != nil && c.Width > 0 {
				b.WriteString(c.Content)
			}
		}
		lines = append(lines, strings.TrimRight(b.String(), " "))
	}
	return lines
}

// While ⌘ is held, each hint sits at the right end of the first line of
// its space card or on its heading, inside the sidebar, and nowhere else.
func TestCommandHintsDrawnOnCardsAndHeadings(t *testing.T) {
	s := model.New("/tmp/one", 120, 30)
	s.Apply(model.CmdNewWorkspace{Cwd: "/tmp/two"})
	s.Apply(model.CmdNewWorkspace{Cwd: "/tmp/three"})
	s.Apply(model.CmdSelectWorkspace{Index: 0})
	hints := &CommandHints{
		Workspaces: map[int]string{0: "⌘1", 1: "⌘2 ⌘J", 2: "⌘3"},
		Sections:   map[model.Section]string{model.SectionNone: "⌘K"},
	}
	plain := sidebarText(Compose(Input{State: s}).Frame, s)
	lines := sidebarText(Compose(Input{State: s, CommandHints: hints}).Frame, s)
	t.Logf("sidebar while ⌘ is held:\n%s", strings.Join(lines, "\n"))
	found := map[string]int{}
	for y, line := range lines {
		for _, label := range []string{"⌘1", "⌘2 ⌘J", "⌘3", "⌘K"} {
			if strings.Contains(line, " "+label+" ") {
				found[label] = y
			}
		}
	}
	if len(found) != 4 {
		t.Fatalf("hints found %v in\n%s", found, strings.Join(lines, "\n"))
	}
	if !strings.Contains(plain[found["⌘K"]], "spaces") {
		t.Fatalf("⌘K is not on the spaces heading: %q", plain[found["⌘K"]])
	}
	for _, label := range []string{"⌘1", "⌘2 ⌘J", "⌘3"} {
		if row := plain[found[label]]; strings.TrimSpace(row) == "" {
			t.Fatalf("%s is not on a card's first line", label)
		}
	}
	if !(found["⌘1"] < found["⌘2 ⌘J"] && found["⌘2 ⌘J"] < found["⌘3"]) {
		t.Fatalf("hints out of card order: %v", found)
	}
	// Without hints nothing changes.
	if again := sidebarText(Compose(Input{State: s}).Frame, s); strings.Join(again, "\n") != strings.Join(plain, "\n") {
		t.Fatal("frame changed without hints")
	}
}

// A plugin heading takes the hint of the stop ⌘J / ⌘K moves to.
func TestCommandHintOnPluginHeading(t *testing.T) {
	s := model.New("/tmp/one", 120, 30)
	panel := &SidebarPanel{Rules: true, Sections: []SidebarPanelSection{{Key: "usage.5m.sh", Title: "usage", Lines: []SidebarPanelLine{{Text: "Claude"}}}}}
	s.SidebarPanelRows = SidebarPanelRows(panel, s.SidebarArea().H-5)
	f := Compose(Input{State: s, SidebarPanel: panel, CommandHints: &CommandHints{Panels: map[string]string{"usage.5m.sh": "⌘K"}}}).Frame
	heads := SidebarPanelLayout(s, panel)
	if len(heads) != 1 || !strings.Contains(frameLine(f, heads[0].Rect.Y), "usage") || !strings.Contains(frameLine(f, heads[0].Rect.Y), " ⌘K ") {
		t.Fatalf("plugin heading row = %q", frameLine(f, heads[0].Rect.Y))
	}
}
