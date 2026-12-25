package guard

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/kazuph/ikesu/internal/api"
	"mvdan.cc/sh/v3/syntax"
)

// 承認画面に、確認対象の行が読む変数の中身を出す。表示だけに使い、判定・承認の鍵・記録には使わない。
// 値を出すのは、guard がその時点の値を知っている変数だけ。推測の値は出さない。

const (
	shownVariablesMax = 12 // 1行に出す変数の数
	shownElementsMax  = 10 // 1つの配列から出す要素の数
)

// variableScope は、1つの行を解析した時点で分かっていた変数。lineCommands が行ごとに写しを残し、
// 中身は確認を出す時だけ調べる（analyze）。
type variableScope struct {
	input Input // 行を解析した時の入力。変数の写し・環境変数・関数の名前を読むだけ
	line  string
	// 入れ子の行（トラップの本文・eval・sh -c）の、外側の行と、その中の位置。
	parent       *variableScope
	parentOffset int
	registration bool // トラップの登録。実行は後なので、値は登録した時点のもの

	secrets     []string // hideSecretVariables が隠す文字
	secretsDone bool

	analyzed bool
	assigned map[string]lineAssignment
	changes  variableChanges
}

func newVariableScope(i Input, line string) *variableScope {
	return &variableScope{input: i, line: line, parent: i.variableScope, parentOffset: i.callOffset, registration: i.trapRegistration}
}

func (s *variableScope) analyze() {
	if s.analyzed {
		return
	}
	s.analyzed = true
	tree, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(s.line), "approval variables")
	if err != nil {
		s.changes = variableChanges{loops: true, opaque: []int{0}}
		return
	}
	s.changes = lineVariableChanges(s.input, tree)
	if !s.registration {
		s.assigned, _ = lineAssignments(s.input, tree)
	}
}

// variableChanges は、行の中で変わりうる変数。names は名前が分かるもの、opaque は、どの変数を
// 変えるか分からない命令の終わりの位置（その命令自身の引数は、動く前に展開される）。loops は、
// 繰り返しがあること（後ろの命令が前の読み取りに効く）。
type variableChanges struct {
	names     map[string]bool
	opaque    []int
	loops     bool
	functions [][2]int // 関数の本文。呼ばれるまでに値が変わりうる
}

