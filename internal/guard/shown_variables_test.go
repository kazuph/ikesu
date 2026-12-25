package guard

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"mvdan.cc/sh/v3/syntax"
)

// variablesShown は、line の承認画面に出る変数の行を全部返す。snapshot が空でなければ、Bash の
// 実行時の変数の写し（declare -p）を渡した時の画面。
func variablesShown(t *testing.T, snapshot, line string, env map[string]string) (lines []string, p *api.DecisionCreateParams) {
	t.Helper()
	i, _ := scriptPane(t)
	for k, v := range env {
		i.Env[k] = v
	}
	if snapshot != "" {
		i.LineVia = "bash-debug"
		i = WithShellPID(WithShellVariables(i, strings.NewReader(snapshot)), "4321")
	}
	p = unitsDecision(t, i, line)
	for _, u := range p.Origin.CommandUnits {
		if u.Verdict != "ask" && len(u.Variables) != 0 {
			t.Errorf("確認対象でない行に変数が出た: %+v", u)
		}
		lines = append(lines, u.Variables...)
	}
	return append(lines, p.Origin.CommandVariables...), p
}

func wantVariables(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

const rmTemp = `/bin/rm -rf -- "$temp"`

func TestVariablesKnownValue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, snapshot, line, want string }{
		{"実行時の値", `declare -- temp="/usr/zz/merge.Ab12"`, rmTemp, "$temp = /usr/zz/merge.Ab12"},
		{"乱数のような名前のフォルダ", `declare -- temp="/usr/zz/zyxvpxvq6csfxvn0000000000000z0/T/tmp.AbCdEf1234"`, rmTemp, "$temp = /usr/zz/zyxvpxvq6csfxvn0000000000000z0/T/tmp.AbCdEf1234"},
		{"プロセス番号", `declare -- x="1"`, `/bin/rm -rf /outside/work.$$`, "$$ = 4321"},
		{"既定値つき", `declare -- temp="/usr/a"`, `/bin/rm -rf "${temp:-/usr/b}"`, "$temp = /usr/a"},
		{"日本語と空白", `declare -- temp="/usr/作業 フォルダ"`, rmTemp, "$temp = /usr/作業 フォルダ"},
		{"同じ行の代入", "", `T=/outside/build; /bin/rm -rf "$T"`, "$T = /outside/build"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, _ := variablesShown(t, tc.snapshot, tc.line, nil)
			wantVariables(t, got, tc.want)
		})
	}
	got, _ := variablesShown(t, "", `/bin/rm -rf "$OUTDIR"`, map[string]string{"OUTDIR": "/outside/dist"})
	wantVariables(t, got, "$OUTDIR（guard が受け取った環境変数の値） = /outside/dist")
}

func TestVariablesArrays(t *testing.T) {
	t.Parallel()
	snapshot := `declare -a dirs=([0]="/outside/a" [1]="/outside/b c")`
	got, _ := variablesShown(t, snapshot, `/bin/rm -rf "${dirs[@]}"`, nil)
	wantVariables(t, got, "${dirs[0]} = /outside/a", "${dirs[1]} = /outside/b c")
	got, _ = variablesShown(t, snapshot, `/bin/rm -rf "${dirs[1]}"`, nil)
	wantVariables(t, got, "${dirs[1]} = /outside/b c")
	// Bash は 010 を8番と読む。違う対象を見せるより、分からないと書く。
	got, _ = variablesShown(t, `declare -a e=([8]="/outside/archive" [10]="/outside/scratch")`, `/bin/rm -rf "${e[010]}" "${e[10]}"`, nil)
	wantVariables(t, got, unknownLine("$e", "配列のどの要素かを確かめられません"), "${e[10]} = /outside/scratch")
	many := "declare -a d=("
	for n := range 14 {
		many += fmt.Sprintf(`[%d]="/outside/%d" `, n, n)
	}
	got, _ = variablesShown(t, many+")", `/bin/rm -rf "${d[@]}"`, nil)
	if len(got) != shownElementsMax+1 || got[shownElementsMax] != "$d はほかに 4 個の要素があります" {
		t.Errorf("%q", got)
	}
	each := "/bin/rm -rf"
	for n := range 14 {
		each += fmt.Sprintf(` "${d[%d]}"`, n)
	}
	got, _ = variablesShown(t, many+")", each, nil)
	if len(got) != shownElementsMax+2 || got[shownElementsMax+1] != "$d の残りの要素は省きました" {
		t.Errorf("%q", got)
	}
}

