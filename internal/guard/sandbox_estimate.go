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
	files, parsed := parseLine(a.Command)
	calls := lineCalls(files)
	if usesNetwork(calls) {
		return SandboxOutward
	}
	// 箱は作業ツリーを書かせる。リポジトリの外で走った行は、箱が何を守るか決まらない。
	if a.Repo == "" || a.Cwd == "" || !insideDir(a.Repo, a.Cwd) || leavesDir(calls) {
		return SandboxOutside
	}
	for _, c := range calls {
		if c.privileged {
			// sudo などは箱の中では動かない。
			return SandboxOther
		}
	}
	switch {
	case RuleKind(a.Rule) == KindUnjudged:
		return SandboxOpaque
	case a.Rule == "rm-paths" || a.Rule == "mv-paths":
		if !parsed {
			return SandboxOpaque
		}
		return classifyWrites(a, files, calls)
	case localGitRules[a.Rule]:
		if !parsed {
			return SandboxOther
		}
		for _, c := range calls {
			if c.name != "git" && !quietCommands[c.name] {
				return SandboxOther
			}
		}
		if writesRedirect(a, files) != SandboxInside {
			return SandboxOther
		}
		return SandboxInside
	}
	return SandboxOther
}

// writeCommands は、引数のパスを書き換える（消す・動かす・作る）コマンド。
var writeCommands = map[string]bool{"rm": true, "rmdir": true, "mv": true, "trash": true, "rimraf": true, "cp": true, "ln": true, "touch": true, "tee": true, "mkdir": true, "truncate": true, "install": true}

// quietCommands は、何も書かないコマンド。rm・mv の行にこれら以外があれば、行き先を確かめられない。
var quietCommands = map[string]bool{"echo": true, "printf": true, "true": true, "false": true, ":": true, "test": true, "[": true, "ls": true, "pwd": true}

// networkCommands は外と通信するコマンド。箱の中では通らず、結局聞くことになる。
var networkCommands = map[string]bool{
	"curl": true, "wget": true, "ssh": true, "scp": true, "sftp": true, "rsync": true, "nc": true, "ncat": true, "telnet": true, "ftp": true,
	"gh": true, "aws": true, "gcloud": true, "gsutil": true, "bq": true, "az": true, "kubectl": true, "helm": true, "docker": true, "podman": true,
	"terraform": true, "wrangler": true, "flyctl": true, "fly": true, "vercel": true, "netlify": true, "heroku": true, "firebase": true,
	"npx": true, "bunx": true, "pnpx": true,
}

// networkSubcommands は、そのサブコマンドなら外と通信するもの。
var networkSubcommands = map[string]map[string]bool{
	"git":  {"push": true, "pull": true, "fetch": true, "clone": true, "ls-remote": true, "submodule": true},
	"npm":  {"install": true, "i": true, "ci": true, "add": true, "publish": true, "update": true, "exec": true},
	"pnpm": {"install": true, "i": true, "add": true, "publish": true, "update": true, "dlx": true},
	"yarn": {"install": true, "add": true, "publish": true, "dlx": true},
	"bun":  {"install": true, "i": true, "add": true},
	"pip":  {"install": true}, "pip3": {"install": true},
	"uv":    {"pip": true, "add": true, "sync": true, "tool": true, "run": true},
	"go":    {"get": true, "install": true, "mod": true},
	"cargo": {"install": true, "add": true, "fetch": true, "publish": true},
	"brew":  {"install": true, "upgrade": true, "update": true},
}

// valueOptions は、次の引数を値に取る前置きの指定（サブコマンドを探すときに飛ばす）。
var valueOptions = map[string]map[string]bool{"git": {"-c": true, "-C": true, "--git-dir": true, "--work-tree": true, "--namespace": true}}

// lineCall は、前置き（builtin・command・env・nice・nohup・time・exec・sudo）をほどいた1つのコマンド。
type lineCall struct {
	name       string
	literal    bool
	args       []*syntax.Word
	assigns    []string // NAME=値 の NAME
	privileged bool     // sudo・doas の後ろ
}

func (c lineCall) texts() []string {
	out := make([]string, len(c.args))
	for k, w := range c.args {
		out[k] = wordText(w)
	}
	return out
}

