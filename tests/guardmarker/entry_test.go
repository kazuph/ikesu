package guardmarker

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kazuph/ikesu/internal/guard"
)

// Exercise the actual CLI and generated shell entries against an isolated
// server. The many real Bash/Zsh invocations can exceed five seconds.
func TestPinnedGuardEntryPoints(t *testing.T) {
	t.Parallel()
	hostHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	workdir, err := os.MkdirTemp(hostHome, ".ikesu-guard-cwd-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(workdir) })
	binary := fixtureBinary
	cases := []struct{ name, code string }{
		{"plain", `rm "$1"`},
		{"marker-empty", `IKESU_GUARD_MARKER= rm "$1"`},
		{"marker-other", `IKESU_GUARD_MARKER="$HOME/other.json" rm "$1"`},
		{"marker-missing", `IKESU_GUARD_MARKER=/missing-marker rm "$1"`},
		{"socket-empty", `IKESU_SOCKET_PATH= rm "$1"`},
		{"socket-other", `IKESU_SOCKET_PATH=/missing.sock rm "$1"`},
		{"pane-other", `IKESU_PANE_ID=p2 rm "$1"`},
		{"unset-marker", `/usr/bin/env -u IKESU_GUARD_MARKER rm "$1"`},
		{"unset-pane", `/usr/bin/env -u IKESU_PANE_ID rm "$1"`},
		{"unset-socket", `/usr/bin/env -u IKESU_SOCKET_PATH rm "$1"`},
		{"export-empty", `export IKESU_GUARD_MARKER=; rm "$1"`},
		{"sh", `/bin/sh -c 'rm "$1"' nested "$1"`},
		{"bash", `/bin/bash -c 'rm "$1"' nested "$1"`},
		{"zsh", `/bin/zsh -c 'rm "$1"' nested "$1"`},
		{"command", `command rm "$1"`},
	}
	for _, shell := range []string{"/bin/bash", "/bin/zsh"} {
		for _, tc := range cases {
			t.Run(filepath.Base(shell)+"/"+tc.name, func(t *testing.T) {
				a, env, target := newEntry(t, binary)
				if e := a.Sync("codex"); e != nil {
					t.Fatal(e)
				}
				c := exec.Command(shell, "-c", tc.code, "test", target)
				c.Env = env
				c.Dir = workdir
				b, e := c.CombinedOutput()
				if e == nil || !strings.Contains(string(b), "なぜ実行したいかを書いた申請文が必要") {
					t.Fatal(e, string(b))
				}
				if _, e = os.Stat(target); e != nil {
					t.Fatal("target removed", e)
				}
				records, e := os.ReadFile(filepath.Join(a.Root, "guard", "decisions.jsonl"))
				if e != nil || !strings.Contains(string(records), `"rule":"rm-paths"`) {
					t.Fatal(e, string(records))
				}
			})
		}
		for _, state := range []string{"ordinary", "missing", "malformed", "mismatch"} {
			t.Run(filepath.Base(shell)+"/"+state, func(t *testing.T) {
				a, env, target := newEntry(t, binary)
				if state != "ordinary" {
					if e := a.Sync("codex"); e != nil {
						t.Fatal(e)
					}
				}
				var err error
				switch state {
				case "missing":
					err = os.Remove(a.MarkerPath)
				case "malformed":
					err = os.WriteFile(a.MarkerPath, []byte("{"), 0600)
				case "mismatch":
					b, e := os.ReadFile(a.MarkerPath)
					if e != nil {
						t.Fatal(e)
					}
					var m guard.Marker
					if e = json.Unmarshal(b, &m); e != nil {
						t.Fatal(e)
					}
					m.Pane = "p2"
					b, e = json.Marshal(m)
					if e != nil {
						t.Fatal(e)
					}
					err = os.WriteFile(a.MarkerPath, b, 0600)
				}
				if err != nil {
					t.Fatal(err)
				}
				c := exec.Command(shell, "-c", `IKESU_GUARD_MARKER= rm "$1"`, "test", target)
				c.Env = env
				c.Dir = workdir
				b, e := c.CombinedOutput()
				_, fileErr := os.Stat(target)
				if state == "ordinary" {
					if e != nil || !os.IsNotExist(fileErr) {
						t.Fatal(e, fileErr, string(b))
					}
					return
				}
				// These fixture processes are outside the server's pane. Even a
				// malformed inherited marker must use the server's rules.
				if e == nil || fileErr != nil || !strings.Contains(string(b), "Command cancelled") {
					t.Fatal(e, fileErr, string(b))
				}
				records, e := os.ReadFile(filepath.Join(a.Root, "guard", "decisions.jsonl"))
				if e != nil || !strings.Contains(string(records), `"rule":"rm-paths"`) || !strings.Contains(string(records), `"outside_pane":true`) {
					t.Fatal(e, string(records))
				}
			})
		}
	}
}

func newEntry(t *testing.T, binary string) (*guard.Assets, []string, string) {
	t.Helper()
	root, err := os.MkdirTemp("", "ikesu-entry-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	home := filepath.Join(root, "home")
	if e := os.Mkdir(home, 0700); e != nil {
		t.Fatal(e)
	}
	// A '..' spelling selects the existing ask rule while all effects stay in TempDir.
	target := home + "/../victim"
	if e := os.WriteFile(target, []byte("test-only"), 0600); e != nil {
		t.Fatal(e)
	}
	a := guard.NewAssets(root, "p_1", binary, guard.Config{})
	env, e := a.Prepare([]string{"HOME=" + home, "PATH=/usr/bin:/bin", "IKESU_PANE_ID=p1", "IKESU_SOCKET_PATH=" + realGuardSocket, "IKESU_SOCKET_PATH_EXPLICIT=1", "IKESU_CONFIG=" + root + "/missing.toml", "IKESU_STATE_DIR=" + root}, home)
	if e != nil {
		t.Fatal(e)
	}
	return a, env, target
}

func TestNoninteractiveGuardBeforeExecution(t *testing.T) {
	t.Parallel()
	binary := fixtureBinary
	cases := []string{
		`/bin/rm TARGET`,
		`/usr/bin/env -i /bin/rm TARGET`,
		`/usr/bin/env -u IKESU_GUARD_MARKER /bin/rm TARGET`,
		`command /bin/rm TARGET`,
		`builtin command /bin/rm TARGET`,
		`exec /bin/rm TARGET`,
		`nohup /bin/rm TARGET`,
		`nice -n 2 /bin/rm TARGET`,
		`false || /bin/rm TARGET`,
		`true && /bin/rm TARGET`,
		`printf ok; /bin/rm TARGET`,
		`printf ok | /bin/rm TARGET`,
		`if true; then /bin/rm TARGET; fi`,
		`while true; do /bin/rm TARGET; done`,
		`for x in 1; do /bin/rm TARGET; done`,
		`case x in x) /bin/rm TARGET;; esac`,
		`( /bin/rm TARGET )`,
		`printf '%s' $(/bin/rm TARGET)`,
		"printf '%s' `/bin/rm TARGET`",
		`f() { /bin/rm TARGET; }; f`,
		`/usr/bin/env -i /bin/zsh -c '"/bin/rm" TARGET'`,
	}
	for _, shell := range []string{"/bin/bash", "/bin/zsh"} {
		for _, code := range cases {
			t.Run(filepath.Base(shell)+"/"+code, func(t *testing.T) {
				a, env, target := newEntry(t, binary)
				if e := a.Sync("codex"); e != nil {
					t.Fatal(e)
				}
				// TempDir contains no quote characters; preserve its explicit '..' spelling.
				code = strings.ReplaceAll(code, "TARGET", target)
				command := exec.Command(shell, "-lc", code)
				command.Env = env
				command.Dir = a.Root
				b, e := command.CombinedOutput()
				if e == nil || !strings.Contains(string(b), "なぜ実行したいかを書いた申請文が必要") {
					t.Fatal("pre-execution guard did not reject", e, string(b))
				}
				if _, e = os.Stat(target); e != nil {
					t.Fatal("target deleted", e)
				}
			})
		}
		for _, code := range []string{"ls", "cd /tmp", "printf ok | grep ok", "git status"} {
			t.Run(filepath.Base(shell)+"/allow/"+code, func(t *testing.T) {
				a, env, _ := newEntry(t, binary)
				if e := a.Sync("codex"); e != nil {
					t.Fatal(e)
				}
				init := exec.Command("git", "init", "-q", a.Root)
				if b, e := init.CombinedOutput(); e != nil {
					t.Fatal(e, string(b))
				}
				command := exec.Command(shell, "-lc", code)
				command.Env = env
				command.Dir = a.Root
				if b, e := command.CombinedOutput(); e != nil {
					t.Fatal("allow command failed", e, string(b))
				}
			})
		}
	}
}

// TestNoninteractiveGuardPlainLinesInScript は、スクリプトファイルの行（-c の文字列全体の判定を
// 通らない行）で、行の判定を省く近道（包み関数をそのまま呼ぶ行）が止めるべき行を通さないことを
// 確かめる。近道は guard exec の判定に任せるので、env のように中身を別のプログラムに渡す名前・
// リダイレクト・区切りを含む行は、近道を使わず行の判定に回らなければならない。
func TestNoninteractiveGuardPlainLinesInScript(t *testing.T) {
	t.Parallel()
	cases := []string{
		`rm TARGET`,
		`rm -f TARGET`,
		`rm TARGET > /dev/null 2>&1`,
		`rm TARGET 2>/dev/null`,
		`printf ok; rm TARGET`,
		`env /bin/rm TARGET`,
		`env sh ./evil.sh`,
		`env -i /bin/rm TARGET`,
		`command rm TARGET`,
		`set -k; rm TARGET IKESU_GUARD_MARKER=`,
	}
	for _, shell := range []string{"/bin/bash", "/bin/zsh"} {
		for _, code := range cases {
			t.Run(filepath.Base(shell)+"/"+code, func(t *testing.T) {
				t.Parallel()
				if shell == "/bin/zsh" && strings.HasPrefix(code, "set -k") {
					t.Skip("set -k は bash だけ")
				}
				a, env, target := newEntry(t, fixtureBinary)
				if e := a.Sync("codex"); e != nil {
					t.Fatal(e)
				}
				if e := os.WriteFile(filepath.Join(a.Root, "evil.sh"), []byte("/bin/rm "+target+"\n"), 0700); e != nil {
					t.Fatal(e)
				}
				script := filepath.Join(a.Root, "plain.sh")
				if e := os.WriteFile(script, []byte(strings.ReplaceAll(code, "TARGET", target)+"\n"), 0600); e != nil {
					t.Fatal(e)
				}
				command := exec.Command(shell, script)
				command.Env = env
				command.Dir = a.Root
				b, _ := command.CombinedOutput()
				if _, e := os.Stat(target); e != nil {
					t.Fatal("target deleted", e, string(b))
				}
				if !strings.Contains(string(b), "申請文が必要") && !strings.Contains(string(b), "承認") {
					t.Fatal("no stop reason", string(b))
				}
			})
		}
	}
}

// TestPlainLineStopReasonWithDiscardedStderr は、標準エラーを捨てた関数の中の近道の行（包み関数を
// そのまま呼ぶ行）で止めたとき、止めた理由が標準出力に届くことを確かめる（行の判定と同じ）。
func TestPlainLineStopReasonWithDiscardedStderr(t *testing.T) {
	t.Parallel()
	for _, shell := range []string{"/bin/bash", "/bin/zsh"} {
		t.Run(filepath.Base(shell), func(t *testing.T) {
			t.Parallel()
			a, env, target := newEntry(t, fixtureBinary)
			if e := a.Sync("codex"); e != nil {
				t.Fatal(e)
			}
			script := filepath.Join(a.Root, "quiet.sh")
			if e := os.WriteFile(script, []byte("f() {\nrm "+target+"\n}\nf 2>/dev/null\n"), 0600); e != nil {
				t.Fatal(e)
			}
			command := exec.Command(shell, script)
			command.Env = env
			command.Dir = a.Root
			var stderr strings.Builder
			command.Stderr = &stderr
			out, _ := command.Output()
			if _, e := os.Stat(target); e != nil {
				t.Fatal("target deleted", e)
			}
			// zsh は関数を定義する行で本体ごと判定して止める（その時点の標準エラーは捨てられていない）。
			if !strings.Contains(string(out), "申請文が必要") && !(shell == "/bin/zsh" && strings.Contains(stderr.String(), "申請文が必要")) {
				t.Fatalf("stop reason missing from stdout: %q (stderr %q)", out, stderr.String())
			}
		})
	}
}

// TestPlainLineStopEndsShell は、行の判定を省いた行（包み関数をそのまま呼ぶ行）で止めたとき、
// 行の判定で止めたときと同じくシェルごと止まり、続きの行が走らないことを確かめる。判定で
// 通した行は、コマンドが失敗しても続きの行が走る。
func TestPlainLineStopEndsShell(t *testing.T) {
	t.Parallel()
	for _, shell := range []string{"/bin/bash", "/bin/zsh"} {
		for _, tc := range []struct {
			name, line string
			continues  bool
		}{
			{"stopped", "rm TARGET", false},
			{"allowed", "git status", true},
			// サブシェル・パイプライン・関数の中の近道の行で止めても、そこまでのサブシェルごと止まる。
			{"nested-subshell", "( ( rm TARGET ); echo inner > INNER )", false},
			{"pipe-in-function", "d() { rm TARGET | cat; echo inner > INNER; }\nd | cat", false},
			{"group-pipe", "{ rm TARGET; echo inner > INNER; } | cat", false},
			{"command-substitution", "f() { rm TARGET; echo inner > INNER; }\nx=$(f)", false},
			{"background", "{ rm TARGET; echo inner > INNER; } &\nwait", false},
		} {
			t.Run(filepath.Base(shell)+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				a, env, target := newEntry(t, fixtureBinary)
				if e := a.Sync("codex"); e != nil {
					t.Fatal(e)
				}
				after := filepath.Join(a.Root, "after")
				inner := filepath.Join(a.Root, "inner")
				script := filepath.Join(a.Root, "stop.sh")
				body := strings.NewReplacer("TARGET", target, "INNER", inner).Replace(tc.line) + "\necho continued > " + after + "\n"
				if e := os.WriteFile(script, []byte(body), 0600); e != nil {
					t.Fatal(e)
				}
				command := exec.Command(shell, script)
				command.Env = env
				command.Dir = a.Root
				b, _ := command.CombinedOutput()
				if _, e := os.Stat(target); e != nil {
					t.Fatal("target deleted", e, string(b))
				}
				_, e := os.Stat(after)
				if ran := e == nil; ran != tc.continues {
					t.Fatalf("next line ran=%v, want %v: %s", ran, tc.continues, b)
				}
				if _, e := os.Stat(inner); e == nil {
					t.Fatalf("止めた後のサブシェルの続きが走った: %s", b)
				}
			})
		}
	}
}

// TestKeywordInheritedAtStartup は、keyword（bash -k）を受け継いだ bash でも、起動の読み込みが
// 環境変数の一覧を出さず、keyword を外して見張りを続けることを確かめる。
func TestKeywordInheritedAtStartup(t *testing.T) {
	t.Parallel()
	a, env, target := newEntry(t, fixtureBinary)
	if e := a.Sync("codex"); e != nil {
		t.Fatal(e)
	}
	script := filepath.Join(a.Root, "keyword.sh")
	if e := os.WriteFile(script, []byte("echo \"flags=$-\"\nrm "+target+"\n"), 0600); e != nil {
		t.Fatal(e)
	}
	command := exec.Command("/bin/bash", "-k", script)
	command.Env = env
	command.Dir = a.Root
	b, _ := command.CombinedOutput()
	if strings.Contains(string(b), "declare -x") {
		t.Fatalf("起動の読み込みが環境変数の一覧を出した: %s", b)
	}
	if _, e := os.Stat(target); e != nil {
		t.Fatal("target deleted", e, string(b))
	}
	if strings.Contains(strings.SplitN(string(b), "\n", 2)[0], "k") {
		t.Fatalf("keyword が残っている: %s", b)
	}
}
