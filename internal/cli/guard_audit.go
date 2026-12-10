package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/guard"
)

// parseSince は 7d・12h・2w のような期間を読む。
func parseSince(s string) (time.Duration, error) {
	if len(s) < 2 {
		return 0, fmt.Errorf("--since は 7d・12h・2w の形です")
	}
	n, err := strconv.Atoi(s[:len(s)-1])
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("--since は 7d・12h・2w の形です")
	}
	unit := map[byte]time.Duration{'h': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour}[s[len(s)-1]]
	if unit == 0 {
		return 0, fmt.Errorf("--since は 7d・12h・2w の形です")
	}
	// 掛け算で桁があふれないよう、先に 10 年までに抑える。
	if n > int(10*366*24*time.Hour/unit) {
		return 0, fmt.Errorf("--since は 10 年までです")
	}
	return time.Duration(n) * unit, nil
}

// guardAudit は ikesu guard audit。コマンド承認の1週間分を束ねて見せる。
func (r *runner) guardAudit(c guard.Config, root string, a []string) int {
	since, top := 7*24*time.Hour, 5
	var jsonMode, replay, sandbox bool
	htmlPath := ""
	for len(a) > 0 {
		switch a[0] {
		case "--json":
			jsonMode, a = true, a[1:]
		case "--replay":
			replay, a = true, a[1:]
		case "--sandbox":
			sandbox, a = true, a[1:]
		case "--since", "--top", "--html":
			if len(a) < 2 {
				return usageErr(r, "guard audit "+a[0]+" requires a value")
			}
			switch a[0] {
			case "--since":
				d, err := parseSince(a[1])
				if err != nil {
					return usageErr(r, err.Error())
				}
				since = d
			case "--top":
				n, err := strconv.Atoi(a[1])
				if err != nil || n <= 0 {
					return usageErr(r, "--top requires a positive integer")
				}
				top = n
			case "--html":
				htmlPath = a[1]
			}
			a = a[2:]
		default:
			return usageErr(r, "unknown guard audit option")
		}
	}
	if sandbox && (replay || htmlPath != "") {
		return usageErr(r, "guard audit --sandbox cannot be combined with --replay or --html")
	}
	now := time.Now()
	asks, err := guard.ReadAsks(guard.AsksPath(root), now.Add(-since).Unix())
	if err != nil {
		fmt.Fprintln(r.errOut(), err)
		return 1
	}
	if sandbox {
		e := guard.EstimateSandbox(asks)
		if jsonMode {
			enc := json.NewEncoder(r.out())
			enc.SetIndent("", "  ")
			if err := enc.Encode(e); err != nil {
				fmt.Fprintln(r.errOut(), err)
				return 1
			}
			return 0
		}
		guard.RenderSandboxText(r.out(), e, top)
		return 0
	}
	decisions, note := r.auditDecisions()
	rep, err := guard.BuildAudit(guard.AuditOptions{Root: root, Now: now, Since: since, Top: top, Asks: asks, Decisions: decisions, ServerNote: note, Replay: replay, Config: c, SampleLog: filepath.Join(root, "guard", "decisions.jsonl"), Env: replayEnv()})
	if err != nil {
		fmt.Fprintln(r.errOut(), err)
		return 1
	}
	if htmlPath != "" {
		if err := os.WriteFile(htmlPath, []byte(guard.RenderAuditHTML(rep)), 0600); err != nil {
			fmt.Fprintln(r.errOut(), err)
			return 1
		}
		fmt.Fprintln(r.errOut(), "HTML:", htmlPath)
	}
	if jsonMode {
		if err := guard.RenderAuditJSON(r.out(), rep); err != nil {
			fmt.Fprintln(r.errOut(), err)
			return 1
		}
		return 0
	}
	guard.RenderAuditText(r.out(), rep)
	return 0
}

// auditDecisions はサーバーの回答済みの承認を取る。繋がらなければ空と、その旨の注。
func (r *runner) auditDecisions() ([]api.Decision, string) {
	data, err := r.request("cli:guard:audit", api.MethodDecisionList, api.DecisionListParams{})
	if err != nil {
		return nil, "サーバーに繋がらないため、asks.jsonl の記録だけで集計しました: " + err.Error()
	}
	var resp api.Response
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, "サーバーの応答を読めないため、asks.jsonl の記録だけで集計しました: " + err.Error()
	}
	if resp.Err != nil {
		return nil, "サーバーが承認の一覧を返さないため、asks.jsonl の記録だけで集計しました: " + strings.TrimSpace(resp.Err.Error())
	}
	var list api.DecisionListResult
	if err := json.Unmarshal(resp.Result, &list); err != nil {
		return nil, "サーバーの承認一覧を読めないため、asks.jsonl の記録だけで集計しました: " + err.Error()
	}
	return list.Decisions, ""
}

// replayEnv は判定し直しに使う環境変数。AI_GUARD_* （申請文・危険語の確認済みの印など）は外し、今の端末の状態で甘く出ないようにする。
func replayEnv() map[string]string {
	env := guard.EnvMap(os.Environ())
	for k := range env {
		if strings.HasPrefix(k, "AI_GUARD_") {
			delete(env, k)
		}
	}
	return env
}
