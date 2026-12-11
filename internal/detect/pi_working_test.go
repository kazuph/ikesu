package detect

import (
	"os"
	"strings"
	"testing"
)

// pi 1.9 shows "── ⠋ Working ───" while it runs; the spinner changes every
// frame. Without that line the pane is idle.
func TestPiSpinnerRuleIsWorking(t *testing.T) {
	b, err := os.ReadFile("testdata/pi-working.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, spin := range []string{"⠋", "⠙", "⠸", "⠴", "⠧", "⠏"} {
		screen := strings.Replace(string(b), "⠋", spin, 1)
		if d := Detect("pi", Input{Screen: screen}); d.State != Working {
			t.Fatalf("spinner %s: %+v", spin, d)
		}
	}
	idle, err := os.ReadFile("testdata/pi-idle.txt")
	if err != nil {
		t.Fatal(err)
	}
	if d := Detect("pi", Input{Screen: string(idle)}); d.State == Working {
		t.Fatalf("idle screen read as working: %+v", d)
	}
}

// pi's own OSC 7501 report decides the state, over the screen.
func TestPiProgramStatusDecides(t *testing.T) {
	idle, err := os.ReadFile("testdata/pi-idle.txt")
	if err != nil {
		t.Fatal(err)
	}
	working, err := os.ReadFile("testdata/pi-working.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		status, screen string
		want           State
	}{
		{"state=working:app=pi:msg=eA==", string(idle), Working},
		{"state=blocked:app=pi:kind=question", string(working), Blocked},
		{"state=idle:app=pi", string(working), Idle},
		{"state=done:app=pi", string(working), Idle},
		{"state=error:app=pi", string(working), Idle},
	} {
		if d := Detect("pi", Input{Screen: c.screen, ProgramStatus: c.status}); d.State != c.want {
			t.Errorf("%q: got %+v, want %v", c.status, d, c.want)
		}
	}
}

// A quoted busy line in a reply, above the idle editor, is not working; nor
// is a line that only starts like it. pi indents every line of a reply by one
// column, so a reply line never starts at column 0 like the editor's border.
func TestPiQuotedSpinnerLineIsNotWorking(t *testing.T) {
	idle, err := os.ReadFile("testdata/pi-idle.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, quoted := range []string{" ── ⠋ Working directory is /tmp\n", " the line was ── ⠋ Working ──\n", " ── ⠋ Working ──\n"} {
		if d := Detect("pi", Input{Screen: quoted + string(idle)}); d.State == Working {
			t.Errorf("%q read as working: %+v", quoted, d)
		}
	}
	// The narrow form keeps only the spinner, and other busy labels count.
	working, _ := os.ReadFile("testdata/pi-working.txt")
	for _, label := range []string{"", " Retrying", " Compacting context", " Auto-compacting", " Summarizing branch"} {
		screen := strings.Replace(string(working), " Working", label, 1)
		if d := Detect("pi", Input{Screen: screen}); d.State != Working {
			t.Errorf("label %q: %+v", label, d)
		}
	}
}

// pi's other border shapes while it runs: the spinner alone with no spaces on
// a narrow pane, and a scroll marker on the right when the editor overflows.
func TestPiBorderShapesAreWorking(t *testing.T) {
	working, err := os.ReadFile("testdata/pi-working.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"───⠋──────", "── ⠋ Working ──── ↑ 3 more ──────", "── ⠋ Reading files… ───────"} {
		screen := strings.Replace(string(working), "── ⠋ Working ─────────────────────────────────────────────", line, 1)
		if screen == string(working) {
			t.Fatal("fixture busy line not found")
		}
		if d := Detect("pi", Input{Screen: screen}); d.State != Working {
			t.Errorf("%q: %+v", line, d)
		}
	}
}
