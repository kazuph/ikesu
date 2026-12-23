package cli

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/approver"
	"github.com/kazuph/ikesu/internal/childenv"
	"github.com/kazuph/ikesu/internal/machine"
)

const guardApproverHelp = `ikesu guard approver commands (signed relay of human approvals to other machines):
  ikesu guard approver init [--force]       create the approver key on this Mac (private key in the Keychain)
  ikesu guard approver show                 print this Mac's approver public key
  ikesu guard approver machine-id           print this machine's id (the target of signed answers)
  ikesu guard approver list                 list approver keys trusted on this machine
  ikesu guard approver trust <key> [--label <name>]   trust an approver key (terminal outside panes only)
  ikesu guard approver remove <key>         stop trusting an approver key
`

// localApproverDir は、この CLI から見た approver の状態のフォルダ（サーバーと同じ場所）。
func localApproverDir() approver.Dir {
	return approver.Dir(filepath.Join(api.StateDir(), "guard-approver"))
}

// approverKeyStore は鍵の置き場（テストで差し替える）。
var approverKeyStore = approver.PlatformKeyStore

func (r *runner) guardApprover(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(r.out(), guardApproverHelp)
		return 0
	}
	switch args[0] {
	case "init":
		force := false
		for _, a := range args[1:] {
			if a != "--force" {
				return usageErr(r, guardApproverHelp)
			}
			force = true
		}
		store, err := approverKeyStore()
		if err != nil {
			fmt.Fprintln(r.errOut(), err)
			return 1
		}
		public, err := approver.Init(localApproverDir(), store, force)
		if errors.Is(err, approver.ErrKeyExists) {
			fmt.Fprintln(r.errOut(), "an approver key already exists on this machine; `ikesu guard approver show` prints it (use --force to replace it, then trust the new key on every machine again)")
			return 1
		}
		if err != nil {
			fmt.Fprintln(r.errOut(), err)
			return 1
		}
		fmt.Fprintln(r.out(), approver.FormatPublicKey(public))
		return 0
	case "show":
		if len(args) != 1 {
			return usageErr(r, guardApproverHelp)
		}
		l, err := localApproverDir().Local()
		if err != nil {
			fmt.Fprintln(r.errOut(), "no approver key on this machine (run `ikesu guard approver init`):", err)
			return 1
		}
		fmt.Fprintln(r.out(), l.PublicKey)
		return 0
	case "machine-id", "list":
		if len(args) != 1 {
			return usageErr(r, guardApproverHelp)
		}
		res, err := r.guardApproverCall(api.GuardApproverParams{Op: args[0]})
		if err != nil {
			fmt.Fprintln(r.errOut(), err)
			return 1
		}
		if args[0] == "machine-id" {
			fmt.Fprintln(r.out(), res.MachineID)
			return 0
		}
		for _, k := range res.Keys {
			fmt.Fprintf(r.out(), "%s\t%s\t%s\n", k.Key, k.Label, time.UnixMilli(k.AddedUnixMS).Format(time.RFC3339))
		}
		return 0
	case "trust", "remove":
		p := api.GuardApproverParams{Op: args[0]}
		for i := 1; i < len(args); {
			switch {
			case args[i] == "--label" && args[0] == "trust":
				v, ok := flagValue(args, &i)
				if !ok {
					return usageErr(r, "missing value for --label")
				}
				p.Label = v
			case strings.HasPrefix(args[i], "-") || p.Key != "":
				return usageErr(r, guardApproverHelp)
			default:
				p.Key = args[i]
				i++
			}
		}
		if p.Key == "" {
			return usageErr(r, guardApproverHelp)
		}
		res, err := r.guardApproverCall(p)
		if err != nil {
			fmt.Fprintln(r.errOut(), err)
			return 1
		}
		switch {
		case args[0] == "trust" && res.Changed:
			fmt.Fprintln(r.out(), "trusted")
		case args[0] == "trust":
			fmt.Fprintln(r.out(), "already trusted")
		case res.Changed:
			fmt.Fprintln(r.out(), "removed")
		default:
			fmt.Fprintln(r.out(), "not trusted")
		}
		return 0
	}
	return usageErr(r, guardApproverHelp)
}

func (r *runner) guardApproverCall(p api.GuardApproverParams) (api.GuardApproverResult, error) {
	var out api.GuardApproverResult
	raw, err := r.request("cli:guard:approver", api.MethodGuardApprover, p)
	if err != nil {
		raw = r.serverNotRunning("cli:guard:approver")
	}
	var resp api.Response
	if err := json.Unmarshal(raw, &resp); err != nil {
		return out, err
	}
	if resp.Err != nil {
		return out, resp.Err
	}
	err = json.Unmarshal(resp.Result, &out)
	return out, err
}

