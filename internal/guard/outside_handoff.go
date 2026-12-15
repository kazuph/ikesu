package guard

import (
	"os"
	"path/filepath"
	"strings"
)

// outsideHandoff は、命令をペインの外（launchd・cron・at・LaunchServices・AppleScript）や、
// シムを通らない exec へ渡して走らせるコマンドかどうかと、その理由（BUG-4、2026-12-14）。
//
// 渡した先はペインの環境（シム・IKESU_GUARD_*）を持たないので、中の命令を guard が判定できない。
// そのため、渡すこと自体を guard-boundary の L3 にする（fail closed）。読むだけの操作
// （launchctl list・crontab -l・at -l など）は対象外。
func outsideHandoff(i Input, cmd string, args []string) string {
	switch cmd {
	case "osascript":
		// do script（Terminal）・do shell script・System Events の keystroke など、どの書き方でも
		// ペインの外で命令を走らせられる。中身を確定できないので、全部聞く。
		return "osascript はペインの外（Terminal・do shell script など）で命令を実行できるため承認が必要です"
	case "launchctl":
		switch arg(args, 0) {
		case "submit", "load", "bootstrap", "kickstart", "start", "asuser", "bsexec", "enable":
			return "launchctl " + arg(args, 0) + " は launchd に命令を渡してペインの外で実行するため承認が必要です"
		}
	case "at":
		switch arg(args, 0) {
		case "-l", "-r", "-d", "-c":
			return ""
		}
		return "at は命令をペインの外（atrun）で後から実行するため承認が必要です"
	case "batch":
		return "batch は命令をペインの外（atrun）で後から実行するため承認が必要です"
	case "crontab":
		if len(args) == 1 && args[0] == "-l" {
			return ""
		}
		return "crontab の変更は命令をペインの外（cron）で実行するため承認が必要です"
	case "ssh", "slogin", "autossh", "mosh":
		// ほかの機械（自分の機械も）で guard の確認へ回答させない（BUG-2。サーバーも端末の無い
		// 回答を断るが、ssh -t は端末を持つため、行の段階でも止める）。
		var words []string
		for _, a := range args {
			words = append(words, strings.Fields(a)...)
		}
		for n := 0; n+1 < len(words); n++ {
			if words[n] == "decision" && words[n+1] == "answer" {
				return "ssh で guard の確認へ回答することはできません。回答は ikesu の画面・判断待ちパネル・Slack・Android から行ってください"
			}
		}
		if guardApproverChange(words) {
			return "ssh で guard の承認の署名鍵（guard approver）を作る・信頼する・外す操作には承認が必要です"
		}
	case "open":
		if openRunsProgram(i, args) {
			return "open でアプリ・実行ファイル・スクリプトを開くと、ペインの外（LaunchServices）で実行されるため承認が必要です"
		}
	case "tmux":
		if !tmuxReadOnly(args) {
			return "tmux のセッション・ウィンドウ・コマンドは、ペインの外（tmux のサーバー）で命令を実行できるため承認が必要です"
		}
	case "screen":
		if !screenReadOnly(args) {
			return "screen のセッションは、ペインの外（screen のサーバー）で命令を実行できるため承認が必要です"
		}
	case "script":
		if scriptRunsCommand(args) {
			return "script は命令を新しいセッションと端末で実行するため承認が必要です"
		}
	}
	if interpreterInlineExec(cmd, args) {
		return cmd + " のその場のプログラムがコマンドを起動するため、シムを通らない実行を確定できません"
	}
	return ""
}

// openSafeSchemes は、open に渡しても手元でプログラムを走らせない URL の scheme。
var openSafeSchemes = map[string]bool{"http": true, "https": true, "mailto": true}

// openRunsAs は、open で開くと実行される（またはアプリを起動する）拡張子。
var openRunsAs = map[string]bool{
	".app": true, ".command": true, ".tool": true, ".terminal": true, ".workflow": true, ".scpt": true,
	".scptd": true, ".applescript": true, ".sh": true, ".zsh": true, ".bash": true, ".csh": true,
	".pkg": true, ".mpkg": true, ".prefpane": true, ".action": true, ".jar": true, ".py": true,
	".pl": true, ".rb": true, ".js": true, ".fileloc": true, ".inetloc": true, ".webloc": true,
}