// parseLine は行を読み、`bash -c '…'` などの文字列の中も読む（3段まで）。
func parseLine(line string) ([]*syntax.File, bool) {
	file, err := syntax.NewParser().Parse(strings.NewReader(line), "")
	if err != nil {
		return nil, false
	}
	files := []*syntax.File{file}
	for depth, k := 0, 0; depth < 3 && k < len(files); depth++ {
		end := len(files)
		for ; k < end; k++ {
			for _, c := range fileCalls(files[k]) {
				if !shellNames[c.name] {
					continue
				}
				for j, w := range c.args {
					if wordText(w) == "-c" && j+1 < len(c.args) {
						if body, ok := literalWord(c.args[j+1]); ok {
							if nested, err := syntax.NewParser().Parse(strings.NewReader(body), ""); err == nil {
								files = append(files, nested)
							}
						}
					}
				}
			}
		}
	}
	return files, true
}

var shellNames = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true}

func lineCalls(files []*syntax.File) []lineCall {
	var out []lineCall
	for _, f := range files {
		out = append(out, fileCalls(f)...)
	}
	return out
}

func fileCalls(file *syntax.File) []lineCall {
	var out []lineCall
	syntax.Walk(file, func(node syntax.Node) bool {
		if d, ok := node.(*syntax.DeclClause); ok {
			// export・declare などは代入として持つ（GIT_DIR の export を見るため）。
			c := lineCall{literal: true}
			if d.Variant != nil {
				c.name = d.Variant.Value
			}
			for _, as := range d.Args {
				if as.Name != nil {
					c.assigns = append(c.assigns, as.Name.Value)
				}
			}
			out = append(out, c)
			return true
		}
		n, ok := node.(*syntax.CallExpr)
		if !ok {
			return true
		}
		var c lineCall
		for _, as := range n.Assigns {
			if as.Name != nil {
				c.assigns = append(c.assigns, as.Name.Value)
			}
		}
		words := n.Args
		for len(words) > 0 {
			name, ok := literalWord(words[0])
			c.name, c.literal = filepath.Base(name), ok
			rest := words[1:]
			switch c.name {
			case "builtin", "command", "nohup", "time", "exec", "sudo", "doas", "nice", "env":
			default:
				c.args = rest
				words = nil
				continue
			}
			c.privileged = c.privileged || c.name == "sudo" || c.name == "doas"
			prefix := c.name
			for len(rest) > 0 {
				text := wordText(rest[0])
				if prefix == "env" && strings.Contains(text, "=") && !strings.HasPrefix(text, "-") {
					name, _, _ := strings.Cut(text, "=")
					c.assigns = append(c.assigns, name)
				} else if !strings.HasPrefix(text, "-") {
					break
				} else if (prefix == "nice" && text == "-n") || (prefix == "env" && text == "-u") || (prefix == "sudo" && (text == "-u" || text == "-g")) {
					rest = rest[1:]
				}
				if len(rest) > 0 {
					rest = rest[1:]
				}
			}
			if len(rest) == 0 {
				c.args = nil
				words = nil
				continue
			}
			words = rest
		}
		if c.name != "" {
			out = append(out, c)
		}
		return true
	})
	return out
}

func usesNetwork(calls []lineCall) bool {
	for _, c := range calls {
		if !c.literal {
			continue
		}
		if networkCommands[c.name] {
			return true
		}
		args := c.texts()
		if (c.name == "python" || c.name == "python3") && len(args) >= 3 && args[0] == "-m" && (args[1] == "pip" || args[1] == "pip3") && args[2] == "install" {
			return true
		}
		subs := networkSubcommands[c.name]
		if subs == nil {
			continue
		}
		for k := 0; k < len(args); k++ {
			if valueOptions[c.name][args[k]] {
				k++
				continue
			}
			if !strings.HasPrefix(args[k], "-") {
				if subs[args[k]] {
					return true
				}
				break
			}
		}
	}
	return false
}

// gitPlaceVars は、git の動く場所を変える環境変数。
var gitPlaceVars = map[string]bool{"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_COMMON_DIR": true, "GIT_INDEX_FILE": true}

