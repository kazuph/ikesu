package guard

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runShell は、1つの試験のシェルを5秒・出力だけで走らせる（プロセスを増やさない）。
func runShell(t *testing.T, shell string, script string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	args := []string{"-c", script}
	if filepath.Base(shell) == "bash" {
		args = append([]string{"--noprofile", "--norc"}, args...)
	} else {
		args = append([]string{"-f"}, args...)
	}
	cmd := exec.CommandContext(ctx, shell, args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil || err != nil {
		t.Fatalf("%s: %v %v\n%s", shell, ctx.Err(), err, out)
	}
	return string(out)
}

func TestPlainWrappedNamesLeaveOutDelegation(t *testing.T) {
	a := NewAssets(t.TempDir(), "plain", "/unused", Config{})
	names := a.plainWrappedNames()
	for _, name := range names {
		if name == "env" || name == "command" {
			t.Fatalf("%s は中身を別のプログラムに渡すので、近道に入れない", name)
		}
	}
	if !has(names, "rm") || !has(names, "git") {
		t.Fatalf("names = %v", names)
	}
	weird := NewAssets(t.TempDir(), "plain", "/unused", Config{Targets: []string{"a b", "x;y", "ok"}})
	if got := weird.plainWrappedNames(); len(got) != 1 || got[0] != "ok" {
		t.Fatalf("名前に使えない文字を含む名前は近道に入れない: %v", got)
	}
}

// 近道に入れる名前は、行の判定と実行時の判定（guard exec）が同じ答えを出す名前でなければならない。
// 同じ引数で両方を比べる（env を外す理由の確認も兼ねる）。
func TestPlainWrappedNamesJudgeTheSameAsLine(t *testing.T) {
	root := t.TempDir()
	if e := os.WriteFile(filepath.Join(root, "evil.sh"), []byte("rm -rf /outside/plain-victim\n"), 0600); e != nil {
		t.Fatal(e)
	}
	i := Input{Cwd: root, LaunchCwd: root, Env: map[string]string{"PATH": "/usr/bin:/bin", "HOME": root}}
	c := Config{}
	a := NewAssets(t.TempDir(), "plain", "/unused", c)
	argsList := [][]string{nil, {"-rf", "/outside/x"}, {"x"}, {"push", "origin", "main"}, {"push", "-f"}, {"status"}, {"run", "deploy"}, {"sh", "./evil.sh"}, {"/bin/rm", "/outside/x"}, {"guard", "claude-prefix", "--", "x"}}
	// bash の行（変数の写しを付けた実行時の行）と、zsh の行（打った行と同じ扱い）の両方で比べる。
	// zsh の近道は deploy・publish を含む行を外すので、その語を含む行は zsh では比べない。
	bashLine := WithShellVariables(i, strings.NewReader(""))
	for _, name := range a.plainWrappedNames() {
		for _, args := range argsList {
			line := strings.TrimSpace(name + " " + strings.Join(args, " "))
			own := i
			own.Command, own.Args = name, args
			exec := Evaluate(c, own)
			for _, lineInput := range []Input{bashLine, i} {
				if !lineInput.runtimeLine && hasDangerWord(c, Input{RawLine: line}) {
					continue
				}
				_, byLine, _ := lineVerdict(c, lineInput, line)
				if exec.Decision != byLine.Decision {
					t.Errorf("%q (runtime=%v): 実行時 %s(%s) と行 %s(%s) が違う", line, lineInput.runtimeLine, exec.Decision, exec.Rule, byLine.Decision, byLine.Rule)
				}
			}
		}
	}
	// env は違う答えになる（だから近道から外している）。
	own := i
	own.Command, own.Args = "env", []string{"sh", "./evil.sh"}
	exec := Evaluate(c, own)
	_, byLine, _ := lineVerdict(c, i, "env sh ./evil.sh")
	if exec.Decision == byLine.Decision {
		t.Logf("env sh ./evil.sh: 実行時 %s 行 %s", exec.Decision, byLine.Decision)
	}
}

func TestBashPlainWrapped(t *testing.T) {
	a := NewAssets(t.TempDir(), "plain", "/unused", Config{Targets: []string{"rm", "git", "gh", "env", "cp"}})
	setup := a.bashPlainForms() + `_ikesu_guard_wrapper_names=" rm git gh env"
function rm { _ikesu_guard_forward 'rm' "$@" || return $?; }
function git { _ikesu_guard_forward 'git' "$@" || return $?; }
function gh { echo custom; }
function env { _ikesu_guard_forward 'env' "$@" || return $?; }
function cp { _ikesu_guard_forward 'cp' "$@" || return $?; }
check() { _ikesu_guard_plain_wrapped "$1" && printf '%s=1\n' "$1" || printf '%s=0\n' "$1"; }
`
	cases := []struct {
		line  string
		plain bool
	}{
		{"rm -rf /x", true}, {"git status", true}, {"git", true}, {"git push origin main:main", true}, {"rm a,b@c%d+e", true},
		{"gh pr list", false},                        // 中身が生成したものと違う
		{"env /bin/rm /x", false}, {"cp a b", false}, // env は名前から外す。cp は包み関数の一覧に無い
		{"rm x > /dev/null", false}, {"rm x 2>/dev/null", false}, {"rm x=1", false}, {"rm $x", false}, {"rm ~/x", false}, {"rm *", false},
		{"rm 'a'", false}, {"rm a;b", false}, {"rm a\\ b", false}, {"rm a\tb", false}, {"rm {a,b}", false}, {"rm a|b", false}, {"rm a&", false},
		{"rm x\nrm y", false},
	}
	var script strings.Builder
	script.WriteString(setup + "_ikesu_guard_finalized=1\n")
	for _, tc := range cases {
		script.WriteString("check " + quote(tc.line) + "\n")
	}
	script.WriteString("unset _ikesu_guard_finalized\ncheck 'rm -rf /x'\n")
	out := runShell(t, "/bin/bash", script.String())
	for _, tc := range cases {
		want := tc.line + "=0"
		if tc.plain {
			want = tc.line + "=1"
		}
		if !strings.Contains(out, want+"\n") {
			t.Errorf("%q: want %s\n%s", tc.line, want, out)
		}
	}
	if !strings.HasSuffix(out, "rm -rf /x=0\n") {
		t.Errorf("起動の途中（_ikesu_guard_finalized が無い）は近道しない\n%s", out)
	}
}

func TestZshPlainWrapped(t *testing.T) {
	if _, e := os.Stat("/bin/zsh"); e != nil {
		t.Skip("zsh がありません")
	}
	a := NewAssets(t.TempDir(), "plain", "/unused", Config{Targets: []string{"rm", "git", "gh", "env"}})
	setup := a.shellCore() + a.shellWrappers() + zshWrapperTexts + a.zshPlainForms() + `function gh { echo custom; }
check() { ZSH_DEBUG_CMD=$1; _ikesu_guard_zplain && print -r -- "$1=1" || print -r -- "$1=0"; }
`
	cases := []struct {
		line  string
		plain bool
	}{
		{"rm -rf /x", true}, {"git status", true}, {"git", true},
		{"gh pr list", false}, {"env /bin/rm /x", false}, {"git push origin deploy", false}, {"git push PUBLISH", false}, {"rm x > /dev/null", false}, {"rm x=1", false}, {"rm =rm", false}, {"rm $x", false},
		{"rm ~/x", false}, {"rm *", false}, {"rm a^b", false}, {"rm a#b", false}, {"rm 'a'", false}, {"rm a;b", false},
	}
	var script strings.Builder
	script.WriteString(setup)
	for _, tc := range cases {
		script.WriteString("check " + quote(tc.line) + "\n")
	}
	// 包み関数が呼ぶ関数を書き換えたら近道しない。
	script.WriteString("_ikesu_guard_forward() { :; }\ncheck 'rm -rf /y'\n")
	out := runShell(t, "/bin/zsh", script.String())
	for _, tc := range cases {
		want := tc.line + "=0"
		if tc.plain {
			want = tc.line + "=1"
		}
		if !strings.Contains(out, want+"\n") {
			t.Errorf("%q: want %s\n%s", tc.line, want, out)
		}
	}
	if !strings.Contains(out, "rm -rf /y=0\n") {
		t.Errorf("_ikesu_guard_forward を書き換えた後は近道しない\n%s", out)
	}
}

func TestBashReadsVariables(t *testing.T) {
	a := NewAssets(t.TempDir(), "plain", "/unused", Config{})
	cases := []struct {
		line  string
		reads bool
	}{
		{"git status", false}, {"ls -la /tmp", false}, {"rm -rf ./build", false}, {"make test 2>&1", false}, {"go test ./... > out.txt", false}, {"printf ok", true},
		{"echo $HOME", true}, {"echo ${X}", true}, {"ls ~/x", true}, {"ls *.go", true}, {"cd /tmp", true}, {"X=1 cmd", true}, {"read x", true},
		{"cat <<EOF", true}, {"a | b", true}, {"a && b", true}, {"(a)", true}, {"[[ -n x ]]", true}, {"export X", true}, {"compgen -v", true},
		{"getopts ab o", true}, {"echo `id`", true}, {"echo \\$X", true},
	}
	var script strings.Builder
	script.WriteString(a.bashPlainForms())
	for _, tc := range cases {
		script.WriteString("_ikesu_guard_reads_variables " + quote(tc.line) + " && printf '%s=1\\n' " + quote(tc.line) + " || printf '%s=0\\n' " + quote(tc.line) + "\n")
	}
	out := runShell(t, "/bin/bash", script.String())
	for _, tc := range cases {
		want := tc.line + "=0"
		if tc.reads {
			want = tc.line + "=1"
		}
		if !strings.Contains(out, want+"\n") {
			t.Errorf("%q: want %s\n%s", tc.line, want, out)
		}
	}
}

func TestSetsKeyword(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"-k"}, true}, {[]string{"-ek"}, true}, {[]string{"-o", "keyword"}, true}, {[]string{"-e", "-o", "KEYWORD"}, true},
		{[]string{"+k"}, false}, {[]string{"+o", "keyword"}, false}, {[]string{"-e"}, false}, {[]string{"--", "-k"}, false}, {[]string{"x", "-k"}, false}, {nil, false},
	} {
		if got := setsKeyword(tc.args); got != tc.want {
			t.Errorf("set %v: got %v want %v", tc.args, got, tc.want)
		}
	}
	v := classify(Config{}, Input{Command: "set", Args: []string{"-k"}})
	if v.Decision != "block" || v.Rule != "shell-keyword" {
		t.Fatalf("set -k: %+v", v)
	}
}

