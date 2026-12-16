package render

import (
	"github.com/kazuph/ikesu/internal/model"
	"testing"
)

func TestOyagoiMobileSectionOrderReview(t *testing.T) {
	s := testState(40, 35)
	s.Apply(model.CmdNewWorkspace{Cwd: t.TempDir(), NoFocus: true})
	s.Apply(model.CmdNewWorkspace{Cwd: t.TempDir(), NoFocus: true})
	s.Workspaces[2].Section = model.SectionFavorite
	got, want := oyagoiSwitcher(t, s, Oyagoi{Machine: "local", Workspace: s.Workspaces[1].ID})
	sameLines(t, got, want)
	hq, favorite := lineIndex(got, "🎏 HQ"), lineIndex(got, "favorite")
	if hq < 0 || favorite <= hq {
		t.Fatalf("incorrect order:\n%s", joinLines(got))
	}
}

func TestOyagoiOfflineHasExplicitTargetReview(t *testing.T) {
	local := Input{ServerUI: true, State: testState(160, 45)}
	m := MachineSidebar{Active: "local", Groups: []MachineGroup{{ID: "local", Input: &local}}, Oyagoi: &Oyagoi{Machine: "remote", Workspace: 9, Offline: true}}
	ComposeMachines(local, &m)
	for _, hit := range m.Hits {
		if hit.Oyagoi && hit.Machine == "remote" && hit.Workspace == 9 {
			return
		}
	}
	t.Fatal("offline HQ has no target for unset")
}