// leavesDir は、行がよそのフォルダで動くか（cd・pushd、git -C・--git-dir・--work-tree、
// GIT_DIR・GIT_WORK_TREE とその export）。記録の cwd につないだ相対パスが当てにならない。
func leavesDir(calls []lineCall) bool {
	for _, c := range calls {
		for _, name := range c.assigns {
			if gitPlaceVars[name] {
				return true
			}
		}
		switch c.name {
		case "cd", "pushd", "popd", "chdir":
			return true
		case "export", "declare", "typeset", "local", "readonly":
			for _, text := range c.texts() {
				name, _, _ := strings.Cut(text, "=")
				if gitPlaceVars[name] {
					return true
				}
			}
		case "git":
			for _, text := range c.texts() {
				if strings.HasPrefix(text, "-C") || strings.HasPrefix(text, "--git-dir") || strings.HasPrefix(text, "--work-tree") {
					return true
				}
			}
		}
	}
	return false
}

// pathCheck は、書き込み先が箱の書いてよい場所の中かを集める。
type pathCheck struct {
	a      AskRecord
	result string
	found  bool
}

func (p *pathCheck) check(text string, literal bool) {
	if !literal {
		if strings.HasPrefix(text, "/") || strings.HasPrefix(text, "~") || strings.Contains(text, "HOME") {
			p.result = SandboxOutside
		} else if p.result == SandboxInside {
			p.result = SandboxOpaque
		}
		return
	}
	p.found = true
	if strings.HasPrefix(text, "~") {
		p.result = SandboxOutside
		return
	}
	path := text
	if !filepath.IsAbs(path) {
		path = filepath.Join(p.a.Cwd, path)
	}
	switch {
	case !insideDir(p.a.Repo, path) && !insideDir("/tmp", path):
		p.result = SandboxOutside
	case filepath.Clean(path) == filepath.Clean(p.a.Repo) || insideDir(filepath.Join(p.a.Repo, ".git"), path):
		// 作業ツリーそのものと .git は、箱が書かせても聞く（消すと戻せない、仕掛けを残せる）。
		if p.result != SandboxOutside {
			p.result = SandboxOther
		}
	}
}

func (p *pathCheck) word(w *syntax.Word) {
	path, ok := literalWord(w)
	if !ok {
		path = wordText(w)
	}
	p.check(path, ok)
}

// redirects は行のリダイレクト先を見る。
func (p *pathCheck) redirects(files []*syntax.File) {
	for _, f := range files {
		syntax.Walk(f, func(node syntax.Node) bool {
			if n, ok := node.(*syntax.Redirect); ok {
				switch n.Op {
				case syntax.RdrOut, syntax.AppOut, syntax.RdrAll, syntax.AppAll, syntax.ClbOut, syntax.DplOut, syntax.RdrInOut:
					if n.Word != nil && !descriptorTarget(wordText(n.Word)) && wordText(n.Word) != "/dev/null" {
						p.word(n.Word)
					}
				case syntax.RdrIn, syntax.DplIn, syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc:
				}
			}
			return true
		})
	}
}

// writesRedirect は、リダイレクト先だけを見た分類。
func writesRedirect(a AskRecord, files []*syntax.File) string {
	p := &pathCheck{a: a, result: SandboxInside}
	p.redirects(files)
	return p.result
}

// classifyWrites は、rm・mv の行の書き込み先が全部箱の書いてよい場所（作業ツリーの中と /tmp）かを見る。
// 行き先が展開で決まるものは、箱の中なら箱が決めるので「中身を読めない」にする。ただし `/`・`~` で
// 始まるもの、HOME を使うものは外。書き込むかわからないコマンドが同じ行にあれば「そのほか」。
func classifyWrites(a AskRecord, files []*syntax.File, calls []lineCall) string {
	p := &pathCheck{a: a, result: SandboxInside}
	p.redirects(files)
	other := false
	for _, c := range calls {
		if !c.literal || !writeCommands[c.name] {
			if !c.literal || !quietCommands[c.name] && !shellNames[c.name] {
				other = true
			}
			continue
		}
		options := true
		for _, w := range c.args {
			text := wordText(w)
			if options && text == "--" {
				options = false
				continue
			}
			if options && strings.HasPrefix(text, "-") {
				// --target-directory=/etc のような、= の後の値も行き先として見る。
				if _, value, ok := strings.Cut(text, "="); ok && value != "" {
					p.check(value, !strings.ContainsAny(value, "$`*?[{"))
				}
				continue
			}
			p.word(w)
		}
	}
	if p.result == SandboxOutside || p.result == SandboxOther {
		return p.result
	}
	if other {
		return SandboxOther
	}
	if !p.found && p.result == SandboxInside {
		// 書き込み先を1つも読めなかった。
		return SandboxOpaque
	}
	return p.result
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
