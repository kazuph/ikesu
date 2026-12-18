package tui

import (
	"testing"

	"github.com/kazuph/ikesu/internal/sidebarplugin"

	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/render"
	"github.com/kazuph/ikesu/internal/teststate"
)

// ⌘J/⌘K also stop at the section headings (⭐ favorites, 💼 work, ...), and
// Enter folds or opens the heading they rest on.
func TestCmdJKStopsAtSectionHeadingsAndEnterFolds(t *testing.T) {
	teststate.Lock(t)
	a := specRuntimeApp(t)
	cfg, err := config.Decode([]byte("[keys]\nprefix=\"ctrl+t\"\nnext_workspace=\"cmd+j\"\nprevious_workspace=\"cmd+k\"\n"))
	if err != nil || len(cfg.Warnings) != 0 {
		t.Fatal(cfg.Warnings, err)
	}
	a.SetSidebarConfig(cfg, false)
	a.exec(model.CmdNewWorkspace{Name: "second", Cwd: a.cwd})
	a.exec(model.CmdNewWorkspace{Name: "third", Cwd: a.cwd})
	a.exec(model.CmdSetSection{Index: 0, Section: model.SectionFavorite})
	a.exec(model.CmdSelectWorkspace{Index: 0})
	const cmdJ, cmdK, enter, esc = "\x1b[106;9u", "\x1b[107;9u", "\r", "\x1b[27u"
	// favorites: [0]; spaces: [1, 2]
	specFeed(a, cmdJ)
	if a.sidebarHeadingFocus != model.SectionNone || a.st.Active != 0 {
		t.Fatalf("cmd+j did not stop at the spaces heading: %q active %d", a.sidebarHeadingFocus, a.st.Active)
	}
	specFeed(a, enter)
	if !a.st.CollapsedSections[model.SectionNone] || a.sidebarHeadingFocus != model.SectionNone {
		t.Fatal("Enter did not fold the heading")
	}
	// The folded spaces are skipped: next wraps to the favorites heading.
	specFeed(a, cmdJ)
	if a.sidebarHeadingFocus != model.SectionFavorite || a.st.Active != 0 {
		t.Fatalf("folded spaces were not skipped: %q active %d", a.sidebarHeadingFocus, a.st.Active)
	}
	specFeed(a, cmdK)
	specFeed(a, enter)
	if a.st.CollapsedSections[model.SectionNone] {
		t.Fatal("Enter did not open the heading again")
	}
	specFeed(a, cmdJ)
	if a.sidebarHeadingFocus != "" || a.st.Active != 1 {
		t.Fatalf("cmd+j did not move from the heading to the space below: %q active %d", a.sidebarHeadingFocus, a.st.Active)
	}
	specFeed(a, cmdK)
	specFeed(a, esc)
	if a.sidebarHeadingFocus != "" || a.st.Active != 1 {
		t.Fatal("Esc did not just leave the heading")
	}
}

// Paste, a non-cycle prefix command and RESIZE mode leave the heading, so a
// later Enter is not taken by it.
func TestSidebarHeadingLeftByPastePrefixAndCopy(t *testing.T) {
	teststate.Lock(t)
	for _, name := range []string{"paste", "prefix", "resize"} {
		t.Run(name, func(t *testing.T) {
			a := specRuntimeApp(t)
			cfg, err := config.Decode([]byte("[keys]\nprefix=\"ctrl+t\"\nnext_workspace=\"cmd+j\"\nprevious_workspace=\"cmd+k\"\n"))
			if err != nil {
				t.Fatal(err)
			}
			a.SetSidebarConfig(cfg, false)
			a.exec(model.CmdNewWorkspace{Name: "second", Cwd: a.cwd})
			a.exec(model.CmdSelectWorkspace{Index: 0})
			if name == "resize" {
				// The heading is reached while RESIZE is on; Enter belongs to RESIZE.
				specFeed(a, "\x14r")
			}
			specFeed(a, "\x1b[107;9u")
			if a.sidebarHeadingFocus == "" {
				t.Fatal("cmd+k did not stop at the heading")
			}
			switch name {
			case "paste":
				specFeed(a, "\x1b[200~x\x1b[201~")
			case "prefix":
				specFeed(a, "\x14z")
			case "resize":
				if !a.resizeMode {
					t.Fatal("resize mode did not start")
				}
			}
			specFeed(a, "\r")
			if a.st.CollapsedSections[model.SectionNone] {
				t.Fatal("Enter folded the heading after it was left")
			}
			if name == "resize" && a.resizeMode {
				t.Fatal("Enter did not reach RESIZE")
			}
		})
	}
}

