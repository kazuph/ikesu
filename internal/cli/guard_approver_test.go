package cli

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/approver"
	"github.com/kazuph/ikesu/internal/machine"
	"github.com/kazuph/ikesu/internal/teststate"
)

const relayTargetMachineID = "0123456789abcdef0123456789abcdef"

// signedRelayFixture は、approver の鍵（メモリの鍵束）を持つ Mac の CLI と、マシンの ID を返す
// 試験用の ssh（PATH の先頭に置くスクリプト。本物の機械へはつながない）。
func signedRelayFixture(t *testing.T) ed25519.PublicKey {
	t.Helper()
	teststate.Lock(t)
	state := t.TempDir()
	teststate.Setenv(t, "IKESU_STATE_DIR", state)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\necho "+relayTargetMachineID+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	teststate.Setenv(t, "PATH", bin+":"+os.Getenv("PATH"))
	store := &approver.MemoryStore{}
	old := approverKeyStore
	approverKeyStore = func() (approver.KeyStore, error) { return store, nil }
	t.Cleanup(func() { approverKeyStore = old })
	public, err := approver.Init(localApproverDir(), store, false)
	if err != nil {
		t.Fatal(err)
	}
	return public
}

func relayRunner(sock string) (*runner, *bytes.Buffer) {
	var errb bytes.Buffer
	return &runner{o: Options{Getenv: sockEnv(sock), Stdout: &bytes.Buffer{}, Stderr: &errb}}, &errb
}

func TestSignedRelayArgsFromBridge(t *testing.T) {
	public := signedRelayFixture(t)
	fs := newFakeServer(t, api.Success("", api.GuardApproverResult{Type: "guard_approver", Bridge: true}))
	defer fs.close()
	r, errb := relayRunner(fs.sock)
	p := machine.Profile{ID: "m1", Label: "mini", Target: "mini", Session: "default", Enabled: true}
	args := r.signedRelayArgs(p, []string{"dec-1", "approve", "--responder", "slack", "--text", "ok"})
	if len(args) != 6 || args[0] != "decision" || args[1] != "answer" || args[2] != "--signed" || args[4] != "--responder" || args[5] != "slack" {
		t.Fatalf("relay args = %q (stderr %q)", args, errb.String())
	}
	claim, key, err := approver.Verify(args[3], []ed25519.PublicKey{public}, time.Now())
	if err != nil || !key.Equal(public) {
		t.Fatalf("relay blob does not verify: %v", err)
	}
	if err := approver.CheckTarget(claim, relayTargetMachineID, "dec-1", "approve", "ok"); err != nil {
		t.Fatal(err)
	}
	if len(fs.reqs) != 1 || fs.reqs[0].Method != api.MethodGuardApprover {
		t.Fatalf("requests = %+v", fs.reqs)
	}
	var sent api.GuardApproverParams
	if err := json.Unmarshal(fs.reqs[0].Params, &sent); err != nil || sent.Op != "attest" {
		t.Fatalf("attest request = %s %v", fs.reqs[0].Params, err)
	}
	// 選択肢が1つでない回答は署名しない（今までどおり送る）。
	if args := r.signedRelayArgs(p, []string{"dec-1", "a", "b"}); args != nil {
		t.Fatalf("multi-option answer signed: %q", args)
	}
}

// Ikesu.app が起こした CLI は、受け取った引換券を、署名する回答と一緒に見せる。
func TestSignedRelayArgsShowsTheAppTicket(t *testing.T) {
	public := signedRelayFixture(t)
	// macOS がコマンドの引数の濁点を分けても、アプリで見えていた文字に署名する。
	seen := "だめ"
	fs := newFakeServer(t, api.Success("", api.GuardApproverResult{Type: "guard_approver", Bridge: true, Text: &seen}))
	defer fs.close()
	r, _ := relayRunner(fs.sock)
	base := r.o.Getenv
	r.o.Getenv = func(key string) string {
		if key == api.GuardApprovalTicketEnv {
			return "ticket-1"
		}
		return base(key)
	}
	p := machine.Profile{ID: "m1", Label: "mini", Target: "mini", Session: "default", Enabled: true}
	args := r.signedRelayArgs(p, []string{"dec-1", "approve", "--text", "た\u3099め"})
	if args == nil {
		t.Fatal("answer with a ticket was not signed")
	}
	claim, _, err := approver.Verify(args[3], []ed25519.PublicKey{public}, time.Now())
	if err != nil || claim.Text != seen {
		t.Fatalf("signed text = %q %v", claim.Text, err)
	}
	var sent api.GuardApproverParams
	if err := json.Unmarshal(fs.reqs[0].Params, &sent); err != nil {
		t.Fatal(err)
	}
	if want := (api.GuardApproverParams{Op: "attest", Decision: "dec-1", Option: "approve", Ticket: "ticket-1"}); sent != want {
		t.Fatalf("attest = %+v, want %+v", sent, want)
	}
}

// 手元のサーバーが登録済みブリッジと認めない（ペインの中の CLI など）ときは署名しない。
func TestSignedRelayArgsRequiresBridge(t *testing.T) {
	signedRelayFixture(t)
	fs := newFakeServer(t, api.Success("", api.GuardApproverResult{Type: "guard_approver"}))
	defer fs.close()
	r, _ := relayRunner(fs.sock)
	p := machine.Profile{ID: "m1", Label: "mini", Target: "mini", Session: "default", Enabled: true}
	if args := r.signedRelayArgs(p, []string{"dec-1", "approve"}); args != nil {
		t.Fatalf("non-bridge process signed: %q", args)
	}
}

func TestDecisionAnswerSignedSendsClaim(t *testing.T) {
	t.Parallel()
	seed, _, err := approver.GenerateSeed()
	if err != nil {
		t.Fatal(err)
	}
	blob, err := approver.Sign(seed, approver.Claim{Machine: relayTargetMachineID, Decision: "dec-9", Option: "approve", Text: "t", IssuedAt: time.Now().UnixMilli(), Nonce: relayTargetMachineID})
	if err != nil {
		t.Fatal(err)
	}
	fs := newFakeServer(t, api.Success("", api.DecisionResult{Type: "decision"}))
	defer fs.close()
	code, _, errOut := runCLI(t, Options{Getenv: sockEnv(fs.sock)}, "decision", "answer", "--signed", blob, "--responder", "slack")
	if code != 0 {
		t.Fatalf("exit = %d: %s", code, errOut)
	}
	var p api.DecisionAnswerParams
	if err := json.Unmarshal(fs.reqs[0].Params, &p); err != nil {
		t.Fatal(err)
	}
	if p.DecisionID != "dec-9" || p.OptionID == nil || *p.OptionID != "approve" || p.Text == nil || *p.Text != "t" || p.Signed != blob || p.Responder != "slack" {
		t.Fatalf("params = %+v", p)
	}
	if code, _, _ := runCLI(t, Options{Getenv: sockEnv(fs.sock)}, "decision", "answer", "--signed", "garbage"); code != 2 {
		t.Fatalf("garbage blob exit = %d", code)
	}
	if code, _, _ := runCLI(t, Options{Getenv: sockEnv(fs.sock)}, "decision", "answer", "--signed", blob, "approve"); code != 2 {
		t.Fatalf("extra argument exit = %d", code)
	}
}
