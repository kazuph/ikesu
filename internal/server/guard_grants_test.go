package server

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/guard"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/teststate"
)

func TestGuardSpaceGrantWorkspaceGenerationAndClose(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "guard-space")
	t.Cleanup(s.sup.KillAll)
	st := s.app.State()
	ws := st.ActiveWorkspace()
	ws.Generation = "first-generation"
	now := time.Now()
	grant := storedSpaceGrant{
		WorkspaceID: fmtWorkspaceID(ws.ID), WorkspaceGeneration: ws.Generation,
		GuardSpaceGrant: api.GuardSpaceGrant{Class: "rm", Expires: now.Add(time.Hour)},
	}
	other := grant
	other.Class = "mv"
	other.Expires = now.Add(-time.Second)
	if err := s.saveGuardGrants([]storedSpaceGrant{grant, other}); err != nil {
		t.Fatal(err)
	}
	check := func(gen string, want int) {
		t.Helper()
		if got := s.workspaceGrants(grant.WorkspaceID, gen, now, time.Time{}); len(got) != want {
			t.Fatalf("generation %q grants %v, want %d", gen, got, want)
		}
	}
	check(ws.Generation, 1)
	check("second-generation", 0)
	s.pruneGuardGrants()
	if len(s.spaceGrants) != 1 {
		t.Fatalf("expired grant not pruned: %+v", s.spaceGrants)
	}
	ws.Generation = "second-generation"
	s.pruneGuardGrants()
	if len(s.spaceGrants) != 0 {
		t.Fatalf("previous generation not pruned: %+v", s.spaceGrants)
	}
	grant.WorkspaceGeneration = ws.Generation
	if err := s.saveGuardGrants([]storedSpaceGrant{grant}); err != nil {
		t.Fatal(err)
	}
	st.Workspaces = nil
	s.pruneGuardGrants()
	data, err := os.ReadFile(s.guardGrantsPath())
	if err != nil {
		t.Fatal(err)
	}
	var disk storedGuardGrants
	if err := json.Unmarshal(data, &disk); err != nil || len(disk.Grants) != 0 || len(s.spaceGrants) != 0 {
		t.Fatalf("closed workspace left a grant: disk %s memory %+v (%v)", data, s.spaceGrants, err)
	}
}

func TestGuardSpaceGrantRevocationPreservesOtherDecision(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "guard-revoke")
	t.Cleanup(s.sup.KillAll)
	ws := s.app.State().ActiveWorkspace()
	ws.Generation = "generation"
	_, start, err := guard.ApprovalProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	meta := &api.GuardSpaceDecision{
		WorkspaceID: fmtWorkspaceID(ws.ID), WorkspaceGeneration: ws.Generation,
		Classes: []string{"rm"}, Owner: os.Getpid(), ProcessStart: start,
	}
	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	p := api.DecisionCreateParams{
		Kind: "command_guard", Title: "隔離した試験", GuardSpace: meta, Origin: &api.DecisionOrigin{PaneID: "p1"},
		Options: []api.DecisionOption{{ID: api.GuardSpace24h, Label: "24時間任せる", Role: "approve"}},
	}
	option := api.GuardSpace24h
	now := time.Now()
	before, err := store.CreateDecision(p, now)
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.answerGuardDecision(store, before, api.DecisionAnswerParams{DecisionID: before.DecisionID, OptionID: &option}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.spaceGrants) != 1 {
		t.Fatal(s.spaceGrants)
	}
	grants := append([]storedSpaceGrant{}, s.spaceGrants...)
	other := grants[0]
	other.DecisionID = "separate decision"
	if err := s.saveGuardGrants(append(grants, other)); err != nil {
		t.Fatal(err)
	}
	// No in-memory binding, as after live handoff. The durable owner still
	// has to match before the server will remove any grant.
	if !s.revokeGuardExecution(os.Getpid(), api.GuardRevokeParams{DecisionID: d.DecisionID, PaneID: "p1"}) ||
		len(s.spaceGrants) != 1 || s.spaceGrants[0].DecisionID != other.DecisionID {
		t.Fatalf("revoking %s affected the wrong grant: %+v", d.DecisionID, s.spaceGrants)
	}
}