// signedRelayArgs は、ほかのマシン p の判断待ちへの回答（clean は `decision answer` の後ろの引数）を
// 署名つきで送る引数を返す。署名しないとき（この Mac に approver の鍵が無い・この CLI が登録済み
// ブリッジの子孫でない・選択肢が1つでない）は nil を返し、呼び出し側は今までどおり署名なしで送る
// （相手は承認を断り、却下などは受ける）。秘密鍵は鍵束から読み、署名の後すぐ消す。
func (r *runner) signedRelayArgs(p machine.Profile, clean []string) []string {
	if len(clean) == 0 || strings.HasPrefix(clean[0], "-") {
		return nil
	}
	decision, options, text, responder := clean[0], []string{}, "", ""
	for i := 1; i < len(clean); i++ {
		switch clean[i] {
		case "--text", "--responder":
			if i+1 >= len(clean) {
				return nil
			}
			if clean[i] == "--text" {
				text = clean[i+1]
			} else {
				responder = clean[i+1]
			}
			i++
		default:
			if strings.HasPrefix(clean[i], "-") {
				return nil
			}
			options = append(options, clean[i])
		}
	}
	if len(options) != 1 {
		return nil
	}
	dir := localApproverDir()
	if _, err := dir.Local(); err != nil {
		return nil
	}
	// 署名してよいのは、手元のサーバーが登録済みブリッジ（の子孫）と認めたプロセスだけ。ペインの
	// 中の CLI は、ここで断られる（サーバーはカーネルの示す相手のプロセスで確かめる）。
	// Ikesu.app が起こしたときは、アプリがこの回答1つに受け取った引換券を見せる。
	ticket := r.o.getenv(api.GuardApprovalTicketEnv)
	attest, err := r.guardApproverCall(api.GuardApproverParams{Op: "attest", Decision: decision, Option: options[0], Ticket: ticket})
	if err != nil || !attest.Bridge {
		return nil
	}
	if attest.Text != nil {
		text = *attest.Text
	}
	note := func(err error) []string {
		fmt.Fprintln(r.errOut(), "guard approver: sending the answer unsigned:", err)
		return nil
	}
	get := childenv.Command("ssh", machine.ForwardArgs(p, r.remoteMachineBinary(), []string{"guard", "approver", "machine-id"})...)
	raw, err := get.Output()
	if err != nil {
		return note(fmt.Errorf("cannot read the machine id of %s: %w", p.Label, err))
	}
	target := strings.TrimSpace(string(raw))
	if b, err := hex.DecodeString(target); err != nil || len(b) != 16 {
		return note(fmt.Errorf("invalid machine id from %s", p.Label))
	}
	store, err := approverKeyStore()
	if err != nil {
		return note(err)
	}
	seed, err := approver.LoadSigner(dir, store)
	if err != nil {
		return note(err)
	}
	defer clear(seed)
	nonce, err := approver.NewNonce()
	if err != nil {
		return note(err)
	}
	blob, err := approver.Sign(seed, approver.Claim{Machine: target, Decision: decision, Option: options[0], Text: text, IssuedAt: time.Now().UnixMilli(), Nonce: nonce})
	if err != nil {
		return note(err)
	}
	out := []string{"decision", "answer", "--signed", blob}
	if responder != "" {
		out = append(out, "--responder", responder)
	}
	return out
}

// decisionAnswerSigned は `ikesu decision answer --signed <blob> [--responder <name>]`。判断待ち・
// 選択肢・文字は署名した中身から取り、受け付けてよいかはサーバーが確かめる。
func (r *runner) decisionAnswerSigned(args []string) int {
	blob, responder := "", "cli"
	for i := 0; i < len(args); {
		switch args[i] {
		case "--signed", "--responder":
			v, ok := flagValue(args, &i)
			if !ok {
				return usageErr(r, "missing value for "+args[i])
			}
			if args[i-2] == "--signed" {
				if blob != "" {
					return usageErr(r, "--signed may only be specified once")
				}
				blob = v
			} else {
				responder = v
			}
		default:
			return usageErr(r, "decision answer --signed <blob> [--responder <name>] takes no other arguments")
		}
	}
	claim, err := approver.Inspect(blob)
	if err != nil {
		fmt.Fprintln(r.errOut(), err)
		return 2
	}
	option := claim.Option
	p := api.DecisionAnswerParams{DecisionID: claim.Decision, OptionID: &option, Responder: responder, Signed: blob}
	if claim.Text != "" {
		text := claim.Text
		p.Text = &text
	}
	return r.printResult("cli:decision:answer", api.MethodDecisionAnswer, p)
}
