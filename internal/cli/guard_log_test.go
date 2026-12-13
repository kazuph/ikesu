package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/guard"
	"github.com/kazuph/ikesu/internal/teststate"
)

func TestParseLogSince(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		in   string
		want int64
		ok   bool
	}{
		{"30m", now.Add(-30 * time.Minute).Unix(), true},
		{"12h", now.Add(-12 * time.Hour).Unix(), true},
		{"7d", now.Add(-7 * 24 * time.Hour).Unix(), true},
		{"2026-12-01T00:00:00Z", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Unix(), true},
		{"1796000000", 1796000000, true},
		{"999999999999999h", 0, false},
		{"3000000h", 0, false}, // 掛け算であふれて未来の時刻にならない
		{"5124096h", 0, false},
		{"87840h", now.Add(-87840 * time.Hour).Unix(), true},
		{"0m", 0, false},
		{"soon", 0, false},
	} {
		got, err := parseLogSince(tc.in, now)
		if (err == nil) != tc.ok || tc.ok && got != tc.want {
			t.Errorf("parseLogSince(%q)=%d,%v", tc.in, got, err)
		}
	}
}

func TestGuardLogCLIOptions(t *testing.T) {
	teststate.Lock(t)
	// Record the same path that --repo . derives from the working directory
	// on hosts with a symlinked temporary directory.
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"HOME": d, "IKESU_CONFIG": filepath.Join(d, "config.toml"), "IKESU_STATE_DIR": filepath.Join(d, "state"), "IKESU_GUARD_MARKER": "", "IKESU_SOCKET_PATH": filepath.Join(d, "absent.sock")} {
		teststate.Setenv(t, k, v)
	}
	root := api.StateDir()
	for _, r := range []guard.AskRecord{
		{TSEpoch: time.Now().Unix(), Outcome: guard.OutcomeBlocked, Rule: "reset", Command: "git reset --hard", Cwd: d, Repo: d},
		{TSEpoch: time.Now().Unix(), Outcome: guard.OutcomeApprove, Rule: "rm", Command: "rm -rf build", Cwd: d, Repo: d},
	} {
		if err := guard.AppendAsk(root, r); err != nil {
			t.Fatal(err)
		}
	}
	run := func(a ...string) (int, string, string) {
		t.Helper()
		var out, errs bytes.Buffer
		code := Run(append([]string{"guard", "log"}, a...), Options{Stdout: &out, Stderr: &errs})
		return code, out.String(), errs.String()
	}
	if code, out, errs := run("--stopped"); code != 0 || !strings.Contains(out, "git reset") || strings.Contains(out, "rm -rf") {
		t.Fatal(code, out, errs)
	}
	if code, out, errs := run("--asks", "--verdict", "approve", "--since", "1h"); code != 0 || !strings.Contains(out, "rm -rf") || strings.Contains(out, "git reset") {
		t.Fatal(code, out, errs)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(d); err != nil {
		t.Fatal(err)
	}
	code, out, errs := run("--asks", "--repo", ".")
	if err := os.Chdir(wd); err != nil {
		t.Fatal(err)
	}
	if code != 0 || strings.Count(out, "\n") != 2 {
		t.Fatal(code, out, errs)
	}
	if code, _, errs := run("--asks", "--verdict", "ask"); code == 0 || !strings.Contains(errs, "--verdict") {
		t.Fatal(code, errs)
	}
	if code, _, _ := run("--bogus"); code == 0 {
		t.Fatal("unknown option accepted")
	}
}
