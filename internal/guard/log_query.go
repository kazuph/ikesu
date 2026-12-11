package guard

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// LogQuery は ikesu guard log の絞り込み。空の項目は絞り込まない。
type LogQuery struct {
	// Lines は最初に出す件数（絞り込んだ後の新しい方から）。負なら全部。
	Lines int
	JSON  bool
	// Grep はコマンド・申請文・判定理由・規則・回答に含まれる文字（大文字小文字を区別しない）。
	Grep string
	// Verdicts は decisions.jsonl の verdict か asks.jsonl の outcome のどれか。
	Verdicts []string
	// Repo は絶対パスならその中（cwd が下にあるもの）、名前ならその名前のリポジトリ。
	Repo       string
	Agent      string
	SinceEpoch int64
	// Asks は asks.jsonl（聞いた・聞かずに止めた結果）を読む。false は decisions.jsonl（判定）。
	Asks bool
	// Stopped は人に聞かずに止めたもの（block・deny・申請文なし・サーバー接続不可）だけ。Asks を含む。
	Stopped bool
	// Follow は最初に出した後も、追記を待って出し続ける（tail -f）。ctx が終わるまで返らない。
	Follow bool
	// Poll は Follow で追記を見に行く間隔。0 なら 250ms。
	Poll time.Duration
}

// logEntry は decisions.jsonl と asks.jsonl の両方の行から、絞り込みと表示に使う項目だけを読む。
type logEntry struct {
	Epoch         int64    `json:"ts_epoch"`
	Verdict       string   `json:"verdict"`
	Outcome       string   `json:"outcome"`
	Rule          string   `json:"rule"`
	Reason        string   `json:"reason"`
	CmdLine       string   `json:"cmd_line"`
	Command       string   `json:"command"`
	Cwd           string   `json:"cwd"`
	Repo          *string  `json:"repo"`
	Pane          string   `json:"pane_id"`
	Agent         string   `json:"agent"`
	Via           string   `json:"via"`
	RequestReason string   `json:"request_reason"`
	AskedHuman    *bool    `json:"asked_human"`
	LatencyMS     int64    `json:"decision_latency_ms"`
	WaitMS        int64    `json:"wait_ms"`
	AnswerText    string   `json:"answer_text"`
	Detail        string   `json:"detail"`
	ShownOn       []string `json:"shown_on"`
}

// stoppedOutcomes は人に聞かずに止めた結果。
var stoppedOutcomes = []string{OutcomeBlocked, OutcomeDenied, OutcomeNoReason, OutcomeNoServer}