func lineVariableChanges(i Input, tree *syntax.File) variableChanges {
	c := variableChanges{names: map[string]bool{}}
	declared := map[string]bool{}
	syntax.Walk(tree, func(node syntax.Node) bool {
		if f, ok := node.(*syntax.FuncDecl); ok {
			declared[f.Name.Value] = true
		}
		return true
	})
	opaque := func(n syntax.Node) { c.opaque = append(c.opaque, int(n.End().Offset())) }
	target := func(n syntax.Node, e syntax.ArithmExpr) {
		word, ok := e.(*syntax.Word)
		if !ok {
			opaque(n)
			return
		}
		name, _, _ := strings.Cut(wordText(word), "[")
		if syntax.ValidName(name) {
			c.names[name] = true
		} else {
			opaque(n)
		}
	}
	syntax.Walk(tree, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.FuncDecl:
			c.functions = append(c.functions, [2]int{int(n.Pos().Offset()), int(n.End().Offset())})
		case *syntax.WhileClause:
			c.loops = true
		case *syntax.ForClause:
			c.loops = true
			if it, ok := n.Loop.(*syntax.WordIter); ok && it.Name != nil {
				c.names[it.Name.Value] = true
			}
		case *syntax.DeclClause:
			for _, a := range n.Args {
				if a.Name != nil {
					c.names[a.Name.Value] = true
				} else if a.Value != nil {
					if text, ok := claudeLiteral(a.Value); !ok || !strings.HasPrefix(text, "-") && !strings.HasPrefix(text, "+") {
						opaque(n)
					}
				}
			}
		case *syntax.CoprocClause:
			opaque(n)
		case *syntax.ParamExp:
			if n.Exp != nil && n.Param != nil && (n.Exp.Op == syntax.AssignUnset || n.Exp.Op == syntax.AssignUnsetOrNull) {
				if n.Excl {
					opaque(n)
				}
				c.names[n.Param.Value] = true
			}
		case *syntax.BinaryArithm:
			if strings.HasSuffix(n.Op.String(), "=") && !has([]string{"==", "!=", "<=", ">="}, n.Op.String()) {
				target(n, n.X)
			}
		case *syntax.UnaryArithm:
			if n.Op == syntax.Inc || n.Op == syntax.Dec {
				target(n, n.X)
			}
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				for _, a := range n.Assigns {
					if a.Name != nil {
						c.names[a.Name.Value] = true
					}
				}
				return true
			}
			words := n.Args
			name, ok := claudeLiteral(words[0])
			for ok && len(words) > 1 && has([]string{"builtin", "command"}, name) {
				words = words[1:]
				name, ok = claudeLiteral(words[0])
			}
			switch {
			case !ok || declared[name] || i.shellFunctions[name]:
				opaque(n)
			case has([]string{"eval", "source", ".", "exec", "builtin", "command", "emulate", "enable", "alias", "autoload", "zparseopts", "vared"}, name):
				opaque(n)
			case has([]string{"cd", "pushd", "popd", "chdir"}, name):
				for _, v := range []string{"PWD", "OLDPWD", "DIRSTACK"} {
					c.names[v] = true
				}
			case name == "trap":
				// 終了時のトラップは、この行の残りの命令より後に動く。
				last, literal := claudeLiteral(words[len(words)-1])
				if len(words) > 2 && (len(words) != 3 || !literal || !has([]string{"EXIT", "0"}, trapSignal(last))) {
					opaque(n)
				}
			case has([]string{"read", "readarray", "mapfile", "getopts", "printf", "print", "wait", "unset", "let", "typeset", "declare", "local", "export", "readonly", "integer", "float", "set", "unsetenv", "setenv"}, name):
				if name == "getopts" {
					c.names["OPTIND"], c.names["OPTARG"] = true, true
				}
				if has([]string{"read", "readarray", "mapfile"}, name) {
					c.names["REPLY"], c.names["MAPFILE"] = true, true
				}
				for k, w := range words[1:] {
					text, literal := claudeLiteral(w)
					if has([]string{"printf", "print", "wait", "set"}, name) {
						// 表示する値は変数でもよい。書き込み先（-v・-p の次か、続けて書いた形）だけを見る。
						before, _ := claudeLiteral(words[k])
						if before != "-v" && before != "-p" && !strings.HasPrefix(text, "-v") && !strings.HasPrefix(text, "-p") {
							continue
						}
					}
					if !literal {
						opaque(n)
						continue
					}
					text, _, _ = strings.Cut(strings.TrimLeft(text, "-+"), "=")
					text, _, _ = strings.Cut(text, "[")
					if syntax.ValidName(text) {
						c.names[text] = true
						// -vNAME や -aNAME のように続けて書いた形。
						c.names[text[1:]] = true
					}
				}
			}
		}
		return true
	})
	return c
}

// variableValue は、変数の中身か、分からない理由。note は値の出どころ（確かな今の値なら空）。
type variableValue struct {
	value    string
	elements map[int]string // 配列のとき（value は使わない）
	unknown  string
	note     string
}

const (
	unknownChanges   = "この行の中で値が変わる変数です"
	unknownNotPassed = "未設定か、guard に渡っていない変数です"
	noteRegistered   = "トラップを登録した時点の値。実行までに変わることがあります"
	noteEnvironment  = "guard が受け取った環境変数の値"
)

// changesBefore は、offset で name を読む前に、行の中で値が変わりうるか。
func (s *variableScope) changesBefore(name string, offset int) bool {
	s.analyze()
	if s.changes.names[name] || s.changes.loops && len(s.changes.opaque) > 0 {
		return true
	}
	for _, at := range s.changes.opaque {
		if at <= offset {
			return true
		}
	}
	return false
}