// openRunsProgram は、open の引数がアプリ・実行ファイル・スクリプトを開くか。分からないものは
// 開くと見なす。
func openRunsProgram(i Input, args []string) bool {
	if i.Unresolved {
		return true
	}
	var operands []string
	for n := 0; n < len(args); n++ {
		a := args[n]
		switch {
		case a == "--args", a == "-a", a == "-b", strings.HasPrefix(a, "--args"):
			// アプリを名指しで起動する・アプリへ引数を渡す。
			return true
		case a == "--":
			operands = append(operands, args[n+1:]...)
			n = len(args)
		case a == "--stdin" || a == "--stdout" || a == "--stderr" || a == "--env" || a == "-i" || a == "-o" || a == "--env=":
			return true
		case strings.HasPrefix(a, "-"):
			// -R・-g・-n・-F・-W・-e・-t・-f・-j・-h・-s などは、開く対象を変えない。
			// -h（ヘッダーを探す）・-s（SDK）は値をとる。
			if a == "-s" && n+1 < len(args) {
				n++
			}
		default:
			operands = append(operands, a)
		}
	}
	for _, p := range operands {
		if scheme, _, ok := strings.Cut(p, ":"); ok && validScheme(scheme) && !strings.HasPrefix(p, "/") {
			if !openSafeSchemes[strings.ToLower(scheme)] {
				return true
			}
			continue
		}
		if openRunsPath(i, p) {
			return true
		}
	}
	return false
}

func validScheme(s string) bool {
	if len(s) < 2 {
		// C:… のような1文字はパスとして扱う。
		return false
	}
	for n, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || n > 0 && (r >= '0' && r <= '9' || r == '+' || r == '-' || r == '.') {
			continue
		}
		return false
	}
	return true
}

func openRunsPath(i Input, p string) bool {
	clean := strings.TrimRight(p, "/")
	if openRunsAs[strings.ToLower(filepath.Ext(clean))] {
		return true
	}
	path := clean
	if !filepath.IsAbs(path) {
		if strings.HasPrefix(path, "~") || i.Cwd == "" {
			return true
		}
		path = filepath.Join(i.Cwd, path)
	}
	fi, err := os.Stat(path)
	if err != nil {
		// 無いものは開けない（open は失敗する）。
		return false
	}
	if fi.IsDir() {
		// バンドル（Contents/MacOS を持つフォルダ）はアプリとして起動される。
		_, err := os.Stat(filepath.Join(path, "Contents", "MacOS"))
		return err == nil
	}
	return fi.Mode()&0o111 != 0
}

// inlineSpawnWords は、その場のプログラム（-c・-e など）がほかのプログラムを起動する書き方。
// 絶対パスで exec するとシムを通らないため、起動の書き方があれば聞く（中身の宛先は確定しない）。
var inlineSpawnWords = []string{
	"exec", "spawn", "system", "popen", "subprocess", "child_process", "fork", "ctypes", "cffi",
	"open3", "deno.command", "bun.$", "$`", "posix",
}