// A pane whose whole tab moves into another space entered that space then,
// like a pane moved on its own; the entry time survives a failed save by
// travelling with the live handoff.
func TestGuardSpaceTabMoveRecordsEntryAndSurvivesFailedSave(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "guard-tab-move")
	t.Cleanup(s.sup.KillAll)
	s.app.SetPostExecHook(s.afterExec)
	s.app.ExecCmd(model.CmdNewWorkspace{Cwd: t.TempDir(), Name: "source", NoFocus: true})
	st := s.app.State()
	if len(st.Workspaces) != 2 {
		t.Fatalf("workspaces = %d", len(st.Workspaces))
	}
	pane := st.Workspaces[1].Tabs[0].Layout.PaneIDs()[0]
	generation := st.PaneGeneration(pane)
	if generation == "" {
		t.Fatal("pane has no generation")
	}
	// Saving fails: the grants path is a directory.
	if err := os.MkdirAll(s.guardGrantsPath(), 0o700); err != nil {
		t.Fatal(err)
	}
	before := time.Now().UTC()
	s.app.ExecCmd(model.CmdMoveTabToWorkspace{Workspace: 1, Index: 0, Dest: 0})
	if ws := s.spaceWorkspace(fmtPaneID(pane)); ws == nil || ws.ID != s.app.State().Workspaces[0].ID {
		t.Fatalf("tab did not move: %+v", ws)
	}
	entered := s.guardPaneEntered[generation]
	if entered.Before(before) {
		t.Fatalf("tab move did not record entry: %v (before %v)", entered, before)
	}
	// An older grant of the destination does not cover the moved pane.
	dest := s.app.State().Workspaces[0]
	s.spaceGrants = []storedSpaceGrant{{WorkspaceID: fmtWorkspaceID(dest.ID), WorkspaceGeneration: dest.Generation,
		GuardSpaceGrant: api.GuardSpaceGrant{Class: "rm", Expires: time.Now().Add(time.Hour)}, Created: before.Add(-time.Minute)}}
	if got := s.workspaceGrants(fmtWorkspaceID(dest.ID), dest.Generation, time.Now(), entered); len(got) != 0 {
		t.Fatalf("pre-move grant covers the moved pane: %+v", got)
	}
	// The next server reads the stale file but keeps the handed-off entry.
	if err := os.Remove(s.guardGrantsPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.guardGrantsPath(), []byte(`{"grants":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var state handoffState
	state.GuardPaneEntered = map[string]time.Time{generation: entered}
	s.guardPaneEntered = state.GuardPaneEntered
	if err := s.loadGuardGrants(); err != nil {
		t.Fatal(err)
	}
	if got := s.guardPaneEntered[generation]; !got.Equal(entered) {
		t.Fatalf("handed-off entry lost on load: %v, want %v", got, entered)
	}
}

// Another spelling of the space ID revokes its grants too.
func TestGuardSpaceGrantRevokeAcceptsIDSpellings(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "guard-revoke-id")
	t.Cleanup(s.sup.KillAll)
	ws := s.app.State().ActiveWorkspace()
	ws.Generation = "generation"
	id := fmtWorkspaceID(ws.ID)
	for _, spelling := range []string{"w" + strings.TrimPrefix(id, "s"), strings.TrimPrefix(id, "s")} {
		grant := storedSpaceGrant{WorkspaceID: id, WorkspaceGeneration: ws.Generation,
			GuardSpaceGrant: api.GuardSpaceGrant{Class: "rm", Expires: time.Now().Add(time.Hour)}}
		if err := s.saveGuardGrants([]storedSpaceGrant{grant}); err != nil {
			t.Fatal(err)
		}
		resp := s.guardGrantsRequest(&api.Request{ID: "1", Params: api.MarshalParams(api.GuardGrantsParams{Workspace: spelling})})
		var out api.GuardGrantsResult
		if resp.Err != nil || json.Unmarshal(resp.Result, &out) != nil || out.Revoked != 1 || len(s.spaceGrants) != 0 {
			t.Fatalf("%s: revoked %d, left %+v (%+v)", spelling, out.Revoked, s.spaceGrants, resp.Err)
		}
	}
}