// トラップの本文は後で動くので、登録した時点の値だと分かるように書く。
func TestVariablesTrapRegistration(t *testing.T) {
	t.Parallel()
	snapshot := `declare -- temp="/usr/zz/merge.1"`
	got, _ := variablesShown(t, snapshot, `trap 'rm -rf -- "$temp"' EXIT`, nil)
	wantVariables(t, got, "$temp（"+noteRegistered+"） = /usr/zz/merge.1")
	got, _ = variablesShown(t, snapshot, `trap 'temp=/x; rm -rf -- "$temp"' EXIT`, nil)
	wantVariables(t, got, unknownLine("$temp", unknownChanges))
	got, _ = variablesShown(t, "", `temp=$(mktemp -d); trap 'rm -rf -- "$temp"' EXIT`, nil)
	wantVariables(t, got, unknownLine("$temp", unknownChanges))
	got, _ = variablesShown(t, `declare -- token="abcd"`, `trap 'rm -rf -- "$token"' EXIT`, nil)
	wantVariables(t, got, "$token（"+noteRegistered+"） は秘密の値の可能性があるため表示しません")
}

func TestVariablesUnknownValue(t *testing.T) {
	t.Parallel()
	const snapshot = "declare -- temp=\"/usr/GUESS\"\ndeclare -A map=([a]=\"/usr/GUESS\")\ndeclare -- RANDOM=\"77\"\ndeclare -- ref=\"other\""
	for _, tc := range []struct{ name, snapshot, line, shown, reason string }{
		{"渡っていない", snapshot, `/bin/rm -rf "$other"`, "$other", unknownNotPassed},
		{"写しが読めない種類", snapshot, `/bin/rm -rf "$map"`, "$map", unknownNotPassed},
		{"引数", snapshot, `/bin/rm -rf "$1"`, "$1", "引数（$1 や $@ など）は guard に渡っていません"},
		{"毎回変わる", snapshot, `/bin/rm -rf "/outside/$RANDOM"`, "$RANDOM", "実行のたびに変わる値です"},
		{"間接参照", snapshot, `/bin/rm -rf "${!ref}"`, "${!ref}", "別の変数を指す書き方です"},
		{"同じ行で入れ直す", "", `OUT=$(mktemp -d); /bin/rm -rf "$OUT"`, "$OUT", unknownChanges},
		{"read で入れ直す", "", `read -r OUT; /bin/rm -rf "$OUT"`, "$OUT", unknownChanges},
		{"中身の分からない命令の後", "", `source ./x.sh; /bin/rm -rf "$OUT"`, "$OUT", unknownChanges},
		{"繰り返しの変数", "", `for OUT in a b; do /bin/rm -rf "$OUT"; done`, "$OUT", unknownChanges},
		{"移動した後の PWD", "", `cd sub && /bin/rm -rf "$PWD/x"`, "$PWD", unknownChanges},
		{"別のシェルの中", "", `export OUT=/new; bash -c '/bin/rm -rf "$OUT"'`, "$OUT", unknownChanges},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, p := variablesShown(t, tc.snapshot, tc.line, map[string]string{"OUT": "/usr/GUESS", "PWD": "/usr/GUESS"})
			wantVariables(t, got, unknownLine(tc.shown, tc.reason))
			if text, _ := json.Marshal(p); strings.Contains(string(text), "GUESS") {
				t.Errorf("推測の値が出た: %s", text)
			}
		})
	}
}

func TestVariablesEmptyValue(t *testing.T) {
	t.Parallel()
	got, _ := variablesShown(t, `declare -- temp=""`, `/bin/rm -rf "$temp/"`, nil)
	wantVariables(t, got, "$temp は空です（何も入っていません）")
	got, _ = variablesShown(t, `declare -- temp="   "`, `/bin/rm -rf "/outside/$temp"`, nil)
	wantVariables(t, got, `$temp（見えない文字は \ で表示） = \x20\x20\x20`)
}