// tmuxReadOnly は、tmux の引数が一覧・表示だけのコマンドか（2026-12-14 レビュー）。tmux は
// 切り離したセッション（new -d）・send-keys・run-shell・書式の #() などで、ペインの外の tmux の
// サーバーに命令を走らせられる。コマンドの略記（一意な前置き）や ; でつないだ列もあるので、
// 読むだけと確かめられた形のほかは全部聞く。
func tmuxReadOnly(args []string) bool {
	for _, a := range args {
		if strings.Contains(a, "#(") || strings.Contains(a, ";") {
			return false
		}
	}
	n := 0
	for ; n < len(args); n++ {
		a := args[n]
		if a == "--" {
			n++
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		if a == "-V" {
			return true
		}
		// -c は命令を走らせる。値をとる -f・-L・-S・-T は、くっつけても離してもよい。
		for k := 1; k < len(a); k++ {
			switch a[k] {
			case 'c':
				return false
			case 'f', 'L', 'S', 'T':
				if k == len(a)-1 {
					n++
				}
				k = len(a)
			case '2', 'C', 'D', 'l', 'N', 'u', 'v':
			default:
				return false
			}
		}
	}
	switch arg(args, n) {
	case "list-sessions", "ls", "list-windows", "lsw", "list-panes", "lsp", "list-clients", "lsc",
		"list-buffers", "lsb", "list-commands", "lscm", "list-keys", "lsk", "has-session", "has",
		"show-options", "show", "show-window-options", "showw", "show-environment", "showenv",
		"show-messages", "showmsgs", "show-hooks", "capture-pane", "capturep", "show-buffer", "showb":
		return true
	}
	return false
}

// screenReadOnly は、screen の引数がセッションの一覧・版の表示だけか。それ以外（新しいセッション・
// -dm・-X で命令を送る・つなぐ）は、ペインの外の screen のサーバーで命令を走らせられる。
func screenReadOnly(args []string) bool {
	switch arg(args, 0) {
	case "-ls", "-list", "--list", "-v", "-version", "--version", "-h", "-help", "--help":
		for _, a := range args[1:] {
			if strings.HasPrefix(a, "-") {
				return false
			}
		}
		return true
	}
	return false
}

// scriptRunsCommand は、script（端末の記録）が命令を新しいセッションと端末で走らせるか。BSD の
// script はファイルの後ろの命令を、util-linux の script は -c の命令を走らせる。
func scriptRunsCommand(args []string) bool {
	operands := 0
	for n := 0; n < len(args); n++ {
		a := args[n]
		switch {
		case a == "--":
			operands += len(args) - n - 1
			n = len(args)
		case a == "--command" || strings.HasPrefix(a, "--command="):
			return true
		case strings.HasPrefix(a, "--"):
			// --log-io=file などの値つき、--timing file など値を離したものもある。値は数えない。
			if !strings.Contains(a, "=") && n+1 < len(args) && has([]string{"--echo", "--log-in", "--log-out", "--log-io", "--log-timing", "--logging-format", "--output-limit", "--timing"}, a) {
				n++
			}
		case strings.HasPrefix(a, "-") && a != "-":
			for k := 1; k < len(a); k++ {
				switch a[k] {
				case 'c':
					return true
				case 't', 'T', 'E', 'I', 'O', 'B', 'm', 'o':
					// 値をとる。くっついていなければ次の引数。
					if k == len(a)-1 && n+1 < len(args) {
						n++
					}
					k = len(a)
				}
			}
		default:
			operands++
		}
	}
	return operands >= 2
}

// interpreterInlineProgram は、インタプリタの引数 a（短いオプションの束）がその場のプログラムを
// 指定するなら、そのプログラム（くっついていればその値、なければ next）と true を返す。
// `python3 -Sc "…"`・`python3 -c'…'`・`perl -wle'…'`・`node -pe '…'` のような書き方を読む
// （2026-12-14 レビュー）。値をとるオプション（python の -W・-X、perl の -I・-M など）の値は、
// プログラムと見なさない。
func interpreterInlineProgram(cmd, a, next string) (string, bool) {
	if !strings.HasPrefix(a, "-") || strings.HasPrefix(a, "--") || len(a) < 2 {
		return "", false
	}
	var program, value, digits string
	switch {
	case cmd == "python" || cmd == "python2" || cmd == "python3" || strings.HasPrefix(cmd, "python3."):
		program, value = "c", "WXm"
	case cmd == "perl":
		program, value, digits = "eE", "IMmFixdDC", "l0"
	case cmd == "ruby":
		program, value, digits = "e", "IrECFxKT", "W0"
	case cmd == "node" || cmd == "bun":
		program, value = "ep", "rC"
	default:
		return "", false
	}
	for k := 1; k < len(a); k++ {
		c := a[k]
		switch {
		case strings.IndexByte(program, c) >= 0:
			rest := a[k+1:]
			if rest == "" || (cmd == "node" || cmd == "bun") && strings.Trim(rest, program) == "" {
				// node -pe: 続く文字もプログラムの指定で、プログラムは次の引数。
				return next, true
			}
			return rest, true
		case strings.IndexByte(value, c) >= 0:
			return "", false
		case strings.IndexByte(digits, c) >= 0:
			for k+1 < len(a) && (a[k+1] >= '0' && a[k+1] <= '9' || c == '0' && (a[k+1] == 'x' || a[k+1] >= 'a' && a[k+1] <= 'f' || a[k+1] >= 'A' && a[k+1] <= 'F')) {
				k++
			}
		}
	}
	return "", false
}

// interpreterInlineExec は、シェル以外のインタプリタのその場のプログラムが、ほかのプログラムを
// 起動しうるか。
func interpreterInlineExec(cmd string, args []string) bool {
	switch cmd {
	case "python", "python2", "python3", "perl", "ruby", "node", "bun", "deno":
	default:
		if !strings.HasPrefix(cmd, "python3.") {
			return false
		}
	}
	for n := 0; n < len(args); n++ {
		a := args[n]
		var program string
		switch {
		case a == "-c" || a == "-e" || a == "--eval" || a == "-p" || a == "--print" || cmd == "deno" && a == "eval":
			if n+1 < len(args) {
				program = args[n+1]
			}
		case strings.HasPrefix(a, "--eval=") || strings.HasPrefix(a, "--print="):
			_, program, _ = strings.Cut(a, "=")
		case cmd == "perl" && strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], "eE"):
			// くっついた値（-e'…'・-wle'…'）も、次の引数も、どちらもプログラムと見なす。
			if inline, ok := interpreterInlineProgram(cmd, a, ""); ok {
				program = inline
			}
			if n+1 < len(args) {
				program += "\n" + args[n+1]
			}
		default:
			next := ""
			if n+1 < len(args) {
				next = args[n+1]
			}
			inline, ok := interpreterInlineProgram(cmd, a, next)
			if !ok {
				continue
			}
			program = inline
		}
		low := strings.ToLower(program)
		if (cmd == "perl" || cmd == "ruby") && (strings.Contains(low, "`") || strings.Contains(low, "%x") || strings.Contains(low, "qx")) {
			return true
		}
		for _, w := range inlineSpawnWords {
			if strings.Contains(low, w) {
				return true
			}
		}
	}
	return false
}
