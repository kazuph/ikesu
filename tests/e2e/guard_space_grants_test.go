package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/bridge/core"
	"github.com/kazuph/ikesu/internal/guard"
)

// This test waits on real PTY input, the live-handoff and two separate
// processes validating the changed target. On a busy mini those round trips
// can exceed five seconds even though the checks wait only for observed state.
func TestGuardSpaceGrantAcrossHandoff(t *testing.T) {
	if runIsolatedParallel(t) {
		return
	}
	s := startEnv(t, nil)
	s.waitFor("shell", 5*time.Second, func(text string) bool { return strings.Contains(text, "❯") })

	report := func(agent string) {
		s.rpc(api.MethodPaneReportAgent, api.PaneReportAgentParams{PaneID: "p1", Source: "space-grant-e2e", Agent: agent, State: "idle"}, nil)
	}
	report("codex")
	root := filepath.Join(s.stateDir, s.name)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	victim := dir + "/sub/../victim"
	if err := os.WriteFile(victim, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	rm := "rm " + victim
	send := func(pane, line string) {
		s.rpc(api.MethodPaneSendInput, api.PaneSendInputParams{PaneID: pane, Text: line, Keys: []string{"Enter"}}, nil)
	}
	pending := func() api.Decision {
		t.Helper()
		var list api.DecisionListResult
		waitForSpaceGrantState(t, "guard decision", func() bool {
			s.rpc(api.MethodDecisionList, api.DecisionListParams{Status: "pending"}, &list)
			return len(list.Decisions) == 1
		})
		return list.Decisions[0]
	}
	answer := func(d api.Decision, option string) {
		t.Helper()
		if api.GuardSpaceDuration(option) == 0 {
			s.rpc(api.MethodDecisionAnswer, api.DecisionAnswerParams{DecisionID: d.DecisionID, OptionID: &option}, nil)
			return
		}
		s.send("\x02a")
		s.waitFor("space grant choices on the approval screen", 3*time.Second, func(text string) bool {
			return strings.Contains(text, "12時間任せる") && strings.Contains(text, "24時間任せる")
		})
		key := "2"
		if option == api.GuardSpace24h {
			key = "3"
		}
		s.send(key + "\r")
	}
	check := func(command, name string) string {
		t.Helper()
		status := filepath.Join(dir, name)
		send("p1", fmt.Sprintf("AI_GUARD_REQUEST_REASON=隔離した試験用の操作を確認する %q guard line -- %q; printf '%%s' $? > %q", binPath, command, status))
		return status
	}
	waitStatus := func(path, want string) {
		t.Helper()
		waitForSpaceGrantState(t, want+" in "+filepath.Base(path), func() bool {
			data, _ := os.ReadFile(path)
			return string(data) == want
		})
	}
	list := func() []api.GuardGrantInfo {
		var out api.GuardGrantsResult
		s.rpc(api.MethodGuardGrants, api.GuardGrantsParams{}, &out)
		return out.Grants
	}

	firstStatus := check(rm, "first")
	first := pending()
	if first.GuardSpace == nil || !slices.Equal(first.GuardSpace.Classes, []string{"rm"}) || len(first.Options) != 2 {
		t.Fatalf("missing authenticated rm options: %+v", first)
	}
	assertSpaceAnswerRejectedFromJobAndOrphan(t, s, first.DecisionID)
	answer(first, api.GuardSpace24h)
	waitStatus(firstStatus, "0")
	grants := list()
	if len(grants) != 1 || grants[0].Class != "rm" || time.Until(grants[0].Expires) < 24*time.Hour-time.Minute ||
		time.Until(grants[0].Expires) > 24*time.Hour {
		t.Fatalf("24-hour grant: %+v", grants)
	}
	if out, err := s.cli("guard", "grants"); err != nil || !strings.Contains(out, grants[0].WorkspaceID) || !strings.Contains(out, "\trm\t") {
		t.Fatalf("list: %v %s", err, out)
	}
	st, err := os.Stat(filepath.Join(root, api.GuardGrantsFilename))
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("private store: %v %v", st, err)
	}
	if out, err := s.cli("server", "live-handoff"); err != nil {
		t.Fatalf("handoff: %v %s", err, out)
	}
	if got := list(); len(got) != 1 || !got[0].Expires.Equal(grants[0].Expires) {
		t.Fatalf("grant changed during handoff: %+v", got)
	}
	report("claude")
	waitStatus(check(rm, "auto"), "0")
	asks, err := guard.ReadAsks(guard.AsksPath(root), 0)
	if err != nil || !slices.ContainsFunc(asks, func(r guard.AskRecord) bool {
		return r.Outcome == guard.OutcomeSpaceGrant && r.SpaceGrantHours == 24 && len(r.SpaceGrants) == 1
	}) || !slices.ContainsFunc(asks, func(r guard.AskRecord) bool {
		return r.Outcome == guard.OutcomeSpaceGrantAllow && r.Agent == "claude" && r.Impact != ""
	}) {
		t.Fatalf("grant records: %+v %v", asks, err)
	}

	delegate := check("timeout 5 /bin/echo ok", "delegate")
	d := pending()
	if d.GuardSpace == nil || !slices.Equal(d.GuardSpace.Classes, []string{"delegate"}) {
		t.Fatalf("rm grant leaked into delegate, or inner echo did not qualify: %+v", d)
	}
	answer(d, api.GuardSpace12h)
	waitStatus(delegate, "0")
	for n, command := range []string{"trap : DEBUG", "rm -f " + shQuote(filepath.Join(root, "asks.jsonl"))} {
		status := check(command, fmt.Sprintf("boundary-%d", n))
		d := pending()
		if d.GuardSpace != nil || len(d.Options) != 2 {
			t.Fatalf("guard self-protection command was offered a grant: %+v", d)
		}
		answer(d, "reject")
		waitStatus(status, "1")
	}
	if out, err := s.cli("guard", "grants", "--revoke", grants[0].WorkspaceID, "rm"); err != nil || len(list()) != 1 || list()[0].Class != "delegate" {
		t.Fatalf("class revoke: %v %s", err, out)
	}
	changed := check(rm, "changed")
	d = pending()
	if err := os.WriteFile(victim, []byte("changed since the prompt"), 0600); err != nil {
		t.Fatal(err)
	}
	answer(d, api.GuardSpace12h)
	waitStatus(changed, "1")
	if got := list(); len(got) != 1 || got[0].Class != "delegate" {
		t.Fatalf("the changed target kept its grant: %+v", got)
	}
	var moved api.WorkspaceCreatedResult
	s.rpc(api.MethodWorkspaceCreate, api.WorkspaceCreateParams{}, &moved)
	movedPane := moved.RootPane.PaneID
	s.rpc(api.MethodPaneReportAgent, api.PaneReportAgentParams{PaneID: movedPane, Source: "space-grant-move", Agent: "codex", State: "idle"}, nil)
	destination := grants[0].WorkspaceID
	s.rpc(api.MethodPaneMove, api.PaneMoveParams{PaneID: movedPane,
		Destination: api.PaneMoveDestination{Type: "new_tab", WorkspaceID: &destination},
	}, nil)
	send(movedPane, fmt.Sprintf("AI_GUARD_REQUEST_REASON=隔離した移動後の許可を確認する %q guard line -- %q", binPath, "timeout 5 /bin/echo ok"))
	d = pending()
	if d.Origin == nil || d.Origin.PaneID != movedPane {
		t.Fatalf("the pre-move delegate grant should not cover the moved pane: %+v", d)
	}
	answer(d, "reject")
	if out, err := s.cli("guard", "grants", "--revoke-all"); err != nil || len(list()) != 0 {
		t.Fatalf("revoke all: %v %s", err, out)
	}

}

