package render

import (
	"strings"
	"testing"

	"github.com/kazuph/ikesu/internal/teststate"
)

func TestClientVersionOnMenuRow(t *testing.T) {
	if teststate.RunIsolatedParallel(t) {
		return
	}
	// The longer version is one cell too wide for some sidebars even when short.
	for _, version := range []string{"0.1.0", "0.10.1234"} {
		testClientVersionOnMenuRow(t, version)
	}
}

func testClientVersionOnMenuRow(t *testing.T, version string) {
	t.Helper()
	full, short := "ikesu v"+version, "v"+version
	tooNarrow := false
	for width := 18; width <= 40; width++ {
		for _, tc := range []struct {
			name                               string
			serverUI, right, legacy, collapsed bool
			mobile, notice, copied             bool
		}{
			{name: "standalone"},
			{name: "server", serverUI: true},
			{name: "menu on the right", serverUI: true, right: true},
			{name: "legacy controls", serverUI: true, legacy: true},
			{name: "legacy notice", serverUI: true, legacy: true, notice: true},
			{name: "notice", serverUI: true, notice: true},
			{name: "copied", serverUI: true, copied: true},
			{name: "collapsed", serverUI: true, collapsed: true},
			{name: "mobile", serverUI: true, mobile: true},
		} {
			input := func() Input {
				s := testState(120, 24)
				s.SidebarSize, s.SidebarVisible = width, !tc.collapsed
				if tc.mobile {
					s.MobileWidthThreshold = s.Cols
				}
				in := Input{State: s, ServerUI: tc.serverUI, SidebarMenuRight: tc.right, LegacySidebarControls: tc.legacy}
				if tc.copied {
					in.Copied = "copied 2 lines"
				}
				return in
			}
			base := ComposeClient(input(), nil, "", tc.notice)
			out := ComposeClient(input(), nil, version, tc.notice)
			if out.ActionBar != base.ActionBar {
				t.Fatalf("%s width=%d: action bar moved", tc.name, width)
			}

			// Cells between the control (and its gap) and the right edge.
			start, end := 7, width-1
			if tc.legacy {
				start = 9
			}
			if tc.right {
				start, end = 0, width-1-len("[menu]")-1
			}
			if !tc.serverUI {
				end -= 2
			}
			want := ""
			if !tc.collapsed && !tc.mobile && !tc.copied && !(tc.legacy && tc.notice) {
				if len(full) <= end-start {
					want = full
				} else if len(short) <= end-start {
					want = short
				} else if len(short) == end-start+1 {
					tooNarrow = true
				}
			}
			for y := 0; y < base.Frame.H; y++ {
				for x := 0; x < base.Frame.W; x++ {
					got, old := out.Frame.Cell(x, y), base.Frame.Cell(x, y)
					if i := x - (end - len(want)); y == base.Frame.H-1 && i >= 0 && i < len(want) {
						if strings.TrimSpace(old.Content) != "" {
							t.Fatalf("%s width=%d: version covers %q at %d", tc.name, width, old.Content, x)
						}
						if got.Content != want[i:i+1] || got.Style.Fg != out.Frame.Palette.Dim || got.Style.Bg != old.Style.Bg {
							t.Fatalf("%s width=%d: cell %d = %+v, want dim %q", tc.name, width, x, got, want[i:i+1])
						}
					} else if got.Content != old.Content || !got.Style.Equal(&old.Style) {
						t.Fatalf("%s width=%d: cell %d,%d changed from %q to %q", tc.name, width, x, y, old.Content, got.Content)
					}
				}
			}
		}
	}
	if version != "0.1.0" && !tooNarrow {
		t.Fatal("no sidebar was one cell too narrow for the short version")
	}
}
