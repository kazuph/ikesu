package server

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/guard"
	"github.com/kazuph/ikesu/internal/latency"
	"github.com/kazuph/ikesu/internal/teststate"
)

// 合言葉は、署名を確かめる前後で相手が替わっていないときだけ出す。exec しても番号と開始時刻は
// 同じで、世代（Version）だけが変わる。
func TestDesktopHelloBindsTheProcessGeneration(t *testing.T) {
	t.Parallel()
	app := latency.PeerIdentity{PID: 100, Version: 7}
	replaced := latency.PeerIdentity{PID: 100, Version: 8}
	for name, c := range map[string]struct {
		accepted latency.PeerIdentity
		seen     []latency.PeerIdentity
		signed   bool
		want     bool
	}{
		"the app":                       {app, []latency.PeerIdentity{app, app}, true, true},
		"another program":               {app, []latency.PeerIdentity{app, app}, false, false},
		"replaced before the check":     {app, []latency.PeerIdentity{replaced, replaced}, true, false},
		"replaced during the check":     {app, []latency.PeerIdentity{app, replaced}, true, false},
		"unknown peer":                  {latency.PeerIdentity{}, []latency.PeerIdentity{{}, {}}, true, false},
		"a system without a generation": {latency.PeerIdentity{PID: 100}, []latency.PeerIdentity{{PID: 100}, {PID: 100}}, true, false},
	} {
		n := 0
		conn := desktopConn{proof: "old"}
		proof := conn.hello(c.accepted, func() latency.PeerIdentity { n++; return c.seen[n-1] }, func(pid int) bool { return c.signed && pid == 100 })
		if (proof != "") != c.want || conn.proof != proof {
			t.Errorf("%s: proof %q", name, proof)
		}
		for _, req := range []*api.Request{{PeerPID: 100}, {PeerPID: 100, Proof: "old"}, {Proof: proof}} {
			if conn.shows(req) {
				t.Errorf("%s: %+v passed", name, req)
			}
		}
		if conn.shows(&api.Request{PeerPID: 100, Proof: proof}) != c.want {
			t.Errorf("%s: the proof itself: want %v", name, c.want)
		}
	}
}

// 本物の接続で: 合言葉の無い要求、違う合言葉、ほかの接続の合言葉は、アプリからのものにならない。
func TestDesktopProofOverTheSocket(t *testing.T) {
	if latency.PeerIdentityOf(selfConn(t)).Version == 0 {
		t.Skip("this system does not report process generations")
	}
	f := newApproverFixture(t)
	signed := true
	f.s.guardDesktopVerify = func(pid int) bool { return signed && pid == os.Getpid() }
	type client struct {
		conn net.Conn
		rd   *bufio.Reader
	}
	dial := func() client {
		t.Helper()
		far, near := connPair(t)
		if !f.s.admitAPI() {
			t.Fatal("server does not admit")
		}
		go f.s.serveAPI(near)
		return client{far, bufio.NewReader(far)}
	}
	call := func(c client, p api.GuardApproverParams, proof string) (api.GuardApproverResult, *api.Error) {
		t.Helper()
		if err := api.WriteRequest(c.conn, api.Request{ID: "t", Method: api.MethodGuardApprover, Params: api.MarshalParams(p), Proof: proof}); err != nil {
			t.Fatal(err)
		}
		resp, err := api.ReadResponse(c.rd)
		if err != nil {
			t.Fatal(err)
		}
		var r api.GuardApproverResult
		if resp.Err == nil {
			if err := json.Unmarshal(resp.Result, &r); err != nil {
				t.Fatal(err)
			}
		}
		return r, resp.Err
	}
	ticket := api.GuardApproverParams{Op: "ticket", Decision: "dec-1", Option: "approve"}
	first, second := dial(), dial()
	if _, err := call(first, ticket, ""); err == nil {
		t.Fatal("a ticket without a proof")
	}
	hello, err := call(first, api.GuardApproverParams{Op: "hello"}, "")
	if err != nil || hello.Proof == "" {
		t.Fatalf("hello = %+v %+v", hello, err)
	}
	for name, c := range map[string]struct {
		client client
		proof  string
	}{"no proof": {first, ""}, "a wrong proof": {first, hello.Proof + "x"}, "another connection": {second, hello.Proof}} {
		if _, err := call(c.client, ticket, c.proof); err == nil || err.Code != "permission_denied" {
			t.Fatalf("%s: %+v", name, err)
		}
	}
	if got, err := call(first, ticket, hello.Proof); err != nil || got.Ticket == "" {
		t.Fatalf("ticket = %+v %+v", got, err)
	}
	// 判断待ちへの回答も、合言葉があれば承認になる（1日許可の道と同じ入口）。
	approve := "approve"
	d := f.create(t)
	if err := api.WriteRequest(first.conn, api.Request{ID: "a", Method: api.MethodDecisionAnswer, Proof: hello.Proof,
		Params: api.MarshalParams(api.DecisionAnswerParams{DecisionID: d.DecisionID, OptionID: &approve, Responder: "mac-client"})}); err != nil {
		t.Fatal(err)
	}
	if resp, err := api.ReadResponse(first.rd); err != nil || resp.Err != nil {
		t.Fatalf("approval with a proof = %+v %v", resp, err)
	}
	signed = false
	if got, err := call(second, api.GuardApproverParams{Op: "hello"}, ""); err == nil || got.Proof != "" {
		t.Fatalf("an unsigned process got %+v", got)
	}
}