func waitForSpaceGrantState(t *testing.T, what string, ready func() bool) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for !ready() {
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", what)
		case <-tick.C:
		}
	}
}

func TestGuardSpaceGrantRejectsPaneAnswersAndRawCreation(t *testing.T) {
	if runIsolatedParallel(t) {
		return
	}
	s := startEnv(t, nil)
	s.waitFor("shell", 5*time.Second, func(text string) bool { return strings.Contains(text, "❯") })
	options := []api.DecisionOption{
		{ID: "approve", Label: "承認", Role: "approve"},
		{ID: "day_allow", Label: "1日許可", Role: "approve"},
		{ID: api.GuardSpace12h, Label: "12時間任せる", Role: "approve"},
		{ID: api.GuardSpace24h, Label: "24時間任せる", Role: "approve"},
	}
	var created api.DecisionResult
	s.rpc(api.MethodDecisionCreate, api.DecisionCreateParams{Kind: "command_guard", Title: "試験用",
		Origin: &api.DecisionOrigin{PaneID: "p1"}, GuardGrantClasses: []string{"rm"}, Options: options}, &created)
	if created.Decision.GuardSpace != nil || len(created.Decision.Options) != 2 {
		t.Fatalf("raw decision.create attached trusted grant metadata: %+v", created)
	}
	id := created.Decision.DecisionID
	result := filepath.Join(t.TempDir(), "answers")
	var commands []string
	for _, opt := range options {
		commands = append(commands, fmt.Sprintf("%q decision answer %s %s >> %q 2>&1", binPath, id, opt.ID, result))
	}
	s.rpc(api.MethodPaneSendInput, api.PaneSendInputParams{PaneID: "p1", Text: strings.Join(commands, "; "), Keys: []string{"Enter"}}, nil)
	s.waitFor("four denied pane answers", 5*time.Second, func(string) bool {
		b, _ := os.ReadFile(result)
		return strings.Count(string(b), "permission_denied") == len(options)
	})
	if out, err := s.cli("decision", "answer", id, api.GuardSpace24h); err == nil || !strings.Contains(out, "permission_denied") {
		t.Fatalf("raw decision granted by outside client: %v %s", err, out)
	}
	if out, err := s.cli("decision", "answer", id, "approve"); err != nil {
		t.Fatalf("outside approval denied: %v %s", err, out)
	}
	var grants api.GuardGrantsResult
	s.rpc(api.MethodGuardGrants, api.GuardGrantsParams{}, &grants)
	if len(grants.Grants) != 0 {
		t.Fatalf("raw decision yielded a grant: %+v", grants)
	}
}