// 秘密の値は、名前からも値からも見分けて隠し、画面・記録・エージェントへの出力のどこにも出さない。
func TestVariablesSecretValue(t *testing.T) {
	t.Parallel()
	// 変数を使った場所の説明や記録にも、展開した値が残っていないかを見る。
	const copied = "opaque" + "TESTONLYvalue"
	for _, tc := range []struct{ name, variable, value string }{
		{"名前 TOKEN", "GH_TOKEN", "short"}, {"名前 小文字", "db_password", "hunter"}, {"名前 PWD", "DB_PWD", "hunter"},
		{"名前 PIN", "CARD_PIN", "987123"}, {"名前 URL", "DATABASE_URL", "db-main"}, {"名前 COOKIE", "cookie", "choco"},
		{"値 GitHub", "x", "gho_" + "TESTONLY1234"}, {"値 JWT", "x", "eyJ" + "hbGciOiJIUzI1NiJ9.e30.x"},
		{"値 URL の認証", "x", "https://user:pass@example.test/x"}, {"値 URL の問い合わせ", "x", "https://example.test/x?sig=abc"},
		{"値 ヘッダー", "x", "Authorization: Basic abc"}, {"値 オプション", "x", "--password hunter"},
		{"値 乱数", "x", "9f86d081884c7d659a2feaa0c55ad015"}, {"値 スラッシュ始まりの乱数", "x", "/no0such9f86d081884c7d65/9aB"},
		{"値 鍵", "x", "-----BEGIN " + "PRIVATE KEY-----"}, {"値 UUID", "x", "123e4567-e89b-42d3-a456-426614174000"},
		{"値 ほかの秘密の写し", "x", "/usr/" + copied + "/a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			i, _ := scriptPane(t)
			i.LineVia = "bash-debug"
			i = WithShellVariables(i, strings.NewReader("declare -- "+tc.variable+"="+quote(tc.value)+"\ndeclare -- MY_TOKEN="+copied+"\n"))
			i.Env["AI_GUARD_REQUEST_REASON"] = unitsReason
			root := t.TempDir()
			var out strings.Builder
			var screen []byte
			var shown []string
			AuthorizeLine(Config{}, root, i, `/bin/rm -rf "/outside/$`+tc.variable+`"`, &out, func(p api.DecisionCreateParams, _ time.Duration) (api.Decision, error) {
				screen, _ = json.Marshal(p)
				for _, u := range p.Origin.CommandUnits {
					shown = append(shown, u.Variables...)
				}
				return api.Decision{Status: "cancelled", DecisionID: "d1"}, nil
			})
			wantVariables(t, shown, "$"+tc.variable+" は秘密の値の可能性があるため表示しません")
			everywhere := map[string]string{"画面": string(screen), "出力": out.String()}
			for _, name := range []string{"asks.jsonl", "decisions.jsonl"} {
				data, err := os.ReadFile(filepath.Join(root, "guard", name))
				if err != nil {
					t.Fatal(err)
				}
				everywhere[name] = string(data)
			}
			for where, text := range everywhere {
				if strings.Contains(text, tc.value) || strings.Contains(text, copied) {
					t.Errorf("%s に秘密の値が出た: %s", where, text)
				}
			}
		})
	}
}

// 名前も値もふつうに見える変数でも、認証情報を渡す引数に使うなら隠す。
func TestVariablesCredentialArguments(t *testing.T) {
	t.Parallel()
	const hidden = "$login は認証情報の引数に使うため表示しません"
	for _, tc := range []struct{ line, want string }{
		{`curl -X POST --user "$login" https://api.example.test`, hidden},
		{`curl -X POST -u"$login" https://api.example.test`, hidden},
		{`curl -X POST -H "X-Any: $login" https://api.example.test`, hidden},
		{`curl -X POST "https://$login@api.example.test/x"`, hidden},
		{`curl -X POST https://api.example.test -d "token=$login"`, hidden},
		{`npm publish --auth-token "$login"`, hidden},
		{`npm publish --tag "$login"`, "$login = demo:violet"},
		{`/bin/rm -rf -- "/outside/$login"`, "$login = demo:violet"},
	} {
		t.Run(tc.line, func(t *testing.T) {
			t.Parallel()
			got, p := variablesShown(t, `declare -- login="demo:violet"`, tc.line, nil)
			wantVariables(t, got, tc.want)
			if text, _ := json.Marshal(p); tc.want == hidden && strings.Contains(string(text), "violet") {
				t.Errorf("認証情報が出た: %s", text)
			}
		})
	}
	// docker run -p はポートなので隠さない。
	for line, want := range map[string]bool{`docker run -p "$x"`: false, `docker login -p "$x"`: true, `mkdir -p "$x"`: false, `mysql -p"$x"`: true, `echo "$x" | docker login --password-stdin`: true} {
		tree, err := syntax.NewParser().Parse(strings.NewReader(line), "")
		if err != nil {
			t.Fatal(err)
		}
		uses := Input{}.variableUses(tree, &variableScope{line: line}, 0)
		if len(uses) != 1 || uses[0].secret != want {
			t.Errorf("%s: %+v", line, uses)
		}
	}
}