func connPair(t *testing.T) (near, far net.Conn) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ikesu-desktop-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if near, err = net.Dial("unix", l.Addr().String()); err != nil {
		t.Fatal(err)
	}
	if far, err = l.Accept(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = near.Close(); _ = far.Close() })
	return near, far
}

func selfConn(t *testing.T) net.Conn {
	_, far := connPair(t)
	return far
}

// 2026-12-24: Ikesu.app の窓で押した承認（1日許可を含む）は、ペイン・job の外からなら受ける。
// スペース許可も受ける（2026-12-25）。ただし、本物の guard が作った判断待ちに限る。
func TestGuardDesktopAppApproves(t *testing.T) {
	f := newApproverFixture(t)
	store, err := f.s.db()
	if err != nil {
		t.Fatal(err)
	}
	create := func() string {
		t.Helper()
		d, err := store.CreateDecision(api.DecisionCreateParams{Kind: "command_guard", Title: "試験", Origin: &api.DecisionOrigin{PaneID: "p1"}, Options: []api.DecisionOption{
			{ID: "approve", Label: "承認", Role: "approve"}, {ID: "day_allow", Label: "1日許可", Role: "approve"},
			{ID: "space_1h", Label: "1時間", Role: "approve"}, {ID: "reject", Label: "却下", Role: "reject"},
		}}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return d.DecisionID
	}
	answer := func(peer int, option string, app bool) *api.Error {
		req := &api.Request{ID: "answer", Method: api.MethodDecisionAnswer, PeerPID: peer, DesktopApp: app,
			Params: api.MarshalParams(api.DecisionAnswerParams{DecisionID: create(), OptionID: &option, Responder: "mac-client"})}
		var resp api.Response
		f.do(func() { resp = f.s.decisionRequestFromDisplay(req, nil) })
		return resp.Err
	}
	for _, option := range []string{"approve", "day_allow", "reject"} {
		if err := answer(f.detached, option, true); err != nil {
			t.Fatalf("Ikesu.app %s refused: %+v", option, err)
		}
	}
	for name, err := range map[string]*api.Error{
		"unproved grant":    answer(f.detached, "space_1h", false),
		"grant in a pane":   answer(f.child, "space_1h", true),
		"unproved approval": answer(f.detached, "approve", false),
		"app in a pane":     answer(f.child, "approve", true),
		"orphan of a pane":  answer(f.orphan, "approve", true),
	} {
		if err == nil || err.Code != "permission_denied" {
			t.Fatalf("%s accepted: %+v", name, err)
		}
	}
	// The app may delegate; this raw decision has no authenticated space.
	if err := answer(f.detached, "space_1h", true); err == nil || err.Code != api.ErrInvalidRequest {
		t.Fatalf("a grant without an authenticated space: %+v", err)
	}
}

// ペインの中からは、任せる選択肢も、任せる返事をしたことも見えない（2026-12-25 店長の決定）。
func TestGuardDelegationHiddenFromPanes(t *testing.T) {
	f := newApproverFixture(t)
	option := api.GuardSpace20m
	_, start, err := guard.ApprovalProcess(f.child)
	if err != nil {
		t.Fatal(err)
	}
	// Even the shell that owns the decision (the AI's own) sees an approval.
	d := api.Decision{Kind: "command_guard", Status: "pending", GuardSpace: &api.GuardSpaceDecision{Classes: []string{"l3.rm-paths"}, Owner: f.child, ProcessStart: start}, Options: []api.DecisionOption{
		{ID: "approve", Label: "承認", Role: "approve"}, {ID: option, Label: "20分任せる", Role: "approve"}, {ID: "reject", Label: "却下", Role: "reject"}}}
	answered := d
	answered.Status, answered.Answer = "answered", &api.DecisionAnswer{OptionID: &option}
	for name, tc := range map[string]struct {
		peer   int
		hidden bool
	}{"a pane": {f.child, true}, "an orphan of a pane": {f.orphan, true}, "outside": {f.detached, false}} {
		for _, in := range []api.Decision{d, answered} {
			got := f.s.guardDecisionForPeer(in, tc.peer)
			env := f.s.guardEventForPeer(api.EventEnvelope{Event: "decision_resolved", Data: api.MarshalParams(in)}, tc.peer)
			for _, text := range []string{string(api.MarshalParams(got)), string(env.Data)} {
				if strings.Contains(text, "space_") == tc.hidden || strings.Contains(text, "任せる") == tc.hidden || strings.Contains(text, "l3.") == tc.hidden {
					t.Fatalf("%s sees %s", name, text)
				}
			}
			if in.Answer != nil && !got.IsApproval() {
				t.Fatalf("%s no longer sees the approval: %+v", name, got)
			}
		}
	}
	store, err := f.s.db()
	if err != nil {
		t.Fatal(err)
	}
	stored, err := store.CreateDecision(api.DecisionCreateParams{Kind: "command_guard", Title: "試験", Origin: &api.DecisionOrigin{PaneID: "p1"}, GuardSpace: d.GuardSpace, Options: d.Options}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AnswerDecision(api.DecisionAnswerParams{DecisionID: stored.DecisionID, OptionID: &option, Responder: "test"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	// 0 is a peer the kernel could not name; it is treated as one in a pane.
	for _, tc := range []struct {
		method string
		peer   int
		params any
	}{
		{api.MethodDecisionGet, f.child, api.DecisionTargetParams{DecisionID: stored.DecisionID}},
		{api.MethodDecisionGet, 0, api.DecisionTargetParams{DecisionID: stored.DecisionID}},
		{api.MethodDecisionReach, f.child, api.DecisionReachParams{DecisionID: stored.DecisionID, Channel: "slack", State: "shown"}},
		{api.MethodDecisionList, f.child, api.DecisionListParams{}},
		{api.MethodDecisionList, 0, api.DecisionListParams{}},
		{api.MethodGuardGrants, f.child, api.GuardGrantsParams{}},
		{api.MethodGuardGrants, f.child, api.GuardGrantsParams{RevokeAll: true}},
		{api.MethodGuardGrants, f.child, api.GuardGrantsParams{Workspace: "s1", Class: "zzz"}},
	} {
		method := tc.method
		var resp api.Response
		req := &api.Request{ID: "x", Method: method, PeerPID: tc.peer, Params: api.MarshalParams(tc.params)}
		f.do(func() {
			if method == api.MethodGuardGrants {
				resp = f.s.guardGrantsForPeer(req)
			} else {
				resp = f.s.decisionRequestFromDisplay(req, nil)
			}
		})
		if method == api.MethodGuardGrants && (resp.Err == nil || resp.Err.Code != "permission_denied") || strings.Contains(string(resp.Result), "space_") || strings.Contains(string(resp.Result), "l3.") {
			t.Fatalf("a pane learns of the delegation from %s: %s %+v", method, resp.Result, resp.Err)
		}
	}
	// The same over decision.wait, whose answer goes straight to the connection.
	near, far := connPair(t)
	go f.s.serveDecisionWait(t.Context(), far, &api.Request{ID: "w", Method: api.MethodDecisionWait, PeerPID: f.child,
		Params: api.MarshalParams(api.DecisionWaitParams{DecisionID: stored.DecisionID})})
	waited, err := api.ReadResponse(bufio.NewReader(near))
	if err != nil || waited.Err != nil || strings.Contains(string(waited.Result), "space_") || !strings.Contains(string(waited.Result), `"approve"`) {
		t.Fatalf("a pane learns of the delegation from decision.wait: %s %+v %v", waited.Result, waited.Err, err)
	}
	if *answered.Answer.OptionID != option {
		t.Fatal("the stored answer changed")
	}
}

// ほかのマシンへの署名の引換券は、同じ回答に1回だけ使え、署名する文字は券のものを返す。
func TestGuardDesktopTicket(t *testing.T) {
	f := newApproverFixture(t)
	answer := api.GuardApproverParams{Decision: "dec-1", Option: "approve", Text: "だめ"}
	attest := func(peer int, change func(*api.GuardApproverParams), ticket string) (string, bool) {
		t.Helper()
		p := api.GuardApproverParams{Op: "attest", Decision: answer.Decision, Option: answer.Option, Ticket: ticket}
		if change != nil {
			change(&p)
		}
		resp := f.approverOp(peer, p)
		var r api.GuardApproverResult
		if resp.Err != nil || json.Unmarshal(resp.Result, &r) != nil {
			t.Fatalf("attest = %+v", resp)
		}
		if !r.Bridge {
			return "", false
		}
		return *r.Text, true
	}
	issue := func() string { return f.s.issueGuardTicket(answer, time.Now()) }
	for name, peer := range map[string]int{"pane child": f.child, "pane orphan": f.orphan} {
		ticket := issue()
		if _, ok := attest(peer, nil, ticket); ok {
			t.Fatalf("%s used a ticket", name)
		}
		if _, ok := attest(f.detached, nil, ticket); !ok {
			t.Fatalf("%s spoiled a ticket", name)
		}
	}
	ticket := issue()
	if text, ok := attest(f.detached, nil, ticket); !ok || text != answer.Text {
		t.Fatalf("ticket = %q %v", text, ok)
	}
	for name, used := range map[string]string{"used": ticket, "none": "", "made up": "x"} {
		if _, ok := attest(f.detached, nil, used); ok {
			t.Fatalf("%s ticket worked", name)
		}
	}
	for name, change := range map[string]func(*api.GuardApproverParams){
		"decision": func(p *api.GuardApproverParams) { p.Decision = "dec-2" },
		"option":   func(p *api.GuardApproverParams) { p.Option = "day_allow" },
	} {
		ticket := issue()
		if _, ok := attest(f.detached, change, ticket); ok {
			t.Fatalf("a ticket worked for another %s", name)
		}
		if _, ok := attest(f.detached, nil, ticket); ok {
			t.Fatalf("a ticket tried on another %s still worked", name)
		}
	}
	if _, ok := attest(f.detached, nil, f.s.issueGuardTicket(answer, time.Now().Add(-guardTicketLife))); ok {
		t.Fatal("an expired ticket worked")
	}
}

// 要件の文字列が、配布しているアプリに合い、ほかのプロセスには合わないこと。
func TestDesktopAppRequirement(t *testing.T) {
	teststate.Lock(t)
	sleep := exec.Command("/bin/sleep", "30")
	if err := sleep.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sleep.Process.Kill(); _ = sleep.Wait() })
	if verifyDesktopApp(sleep.Process.Pid) {
		t.Fatal("/bin/sleep passed as Ikesu.app")
	}
	const app = "/Applications/Ikesu.app"
	if _, err := os.Stat(app); err != nil {
		t.Skip("Ikesu.app is not installed here")
	}
	if out, err := exec.Command("/usr/bin/codesign", "--verify", "-R", desktopAppRequirement, app).CombinedOutput(); err != nil {
		t.Fatalf("the installed app does not meet the requirement: %v %s", err, out)
	}
}
