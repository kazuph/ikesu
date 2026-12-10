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
		{"redirect out", AskRecord{Rule: "rm-paths", Command: "rm a > /tmp/log", Cwd: repo, Repo: repo}, SandboxOutside},
		{"redirect null", AskRecord{Rule: "rm-paths", Command: "rm a 2>/dev/null >&2", Cwd: repo, Repo: repo}, SandboxInside},
		{"outside repo", AskRecord{Rule: "rm-paths", Command: "rm a", Cwd: "/tmp", Repo: ""}, SandboxOutside},
		{"prefix dir", AskRecord{Rule: "mv-paths", Command: "mv a /work/app2/b", Cwd: repo, Repo: repo}, SandboxOutside},
		{"reset", AskRecord{Rule: "git-reset", Command: "git reset --hard", Cwd: repo, Repo: repo}, SandboxInside},
		{"reset no repo", AskRecord{Rule: "git-reset", Command: "git reset --hard", Cwd: "/tmp"}, SandboxOutside},
		{"other", AskRecord{Rule: "git-alias", Command: "git config alias.x y", Cwd: repo, Repo: repo}, SandboxOther},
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