func (s *variableScope) lookup(name string, offset int) variableValue {
	s.analyze()
	switch {
	case name == "$" && s.input.shellPID != "" && s.parent == nil:
		return variableValue{value: s.input.shellPID}
	case name == "@" || name == "*" || name == "#" || strings.Trim(name, "0123456789") == "":
		return variableValue{unknown: "引数（$1 や $@ など）は guard に渡っていません"}
	case !syntax.ValidName(name) || variesByItself(name):
		return variableValue{unknown: "実行のたびに変わる値です"}
	case snapshotReservedName(name):
		return variableValue{unknown: "guard が使う変数です"}
	}
	for _, body := range s.changes.functions {
		if offset >= body[0] && offset < body[1] {
			return variableValue{unknown: "関数が呼ばれるまでに変わることがあります"}
		}
	}
	if a, ok := s.assigned[name]; ok && uint(offset) >= a.after {
		return variableValue{value: a.value}
	}
	if s.changesBefore(name, offset) {
		return variableValue{unknown: unknownChanges}
	}
	if s.registration {
		if s.parent == nil {
			return variableValue{unknown: unknownNotPassed}
		}
		v := s.parent.lookup(name, s.parentOffset)
		if v.unknown == "" {
			v.note = noteRegistered
		}
		return v
	}
	for p, at := s.parent, s.parentOffset; p != nil; p, at = p.parent, p.parentOffset {
		if p.changesBefore(name, at) {
			return variableValue{unknown: unknownChanges}
		}
	}
	if s.input.shellVariables != nil {
		if values, ok := s.input.shellArrays[name]; ok {
			return variableValue{elements: values}
		}
		if value, ok := s.input.shellVariables[name]; ok {
			return variableValue{value: value}
		}
		return variableValue{unknown: unknownNotPassed}
	}
	if value, ok := s.input.Env[name]; ok {
		return variableValue{value: value, note: noteEnvironment}
	}
	return variableValue{unknown: unknownNotPassed}
}

// variesByItself は、代入しなくても値が変わる変数、または guard の判定の中で値が変わる変数か。
func variesByItself(name string) bool {
	return has([]string{"_", "RANDOM", "SRANDOM", "SECONDS", "LINENO", "BASHPID", "BASH_COMMAND", "BASH_SUBSHELL", "BASH_LINENO", "BASH_SOURCE", "BASH_ARGC", "BASH_ARGV", "BASH_ARGV0", "BASHOPTS", "SHELLOPTS", "SHLVL", "FUNCNAME", "PIPESTATUS", "EPOCHSECONDS", "EPOCHREALTIME", "HISTCMD", "DIRSTACK", "pipestatus", "status", "funcstack", "ZSH_DEBUG_CMD", "ZSH_SUBSHELL", "COMP_WORDS"}, name)
}

// variableUse は、行の中で変数を読む場所。
type variableUse struct {
	offset int // 承認画面に出すコマンドの中での位置
	param  *syntax.ParamExp
	scope  *variableScope // トラップの本文なら、その本文
	at     int            // scope の中での位置
	target bool           // 削除・書き込みの対象に使う
	secret bool           // 認証情報を渡す引数に使う（名前と値がふつうでも隠す）
}

