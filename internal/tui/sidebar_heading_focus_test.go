package tui

import (
	"testing"

	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/model"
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
