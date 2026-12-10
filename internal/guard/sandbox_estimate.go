package guard

import (
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// 箱（sandbox）の見積もり: 書き込みを作業ツリーの中に、通信を止めた箱の中でコマンドを走らせたら、
// これまでの確認（asks.jsonl）のうちいくつを聞かずに通せたかを、記録から見積もる。
//
// 箱は文字列を読まずに、作業ツリーの外への書き込みと外への通信を OS で止める。だから、
// 作業ツリーの中だけを書く確認と、中身を読めずに確認にしていた行は、箱の中なら聞かずに通せる
// （箱を越えようとしたらそこで止まる）。外への通信と作業ツリーの外への書き込みは、今までどおり聞く。
// 記録の文字列からの見積もりなので、目安として使う。

// 見積もりの分類。
const (
	SandboxInside  = "作業ツリーの中だけ（聞かずに通せる）"
	SandboxOpaque  = "中身を読めない（箱の中なら聞かずに通せる）"
	SandboxOutward = "外への通信（今までどおり聞く）"
	SandboxOutside = "作業ツリーの外を書く（今までどおり聞く）"
	SandboxOther   = "そのほか（今までどおり聞く）"
)

// SandboxClasses は見積もりの分類を、表に出す順に並べたもの。
var SandboxClasses = []string{SandboxInside, SandboxOpaque, SandboxOutward, SandboxOutside, SandboxOther}

// SandboxEstimate は見積もりの結果。
type SandboxEstimate struct {
	Total int `json:"total"`
	// Avoidable は箱の中なら聞かずに通せた件数（作業ツリーの中だけ＋中身を読めない）。
	Avoidable int `json:"avoidable"`
	// AskedHuman は人に判断待ちを出した件数。AvoidableHuman はそのうち聞かずに通せた件数。
	AskedHuman     int                    `json:"asked_human"`
	AvoidableHuman int                    `json:"avoidable_human"`
	Classes        []SandboxEstimateClass `json:"classes"`
}

// SandboxEstimateClass は分類ごとの件数と、多い規則。
type SandboxEstimateClass struct {
	Class string         `json:"class"`
	Count int            `json:"count"`
	Rules map[string]int `json:"rules,omitempty"`
}

// localGitRules は、作業ツリーの中の .git だけを変える git の確認の規則。
var localGitRules = map[string]bool{"git-reset": true, "reset-restore": true, "stash-drop-clear": true, "git-commit-amend": true}

// EstimateSandbox は記録から見積もる。
func EstimateSandbox(asks []AskRecord) SandboxEstimate {
	counts := map[string]*SandboxEstimateClass{}
	for _, c := range SandboxClasses {
		counts[c] = &SandboxEstimateClass{Class: c, Rules: map[string]int{}}
	}
	var e SandboxEstimate
	for _, a := range asks {
		class := ClassifySandbox(a)
		counts[class].Count++
		counts[class].Rules[a.Rule]++
		e.Total++
		avoidable := class == SandboxInside || class == SandboxOpaque
		human := a.AskedHuman == nil || *a.AskedHuman
		if avoidable {
			e.Avoidable++
		}
		if human {
			e.AskedHuman++
			if avoidable {
				e.AvoidableHuman++
			}
		}
	}
	for _, c := range SandboxClasses {
		e.Classes = append(e.Classes, *counts[c])
	}
	return e
}

// ClassifySandbox は1件の確認を、箱の中ならどうなるかで分類する。迷うものは「今までどおり聞く」
// 側に倒す（見積もりを楽観にしないため）。
func ClassifySandbox(a AskRecord) string {
	if RuleKind(a.Rule) == KindOutward || a.Dest != "" && a.Dest != DestEmulator {
		return SandboxOutward
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(a.Command), "")
	if err == nil && usesNetwork(file) {
		return SandboxOutward
	}
	// 箱は作業ツリーを書かせる。リポジトリの外で走った行は、箱が何を守るか決まらない。
	if a.Repo == "" || a.Cwd == "" || !insideDir(a.Repo, a.Cwd) {
		return SandboxOutside
	}
	if err == nil && leavesDir(file) {
		return SandboxOutside
	}
	switch {
	case RuleKind(a.Rule) == KindUnjudged:
		return SandboxOpaque
	case a.Rule == "rm-paths" || a.Rule == "mv-paths":
		if err != nil {
			return SandboxOpaque
		}
		return classifyWrites(a, file)
	case localGitRules[a.Rule]:
		return SandboxInside
	}
	return SandboxOther
}

// writeCommands は、引数のパスを書き換える（消す・動かす・作る）コマンド。
var writeCommands = map[string]bool{"rm": true, "rmdir": true, "mv": true, "trash": true, "rimraf": true, "cp": true, "ln": true, "touch": true, "tee": true, "mkdir": true, "truncate": true, "install": true}

// quietCommands は、何も書かないコマンド。rm・mv の行にこれら以外があれば、行き先を確かめられない。
var quietCommands = map[string]bool{"echo": true, "printf": true, "true": true, "false": true, ":": true, "test": true, "[": true, "ls": true, "pwd": true}

// networkCommands は外と通信するコマンド。箱の中では通らず、結局聞くことになる。
var networkCommands = map[string]bool{"curl": true, "wget": true, "ssh": true, "scp": true, "sftp": true, "rsync": true, "nc": true, "ncat": true, "telnet": true, "ftp": true, "gh": true}

// networkSubcommands は、そのサブコマンドなら外と通信するもの。
var networkSubcommands = map[string]map[string]bool{
	"git":  {"push": true, "pull": true, "fetch": true, "clone": true, "ls-remote": true},
	"npm":  {"install": true, "i": true, "ci": true, "add": true, "publish": true, "update": true},
	"pnpm": {"install": true, "i": true, "add": true, "publish": true, "update": true},
	"yarn": {"install": true, "add": true, "publish": true},
	"bun":  {"install": true, "i": true, "add": true},
	"pip":  {"install": true}, "pip3": {"install": true},
}

func callName(n *syntax.CallExpr) (string, bool) {
	if len(n.Args) == 0 {
		return "", false
	}
	name, ok := literalWord(n.Args[0])
	return filepath.Base(name), ok
}

func usesNetwork(file *syntax.File) bool {
	found := false
	syntax.Walk(file, func(node syntax.Node) bool {
		if n, ok := node.(*syntax.CallExpr); ok {
			if name, ok := callName(n); ok {
				if networkCommands[name] {
					found = true
				}
				if subs := networkSubcommands[name]; subs != nil {
					for _, w := range n.Args[1:] {
						if text := wordText(w); !strings.HasPrefix(text, "-") {
							found = found || subs[text]
							break
						}
					}
				}
			}
		}
		return !found
	})
	return found
}

// leavesDir は、行がよそのフォルダで動くか（cd・pushd、git -C・--git-dir・--work-tree、
// GIT_DIR・GIT_WORK_TREE）。記録の cwd につないだ相対パスが当てにならない。
func leavesDir(file *syntax.File) bool {
	found := false
	syntax.Walk(file, func(node syntax.Node) bool {
		n, ok := node.(*syntax.CallExpr)
		if !ok {
			return !found
		}
		for _, as := range n.Assigns {
			if as.Name != nil && (as.Name.Value == "GIT_DIR" || as.Name.Value == "GIT_WORK_TREE") {
				found = true
			}
		}
		name, _ := callName(n)
		switch name {
		case "cd", "pushd", "popd", "chdir":
			found = true
		case "git":
			for _, w := range n.Args[1:] {
				text := wordText(w)
				if text == "-C" || strings.HasPrefix(text, "--git-dir") || strings.HasPrefix(text, "--work-tree") {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

// classifyWrites は、rm・mv の行の書き込み先が全部箱の書いてよい場所（作業ツリーの中と /tmp）かを見る。
// 行き先が展開で決まるものは、箱の中なら箱が決めるので「中身を読めない」にする。ただし `/`・`~` で
// 始まるもの、HOME を使うものは外。書き込むかわからないコマンドが同じ行にあれば「そのほか」。
func classifyWrites(a AskRecord, file *syntax.File) string {
	result, found := SandboxInside, false
	check := func(w *syntax.Word, text string, literal bool) {
		if !literal {
			if strings.HasPrefix(text, "/") || strings.HasPrefix(text, "~") || strings.Contains(text, "HOME") {
				result = SandboxOutside
			} else if result == SandboxInside {
				result = SandboxOpaque
			}
			return
		}
		found = true
		path := text
		if strings.HasPrefix(path, "~") {
			result = SandboxOutside
			return
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(a.Cwd, path)
		}
		if !insideDir(a.Repo, path) && !insideDir("/tmp", path) {
			result = SandboxOutside
		}
	}
	checkWord := func(w *syntax.Word) {
		path, ok := literalWord(w)
		if !ok {
			path = wordText(w)
		}
		check(w, path, ok)
	}
	other := false
	syntax.Walk(file, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.Redirect:
			switch n.Op {
			case syntax.RdrOut, syntax.AppOut, syntax.RdrAll, syntax.AppAll, syntax.ClbOut, syntax.DplOut, syntax.RdrInOut:
				if n.Word != nil && !descriptorTarget(wordText(n.Word)) && wordText(n.Word) != "/dev/null" {
					checkWord(n.Word)
				}
			}
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				return true
			}
			name, ok := callName(n)
			if !ok || !writeCommands[name] {
				if !ok || !quietCommands[name] {
					other = true
				}
				return true
			}
			options := true
			for _, w := range n.Args[1:] {
				text := wordText(w)
				if options && text == "--" {
					options = false
					continue
				}
				if options && strings.HasPrefix(text, "-") {
					// --target-directory=/etc のような、= の後の値も行き先として見る。
					if _, value, ok := strings.Cut(text, "="); ok && value != "" {
						literal := !strings.ContainsAny(value, "$`*?[{")
						check(w, value, literal)
					}
					continue
				}
				checkWord(w)
			}
		}
		return true
	})
	if result == SandboxOutside {
		return SandboxOutside
	}
	if other {
		return SandboxOther
	}
	if !found && result == SandboxInside {
		// 書き込み先を1つも読めなかった。
		return SandboxOpaque
	}
	return result
}

// insideDir は path が dir そのものかその下か（文字列で比べる。記録の上の見積もり用）。
func insideDir(dir, path string) bool {
	dir, path = filepath.Clean(dir), filepath.Clean(path)
	return path == dir || strings.HasPrefix(path, dir+string(filepath.Separator))
}

// TopRules は分類の中の規則を多い順に n 件まで返す。
func (c SandboxEstimateClass) TopRules(n int) []string {
	var rules []string
	for r := range c.Rules {
		rules = append(rules, r)
	}
	sort.Slice(rules, func(x, y int) bool {
		if c.Rules[rules[x]] != c.Rules[rules[y]] {
			return c.Rules[rules[x]] > c.Rules[rules[y]]
		}
		return rules[x] < rules[y]
	})
	if len(rules) > n {
		rules = rules[:n]
	}
	return rules
}

// RenderSandboxText は見積もりを文字で書く。
func RenderSandboxText(w io.Writer, e SandboxEstimate, top int) {
	fmt.Fprintf(w, "箱（作業ツリーの外への書き込みと外への通信だけを止める）の見積もり: 確認 %d 件\n", e.Total)
	if e.Total == 0 {
		fmt.Fprintln(w, "記録がありません。")
		return
	}
	fmt.Fprintf(w, "箱の中なら聞かずに通せた: %d 件（%d%%）\n", e.Avoidable, percent(e.Avoidable, e.Total))
	fmt.Fprintf(w, "人に判断待ちを出した %d 件のうち、聞かずに通せた: %d 件（%d%%）\n", e.AskedHuman, e.AvoidableHuman, percent(e.AvoidableHuman, e.AskedHuman))
	for _, c := range e.Classes {
		if c.Count == 0 {
			continue
		}
		var rules []string
		for _, r := range c.TopRules(top) {
			rules = append(rules, fmt.Sprintf("%s %d", r, c.Rules[r]))
		}
		fmt.Fprintf(w, "- %s: %d 件（%s）\n", c.Class, c.Count, strings.Join(rules, "、"))
	}
	fmt.Fprintln(w, "記録の文字列からの見積もりなので、目安です。")
}

func percent(n, total int) int {
	if total == 0 {
		return 0
	}
	return n * 100 / total
}
