package server

import (
	"testing"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/teststate"
)

// B3: when a pane's reported agent changes, the previous agent's session
// identity must not be relabelled as the new agent's session.
func TestReportAgentSwitchDropsPreviousAgentSession(t *testing.T) {
	for _, tc := range []struct {
		name  string
		title *string
	}{
		{"title-only", ptr("new task")},
		{"state-only", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			teststate.Lock(t)
			s := newTestServer(t, "report-switch")
			sid := "claude-session-1"
			if r := s.paneReportAgent("a", api.PaneReportAgentParams{PaneID: "p1", Source: "test", Agent: "claude", State: "idle", SessionID: &sid}); r.Err != nil {
				t.Fatal(r.Err)
			}
			if r := s.paneReportAgent("b", api.PaneReportAgentParams{PaneID: "p1", Source: "test", Agent: "codex", State: "working", Title: tc.title}); r.Err != nil {
				t.Fatal(r.Err)
			}
			rec, _ := s.app.SessionRecord(1)
			if rec.Value == sid || rec.Kind != "" {
				t.Fatalf("record after switch keeps claude session: %+v", rec)
			}
			if rec.Agent != "" && rec.Agent != "codex" {
				t.Fatalf("record agent = %q", rec.Agent)
			}
			if tc.title != nil && rec.Title != *tc.title {
				t.Fatalf("title not applied: %+v", rec)
			}
			for pid, entry := range s.ledgerEntries() {
				if pid == 1 && entry.SessionID == sid {
					t.Fatalf("ledger keeps claude session for the codex pane: %+v", entry)
				}
			}
		})
	}
}

// B3: a title-only report from the same agent keeps its session.
func TestReportAgentTitleKeepsSameAgentSession(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "report-same")
	sid := "claude-session-1"
	if r := s.paneReportAgent("a", api.PaneReportAgentParams{PaneID: "p1", Source: "test", Agent: "claude", State: "idle", SessionID: &sid}); r.Err != nil {
		t.Fatal(r.Err)
	}
	title := "task"
	if r := s.paneReportAgent("b", api.PaneReportAgentParams{PaneID: "p1", Source: "test", Agent: "claude", State: "working", Title: &title}); r.Err != nil {
		t.Fatal(r.Err)
	}
	if rec, _ := s.app.SessionRecord(1); rec.Agent != "claude" || rec.Value != sid || rec.Title != title {
		t.Fatalf("same-agent title report lost the session: %+v", rec)
	}
}
