package guard

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestBashRuntimeLoopCost は、実行時の見張り（bash の DEBUG）がループの中の行を
// 1回ずつ判定するときの時間を測る。ふだんは飛ばし、IKESU_GUARD_COST=回数 のときだけ動かす。
// 例: IKESU_GUARD_COST=200 go test ./internal/guard -run TestBashRuntimeLoopCost -v
func TestBashRuntimeLoopCost(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("IKESU_GUARD_COST"))
	if n <= 0 {
		t.Skip("IKESU_GUARD_COST が無いので測らない")
	}
	binary := filepath.Join(t.TempDir(), "ikesu")
	guardBinary(t, binary)
	for _, tc := range []struct{ name, body string }{
		{"sed", `y=$(printf '%s\n' "$line" | sed -n 1p)`},
		{"env-var-ref", `env X="$line" true`},
		{"simple-echo", `echo "$line" >/dev/null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			a := NewAssets(root, "p_1", binary, Config{})
			env, err := a.Prepare([]string{"HOME=" + root, "PATH=/usr/bin:/bin", "IKESU_PANE_ID=p1", "IKESU_SOCKET_PATH=" + realGuardFixture(t), "IKESU_SOCKET_PATH_EXPLICIT=1"}, root)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			if err := a.Sync("codex"); err != nil {
				t.Fatal(err)
			}
			script := filepath.Join(root, "loop.sh")
			body := fmt.Sprintf("for i in $(seq %d); do line=\"proc $i\"; %s; done\n", n, tc.body)
			if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			run := func(e []string) time.Duration {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
				defer cancel()
				cmd := exec.CommandContext(ctx, "/bin/bash", script)
				cmd.Env, cmd.Dir = e, root
				start := time.Now()
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%v %s", err, out)
				}
				return time.Since(start)
			}
			plain := EnvMap(env)
			delete(plain, "BASH_ENV")
			base := run(environment(plain))
			guarded := run(env)
			// 起動回数は strace があるときだけ、時間とは別にもう1回流して数える。
			calls := -1
			if strace, err := exec.LookPath("strace"); err == nil {
				trace := filepath.Join(root, "exec.trace")
				cmd := exec.Command(strace, "-f", "-qq", "-e", "trace=execve", "-o", trace, "/bin/bash", script)
				cmd.Env, cmd.Dir = env, root
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%v %s", err, out)
				}
				if data, err := os.ReadFile(trace); err == nil {
					calls = len(regexp.MustCompile(`execve\("[^"]*/ikesu"`).FindAll(data, -1))
				}
			}
			// guard line だけを同じ回数起動した時間（変数の書き出しなし）。
			lineStart := time.Now()
			for range 20 {
				cmd := exec.Command(binary, "guard", "line", "--via", "bash-debug", "--shell-pid", strconv.Itoa(os.Getpid()), "--", tc.body)
				cmd.Env, cmd.Dir = env, root
				cmd.Stdin = strings.NewReader("declare -- line=\"proc 1\"\n")
				_, _ = cmd.CombinedOutput()
			}
			t.Logf("%s: guard line 単体 1回あたり=%v", tc.name, time.Since(lineStart)/20)
			t.Logf("%s: n=%d 見張りなし=%v 見張りあり=%v 1回あたり=%v ikesu 起動=%d（1行あたり %.1f 回）", tc.name, n, base, guarded, (guarded-base)/time.Duration(n), calls, float64(calls)/float64(n))
		})
	}
}
