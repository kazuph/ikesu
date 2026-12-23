package server

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
)

// 2026-12-24: Ikesu.app の窓で押した承認は、つないできたプロセスそのものが配布している署名の
// アプリで、ペイン・job の外にいるときだけ受ける。
func TestGuardDesktopAppApproves(t *testing.T) {
	f := newApproverFixture(t)
	app := f.detached
	checked := 0
	f.s.guardDesktopVerify = func(pid int) bool { checked++; return pid == app || pid == f.child || pid == f.orphan }
	other := exec.Command("/bin/sleep", "30")
	other.SysProcAttr = detachedAttr()
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })

	for range 2 {
		if err := f.answer(f.create(t).DecisionID, app, "approve", ""); err != nil {
			t.Fatalf("Ikesu.app approval refused: %+v", err)
		}
	}
	if checked != 1 {
		t.Fatalf("signature checked %d times for one process", checked)
	}
	// 署名の無いプロセスと、署名したアプリでもペインの中のものは断る。
	for name, peer := range map[string]int{"unsigned": other.Process.Pid, "pane child": f.child, "pane orphan": f.orphan} {
		if err := f.answer(f.create(t).DecisionID, peer, "approve", ""); err == nil || err.Code != "permission_denied" {
			t.Fatalf("%s approved: %+v", name, err)
		}
	}
	// 同じ番号でも、開始時刻や実行ファイルが違えば確かめ直す。
	f.s.guardBridgeMu.Lock()
	f.s.guardDesktopApps[app] = desktopApp{"0:0", "/old"}
	f.s.guardBridgeMu.Unlock()
	f.s.guardDesktopVerify = func(int) bool { return false }
	if err := f.answer(f.create(t).DecisionID, app, "approve", ""); err == nil || err.Code != "permission_denied" {
		t.Fatalf("a reused process number approved: %+v", err)
	}
}

// アプリの子孫（アプリが起動したプログラム）は、アプリとして扱わない。
func TestGuardDesktopAppIsTheProcessItself(t *testing.T) {
	f := newApproverFixture(t)
	parent := exec.Command("/bin/sh", "-c", "/bin/sleep 30 & echo $!; wait")
	parent.SysProcAttr = detachedAttr()
	out, err := parent.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	var child int
	if _, err := fmt.Fscan(out, &child); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL); _ = parent.Process.Kill(); _ = parent.Wait() })
	f.s.guardDesktopVerify = func(pid int) bool { return pid == parent.Process.Pid }
	if err := f.answer(f.create(t).DecisionID, child, "approve", ""); err == nil || err.Code != "permission_denied" {
		t.Fatalf("a program started by the app approved: %+v", err)
	}
	if err := f.answer(f.create(t).DecisionID, parent.Process.Pid, "approve", ""); err != nil {
		t.Fatalf("the app itself was refused: %+v", err)
	}
}

// ほかのマシンへの署名の引換券は、アプリにだけ出し、同じ回答に1回だけ使える。
func TestGuardDesktopTicket(t *testing.T) {
	f := newApproverFixture(t)
	app := f.detached
	f.s.guardDesktopVerify = func(pid int) bool { return pid == app }
	answer := api.GuardApproverParams{Op: "ticket", Decision: "dec-1", Option: "approve", Text: "ok"}
	issue := func() string {
		t.Helper()
		resp := f.approverOp(app, answer)
		var r api.GuardApproverResult
		if resp.Err != nil || json.Unmarshal(resp.Result, &r) != nil || r.Ticket == "" {
			t.Fatalf("ticket = %+v", resp)
		}
		return r.Ticket
	}
	attest := func(peer int, change func(*api.GuardApproverParams), ticket string) bool {
		t.Helper()
		p := answer
		p.Op, p.Ticket = "attest", ticket
		if change != nil {
			change(&p)
		}
		resp := f.approverOp(peer, p)
		var r api.GuardApproverResult
		if resp.Err != nil || json.Unmarshal(resp.Result, &r) != nil {
			t.Fatalf("attest = %+v", resp)
		}
		return r.Bridge
	}
	for name, peer := range map[string]int{"pane child": f.child, "pane orphan": f.orphan} {
		if resp := f.approverOp(peer, answer); resp.Err == nil {
			t.Fatalf("%s got a ticket", name)
		}
		if attest(peer, nil, issue()) {
			t.Fatalf("%s used a ticket", name)
		}
	}
	ticket := issue()
	if !attest(app, nil, ticket) || attest(app, nil, ticket) || attest(app, nil, "") || attest(app, nil, "made-up") {
		t.Fatal("a ticket must work exactly once")
	}
	for name, change := range map[string]func(*api.GuardApproverParams){
		"decision": func(p *api.GuardApproverParams) { p.Decision = "dec-2" },
		"option":   func(p *api.GuardApproverParams) { p.Option = "day_allow" },
		"text":     func(p *api.GuardApproverParams) { p.Text = "other" },
	} {
		ticket := issue()
		if attest(app, change, ticket) || attest(app, nil, ticket) {
			t.Fatalf("a ticket worked for another %s", name)
		}
	}
	p := answer
	p.Ticket = f.s.issueGuardTicket(answer, time.Now().Add(-guardTicketLife))
	if f.s.useGuardTicket(p, time.Now()) {
		t.Fatal("an expired ticket worked")
	}
}

// 本物の確かめ方は、署名の無い（この試験の）プロセスを断る。
func TestVerifyDesktopAppRefusesOthers(t *testing.T) {
	f := newApproverFixture(t)
	if verifyDesktopApp(f.detached) {
		t.Fatal("/bin/sleep passed as Ikesu.app")
	}
}
