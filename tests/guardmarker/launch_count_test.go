package guardmarker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestGuardLaunchesPerLine は、見張られた非対話シェルが1行ごとに起こす ikesu と git の数を数える。
// 判定のたびに ikesu と git をいくつも起こすと、エージェントの繰り返しの1行ごとに数十ミリ秒かかる
// （2026-12-10 の測定で 1行 24〜27ms、ikesu 2回・git 4回）。ここでは、ただの `git status` 1行で
// ikesu は1回（包み関数の guard exec だけ）、git は git 自身の1回だけにとどめる。
//
// 数えるのに strace を使う。無い環境では飛ばす。
func TestGuardLaunchesPerLine(t *testing.T) {
	t.Parallel()
	strace, err := exec.LookPath("strace")
	if err != nil {
		t.Skip("strace がありません")
	}
	for _, shell := range []string{"/bin/bash", "/bin/zsh"} {
		t.Run(filepath.Base(shell), func(t *testing.T) {
			t.Parallel()
			if _, e := os.Stat(shell); e != nil {
				t.Skip(shell, "がありません")
			}
			a, env, _ := newEntry(t, fixtureBinary)
			if e := a.Sync("codex"); e != nil {
				t.Fatal(e)
			}
			if b, e := exec.Command("git", "init", "-q", a.Root).CombinedOutput(); e != nil {
				t.Fatal(e, string(b))
			}
			script := filepath.Join(a.Root, "lines.sh")
			if e := os.WriteFile(script, []byte("git status\n"), 0600); e != nil {
				t.Fatal(e)
			}
			trace := filepath.Join(a.Root, "trace")
			c := exec.Command(strace, "-f", "-qq", "-e", "trace=execve", "-e", "signal=none", "-o", trace, shell, script)
			c.Env, c.Dir = env, a.Root
			start := time.Now()
			if b, e := c.CombinedOutput(); e != nil {
				t.Fatal(e, string(b))
			}
			t.Log("elapsed", time.Since(start))
			b, e := os.ReadFile(trace)
			if e != nil {
				t.Fatal(e)
			}
			runtime := a.RuntimePath()
			ikesu, git := 0, 0
			var gitLines []string
			for _, line := range strings.Split(string(b), "\n") {
				if !strings.Contains(line, "execve(") || strings.Contains(line, "= -1 ") {
					continue
				}
				switch {
				case strings.Contains(line, `execve("`+runtime+`"`):
					if strings.Contains(line, `"guard", "refresh"`) {
						continue // 起動時の1回
					}
					ikesu++
					gitLines = append(gitLines, line)
				case strings.Contains(line, `/git", [`):
					git++
					gitLines = append(gitLines, line)
				}
			}
			t.Logf("ikesu %d git %d\n%s", ikesu, git, strings.Join(gitLines, "\n"))
			if ikesu > 1 || git > 1 {
				t.Fatalf("1行で ikesu %d 回・git %d 回（上限 1・1）", ikesu, git)
			}
		})
	}
}
