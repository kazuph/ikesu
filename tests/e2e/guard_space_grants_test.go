package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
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
		s.rpc(api.MethodDecisionAnswer, api.DecisionAnswerParams{DecisionID: d.DecisionID, OptionID: &option}, nil)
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
	if first.GuardSpace == nil || !slices.Equal(first.GuardSpace.Classes, []string{"rm"}) || len(first.Options) != 4 {
		t.Fatalf("missing authenticated rm options: %+v", first)
	}
	s.send("\x02a")
	s.waitFor("space grant choices on the approval screen", 3*time.Second, func(text string) bool {
		return strings.Contains(text, "12時間任せる") && strings.Contains(text, "24時間任せる")
	})
	t.Logf("guard space choices on the approval screen:\n%s", s.text())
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
	for n, command := range []string{"timeout 5 /usr/bin/git push", "timeout 5 aws s3 ls"} {
		status := check(command, fmt.Sprintf("outward-%d", n))
		d := pending()
		if d.GuardSpace != nil || len(d.Options) != 2 {
			t.Fatalf("outward command was offered a grant: %+v", d)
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
	if created.Decision.GuardSpace != nil {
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
	if out, err := s.cli("decision", "answer", id, api.GuardSpace24h); err == nil || !strings.Contains(out, "authenticated guard decision") {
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