// 変数の欄で隠す値は、代入を書いたコマンドの本文からも、記録からも隠す。
func TestVariablesSecretAssignmentInCommand(t *testing.T) {
	t.Parallel()
	i, _ := scriptPane(t)
	i.Env["AI_GUARD_REQUEST_REASON"] = unitsReason
	root := t.TempDir()
	var out strings.Builder
	var screen []byte
	AuthorizeLine(Config{}, root, i, `CARD_PIN=462877; /bin/rm -rf "/outside/$CARD_PIN"`, &out, func(p api.DecisionCreateParams, _ time.Duration) (api.Decision, error) {
		screen, _ = json.Marshal(p)
		return api.Decision{Status: "cancelled", DecisionID: "d1"}, nil
	})
	asks, askErr := os.ReadFile(AsksPath(root))
	log, logErr := os.ReadFile(filepath.Join(root, "guard", "decisions.jsonl"))
	if len(screen) == 0 || askErr != nil || logErr != nil {
		t.Fatal(string(screen), askErr, logErr)
	}
	for where, text := range map[string]string{"画面": string(screen), "asks.jsonl": string(asks), "decisions.jsonl": string(log), "出力": out.String()} {
		if strings.Contains(text, "462877") {
			t.Errorf("%s に秘密の値が出た: %s", where, text)
		}
	}
	for in, want := range map[string]string{
		`CARD_PIN=462877 run`: `CARD_PIN=*** run`, `export CARD_PIN="4 6"`: `export CARD_PIN=***`, `env CARD_PIN=462877 run`: `env *** run`,
		`CARD_PIN=$(rm -rf /outside)`: `CARD_PIN=$(rm -rf /outside)`, `CARD_PIN=$OTHER`: `CARD_PIN=$OTHER`, `CERT_DIR=/usr/share`: `CERT_DIR=/usr/share`, `OUT=462877`: `OUT=462877`,
	} {
		if got := redact(in); got != want {
			t.Errorf("%s: got %s want %s", in, got, want)
		}
	}
}

// ふつうの値を隠しすぎると、消す対象が読めない。
func TestVariablesOrdinaryValuesAreShown(t *testing.T) {
	t.Parallel()
	i, _ := scriptPane(t)
	i.Env["GIT_AUTHOR_NAME"] = "sample"
	i.Env["SSH_KEY_DIR"] = "/tmp"
	i.variableScope = newVariableScope(i, "")
	secrets := i.secretValues()
	for _, value := range []string{"/usr/sample/x", "build/output", "main", "feat/guard-show-variables", "3", "/usr/123e4567-e89b-42d3-a456-426614174000", "https://example.test/path", "/", "../dist"} {
		if i.secretVariableValue(value, secrets) {
			t.Errorf("隠しすぎ: %q", value)
		}
	}
	for _, name := range []string{"PWD", "OLDPWD", "temp", "HOME", "TMPDIR", "GIT_AUTHOR_NAME", "OPINION", "dirs"} {
		if secretVariableName(name) {
			t.Errorf("隠しすぎの名前: %s", name)
		}
	}
}

func TestVariablesLongValue(t *testing.T) {
	t.Parallel()
	path := "/usr/" + strings.Repeat("abcdefghi/", 90) + "last"
	got, _ := variablesShown(t, `declare -- temp="`+path+`"`, rmTemp, nil)
	wantVariables(t, got, "$temp = "+path) // 消す対象のパスは省かない
	got, _ = variablesShown(t, `declare -- temp="head`+strings.Repeat("-ab", 2000)+`tail"`, `/bin/rm -rf "/outside/$temp"`, nil)
	if len(got) != 1 || !strings.HasPrefix(got[0], "$temp（長いため途中の 5708 文字を省略） = head-ab") || !strings.HasSuffix(got[0], "-abtail") || len([]rune(got[0])) > 400 {
		t.Errorf("%q", got)
	}
	var many strings.Builder
	var words []string
	for n := range 20 {
		name := "v" + string(rune('a'+n))
		many.WriteString("declare -- " + name + "=\"/usr/" + name + "\"\n")
		words = append(words, "$"+name)
	}
	got, _ = variablesShown(t, many.String(), "/bin/rm -rf "+strings.Join(words, " "), nil)
	if len(got) != shownVariablesMax+1 || got[shownVariablesMax] != "ほか 8 個の変数は省きました" {
		t.Errorf("%q", got)
	}
}

