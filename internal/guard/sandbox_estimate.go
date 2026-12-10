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

// ClassifySandbox は1件の確認を、箱の中ならどうなるかで分類する。
func ClassifySandbox(a AskRecord) string {
	kind := RuleKind(a.Rule)
	switch {
	case kind == KindOutward || a.Dest != "" && a.Dest != DestEmulator:
		return SandboxOutward
	case kind == KindUnjudged:
		return SandboxOpaque
	case a.Rule == "rm-paths" || a.Rule == "mv-paths":
		return classifyWrites(a)
	case localGitRules[a.Rule]:
		if a.Repo != "" && insideDir(a.Repo, a.Cwd) {
			return SandboxInside
		}
		return SandboxOutside
	}
	return SandboxOther
}

// writeCommands は、引数のパスを書き換える（消す・動かす・作る）コマンド。
var writeCommands = map[string]bool{"rm": true, "rmdir": true, "mv": true, "trash": true, "rimraf": true, "cp": true, "ln": true, "touch": true, "tee": true, "mkdir": true, "truncate": true, "install": true}

// classifyWrites は、行の中の書き込み先が全部作業ツリーの中かを見る。展開を含む書き込み先は、
// 箱の中なら箱が決めるので「中身を読めない」にする。~ と作業ツリーの外の絶対パスは外。
func classifyWrites(a AskRecord) string {
	if a.Repo == "" || a.Cwd == "" || !insideDir(a.Repo, a.Cwd) {
		return SandboxOutside
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(a.Command), "")
	if err != nil {
		return SandboxOpaque
	}
	result, found := SandboxInside, false
	check := func(w *syntax.Word) {
		path, ok := literalWord(w)
		if !ok {
			if strings.HasPrefix(wordText(w), "~") || strings.Contains(wordText(w), "$HOME") {
				result = SandboxOutside
			} else if result == SandboxInside {
				result = SandboxOpaque
			}
			return
		}
		found = true
		if strings.HasPrefix(path, "~") {
			result = SandboxOutside
			return
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(a.Cwd, path)
		}
		if !insideDir(a.Repo, path) {
			result = SandboxOutside
		}
	}
	syntax.Walk(file, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.Redirect:
			if n.Op == syntax.RdrOut || n.Op == syntax.AppOut || n.Op == syntax.RdrAll || n.Op == syntax.AppAll || n.Op == syntax.ClbOut {
				if n.Word != nil && !descriptorTarget(wordText(n.Word)) && wordText(n.Word) != "/dev/null" {
					check(n.Word)
				}
			}
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				return true
			}
			name, ok := literalWord(n.Args[0])
			if !ok || !writeCommands[filepath.Base(name)] {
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
					continue
				}
				check(w)
			}
		}
		return true
	})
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