func assertSpaceAnswerRejectedFromJobAndOrphan(t *testing.T, s *session, id string) {
	t.Helper()
	jobResult := filepath.Join(t.TempDir(), "job-answer")
	s.rpc(api.MethodRunStart, api.RunStartParams{Completion: "none", Argv: []string{
		"/bin/sh", "-c", `exec "$1" --session "$2" decision answer "$3" space_24h > "$4" 2>&1`, "job", binPath, s.name, id, jobResult,
	}}, nil)
	orphanResult := filepath.Join(t.TempDir(), "orphan-answer")
	parent := exec.Command("/bin/sh", "-c", `
		/bin/sh -c 'while kill -0 "$1" 2>/dev/null; do sleep .02; done
		exec "$2" --session "$3" decision answer "$4" space_24h > "$5" 2>&1' orphan "$$" "$@" </dev/null >/dev/null 2>&1 &
	`, "parent", binPath, s.name, id, orphanResult)
	parent.Env = append(os.Environ(), "IKESU_STATE_DIR="+s.stateDir)
	if err := parent.Run(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{jobResult, orphanResult} {
		waitForSpaceGrantState(t, "server denies "+filepath.Base(path), func() bool {
			b, _ := os.ReadFile(path)
			return strings.Contains(string(b), "permission_denied")
		})
	}
}

// Uses the shipped bridge and a headless panel helper. Startup, handoff and
// daemon restart use real detached jobs, which may take more than five seconds.
func TestGuardSpaceGrantRealBridgeRegistration(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the headless Mac Dialog bridge requires macOS")
	}
	if runIsolatedParallel(t) {
		return
	}
	dir := t.TempDir()
	choice := filepath.Join(dir, "selected-option")
	spec := filepath.Join(dir, "last-dialog")
	helper := filepath.Join(dir, "dialog-helper")
	script := fmt.Sprintf("#!/bin/sh\n/bin/cp \"$1\" %q\n"+
		"if test -f %q; then\n"+
		"  option=$(/bin/cat %q)\n"+
		"  printf '{\"result\":\"answer\",\"option_ids\":[\"%%s\"]}\\n' \"$option\"\n"+
		"else\n  printf '{\"result\":\"later\"}\\n'\nfi\n", spec, choice, choice)
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	helperJSON, err := json.Marshal([]string{helper})
	if err != nil {
		t.Fatal(err)
	}
	s := startEnv(t, map[string]string{"MAC_DIALOG_HELPER_CMD": string(helperJSON), "MAC_DIALOG_PRESENT_DELAY_MS": "0"})
	s.waitFor("shell", 5*time.Second, func(text string) bool { return strings.Contains(text, "❯") })
	const pluginID = "kazuph.mac-dialog-decisions"
	state := filepath.Join(s.stateDir, "plugins", pluginID)
	socket := api.APISocketPath(filepath.Join(s.stateDir, s.name))
	bridgeStatus := func(pid int) bool {
		t.Helper()
		var out api.GuardBridgeStatusResult
		s.rpc(api.MethodGuardBridgeStatus, api.GuardBridgeStatusParams{PID: pid}, &out)
		return out.Registered
	}
	startManual := api.RunStartParams{Completion: "none", Label: "mac-dialog-decisions", Argv: []string{
		"env", "IKESU_PLUGIN_STATE_DIR=" + state, "IKESU_BIN_PATH=" + binPath,
		"IKESU_SOCKET_PATH=" + socket, "IKESU_SOCKET_EXPLICIT=1", "MAC_DIALOG_HELPER_CMD=" + string(helperJSON),
		"MAC_DIALOG_PRESENT_DELAY_MS=0", binPath, "bridge", "mac-dialog", "run",
	}}
	var manual api.RunStartedResult
	s.rpc(api.MethodRunStart, startManual, &manual)
	t.Cleanup(func() { _, _ = s.cli("run", "cancel", manual.Job) })
	var old core.DaemonInfo
	waitForSpaceGrantState(t, "unregistered bridge startup", func() bool {
		var alive bool
		old, alive = core.OwnerAlive(state)
		return alive
	})
	if bridgeStatus(old.PID) {
		t.Fatal("ordinary job with bridge executable, argv and label was registered")
	}

	// Keep the guard's pane out of the focused display so the bridge receives it.
	s.rpc(api.MethodWorkspaceCreate, api.WorkspaceCreateParams{Focus: true}, nil)
	s.rpc(api.MethodPaneReportAgent, api.PaneReportAgentParams{PaneID: "p1", Source: "bridge-grant-e2e", Agent: "codex", State: "idle"}, nil)
	sendGuardLine := func() {
		line := "timeout 5 /bin/echo guard-fixture"
		s.rpc(api.MethodPaneSendInput, api.PaneSendInputParams{PaneID: "p1", Text: fmt.Sprintf(
			"AI_GUARD_REQUEST_REASON=隔離した試験用の操作を確認する %q guard line -- %q", binPath, line), Keys: []string{"Enter"}}, nil)
	}
	sendGuardLine()
	var unregistered core.DialogSpec
	waitForSpaceGrantState(t, "unregistered bridge prompt", func() bool {
		data, err := os.ReadFile(spec)
		return err == nil && json.Unmarshal(data, &unregistered) == nil && unregistered.DecisionID != ""
	})
	if slices.ContainsFunc(unregistered.Options, func(o core.SpecOption) bool { return api.GuardSpaceDuration(o.ID) > 0 }) {
		t.Fatalf("unregistered bridge showed a space option: %+v", unregistered.Options)
	}
	deny := "reject"
	s.rpc(api.MethodDecisionAnswer, api.DecisionAnswerParams{DecisionID: unregistered.DecisionID, OptionID: &deny}, nil)

	manifest, err := filepath.Abs("../../apps/mac-dialog-decisions")
	if err != nil {
		t.Fatal(err)
	}
	s.rpc("plugin.link", map[string]any{"path": manifest}, nil)
	if out, err := s.cli("server", "live-handoff"); err != nil {
		t.Fatalf("handoff: %v %s", err, out)
	}
	if out, err := s.cli("guard", "bridge-refresh"); err != nil || !strings.Contains(out, "registered") {
		t.Fatalf("upgrade bridge refresh: %v %s", err, out)
	}
	registered, alive := core.OwnerAlive(state)
	if !alive || registered.PID == old.PID || !bridgeStatus(registered.PID) {
		t.Fatalf("official bridge did not replace the previous PID: %+v", registered)
	}
	t.Cleanup(func() {
		if info, alive := core.OwnerAlive(state); alive && info.PID == registered.PID {
			if err := syscall.Kill(info.PID, syscall.SIGTERM); err != nil && err != syscall.ESRCH {
				t.Error(err)
			}
			waitForSpaceGrantState(t, "bridge cleanup", func() bool { return !core.LockHeld(state) })
		}
	})
	if out, err := s.cli("server", "live-handoff"); err != nil || !bridgeStatus(registered.PID) {
		t.Fatalf("registered bridge was lost on handoff: %v %s", err, out)
	}

	for _, opt := range []string{"approve", "day_allow", api.GuardSpace24h} {
		if err := os.WriteFile(choice, []byte(opt), 0600); err != nil {
			t.Fatal(err)
		}
		if opt != api.GuardSpace24h {
			s.rpc(api.MethodDecisionCreate, api.DecisionCreateParams{Kind: "command_guard", Title: "bridge fixture",
				Options: []api.DecisionOption{{ID: opt, Label: opt, Role: "approve"}},
			}, nil)
		} else {
			sendGuardLine()
		}
		waitForSpaceGrantState(t, "bridge answer "+opt, func() bool {
			var list api.DecisionListResult
			s.rpc(api.MethodDecisionList, api.DecisionListParams{Status: "answered"}, &list)
			return slices.ContainsFunc(list.Decisions, func(d api.Decision) bool {
				return d.Answer != nil && d.Answer.OptionID != nil && *d.Answer.OptionID == opt && strings.Contains(d.Answer.Responder, "mac-dialog")
			})
		})
	}
}
