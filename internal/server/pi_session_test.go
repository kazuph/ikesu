package server

import (
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/platform"
	"github.com/kazuph/ikesu/internal/session"
	"github.com/kazuph/ikesu/internal/teststate"
	"github.com/kazuph/ikesu/internal/tui"
)

// pi --session also accepts a shortened id, so its launch arguments are not
// evidence of the conversation.
func TestPiLaunchArgumentsAreNotObserved(t *testing.T) {
	job := platform.ForegroundJob{Processes: []platform.ForegroundProcess{{Name: "pi", Argv: []string{"pi", "--session", "abc"}}}}
	if id, ok := observeCmdline(job); ok {
		t.Fatalf("observed %q", id)
	}
}

// startPiPanes starts two real shell panes and labels both as pi.
func startPiPanes(t *testing.T, s *Server) [2]int {
	t.Helper()
	if err := s.app.StartInitialPane(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.sup.KillAll)
	first := s.app.State().Workspaces[0].Tabs[0].Layout.Focused()
	if r := s.paneSplit(&api.Request{ID: "split", CallerPaneID: fmtPaneID(first)}, api.PaneSplitParams{Direction: "right"}); r.Err != nil {
		t.Fatal(r.Err)
	}
	ids := s.app.State().Workspaces[0].Tabs[0].Layout.PaneIDs()
	if len(ids) != 2 {
		t.Fatal(ids)
	}
	for _, pid := range ids {
		s.sup.Get(pid).SetAgent("pi")
	}
	return [2]int{ids[0], ids[1]}
}

// A pane that switched to a conversation another live pane shows must not go
// back to the one it left.
func TestReportAgentSessionDuplicateForgetsThePreviousSession(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "pi-session-duplicate")
	p := startPiPanes(t, s)
	for i, id := range []string{"session-a", "session-b"} {
		if r := reportPiSession(s, fmtPaneID(p[i]), id); r.Err != nil {
			t.Fatal(r.Err)
		}
	}
	if r := reportPiSession(s, fmtPaneID(p[1]), "session-a"); r.Err == nil {
		t.Fatal("a conversation open in a live pane was recorded twice")
	}
	if v := s.resolvePaneSession(p[1]); v.safe {
		t.Fatalf("the previous conversation would come back: %+v", v)
	}
	if v := s.resolvePaneSession(p[0]); !v.safe || v.value != "session-a" {
		t.Fatalf("the live owner lost its conversation: %+v", v)
	}
}

// A pane whose pi has ended gives its conversation to the pane that opens it.
func TestReportAgentSessionMovesFromAnEndedPane(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "pi-session-move")
	p := startPiPanes(t, s)
	if r := reportPiSession(s, fmtPaneID(p[0]), "session-a"); r.Err != nil {
		t.Fatal(r.Err)
	}
	s.sup.Get(p[0]).SetAgent("")
	if r := reportPiSession(s, fmtPaneID(p[1]), "session-a"); r.Err != nil {
		t.Fatal(r.Err)
	}
	if v := s.resolvePaneSession(p[1]); !v.safe || v.value != "session-a" {
		t.Fatalf("not moved: %+v", v)
	}
	s.ledgerWG.Wait() // the first pane's row may be written after the move
	if v := s.resolvePaneSession(p[0]); v.safe {
		t.Fatalf("both panes would restore it: %+v", v)
	}
}

// A reopened space already records the conversation when its pi reports it; an
// ended pane that recorded it meanwhile must still give it up.
func TestReportAgentSessionMovesToAReopenedPane(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "pi-session-reopen")
	p := startPiPanes(t, s)
	for _, pid := range p {
		s.app.RecordSession(pid, tui.AgentRecord{Agent: "pi", Kind: "id", Value: "session-a", Source: "report:pi"})
	}
	s.sup.Get(p[0]).SetAgent("")
	if r := reportPiSession(s, fmtPaneID(p[1]), "session-a"); r.Err != nil {
		t.Fatal(r.Err)
	}
	s.ledgerWG.Wait()
	if a, b := s.resolvePaneSession(p[0]), s.resolvePaneSession(p[1]); a.safe || !b.safe {
		t.Fatalf("ended=%+v reopened=%+v", a, b)
	}
}

// A record pi left behind must not stop another agent from being observed by
// its launch arguments.
func TestPiRecordDoesNotHideQwenArguments(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "pi-session-qwen")
	p := startPiPanes(t, s)
	if r := reportPiSession(s, fmtPaneID(p[0]), "session-a"); r.Err != nil {
		t.Fatal(r.Err)
	}
	s.sup.Get(p[0]).SetAgent("qwen")
	o, ok := s.prepareSessionObservation(p[0])
	if !ok {
		t.Fatal("not observed")
	}
	o.observeCommandLine(platform.ForegroundJob{Processes: []platform.ForegroundProcess{{Name: "qwen", Argv: []string{"qwen", "--resume", "session-q"}}}})
	if !o.found || o.result.Agent != "qwen" || o.result.Value != "session-q" {
		t.Fatalf("qwen conversation missed: %+v", o.result)
	}
}