// A heading below a long section stays on screen after Enter folds it.
func TestSidebarHeadingStaysVisibleAfterFold(t *testing.T) {
	teststate.Lock(t)
	a := specRuntimeApp(t)
	cfg, err := config.Decode([]byte("[keys]\nnext_workspace=\"cmd+j\"\nprevious_workspace=\"cmd+k\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	a.SetSidebarConfig(cfg, false)
	for range 15 {
		a.exec(model.CmdNewWorkspace{Cwd: a.cwd})
	}
	for i := range 15 {
		a.exec(model.CmdSetSection{Index: i, Section: model.SectionFavorite})
	}
	a.exec(model.CmdSetSection{Index: 15, Section: model.SectionWork})
	a.exec(model.CmdSelectWorkspace{Index: 14})
	shown := func() bool {
		for _, pos := range a.sidebarView().Rows {
			if pos.Row.Kind == render.RowSection && pos.Row.Section == model.SectionWork {
				return true
			}
		}
		return false
	}
	specFeed(a, "\x1b[106;9u")
	if a.sidebarHeadingFocus != model.SectionWork || !shown() {
		t.Fatalf("work heading not reached and shown: %q", a.sidebarHeadingFocus)
	}
	specFeed(a, "\r")
	if !a.st.CollapsedSections[model.SectionWork] || !shown() {
		t.Fatal("folded heading went off screen")
	}
}

// ⌘J/⌘K also stop at the plugin headings at the bottom (マシン, usage, ...),
// after the spaces, and Enter folds or opens the one they rest on.
func TestCmdJKStopsAtPluginHeadingsAndEnterFolds(t *testing.T) {
	teststate.Lock(t)
	a := specRuntimeApp(t)
	cfg, err := config.Decode([]byte("[keys]\nprefix=\"ctrl+t\"\nnext_workspace=\"cmd+j\"\nprevious_workspace=\"cmd+k\"\n"))
	if err != nil || len(cfg.Warnings) != 0 {
		t.Fatal(cfg.Warnings, err)
	}
	a.SetSidebarConfig(cfg, false)
	a.exec(model.CmdNewWorkspace{Name: "second", Cwd: a.cwd})
	a.exec(model.CmdSelectWorkspace{Index: 1})
	a.panel = &sidebarPanelState{plugins: []sidebarplugin.Item{
		{File: "resources.1m.sh", Name: "マシン", Lines: []string{"CPU 40%"}, Ran: true},
		{File: "usage.5m.sh", Name: "usage", Lines: []string{"Claude W 12%"}, Ran: true},
	}}
	a.layoutSidebarPanel()
	const cmdJ, cmdK, enter, esc = "\x1b[106;9u", "\x1b[107;9u", "\r", "\x1b[27u"
	// stops: [spaces heading, 0, 1, マシン, usage]; the last space is active.
	specFeed(a, cmdJ)
	if a.panelKeyFocus() != "resources.1m.sh" || a.sectionKeyFocus() != "" || a.st.Active != 1 {
		t.Fatalf("cmd+j did not stop at the first plugin heading: %q active %d", a.sidebarHeadingFocus, a.st.Active)
	}
	specFeed(a, enter)
	if !a.panel.collapsed["resources.1m.sh"] || a.panel.collapsed["usage.5m.sh"] || a.panelKeyFocus() != "resources.1m.sh" {
		t.Fatal("Enter did not fold only that plugin")
	}
	specFeed(a, cmdJ)
	if a.panelKeyFocus() != "usage.5m.sh" {
		t.Fatalf("cmd+j did not reach the next plugin heading: %q", a.sidebarHeadingFocus)
	}
	// The last stop wraps to the first heading.
	specFeed(a, cmdJ)
	if a.sidebarHeadingFocus != model.SectionNone {
		t.Fatalf("cmd+j did not wrap to the top: %q", a.sidebarHeadingFocus)
	}
	specFeed(a, cmdK)
	specFeed(a, cmdK)
	specFeed(a, enter)
	if a.panel.collapsed["resources.1m.sh"] {
		t.Fatal("Enter did not open the plugin again")
	}
	specFeed(a, esc)
	if a.sidebarHeadingFocus != "" || a.st.Active != 1 || a.panel.collapsed["resources.1m.sh"] {
		t.Fatal("Esc did not just leave the plugin heading")
	}
	// Any other key leaves the heading and goes on to the pane.
	specFeed(a, cmdK)
	specFeed(a, "x")
	if a.sidebarHeadingFocus != "" {
		t.Fatal("a typed key did not leave the plugin heading")
	}
}