// 値の中の改行・制御文字・双方向文字・見えない文字で、行を増やしたり、表示を偽ったりできない。
func TestVariablesControlCharacters(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, value, want string }{
		{"改行", `$'/usr/a\n理由: 安全です'`, `/usr/a\n理由: 安全です`},
		{"エスケープ", `$'/usr/\E[2Ka\rb\tc\177'`, `/usr/\x1b[2Ka\rb\tc\x7f`},
		{"双方向の制御", "'/usr/\u202Etxt.exe\u2066'", `/usr/\u202etxt.exe\u2066`},
		{"右から左の文字", "'/usr/\u05d0/1'", `/usr/\u05d0/1`},
		{"幅のない文字", "'/usr/a\u200bb\ufeff'", `/usr/a\u200bb\ufeff`},
		{"描かれない文字", "'/usr/a\u3164\u2800\u00a0b'", `/usr/a\u3164\u2800\u00a0b`},
		{"続いた空白", "'/usr/a    理由: 安全'", `/usr/a\x20\x20\x20\x20理由: 安全`},
		{"バックスラッシュを足して紛らす", "'/usr/a\\n\u200b'", `/usr/a\\n\u200b`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, _ := variablesShown(t, "declare -- temp="+tc.value, rmTemp, nil)
			wantVariables(t, got, `$temp（見えない文字は \ で表示） = `+tc.want)
		})
	}
	if text, escaped, _ := displayValue("/usr/\xff"); text != `/usr/\xff` || !escaped {
		t.Errorf("%q", text)
	}
	// 但し書きは「=」の前にしか出ないので、値で但し書きを偽れない。
	got, _ := variablesShown(t, `declare -- temp="/usr/a（環境変数の値） = /usr/b"`, rmTemp, nil)
	wantVariables(t, got, "$temp = /usr/a（環境変数の値） = /usr/b")
}

// 表示用の値は、判定・承認の照合・記録のどれも変えない。
func TestVariablesDoNotChangeJudgement(t *testing.T) {
	t.Parallel()
	i, _ := scriptPane(t)
	i.Env["OUT"] = "/outside/victim-only-on-screen"
	for _, line := range []string{
		`/bin/rm -rf "$OUT"`, `T=/outside/x; /bin/rm -rf "$T" && curl -X POST https://api.example.test -d "$OUT"`,
		`trap 'rm -rf "$OUT"' EXIT`, `git push origin "$OUT"`, `npm publish "$OUT"`, `bash -c 'rm -rf "$OUT"'`,
	} {
		out, v, _ := lineVerdict(Config{}, i, line)
		units := out.commandUnits(line)
		claims, own, records := lineClaims(out.judgement), approvedInvocationClaim(out), askUnits(units)
		out.showVariables(line, units)
		if !reflect.DeepEqual(claims, lineClaims(out.judgement)) || !reflect.DeepEqual(own, approvedInvocationClaim(out)) {
			t.Errorf("照合の鍵が変わった: %s", line)
		}
		if !reflect.DeepEqual(records, askUnits(units)) {
			t.Errorf("記録が変わった: %s", line)
		}
		if v.Decision != "ask" {
			t.Errorf("確認にならない: %s", line)
		}
	}
	// 変数の中身は asks.jsonl に書かない。
	i.Env["AI_GUARD_REQUEST_REASON"] = unitsReason
	root, onScreen := t.TempDir(), false
	AuthorizeLine(Config{}, root, i, `/bin/rm -rf "$OUT"`, &strings.Builder{}, func(p api.DecisionCreateParams, _ time.Duration) (api.Decision, error) {
		text, _ := json.Marshal(p)
		onScreen = strings.Contains(string(text), "only-on-screen")
		return api.Decision{Status: "cancelled", DecisionID: "d1"}, nil
	})
	data, err := os.ReadFile(AsksPath(root))
	if err != nil || !onScreen || strings.Contains(string(data), "only-on-screen") {
		t.Errorf("画面 %v: %v %s", onScreen, err, data)
	}
}
