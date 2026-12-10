package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kazuph/ikesu/internal/guard"
)

const guardLogUsage = `ikesu guard log [--lines N] [--json] [--follow] [--asks | --stopped]
                [--grep TEXT] [--verdict V[,V]] [--repo PATH|NAME] [--agent NAME] [--since 30m|12h|7d|2w|日付|RFC3339|UNIX秒]

  既定は decisions.jsonl（判定）。--asks は asks.jsonl（聞いた結果と、人に聞かずに止めた結果）。
  --stopped は人に聞かずに止めたもの（blocked・denied・no_reason・no_server）だけ。
  --verdict は判定（allow・ask・block・deny）か、--asks のときは結果（approve・reject・blocked など）。
  --repo は「.」や「/」を含む値ならそのフォルダの下、それ以外はリポジトリのフォルダ名。
  --json は1行1件の JSON。--follow は追記を待って出し続けます（Ctrl-C で終わります）。`

var errSinceForm = fmt.Errorf("--since は 30m・12h・7d・2w・2026-12-10・RFC3339・UNIX 秒の形です")

// parseLogSince は --since。30m・12h・7d・2w の期間か、RFC3339 の時刻か、UNIX 秒。
func parseLogSince(s string, now time.Time) (int64, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.Unix(), nil
	}
	if t, err := time.ParseInLocation("2006-01-02", s, time.Local); err == nil {
		return t.Unix(), nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 1_000_000_000 {
		return n, nil
	}
	if strings.HasSuffix(s, "m") {
		n, err := strconv.Atoi(strings.TrimSuffix(s, "m"))
		if err != nil || n <= 0 || n > 10*366*24*60 {
			return 0, errSinceForm
		}
		return now.Add(-time.Duration(n) * time.Minute).Unix(), nil
	}
	d, err := parseSince(s)
	if err != nil || d > 10*366*24*time.Hour {
		return 0, errSinceForm
	}
	return now.Add(-d).Unix(), nil
}

// guardLog は ikesu guard log。判定の記録を絞り込んで出し、--follow なら追記を待つ。
func (r *runner) guardLog(root string, a []string) int {
	q := guard.LogQuery{Lines: 20}
	for len(a) > 0 {
		flag := a[0]
		switch flag {
		case "--json":
			q.JSON, a = true, a[1:]
			continue
		case "--follow", "-f":
			q.Follow, a = true, a[1:]
			continue
		case "--asks":
			q.Asks, a = true, a[1:]
			continue
		case "--stopped":
			q.Stopped, a = true, a[1:]
			continue
		case "--help", "-h":
			fmt.Fprintln(r.out(), guardLogUsage)
			return 0
		case "--lines", "--grep", "--verdict", "--repo", "--agent", "--since":
		default:
			return usageErr(r, "unknown guard log option: "+flag+"\n"+guardLogUsage)
		}
		if len(a) < 2 {
			return usageErr(r, flag+" requires a value")
		}
		value := a[1]
		a = a[2:]
		switch flag {
		case "--lines":
			n, e := strconv.Atoi(value)
			if e != nil || n < 0 {
				return usageErr(r, "--lines requires a nonnegative integer")
			}
			q.Lines = n
		case "--grep":
			q.Grep = value
		case "--verdict":
			for _, v := range strings.Split(value, ",") {
				if v = strings.TrimSpace(v); v != "" {
					q.Verdicts = append(q.Verdicts, v)
				}
			}
		case "--repo":
			q.Repo = value
			if value == "." || value == ".." || strings.Contains(value, string(filepath.Separator)) {
				abs, e := filepath.Abs(value)
				if e != nil {
					return usageErr(r, "--repo: "+e.Error())
				}
				q.Repo = abs
			}
		case "--agent":
			q.Agent = value
		case "--since":
			epoch, e := parseLogSince(value, time.Now())
			if e != nil {
				return usageErr(r, e.Error())
			}
			q.SinceEpoch = epoch
		}
	}
	valid := guard.ValidLogVerdicts(q.Asks || q.Stopped)
	for _, v := range q.Verdicts {
		if !slices.Contains(valid, v) {
			return usageErr(r, "--verdict に書ける値は "+strings.Join(valid, "・")+" です: "+v)
		}
	}
	path := filepath.Join(root, "guard", "decisions.jsonl")
	if q.Asks || q.Stopped {
		path = guard.AsksPath(root)
	}
	ctx := context.Background()
	if q.Follow {
		var stop context.CancelFunc
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
	}
	if e := guard.QueryLog(ctx, path, q, r.out()); e != nil {
		fmt.Fprintln(r.errOut(), e)
		return 1
	}
	return 0
}
