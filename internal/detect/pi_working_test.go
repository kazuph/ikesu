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
