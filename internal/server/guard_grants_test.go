package server

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/guard"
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
