package render

import (
	"reflect"
	"strings"
	"testing"

	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/layout"
)

func TestBrowserPlaybackSpeaker(t *testing.T) {
	in := continuousInput(t, true, false)
	ws := in.State.Workspaces[0]
	ws.Name, ws.CustomName = strings.Repeat("長", 30), true
	for _, configured := range []bool{false, true} {
		if configured {
			in.SidebarConfig.UI.Sidebar.Spaces.Rows = [][]config.SidebarToken{{{Token: "workspace"}}}
		}
		for _, playing := range []bool{true, false} {
			in.BrowserPlaying = map[int]bool{ws.ID: playing, ws.ID + 1: true}
			f := NewFrame(21, 1)
			drawSidebarRowContent(f, in.State, in, SidebarRow{Kind: RowWorkspace}, 0, 0, 20, false, sidebarSpaceNumber{value: 1})
			if got := f.Cell(18, 0).Content == "🔊"; got != playing || f.Cell(20, 0).Content == "🔊" {
				t.Fatalf("configured=%v playing=%v speaker=%v", configured, playing, got)
			}
		}
	}
}

func TestCheckLineShowsSpeakerOfHiddenSpace(t *testing.T) {
	for _, tc := range []struct {
		width, waiting int
		want           string
	}{
		{30, 0, " ↓ check 🔊"},
		{30, 2, " ↓ check ● ● 🔊"},
		{15, 9, " ↓ check +9 🔊"},
		{11, 0, " ↓ check 🔊"},
		{10, 0, "↓🔊"},
		{6, 9, "↓●+8🔊"},
		{3, 1, "↓●"},
		{2, 0, "↓"},
	} {
		c := SidebarCheck{Rect: layout.Rect{W: tc.width, H: 1}, Playing: true}
		for range tc.waiting {
			c.Glyphs = append(c.Glyphs, checkBlocked)
		}
		f := NewFrame(tc.width, 1)
		drawSidebarCheck(f, c, "↓", nil)
		if got := strings.TrimRight(frameLine(f, 0), " "); got != tc.want {
			t.Errorf("width %d waiting %d: %q, want %q", tc.width, tc.waiting, got, tc.want)
		}
	}
}

func TestMachineCheckLineFindsPlayingSpace(t *testing.T) {
	for _, tc := range []struct {
		name          string
		statuses      map[int]StatusGlyph
		playing       int
		want          string
		revealed      int
		revealedAbove string
	}{
		{"only sound", nil, 7, " ↓ check 🔊", 7, ""},
		{"waiting space first", map[int]StatusGlyph{7: checkDone}, 5, " ↓ check ● ● 🔊", 7, ""},
		{"same space", map[int]StatusGlyph{7: checkDone}, 7, " ↓ check ● ● 🔊", 7, ""},
		{"visible space", nil, 0, "", 7, " ↑ check 🔊"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := checkInput(t, true, tc.statuses)
			remote := in
			local := in
			local.BrowserPlaying = map[int]bool{in.State.Workspaces[tc.playing].ID: true}
			m := MachineSidebar{Active: "local", Groups: []MachineGroup{
				{ID: "local", Label: "Local", Status: "online", Input: &local},
				{ID: "remote", Label: "Mini", Status: "online", Input: &remote},
			}}
			full := SidebarWorkspaceRect(in.State)
			line := func(y int) (string, *MachineHit) {
				f := ComposeMachines(local, &m).Frame
				for i := range m.Hits {
					if m.Hits[i].Check && m.Hits[i].Rect.Y == y {
						return frameLine(f, y), &m.Hits[i]
					}
				}
				return "", nil
			}
			got, hit := line(full.Y + full.H - 1)
			if tc.want == "" {
				if strings.Contains(got, "🔊") {
					t.Fatalf("a visible space is already marked: %q", got)
				}
				m.Scroll = 7
				if got, _ := line(full.Y); !strings.HasPrefix(got, tc.revealedAbove) {
					t.Fatalf("line above %q", got)
				}
				return
			}
			if hit == nil || !strings.HasPrefix(got, tc.want) {
				t.Fatalf("line %q, want %q", got, tc.want)
			}
			m.Scroll = hit.Scroll
			ComposeMachines(local, &m)
			for _, h := range m.Hits {
				if h.Machine == "local" && !h.Right && h.Row.Kind == RowWorkspace && h.Row.Ws == tc.revealed {
					return
				}
			}
			t.Fatalf("scroll %d does not reveal space %d", hit.Scroll, tc.revealed)
		})
	}
}

// The server lays out a single machine's list for clicks without knowing what
// plays, so sound alone must not move its rows.
func TestSingleMachineSpeakerKeepsRows(t *testing.T) {
	for _, waiting := range []bool{false, true} {
		statuses := map[int]StatusGlyph{}
		if waiting {
			statuses[7] = checkDone
		}
		in := checkInput(t, true, statuses)
		silent := SidebarViewForInput(in)
		in.BrowserPlaying = map[int]bool{in.State.Workspaces[6].ID: true}
		view := SidebarViewForInput(in)
		if !reflect.DeepEqual(view.Rows, silent.Rows) || view.Workspace != silent.Workspace || view.CheckBelow.Scroll != silent.CheckBelow.Scroll {
			t.Fatalf("waiting=%v: sound moved the list", waiting)
		}
		if view.CheckBelow.Visible() != waiting || waiting && !view.CheckBelow.Playing {
			t.Fatalf("waiting=%v: check line %+v", waiting, view.CheckBelow)
		}
	}
}
