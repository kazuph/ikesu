package guard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
)

func preparedGuardInput(t *testing.T, root string, command string, args ...string) Input {
	t.Helper()
	a := NewAssets(root, "p1", "/usr/bin/true", Config{})
	env, err := a.Prepare([]string{"HOME=" + root, "PATH=/usr/bin:/bin", "IKESU_PANE_ID=p1", "IKESU_SOCKET_PATH=" + root + "/socket"}, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Sync("codex"); err != nil {
		t.Fatal(err)
	}
	return Input{Command: command, Args: args, Cwd: root, Env: EnvMap(env)}
}

// 申請文は decisions.jsonl と asks.jsonl の両方に残り、環境変数の秘密の値そのものは伏せられる。
func TestRequestReasonRecordedAndRedacted(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	i := preparedGuardInput(t, root, "npx", "wrangler", "deploy", "--env", "live")
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	i.Env["MY_API_TOKEN"] = "fixture-secret-value-123"
	i.Env["AI_GUARD_REQUEST_REASON"] = "fixture-secret-value-123 を使って確認用の環境へ出すため"
	shown := time.Now().Add(-1500 * time.Millisecond).UnixMilli()
	await := func(p api.DecisionCreateParams, _ time.Duration) (api.Decision, error) {
		option := "approve"
		return api.Decision{DecisionID: "d1", Status: "answered", CreatedUnixMS: shown - 500,
			Reach:  map[string]api.DecisionReach{"mac-panel": {State: api.ReachShown, AtUnixMS: shown}, "android": {State: api.ReachNoClient, AtUnixMS: shown}},
			Answer: &api.DecisionAnswer{OptionID: &option, AnsweredUnixMS: shown + 1200}}, nil
	}
	var out bytes.Buffer
	if !Authorize(Config{}, root, i, "shim", &out, await) {
		t.Fatal(out.String())
	}
	recs := readAskLines(t, root)
	if len(recs) != 1 {
		t.Fatal(recs)
	}
	r := recs[0]
	if strings.Contains(r.RequestReason, "fixture-secret") || !strings.Contains(r.RequestReason, "$MY_API_TOKEN を使って") {
		t.Fatalf("request_reason=%q", r.RequestReason)
	}
	if r.AskedHuman == nil || !*r.AskedHuman || r.DecisionLatencyMS != 1200 || strings.Join(r.ShownOn, ",") != "mac-panel" {
		t.Fatalf("latency/shown: %+v", r)
	}
	data, err := os.ReadFile(filepath.Join(root, "guard", "decisions.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "fixture-secret") || !strings.Contains(string(data), `"request_reason":"$MY_API_TOKEN を使って`) || !strings.Contains(string(data), `"repo":`) {
		t.Fatalf("decisions=%s", data)
	}
}

// block は人に聞かずに止めたものとして asks.jsonl に残る。見直し（audit）の束には入らない。
func TestBlockRecordedAsStoppedWithoutHuman(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	i := preparedGuardInput(t, root, "git", "reset", "--hard")
	i.Env["AI_GUARD_REQUEST_REASON"] = "作業ツリーを戻すため"
	called := false
	await := func(api.DecisionCreateParams, time.Duration) (api.Decision, error) {
		called = true
		return api.Decision{}, nil
	}
	var out bytes.Buffer
	if Authorize(Config{}, root, i, "shim", &out, await) || called {
		t.Fatalf("block passed or asked: %q", out.String())
	}
	recs := readAskLines(t, root)
	if len(recs) != 1 || recs[0].Outcome != OutcomeBlocked || recs[0].AskedHuman == nil || *recs[0].AskedHuman || recs[0].RequestReason != "作業ツリーを戻すため" || recs[0].Reason == "" {
		t.Fatalf("records=%+v", recs)
	}
	rep, err := BuildAudit(AuditOptions{Root: root, Now: time.Now(), Asks: recs})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total != 0 {
		t.Fatalf("audit counted a block: %+v", rep)
	}
	var log bytes.Buffer
	if err := QueryLog(context.Background(), AsksPath(root), LogQuery{Lines: -1, Stopped: true}, &log); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "blocked") || !strings.Contains(log.String(), "人に聞いていない") || !strings.Contains(log.String(), "申請=") {
		t.Fatalf("log=%q", log.String())
	}
}

// asks.jsonl は上限を超えたら .1 へ回し、読むときは両方を古い順に読む。1件が大きすぎるときは切り詰める。
func TestAskLogRotationAndRecordLimit(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for n := range 3 {
		r := AskRecord{TSEpoch: int64(1000 + n), Outcome: OutcomeApprove, Command: "echo " + string(rune('a'+n))}
		if err := appendAskWithLimit(root, r, 10); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(AsksPath(root) + ".1"); err != nil {
		t.Fatal("not rotated:", err)
	}
	got, err := ReadAsks(AsksPath(root), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Command != "echo b" || got[1].Command != "echo c" {
		t.Fatalf("read=%+v", got)
	}
	big := AskRecord{Outcome: OutcomeApprove, Command: strings.Repeat("あ", 4000), RequestReason: strings.Repeat("い", 2000)}
	for range 100 {
		big.Units = append(big.Units, AskUnit{Label: strings.Repeat("u", 300)})
	}
	b, err := marshalAskRecord(big)
	if err != nil || len(b) > askRecordMaxBytes {
		t.Fatalf("size=%d err=%v", len(b), err)
	}
	var back AskRecord
	if err := json.Unmarshal(b, &back); err != nil || !back.Truncated {
		t.Fatalf("truncated=%v err=%v", back.Truncated, err)
	}
}

// 判断待ちを作った後に待ちで通信が切れたら、人の画面に出た可能性があるので wait_failed・asked_human=true で残す。
func TestWaitFailureAfterCreateRecordsAskedHuman(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	i := preparedGuardInput(t, root, "npx", "wrangler", "deploy", "--env", "live")
	i.Env["AI_GUARD_REQUEST_REASON"] = "確認用の環境へ出すため"
	await := func(api.DecisionCreateParams, time.Duration) (api.Decision, error) {
		return api.Decision{DecisionID: "d9"}, errors.New("connection reset")
	}
	var out bytes.Buffer
	if Authorize(Config{}, root, i, "shim", &out, await) {
		t.Fatal("allowed")
	}
	recs := readAskLines(t, root)
	if len(recs) != 1 || recs[0].Outcome != OutcomeWaitFailed || recs[0].DecisionID != "d9" || recs[0].AskedHuman == nil || !*recs[0].AskedHuman || !strings.Contains(recs[0].Detail, "作成済み") {
		t.Fatalf("records=%+v", recs)
	}
}
