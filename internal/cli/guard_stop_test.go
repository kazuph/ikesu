package cli

import (
	"os"
	"strconv"
	"testing"

	"github.com/kazuph/ikesu/internal/guard"
)

// 包み関数からの guard exec は、--stdout-id が無ければ IKESU_GUARD_STDOUT_ID を使う
// （旧版の ikesu へ戻しても包み関数が動くよう、引数では渡さない）。
func TestExecStdoutID(t *testing.T) {
	for _, tc := range []struct {
		args []string
		env  string
		want string
	}{
		{[]string{"--via", "shell-func", "--", "git"}, "dev:1", "dev:1"},
		{[]string{"--via", "shell-func", "--", "git"}, "", guard.NoStdoutIdentity},
		{[]string{"--via", "shim", "--", "git"}, "dev:1", guard.NoStdoutIdentity},
		{[]string{"--", "git", "--via", "shell-func"}, "dev:1", guard.NoStdoutIdentity},
		{[]string{"--stdout-id", "dev:2", "--via", "shell-func", "--", "git"}, "dev:1", "dev:2"},
	} {
		if got := execStdoutID(tc.args, tc.env); got != tc.want {
			t.Errorf("%v %q: got %q want %q", tc.args, tc.env, got, tc.want)
		}
	}
}

// 止めるのは、この guard exec から親をたどって見つかったシェルだけ。
func TestStopGuardedShellOnlyAncestors(t *testing.T) {
	if parentOf(os.Getpid()) != os.Getppid() {
		t.Fatalf("parentOf(self) = %d, want %d", parentOf(os.Getpid()), os.Getppid())
	}
	// 自分自身・PID 1・数字でない値は止めない（止めたらこの試験が終わる）。
	for _, v := range []string{"", "x", "1", "0", "-5"} {
		stopGuardedShell(v)
	}
	stopGuardedShell(strconv.Itoa(os.Getpid()))
}