// variableUses は、tree が読む変数を集める。shift は、scope の行の中での tree の始まり。
func (i Input) variableUses(tree *syntax.File, scope *variableScope, shift int) []variableUse {
	var uses []variableUse
	targets := map[syntax.Node]bool{}
	credentials := credentialWords(tree, scope.line)
	syntax.Walk(tree, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.Stmt:
			if label := unitLabel(n); label == "消す" || label == "書く" {
				if call, ok := n.Cmd.(*syntax.CallExpr); ok {
					for _, w := range call.Args {
						targets[w] = true
					}
				}
			}
			for _, r := range n.Redirs {
				if strings.HasPrefix(r.Op.String(), ">") || strings.HasPrefix(r.Op.String(), "&>") {
					targets[r.Word] = true
				}
			}
		case *syntax.Word:
			target := targets[n]
			syntax.Walk(n, func(inner syntax.Node) bool {
				if p, ok := inner.(*syntax.ParamExp); ok && p.Param != nil {
					offset := int(p.Pos().Offset())
					uses = append(uses, variableUse{offset: offset, param: p, scope: scope, at: shift + offset, target: target, secret: credentials.all || credentials.words[n]})
				}
				return true
			})
			return false
		case *syntax.ParamExp:
			if n.Param != nil {
				offset := int(n.Pos().Offset())
				uses = append(uses, variableUse{offset: offset, param: n, scope: scope, at: shift + offset, secret: credentials.all})
			}
		case *syntax.CallExpr:
			if len(n.Args) < 3 || n.Args[0].Lit() != "trap" {
				return true
			}
			// 登録するトラップの本文は引用符の中にあり、この行の変数としては現れない。
			action := n.Args[1]
			if action.Lit() == "--" {
				action = n.Args[2]
			}
			text, ok := claudeLiteral(action)
			if !ok {
				return true
			}
			body, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(text), "trap variables")
			if err != nil {
				return true
			}
			offset := int(n.Pos().Offset())
			inner := &variableScope{input: i, line: text, parent: scope, parentOffset: shift + offset, registration: true}
			for _, use := range i.variableUses(body, inner, 0) {
				use.offset = offset
				uses = append(uses, use)
			}
		}
		return true
	})
	// 1か所で認証情報に使う変数は、同じ行のほかの場所でも隠す。
	secret := map[string]bool{}
	for _, use := range uses {
		if use.secret {
			secret[use.param.Param.Value] = true
		}
	}
	for n := range uses {
		uses[n].secret = secret[uses[n].param.Param.Value]
	}
	return uses
}

// showVariables は、確認対象の行が読む変数の中身を units に足す。確認対象の行が決まらない時は、
// コマンド全体の分を返す。
func (i Input) showVariables(command string, units []api.CommandUnit) []string {
	scope := i.variableScope
	if scope == nil || !strings.Contains(command, "$") {
		return nil
	}
	shift := strings.Index(scope.line, command)
	tree, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "approval variables")
	if err != nil {
		return nil
	}
	if shift < 0 {
		// 行の中の位置が分からないので、どの代入より前か後かを決めない。
		scope.analyze()
		loose := *scope
		loose.assigned, loose.changes.loops = nil, true
		scope, shift = &loose, 0
	}
	uses := i.variableUses(tree, scope, shift)
	flagged := false
	for _, u := range units {
		flagged = flagged || u.Verdict == "ask" || u.Verdict == "block"
	}
	raw, ok := splitUnits(command)
	if scope.parent != nil && len(units) > 1 {
		// 入れ子の行の判定は、外側の行での位置に付く。行ごとに分けず、まとめて出す。
		flagged = false
	}
	if !flagged || !ok || len(raw) != len(units) {
		return i.variableLines(uses)
	}
	perUnit := make([][]variableUse, len(units))
	for _, use := range uses {
		n := max(sort.Search(len(raw), func(k int) bool { return raw[k].start > use.offset })-1, 0)
		perUnit[n] = append(perUnit[n], use)
	}
	for n := range units {
		if units[n].Verdict == "ask" || units[n].Verdict == "block" {
			units[n].Variables = i.variableLines(perUnit[n])
		}
	}
	return nil
}

// variableLines は、変数ごとに1行にする。削除・書き込みの対象に使う変数を先に出す。
func (i Input) variableLines(uses []variableUse) []string {
	sort.SliceStable(uses, func(a, b int) bool { return uses[a].target && !uses[b].target })
	secrets := i.secretValues()
	var lines []string
	seen := map[string]bool{}
	names, omitted, count := map[string]bool{}, map[string]bool{}, map[string]int{}
	for _, use := range uses {
		name := use.param.Param.Value
		if !names[name] && len(names) >= shownVariablesMax {
			omitted[name] = true
			continue
		}
		names[name] = true
		for _, line := range i.useLines(use, secrets) {
			if seen[line] {
				continue
			}
			seen[line] = true
			// 1つずつ番号で読む配列も、要素の数を抑える（最後の1行は、省いた知らせ）。
			if count[name]++; count[name] <= shownElementsMax+1 {
				lines = append(lines, line)
			} else if count[name] == shownElementsMax+2 {
				lines = append(lines, "$"+name+" の残りの要素は省きました")
			}
		}
	}
	if len(omitted) > 0 {
		lines = append(lines, fmt.Sprintf("ほか %d 個の変数は省きました", len(omitted)))
	}
	return lines
}