func (q LogQuery) match(e logEntry) bool {
	if q.SinceEpoch > 0 && e.Epoch < q.SinceEpoch {
		return false
	}
	kind := e.Verdict
	if q.Asks || q.Stopped {
		kind = e.Outcome
	}
	if q.Stopped && !slices.Contains(stoppedOutcomes, e.Outcome) {
		return false
	}
	if len(q.Verdicts) > 0 && !slices.Contains(q.Verdicts, kind) {
		return false
	}
	if q.Agent != "" && e.Agent != q.Agent {
		return false
	}
	if q.Repo != "" && !matchRepo(q.Repo, e) {
		return false
	}
	if q.Grep != "" {
		needle := strings.ToLower(q.Grep)
		found := false
		for _, field := range []string{e.CmdLine, e.Command, e.RequestReason, e.Reason, e.Rule, e.AnswerText, e.Detail} {
			if strings.Contains(strings.ToLower(field), needle) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// matchRepo は、絶対パスなら repo か cwd がその下にあるか、名前ならリポジトリのフォルダ名が一致するか。
// repo 項目そのものが無い古い行だけは、cwd の途中のフォルダ名で見る（ファイルは見に行かない）。
// repo 項目が空の新しい行は、リポジトリの外なので名前では一致しない。
func matchRepo(want string, e logEntry) bool {
	repo := ""
	if e.Repo != nil {
		repo = *e.Repo
	}
	if filepath.IsAbs(want) {
		want = filepath.Clean(want)
		if want == string(filepath.Separator) {
			return repo != "" || e.Cwd != ""
		}
		for _, p := range []string{repo, e.Cwd} {
			if p != "" && (p == want || strings.HasPrefix(p, want+string(filepath.Separator))) {
				return true
			}
		}
		return false
	}
	if e.Repo != nil {
		return repo != "" && filepath.Base(repo) == want
	}
	return slices.Contains(strings.Split(filepath.ToSlash(e.Cwd), "/"), want)
}

// ValidLogVerdicts は --verdict に書ける値。asks は asks.jsonl（--asks）、stopped は人に聞かずに止めたもの（--stopped）のとき。
func ValidLogVerdicts(asks, stopped bool) []string {
	if stopped {
		return []string{OutcomeBlocked, OutcomeDenied, OutcomeNoReason, OutcomeNoServer}
	}
	if asks {
		return []string{OutcomeL1Allow, OutcomeApprove, OutcomeDayAllow, OutcomeSpaceGrant, OutcomeSpaceGrantAllow, OutcomeReject, OutcomeExpired, OutcomeCancelled, OutcomeWaitFailed, OutcomeChangedAfterApproval, OutcomeBlocked, OutcomeDenied, OutcomeNoReason, OutcomeNoServer}
	}
	return []string{"allow", "ask", "block", "deny"}
}

// filtered は、行を JSON として読まないと決められない絞り込みがあるか。
func (q LogQuery) filtered() bool {
	return q.Grep != "" || len(q.Verdicts) > 0 || q.Agent != "" || q.Repo != "" || q.SinceEpoch > 0 || q.Stopped
}

// mayMatch は JSON を読む前の安いふるい。--grep の文字が行のどこにも無ければ一致しない。
// JSON で書き換わる文字（引用符・バックスラッシュ・<>&・制御文字・U+2028/U+2029）を含むときはふるわない。
func (q LogQuery) mayMatch(raw []byte) bool {
	if q.Grep == "" || strings.ContainsAny(q.Grep, "\"\\<>&") || strings.IndexFunc(q.Grep, func(r rune) bool { return r < 0x20 || r == 0x2028 || r == 0x2029 }) >= 0 {
		return true
	}
	return bytes.Contains(bytes.ToLower(raw), []byte(strings.ToLower(q.Grep)))
}

func formatLogEntry(w io.Writer, raw []byte, q LogQuery, e logEntry) {
	if q.JSON {
		_, _ = w.Write(append(bytes.TrimRight(raw, "\r\n"), '\n'))
		return
	}
	var b strings.Builder
	if q.Asks || q.Stopped {
		fmt.Fprintf(&b, "%d\t%-9s\t%s\t%s", e.Epoch, e.Outcome, e.Rule, oneLine(e.Command))
		if e.AskedHuman != nil {
			if *e.AskedHuman {
				b.WriteString(" 人に聞いた")
			} else {
				b.WriteString(" 人に聞いていない")
			}
		}
		if e.LatencyMS > 0 {
			fmt.Fprintf(&b, " 判断=%s", fmtWait(e.LatencyMS))
		}
		if e.Detail != "" {
			fmt.Fprintf(&b, " 補足=%q", oneLine(e.Detail))
		}
	} else {
		fmt.Fprintf(&b, "%d\t%-5s\t%s\t%s", e.Epoch, e.Verdict, e.Rule, e.CmdLine)
	}
	if e.Pane != "" {
		fmt.Fprintf(&b, " pane=%s", e.Pane)
	}
	if e.Agent != "" {
		fmt.Fprintf(&b, " agent=%s", e.Agent)
	}
	if e.Via != "" {
		fmt.Fprintf(&b, " via=%s", e.Via)
	}
	if e.RequestReason != "" {
		fmt.Fprintf(&b, " 申請=%q", oneLine(e.RequestReason))
	}
	if e.AnswerText != "" {
		fmt.Fprintf(&b, " 回答=%q", oneLine(e.AnswerText))
	}
	b.WriteByte('\n')
	_, _ = io.WriteString(w, b.String())
}

func oneLine(s string) string { return strings.NewReplacer("\r", " ", "\n", " ").Replace(s) }

// QueryLog は decisions.jsonl か asks.jsonl（回した .1 を含む）を絞り込んで出す。
// path は decisions.jsonl か asks.jsonl。q.Follow なら ctx が終わるまで追記を出し続ける。
func QueryLog(ctx context.Context, path string, q LogQuery, w io.Writer) error {
	files, err := openDecisionLogFiles(path)
	if err != nil {
		return err
	}
	type kept struct {
		raw       []byte
		entry     logEntry
		malformed bool
	}
	var ring []kept
	start := 0
	consider := func(raw []byte) {
		if q.Lines == 0 || !q.mayMatch(raw) {
			return
		}
		if !q.filtered() {
			// 絞り込みが無いときは、出す件数だけを後で読む。
			ring = appendRing(ring, &start, kept{raw: slices.Clone(raw)}, q.Lines)
			return
		}
		var e logEntry
		if json.Unmarshal(raw, &e) == nil && q.match(e) {
			ring = appendRing(ring, &start, kept{raw: slices.Clone(raw), entry: e}, q.Lines)
		}
	}
	var current *os.File
	var offset int64
	var fragment []byte
	for _, f := range files {
		isCurrent := f.Name() == path
		rest, end, err := readCompleteLines(f, 0, false, consider)
		if err != nil {
			closeLogFiles(files)
			return err
		}
		if isCurrent && q.Follow {
			current, offset, fragment = f, end, rest
			continue
		}
		if len(rest) > 0 {
			consider(rest)
		}
		f.Close()
	}
	for n := range ring {
		k := ring[(start+n)%len(ring)]
		if !q.filtered() {
			k.malformed = json.Unmarshal(k.raw, &k.entry) != nil
		}
		if k.malformed {
			if q.JSON {
				_, _ = w.Write(append(k.raw, '\n'))
			} else {
				fmt.Fprintln(w, "malformed:", string(k.raw))
			}
			continue
		}
		formatLogEntry(w, k.raw, q, k.entry)
	}
	if !q.Follow {
		return nil
	}
	return followLog(ctx, path, q, w, current, offset, fragment)
}

func appendRing[T any](ring []T, start *int, v T, limit int) []T {
	if limit < 0 || len(ring) < limit {
		return append(ring, v)
	}
	ring[*start] = v
	*start = (*start + 1) % len(ring)
	return ring
}

// readCompleteLines は f の from から末尾までを読み、改行で終わった行を visit に渡す。
// 返すのは改行の無い末尾の断片と、読み終えた位置。
// keepEmpty なら空の行（改行だけ）も渡す。追跡では、先に読んだ断片を改行で確定させるのに使う。
func readCompleteLines(f *os.File, from int64, keepEmpty bool, visit func([]byte)) ([]byte, int64, error) {
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return nil, from, err
	}
	reader := bufio.NewReader(f)
	pos := from
	for {
		line, err := reader.ReadBytes('\n')
		pos += int64(len(line))
		if err == io.EOF {
			return line, pos, nil
		}
		if err != nil {
			return nil, pos, err
		}
		line = bytes.TrimSuffix(bytes.TrimSuffix(line, []byte{'\n'}), []byte{'\r'})
		if len(line) > 0 || keepEmpty {
			visit(line)
		}
	}
}

// followLog は追記を待って出す。ログが回された（別のファイルに置き換わった）ら、古い方の残りを読んでから新しい方を先頭から読む。
func followLog(ctx context.Context, path string, q LogQuery, w io.Writer, current *os.File, offset int64, fragment []byte) error {
	poll := q.Poll
	if poll <= 0 {
		poll = 250 * time.Millisecond
	}
	emit := func(raw []byte) {
		if len(fragment) > 0 {
			raw = append(fragment, raw...)
			fragment = nil
		}
		if len(raw) == 0 || !q.mayMatch(raw) {
			return
		}
		var e logEntry
		if json.Unmarshal(raw, &e) != nil {
			if !q.filtered() && !q.JSON {
				fmt.Fprintln(w, "malformed:", string(raw))
			} else if !q.filtered() {
				_, _ = w.Write(append(raw, '\n'))
			}
			return
		}
		if q.match(e) {
			formatLogEntry(w, raw, q, e)
		}
	}
	drain := func() error {
		if current == nil {
			return nil
		}
		if st, err := current.Stat(); err == nil && st.Size() < offset {
			// 切り詰められたら先頭から読み直す。
			offset, fragment = 0, nil
		}
		rest, end, err := readCompleteLines(current, offset, true, emit)
		if err != nil {
			return err
		}
		if len(rest) > 0 {
			fragment = append(fragment, rest...)
		}
		offset = end
		return nil
	}
	defer func() {
		if current != nil {
			current.Close()
		}
	}()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		if err := drain(); err != nil {
			return err
		}
		if st, err := os.Stat(path); err == nil {
			var same bool
			if current != nil {
				if cst, cerr := current.Stat(); cerr == nil {
					same = os.SameFile(st, cst)
				}
			}
			if !same {
				// 古い方の残りを読み切ってから乗り換える。
				if err := drain(); err != nil {
					return err
				}
				// 古い方の最後に改行の無い行が残っていれば、その行として出してから乗り換える。
				// （書き込みは1回の追記で行ごと入るので、ここに残るのは壊れた行だけ。
				// 1回の見回りの間に2回切り替わると、間の世代は読めない。256MB ごとなので実際には起きない。）
				if len(fragment) > 0 {
					emit(nil)
				}
				if f, err := os.Open(path); err == nil {
					if current != nil {
						current.Close()
					}
					current, offset, fragment = f, 0, nil
					continue
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// ReadLog は今までの ikesu guard log（新しい方から lines 件）。lines が nil なら全部。
func ReadLog(path string, lines *int, w io.Writer, jsonMode bool) error {
	q := LogQuery{Lines: -1, JSON: jsonMode}
	if lines != nil {
		q.Lines = *lines
	}
	return QueryLog(context.Background(), path, q, w)
}