func reportPiSession(s *Server, pane, id string) api.Response {
	return s.dispatchOnLoop(&api.Request{ID: "pi", Method: api.MethodPaneReportAgentSession, Params: api.MarshalParams(
		api.PaneReportAgentSessionParams{PaneID: pane, Source: "pi", Agent: "pi", AgentSessionID: &id})})
}

// pane.report_agent_session records the conversation and leaves the state
// that screen detection found alone.
func TestReportAgentSessionRecordsOnlyTheSession(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "pi-session")
	for _, id := range []string{"pi-session-1", "pi-session-2"} { // startup, then /new
		if r := reportPiSession(s, "p1", id); r.Err != nil {
			t.Fatal(r.Err)
		}
		v := s.resolvePaneSession(1)
		cmd, ok := s.buildResumeCommand(v.agent, v.kind, v.value)
		if !v.safe || !ok || cmd != "pi --session "+id {
			t.Fatalf("restore of %s = %q %v %+v", id, cmd, ok, v)
		}
	}
	if agent, state, ok := s.app.Reported(1); ok {
		t.Fatalf("session report overrides the state: %q %q", agent, state)
	}
}

func TestReportAgentSessionRejectsUnusableSessions(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "pi-session-reject")
	if r := reportPiSession(s, "p1", "pi-session-1"); r.Err != nil {
		t.Fatal(r.Err)
	}
	for _, id := range []string{"", "--last", "one;two"} {
		if r := reportPiSession(s, "p1", id); r.Err == nil {
			t.Fatalf("%q was accepted", id)
		}
	}
	if rec, _ := s.app.SessionRecord(1); rec.Value != "pi-session-1" {
		t.Fatalf("a rejected report changed the record: %+v", rec)
	}
	path := "/tmp/conversation.jsonl"
	if r := s.paneReportAgentSession("path", api.PaneReportAgentSessionParams{PaneID: "p1", Source: "pi", Agent: "pi", AgentSessionPath: &path}); r.Err == nil {
		t.Fatal("pi cannot resume by path, but it was accepted")
	}
	if rec, _ := s.app.SessionRecord(1); rec.Value != "pi-session-1" {
		t.Fatalf("a rejected path changed the record: %+v", rec)
	}
	if r := reportPiSession(s, "p99", "pi-session-9"); r.Err == nil {
		t.Fatal("unknown pane was accepted")
	}
}

// The pi report must not hide the conversation of an agent started later in
// the same pane.
func TestReportedPiSessionDoesNotHideAnotherAgent(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "pi-session-switch")
	if err := s.app.StartInitialPane(); err != nil {
		t.Fatal(err)
	}
	defer s.sup.KillAll()
	pid := s.app.State().Workspaces[0].Tabs[0].Layout.Focused()
	if r := reportPiSession(s, fmtPaneID(pid), "pi-session-1"); r.Err != nil {
		t.Fatal(r.Err)
	}
	s.sup.Get(pid).SetAgent("pi")
	if _, ok := s.prepareSessionObservation(pid); ok {
		t.Fatal("the report no longer wins over observation for pi")
	}
	s.sup.Get(pid).SetAgent("codex")
	if _, ok := s.prepareSessionObservation(pid); !ok {
		t.Fatal("codex is not observed after pi")
	}
}

// A closed space must not open a conversation that another pane shows now.
func TestReopenedSpaceDoesNotOpenALivePiSessionAgain(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "pi-session-closed")
	p := startPiPanes(t, s)
	if r := reportPiSession(s, fmtPaneID(p[0]), "session-a"); r.Err != nil {
		t.Fatal(r.Err)
	}
	ws := s.app.State().Snapshot().Workspaces[0]
	cwd := s.sup.Get(p[0]).SpawnCwd()
	ws.ID, ws.Cwd, ws.Tabs = 91, cwd, ws.Tabs[:1]
	tab := &ws.Tabs[0]
	tab.ID, tab.Layout, tab.Order, tab.Focused = 91, &session.Node{Leaf: 91}, []int{91}, 91
	tab.Panes = []session.Pane{{ID: 91, Cwd: cwd, Agent: "pi", SessionKind: "id", SessionID: "session-a"}}
	s.closedSpaces.loaded = true
	s.closedSpaces.entries = []closedSpaceEntry{{ID: "entry", ClosedAt: time.Now(), Reason: "closed", Workspace: ws}}
	index, err := s.reopenClosedSpace("entry")
	if err != nil {
		t.Fatal(err)
	}
	pid := s.app.State().Workspaces[index].Tabs[0].Layout.PaneIDs()[0]
	if v := s.resolvePaneSession(pid); v.safe {
		t.Fatalf("opened twice: %+v", v)
	}
	if v := s.resolvePaneSession(p[0]); !v.safe || v.value != "session-a" {
		t.Fatalf("the live pane lost it: %+v", v)
	}
}