func (i Input) useLines(use variableUse, secrets []string) []string {
	p, name := use.param, use.param.Param.Value
	if p.Excl {
		return []string{unknownLine("${!"+name+"}", "別の変数を指す書き方です")}
	}
	v := use.scope.lookup(name, use.at)
	if v.unknown != "" {
		return []string{unknownLine("$"+name, v.unknown)}
	}
	if use.secret && (v.value != "" || len(v.elements) > 0) {
		return []string{"$" + name + " は認証情報の引数に使うため表示しません"}
	}
	if v.elements == nil {
		return []string{i.valueLine("$"+name, name, v.value, v.note, secrets)}
	}
	element := func(n int) string {
		return i.valueLine("${"+name+"["+strconv.Itoa(n)+"]}", name, v.elements[n], v.note, secrets)
	}
	index := "0" // $a は ${a[0]} と同じ
	if p.Index != nil {
		word, ok := p.Index.(*syntax.Word)
		if !ok {
			return []string{unknownLine("$"+name, "配列のどの要素かを確かめられません")}
		}
		index = wordText(word)
	}
	if index != "@" && index != "*" {
		n, err := strconv.Atoi(index)
		if err != nil || strconv.Itoa(n) != index {
			// Bash は 010 を8進数の8と読むなど、10進数と違う読み方をする。
			return []string{unknownLine("$"+name, "配列のどの要素かを確かめられません")}
		}
		if _, ok := v.elements[n]; !ok {
			return []string{unknownLine("${"+name+"["+index+"]}", "その番号の要素がありません")}
		}
		return []string{element(n)}
	}
	if len(v.elements) == 0 {
		return []string{"$" + name + " は要素のない配列です"}
	}
	keys := slices.Sorted(maps.Keys(v.elements))
	var lines []string
	for _, n := range keys[:min(len(keys), shownElementsMax)] {
		lines = append(lines, element(n))
	}
	if len(keys) > shownElementsMax {
		lines = append(lines, fmt.Sprintf("$%s はほかに %d 個の要素があります", name, len(keys)-shownElementsMax))
	}
	return lines
}

// variableCallSource は、変数を読む命令の、行に書かれたままの文字。展開した引数には、行の途中で
// 変わる前の古い値が入ることがあるので、承認画面には出さない（中身は variableLines が出す）。
func (i Input) variableCallSource() string {
	if i.callEnd <= i.callOffset || i.callEnd > len(i.RawLine) {
		return ""
	}
	source := i.RawLine[i.callOffset:i.callEnd]
	if !strings.Contains(source, "$") {
		return ""
	}
	return source
}

func unknownLine(shown, reason string) string {
	return shown + " の中身は分かりません（" + reason + "）"
}

// valueLine の但し書きは、すべて「=」より前に置く。「=」より後ろは値だけなので、値の中の文字で
// 但し書きを偽れない。
func (i Input) valueLine(shown, name, value, note string, secrets []string) string {
	notes := []string{}
	if note != "" {
		notes = append(notes, note)
	}
	withNotes := func() string {
		if len(notes) == 0 {
			return shown
		}
		return shown + "（" + strings.Join(notes, "。") + "）"
	}
	if value == "" {
		return withNotes() + " は空です（何も入っていません）"
	}
	if secretVariableName(name) || i.secretVariableValue(value, secrets) {
		return withNotes() + " は秘密の値の可能性があるため表示しません"
	}
	text, escaped, cut := displayValue(value)
	if cut > 0 {
		notes = append(notes, fmt.Sprintf("長いため途中の %d 文字を省略", cut))
	}
	if escaped {
		notes = append(notes, `見えない文字は \ で表示`)
	}
	return withNotes() + " = " + text
}
