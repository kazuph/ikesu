package server

import (
	"os/exec"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
)

// BUG-2（2026-12-14）: ペインから仕込めるプロセス（ペインの子・離れた孤児・job・端末の無い CLI）は、
// command_guard の判断待ちを承認できない。却下は、ペイン・job と無関係なら端末が無くてもよい。
func TestGuardAnswerRequiresHumanChannel(t *testing.T) {
	f := newGuardPaneFixture(t)
	store, err := f.s.db()
	if err != nil {
		t.Fatal(err)
	}
	create := func() api.Decision {
		t.Helper()
		d, err := store.CreateDecision(api.DecisionCreateParams{Kind: "command_guard", Title: "試験", Origin: &api.DecisionOrigin{PaneID: "p1"}, Options: []api.DecisionOption{
			{ID: "approve", Label: "承認", Role: "approve"}, {ID: "day_allow", Label: "1日許可", Role: "approve"}, {ID: "reject", Label: "却下", Role: "reject"},
		}}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	answer := func(d api.Decision, peer int, option string, display *clientConn) *api.Error {
		req := &api.Request{ID: "answer", Method: api.MethodDecisionAnswer, PeerPID: peer, Params: api.MarshalParams(api.DecisionAnswerParams{DecisionID: d.DecisionID, OptionID: &option})}
		var resp api.Response
		f.do(func() { resp = f.s.decisionRequestFromDisplay(req, display) })
		return resp.Err
	}
	for _, option := range []string{"approve", "day_allow", "reject"} {
		for name, peer := range map[string]int{"child": f.child, "orphan": f.orphan} {
			if err := answer(create(), peer, option, nil); err == nil || err.Code != "permission_denied" {
				t.Fatalf("%s answered %s: %+v", name, option, err)
			}
		}
	}
	// 端末の無いプロセス（この試験は go test の子で、端末の有無は実行のしかたによる）として、
	// setsid した子を peer にする。承認は断り、却下は通す。
	detached := exec.Command("/bin/sleep", "30")
	detached.SysProcAttr = detachedAttr()
	if err := detached.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = detached.Process.Kill(); _ = detached.Wait() })
	if err := answer(create(), detached.Process.Pid, "approve", nil); err == nil || err.Code != "permission_denied" {
		t.Fatalf("CLI without a terminal approved: %+v", err)
	}
	if err := answer(create(), detached.Process.Pid, "reject", nil); err != nil {
		t.Fatalf("outside rejection denied: %+v", err)
	}
	// 表示中の画面からの承認は通す。
	display := &clientConn{}
	f.s.mu.Lock()
	if f.s.clients == nil {
		f.s.clients = map[*clientConn]bool{}
	}
	f.s.clients[display] = true
	f.s.mu.Unlock()
	if err := answer(create(), detached.Process.Pid, "approve", display); err != nil {
		t.Fatalf("display approval denied: %+v", err)
	}
	// 画面でも、ペインのセッションの孤児からは通さない。
	if err := answer(create(), f.orphan, "approve", display); err == nil || err.Code != "permission_denied" {
		t.Fatalf("orphan display approval accepted: %+v", err)
	}
}