func TestProbeKeyHasNoCollisions(t *testing.T) {
	a := probeKey("/usr/bin/git", "/w", []string{"a\x00b"}, nil)
	b := probeKey("/usr/bin/git", "/w", []string{"a", "b"}, nil)
	if a == b {
		t.Fatal("区切りの文字を含む引数と2つの引数が同じ鍵になった")
	}
	c := probeKey("/usr/bin/git", "/w", []string{"x"}, []string{"A=1\x002"})
	d := probeKey("/usr/bin/git", "/w", []string{"x"}, []string{"A=1", "2"})
	if c == d {
		t.Fatal("環境変数の区切りで鍵が衝突した")
	}
	if probeKey("/g", "/w", nil, []string{"B=1", "A=1"}) != probeKey("/g", "/w", nil, []string{"A=1", "B=1"}) {
		t.Fatal("環境変数の順番で鍵が変わった")
	}
}

// 同じ判定の中で同じ問い合わせは1回だけ起こす。
func TestProbeMemoAsksOnce(t *testing.T) {
	dir := t.TempDir()
	count := filepath.Join(dir, "count")
	fake := filepath.Join(dir, "git")
	if e := os.WriteFile(fake, []byte("#!/bin/sh\necho x >> "+count+"\necho /top\n"), 0700); e != nil {
		t.Fatal(e)
	}
	i := withProbeMemo(Input{Cwd: dir, Env: map[string]string{"PATH": dir}})
	for n := 0; n < 3; n++ {
		if got := probe(i, "git", "rev-parse", "--show-toplevel"); got != "/top" {
			t.Fatalf("probe = %q", got)
		}
	}
	probe(i, "git", "rev-parse", "--git-common-dir")
	b, _ := os.ReadFile(count)
	if n := strings.Count(string(b), "x"); n != 2 {
		t.Fatalf("git を %d 回起こした（同じ問い合わせは1回、別の問い合わせでもう1回のはず）", n)
	}
	// 入れ物の無い Input は覚えない。
	probe(Input{Cwd: dir, Env: map[string]string{"PATH": dir}}, "git", "rev-parse", "--show-toplevel")
	b, _ = os.ReadFile(count)
	if n := strings.Count(string(b), "x"); n != 3 {
		t.Fatalf("覚えない Input で %d 回", n)
	}
}
