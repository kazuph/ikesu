package server

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
)

func delegableDecision(t *testing.T, f approverFixture) api.Decision {
	t.Helper()
	store, err := f.s.db()
	if err != nil {
		t.Fatal(err)
	}
	d, err := store.CreateDecision(api.DecisionCreateParams{Kind: "command_guard", Title: "試験", Origin: &api.DecisionOrigin{PaneID: "p1"}, Options: []api.DecisionOption{
		{ID: "approve", Label: "承認", Role: "approve"}, {ID: api.GuardSpace20m, Label: "20分任せる", Role: "approve"}, {ID: "reject", Label: "却下", Role: "reject"}}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// 一覧の全件に同じ調べた結果を使い、次の一覧ではまた調べる。
func TestGuardDecisionViewLooksOncePerRequest(t *testing.T) {
	f := newApproverFixture(t)
	d := delegableDecision(t, f)
	visible := func(d api.Decision) bool { return strings.Contains(string(api.MarshalParams(d)), "任せる") }
	outside := exec.Command("/bin/sleep", "30")
	outside.SysProcAttr = detachedAttr()
	if err := outside.Start(); err != nil {
		t.Fatal(err)
	}
	peer := outside.Process.Pid
	view := f.s.guardDecisionView(peer)
	first := visible(view(d))
	_ = outside.Process.Kill()
	_ = outside.Wait()
	if !first || !visible(view(d)) {
		t.Fatal("the rest of one list was looked up again")
	}
	if visible(f.s.guardDecisionView(peer)(d)) {
		t.Fatal("the next request used the answer of the one before")
	}
}

// ペインの外からの一覧の直後でも、ペインの中からは任せる選択肢が1件も見えず、任せられない。
func TestGuardDecisionListsDoNotShareTheirPeer(t *testing.T) {
	f := newApproverFixture(t)
	const count = 3
	var last api.Decision
	for range count {
		last = delegableDecision(t, f)
	}
	onLoop := func(req *api.Request) (resp api.Response) {
		f.do(func() { resp = f.s.decisionRequestFromDisplay(req, nil) })
		return resp
	}
	option := api.GuardSpace20m
	// 0 is a peer the kernel could not name; it is treated as one in a pane.
	for n, tc := range []struct {
		peer int
		want int
	}{{f.detached, count}, {f.child, 0}, {f.detached, count}, {f.orphan, 0}, {f.detached, count}, {0, 0}} {
		for name, list := range map[string]func(*api.Request) api.Response{"off the loop": f.s.decisionReadOffLoop, "on the loop": onLoop} {
			resp := list(&api.Request{ID: "l", Method: api.MethodDecisionList, PeerPID: tc.peer, Params: api.MarshalParams(api.DecisionListParams{})})
			if got := strings.Count(string(resp.Result), "任せる"); resp.Err != nil || got != tc.want {
				t.Fatalf("list %d %s shows %d delegations, want %d: %+v", n, name, got, tc.want, resp.Err)
			}
		}
		if tc.want == 0 {
			resp := onLoop(&api.Request{ID: "a", Method: api.MethodDecisionAnswer, PeerPID: tc.peer, DesktopApp: true,
				Params: api.MarshalParams(api.DecisionAnswerParams{DecisionID: last.DecisionID, OptionID: &option, Responder: "mac-client"})})
			if resp.Err == nil || resp.Err.Code != "permission_denied" {
				t.Fatalf("list %d: a pane delegated: %+v", n, resp.Err)
			}
		}
	}
}
