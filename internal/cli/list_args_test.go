package cli

import (
	"strings"
	"testing"
)

// Every `list` subcommand rejects options it does not define (exit 2,
// "unknown option") before contacting the server or the store, the same
// way `pane list` and `tab list` do. `workspace list`, `agent list` and
// `run list` used to ignore extra arguments, including `--json`.
func TestListCommandsRejectUnknownOptions(t *testing.T) {
	t.Parallel()
	cases := [][]string{
		{"workspace", "list", "--json"},
		{"workspace", "list", "extra"},
		{"agent", "list", "--json"},
		{"run", "list", "--json"},
		{"pane", "list", "--json"},
		{"tab", "list", "--json"},
	}
	for _, args := range cases {
		args := args
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			code, out, errOut := runCLI(t, Options{Getenv: testEnv(dir)}, args...)
			if code != 2 || out != "" || !strings.Contains(errOut, "unknown option: "+args[2]) {
				t.Fatalf("ikesu %s: exit=%d stdout=%q stderr=%q, want exit 2 and unknown option",
					strings.Join(args, " "), code, out, errOut)
			}
		})
	}
}
