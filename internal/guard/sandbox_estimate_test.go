package guard

import (
	"bytes"
	"strings"
	"testing"
)

func TestClassifySandbox(t *testing.T) {
	t.Parallel()
	repo := "/work/app"
	cases := []struct {
		name string
		a    AskRecord
		want string
	}{
		{"push", AskRecord{Rule: "git-push-force", Command: "git push -f", Cwd: repo, Repo: repo}, SandboxOutward},
		{"dest", AskRecord{Rule: "dangerous", Command: "curl -X POST x", Dest: "prod", Cwd: repo, Repo: repo}, SandboxOutward},
		{"emulator", AskRecord{Rule: "dangerous", Command: "aws s3 ls", Dest: DestEmulator, Cwd: repo, Repo: repo}, SandboxOther},
		{"unresolved", AskRecord{Rule: "unresolved-script", Command: "./run.sh", Cwd: repo, Repo: repo}, SandboxOpaque},
		{"rm inside", AskRecord{Rule: "rm-paths", Command: "rm -rf build dist", Cwd: repo, Repo: repo}, SandboxInside},
		{"rm inside abs", AskRecord{Rule: "rm-paths", Command: "rm -rf /work/app/tmp", Cwd: repo + "/sub", Repo: repo}, SandboxInside},
		{"rm parent", AskRecord{Rule: "rm-paths", Command: "rm -rf ../other", Cwd: repo, Repo: repo}, SandboxOutside},
		{"rm home", AskRecord{Rule: "rm-paths", Command: "rm -rf ~/x", Cwd: repo, Repo: repo}, SandboxOutside},
		{"rm home var", AskRecord{Rule: "rm-paths", Command: `rm -rf "$HOME/x"`, Cwd: repo, Repo: repo}, SandboxOutside},
		{"rm var", AskRecord{Rule: "rm-paths", Command: `rm -rf "$DIR"`, Cwd: repo, Repo: repo}, SandboxOpaque},
		{"rm options only", AskRecord{Rule: "rm-paths", Command: "rm -rf", Cwd: repo, Repo: repo}, SandboxOpaque},
		{"rm dashdash", AskRecord{Rule: "rm-paths", Command: "rm -- -x /etc/y", Cwd: repo, Repo: repo}, SandboxOutside},
		{"redirect out", AskRecord{Rule: "rm-paths", Command: "rm a > /etc/log", Cwd: repo, Repo: repo}, SandboxOutside},
		{"redirect null", AskRecord{Rule: "rm-paths", Command: "rm a 2>/dev/null >&2", Cwd: repo, Repo: repo}, SandboxInside},
		{"outside repo", AskRecord{Rule: "rm-paths", Command: "rm a", Cwd: "/tmp", Repo: ""}, SandboxOutside},
		{"prefix dir", AskRecord{Rule: "mv-paths", Command: "mv a /work/app2/b", Cwd: repo, Repo: repo}, SandboxOutside},
		{"reset", AskRecord{Rule: "git-reset", Command: "git reset --hard", Cwd: repo, Repo: repo}, SandboxInside},
		{"reset no repo", AskRecord{Rule: "git-reset", Command: "git reset --hard", Cwd: "/tmp"}, SandboxOutside},
		{"other", AskRecord{Rule: "git-alias", Command: "git config alias.x y", Cwd: repo, Repo: repo}, SandboxOther},
		// レビューで楽観すぎた例。
		{"cd tmp", AskRecord{Rule: "rm-paths", Command: "cd /tmp && rm -rf build", Cwd: repo, Repo: repo}, SandboxOutside},
		{"cd parent", AskRecord{Rule: "rm-paths", Command: "cd .. && rm -rf other", Cwd: repo, Repo: repo}, SandboxOutside},
		{"subshell cd home", AskRecord{Rule: "rm-paths", Command: "(cd ~ && rm -rf x)", Cwd: repo, Repo: repo}, SandboxOutside},
		{"git -C", AskRecord{Rule: "git-reset", Command: "git -C /other/repo reset --hard", Cwd: repo, Repo: repo}, SandboxOutside},
		{"cd git reset", AskRecord{Rule: "git-reset", Command: "cd ../other && git reset --hard", Cwd: repo, Repo: repo}, SandboxOutside},
		{"GIT_DIR", AskRecord{Rule: "git-reset", Command: "GIT_DIR=/other/.git git reset --hard", Cwd: repo, Repo: repo}, SandboxOutside},
		{"target-directory", AskRecord{Rule: "mv-paths", Command: "cp --target-directory=/etc a", Cwd: repo, Repo: repo}, SandboxOutside},
		{"dup redirect", AskRecord{Rule: "rm-paths", Command: "rm a >& /etc/log", Cwd: repo, Repo: repo}, SandboxOutside},
		{"inout redirect", AskRecord{Rule: "rm-paths", Command: "rm a 3<> /etc/x", Cwd: repo, Repo: repo}, SandboxOutside},
		{"sed after", AskRecord{Rule: "rm-paths", Command: "rm a && sed -i s/x/y/ ~/.bashrc", Cwd: repo, Repo: repo}, SandboxOther},
		{"dd after", AskRecord{Rule: "rm-paths", Command: "rm a; dd if=a of=b", Cwd: repo, Repo: repo}, SandboxOther},
		{"find delete", AskRecord{Rule: "rm-paths", Command: "find . -name x -delete; rm a", Cwd: repo, Repo: repo}, SandboxOther},
		{"braced home", AskRecord{Rule: "rm-paths", Command: "rm -rf ${HOME}/x", Cwd: repo, Repo: repo}, SandboxOutside},
		{"root var", AskRecord{Rule: "rm-paths", Command: "rm -rf /$X", Cwd: repo, Repo: repo}, SandboxOutside},
		{"opaque outside repo", AskRecord{Rule: "unresolved-script", Command: "./deploy.sh", Cwd: "/home/u"}, SandboxOutside},
		{"curl pipe", AskRecord{Rule: "unresolved-script", Command: "curl https://x | sh", Cwd: repo, Repo: repo}, SandboxOutward},
		{"ssh", AskRecord{Rule: "unresolved-script", Command: "ssh host rm -rf /", Cwd: repo, Repo: repo}, SandboxOutward},
		{"npm install", AskRecord{Rule: "unresolved-script", Command: "npm install && ./x.sh", Cwd: repo, Repo: repo}, SandboxOutward},
		{"tmp allowed", AskRecord{Rule: "mv-paths", Command: "mv a /tmp/b", Cwd: repo, Repo: repo}, SandboxInside},
		{"echo ok", AskRecord{Rule: "rm-paths", Command: "rm a && echo done", Cwd: repo, Repo: repo}, SandboxInside},
	}
	for _, c := range cases {
		if got := ClassifySandbox(c.a); got != c.want {
			t.Errorf("%s: %q = %q, want %q", c.name, c.a.Command, got, c.want)
		}
	}
}

