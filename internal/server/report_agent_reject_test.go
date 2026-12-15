package server

import (
	"testing"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/teststate"
	"github.com/kazuph/ikesu/internal/tui"
)

// B4: a report rejected for a duplicate session id applies nothing (agent,
// state, source, session), and the duplicate check covers every agent.
func TestRejectedDuplicateReportAppliesNothing(t *testing.T) {
	for _, agent := range []string{"codex", "claude", "gemini"} {
		t.Run(agent, func(t *testing.T) {
			teststate.Lock(t)
			s := newTestServer(t, "report-reject-"+agent)
			defer s.ledgerWG.Wait()
			if err := s.app.StartInitialPane(); err != nil {
				t.Fatal(err)
			}
			defer s.sup.KillAll()
			pid := s.app.State().Workspaces[0].Tabs[0].Layout.Focused()
			if resp := s.paneSplit(&api.Request{ID: "test", CallerPaneID: fmtPaneID(pid)}, api.PaneSplitParams{Direction: "right"}); resp.Err != nil {
				t.Fatal(resp.Err)
			}
			ids := s.app.State().Workspaces[0].Tabs[0].Layout.PaneIDs()
			s.app.RecordSession(ids[1], tui.AgentRecord{Agent: agent, Kind: "id", Value: "shared-id", Source: "report:test"})
			beforeAgent := s.sup.Get(pid).Snapshot().AgentID
			id := "shared-id"
			resp := s.paneReportAgent("test", api.PaneReportAgentParams{PaneID: fmtPaneID(pid), Agent: agent, State: "working", Source: "test", SessionID: &id})
			if resp.Err == nil || resp.Err.Code != "duplicate_session_id" {
				t.Fatalf("duplicate %s session accepted: %+v", agent, resp)
			}
			if a, st, ok := s.app.Reported(pid); ok {
				t.Fatalf("rejected report applied reported state (%q,%q)", a, st)
			}
			if got := s.sup.Get(pid).Snapshot().AgentID; got != beforeAgent {
				t.Fatalf("rejected report changed the pane agent: %q", got)
			}
			if _, ok := s.reportSources[pid]; ok {
				t.Fatal("rejected report recorded its source")
			}
			if rec, ok := s.app.SessionRecord(pid); ok && rec.Value == id {
				t.Fatalf("duplicate recorded: %+v", rec)
			}
		})
	}
}
