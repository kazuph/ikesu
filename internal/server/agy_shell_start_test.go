package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/teststate"
)

// waitPaneOutput waits until pane.read shows text, ignoring whitespace so a
// line soft-wrapped in a narrow pane still matches.
func waitPaneOutput(t *testing.T, dir, paneID, text string) {
	t.Helper()
	squeeze := func(s string) string {
		return strings.Map(func(r rune) rune {
			if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
				return -1
			}
			return r
		}, s)
	}
	need := squeeze(text)
	deadline := time.Now().Add(5 * time.Second)
	for {
		var res api.PaneReadResultEnvelope
		apiOK(t, dir, api.MethodPaneRead, api.PaneReadParams{PaneID: paneID, Source: "recent", Format: "text"}, &res)
		if strings.Contains(squeeze(res.Read.Text), need) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pane %s did not show %s: %q", paneID, text, res.Read.Text)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// agent.start with agy opens the user's shell and types agy into it. The
// result still names the agent agy, and the shell stays after agy exits.
// A shell that exits before agy is typed fails the start and closes the pane.
func TestAgentStartTypesAgyIntoTheUsersShell(t *testing.T) {
	teststate.Lock(t)
	shell, _ := teststate.TypingShell(t, "1")
	dir, done := startTestEndpointWithSetup(t, endpoint.Current(), wallReceiptClock{}, func() {
		teststate.Setenv(t, "SHELL", shell)
	})
	defer func() { apiOK(t, dir, api.MethodServerStop, api.EmptyParams{}, nil); waitServerExit(t, done) }()
	ws := "s1"
	split := "right"
	var started api.AgentStartedResult
	apiOK(t, dir, api.MethodAgentStart, api.AgentStartParams{
		Name: "agyworker", WorkspaceID: &ws, Split: &split,
		Argv: []string{"agy", "--model", "two words"},
	}, &started)
	pane := started.Agent.PaneID
	if started.Agent.Agent == nil || *started.Agent.Agent != "agy" {
		t.Fatalf("agent start result does not name agy: %+v", started.Agent)
	}
	waitPaneOutput(t, dir, pane, "TYPING_SHELL_READ:[agy --model 'two words']")
	waitPaneOutput(t, dir, pane, "AGY_RAN:[--model two words]")
	waitPaneOutput(t, dir, pane, "AGY_EXITED")
	waitPaneOutput(t, dir, pane, "TYPING_SHELL_BACK")
	// The pane is the user's shell again, no longer an agy pane.
	waitPromptCondition(t, func() bool {
		var info api.PaneInfoResult
		apiOK(t, dir, api.MethodPaneGet, api.PaneTarget{PaneID: pane}, &info)
		return info.Pane.Agent == nil
	})

	exiting := filepath.Join(teststate.TempDir(t), "exiting-shell")
	if err := os.WriteFile(exiting, []byte("#!/bin/sh\nexit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	teststate.Setenv(t, "SHELL", exiting)
	var before api.PaneListResult
	apiOK(t, dir, api.MethodPaneList, api.PaneListParams{}, &before)
	resp := apiReq(t, dir, api.MethodAgentStart, api.AgentStartParams{WorkspaceID: &ws, Split: &split, Argv: []string{"agy"}})
	if resp.Err == nil || resp.Err.Code != api.ErrInvalidRequest || !strings.Contains(resp.Err.Message, "agent process could not start") {
		t.Fatalf("want a failed agent start, got %+v", resp)
	}
	var after api.PaneListResult
	apiOK(t, dir, api.MethodPaneList, api.PaneListParams{}, &after)
	if len(after.Panes) != len(before.Panes) {
		t.Fatalf("failed agy pane stayed open: %d panes before, %d after", len(before.Panes), len(after.Panes))
	}
}