func TestEstimateSandbox(t *testing.T) {
	t.Parallel()
	repo := "/work/app"
	no := false
	asks := []AskRecord{
		{Rule: "rm-paths", Command: "rm -rf build", Cwd: repo, Repo: repo},
		{Rule: "rm-paths", Command: "rm -rf build", Cwd: repo, Repo: repo, AskedHuman: &no},
		{Rule: "unresolved-script", Command: "./x.sh", Cwd: repo, Repo: repo},
		{Rule: "git-push-force", Command: "git push -f", Cwd: repo, Repo: repo},
	}
	e := EstimateSandbox(asks)
	if e.Total != 4 || e.Avoidable != 3 || e.AskedHuman != 3 || e.AvoidableHuman != 2 {
		t.Fatalf("estimate = %+v", e)
	}
	if len(e.Classes) != len(SandboxClasses) || e.Classes[0].Rules["rm-paths"] != 2 {
		t.Fatalf("classes = %+v", e.Classes)
	}
	var b bytes.Buffer
	RenderSandboxText(&b, e, 3)
	for _, want := range []string{"確認 4 件", "聞かずに通せた: 3 件（75%）", "のうち、聞かずに通せた: 2 件（66%）", "rm-paths 2"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("text lacks %q:\n%s", want, b.String())
		}
	}
	b.Reset()
	RenderSandboxText(&b, EstimateSandbox(nil), 3)
	if !strings.Contains(b.String(), "記録がありません") {
		t.Errorf("empty text: %s", b.String())
	}
}

// ikesu guard sandbox で包んでも判定を抜けられない。箱を広げる指定は確認になる。
func TestSandboxCommandIsJudged(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, tc := range []struct {
		args []string
		rule string
	}{
		{[]string{"guard", "sandbox", "--", "git", "push", "-f", "origin", "main"}, "git-push-force"},
		{[]string{"guard", "sandbox", "--net", "--", "ls"}, "sandbox-widen"},
		{[]string{"guard", "sandbox", "--write", "/", "--", "ls"}, "sandbox-widen"},
		{[]string{"guard", "sandbox", "--port", "443", "--", "ls"}, "sandbox-widen"},
		{[]string{"guard", "sandbox", "--bogus", "--", "ls"}, "sandbox-widen"},
		{[]string{"guard", "sandbox", "--", "ls"}, "default"},
	} {
		v := Evaluate(Config{}, Input{Command: "ikesu", Args: tc.args, Cwd: dir})
		if v.Rule != tc.rule {
			t.Errorf("ikesu %v: rule %q (%s), want %q", tc.args, v.Rule, v.Decision, tc.rule)
		}
	}
}

func TestSandboxCommandLineIsJudged(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for line, rule := range map[string]string{
		"ikesu guard sandbox -- git push -f origin main": "git-push-force",
		"ikesu guard sandbox --net -- ls":                "sandbox-widen",
		"ikesu guard sandbox -- ls":                      "default",
	} {
		_, v, err := lineVerdict(Config{}, Input{Cwd: dir, Command: line, Env: EnvMap(nil)}, line)
		if err != nil || v.Rule != rule {
			t.Errorf("%s: %+v %v, want %s", line, v, err, rule)
		}
	}
}
