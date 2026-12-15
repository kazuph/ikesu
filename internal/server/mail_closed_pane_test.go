package server

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/dispatch"
	"github.com/kazuph/ikesu/internal/layout"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/teststate"
)

// B7: ordinary mail to a pane that was closed fails like a job notice does,
// instead of staying queued forever and reserving the pane id.
func TestMailToClosedPaneFailsAndReleasesPaneID(t *testing.T) {
	for _, path := range []string{"sweep", "pane-read"} {
		t.Run(path, func(t *testing.T) {
			teststate.Lock(t)
			teststate.Setenv(t, dispatch.DBPathEnvVar, filepath.Join(t.TempDir(), "mail.db"))
			s := newTestServer(t, "mail-closed-"+path)
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			s.app.State().Apply(model.CmdSplitFocused{Dir: layout.Vertical})
			closed := s.app.State().FocusedPane()
			store, err := s.db()
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			gen := s.app.State().PaneGeneration(closed)
			pane := fmtPaneID(closed)
			if _, err := store.InsertPaneMessage("room", "", "sender", pane, "to a pane that closes", nil, false, gen); err != nil {
				t.Fatal(err)
			}
			live, err := store.InsertPaneMessage("room", "", "sender", "p1", "to a live pane", nil, false, s.app.State().PaneGeneration(1))
			if err != nil {
				t.Fatal(err)
			}
			if reserved, _ := store.ReservedPaneIDs(s.session); !reserved[closed] {
				t.Fatal("fixture: queued mail does not reserve the pane id")
			}
			s.app.State().Apply(model.CmdClosePane{Pane: closed})
			appDone := make(chan struct{})
			go func() { s.app.Run(); close(appDone) }()
			defer func() { s.app.Stop(); <-appDone }()
			if path == "sweep" {
				s.requestMailSweep()
			} else {
				s.app.Do(func() { s.requestPaneMail(closed) })
			}
			deadline := time.Now().Add(3 * time.Second)
			for {
				pending, err := store.PendingForAgentCreationOrder(pane)
				if err != nil {
					t.Fatal(err)
				}
				if len(pending) == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("mail to closed pane %s stays queued: %+v", pane, pending)
				}
				time.Sleep(10 * time.Millisecond)
			}
			if reserved, _ := store.ReservedPaneIDs(s.session); reserved[closed] {
				t.Fatalf("closed pane id %d still reserved", closed)
			}
			if pending, _ := store.PendingForAgentCreationOrder("p1"); len(pending) != 1 || pending[0].ID != live.ID {
				t.Fatalf("mail to the live pane was touched: %+v", pending)
			}
		})
	}
}
