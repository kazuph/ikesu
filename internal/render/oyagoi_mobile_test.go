package render

import (
	"strings"
	"testing"

	"github.com/kazuph/ikesu/internal/model"
)

// oyagoiSwitcher composes the narrow layout's open switcher with an HQ, the
// way the client composes it, and the same list on a wide sidebar.
func oyagoiSwitcher(t *testing.T, s *model.AppState, oyagoi Oyagoi) (got, want []string) {
	t.Helper()
	s.MobileWidthThreshold = 64
	in := Input{ServerUI: true, State: s}
	return switcherLines(t, in, func() *MachineSidebar {
		local := in
		local.MobileSwitcher = true
		hq := oyagoi
		return &MachineSidebar{Active: "local", Groups: []MachineGroup{{ID: "local", Label: "Local", Input: &local}}, Oyagoi: &hq}
	})
}

func lineIndex(lines []string, part string) int {
	for i, line := range lines {
		if strings.Contains(line, part) {
			return i
		}
	}
	return -1
}

func TestOyagoiMobileMovesWorkspaceAheadOfFavorites(t *testing.T) {
	s := testState(40, 35)
	s.Apply(model.CmdNewWorkspace{Cwd: t.TempDir(), NoFocus: true})
	s.Workspaces[1].Section = model.SectionFavorite
	s.Workspaces[1].Name, s.Workspaces[1].CustomName = "hq-space", true
	got, want := oyagoiSwitcher(t, s, Oyagoi{Machine: "local", Workspace: s.Workspaces[1].ID, HideOriginal: true})
	sameLines(t, got, want)
	hq, favorite := lineIndex(got, "🎏 HQ"), lineIndex(got, "favorite")
	if hq < 0 || lineIndex(got, "hq-space") <= hq {
		t.Fatalf("HQ must come first with its space:\n%s", joinLines(got))
	}
	if favorite >= 0 && favorite < hq {
		t.Fatalf("favorites above HQ:\n%s", joinLines(got))
	}
	if strings.Count(joinLines(got), "hq-space") != 1 {
		t.Fatalf("HQ space shown twice:\n%s", joinLines(got))
	}
}

func TestOyagoiMobileShowsForeignWorkspaceFirst(t *testing.T) {
	s := testState(40, 35)
	got, want := oyagoiSwitcher(t, s, Oyagoi{Machine: "remote", Workspace: 9, Offline: true})
	sameLines(t, got, want)
	if hq := lineIndex(got, "🎏 HQ"); hq < 0 || hq > 2 || lineIndex(got, "(offline)") <= hq {
		t.Fatalf("foreign HQ missing:\n%s", joinLines(got))
	}
}
