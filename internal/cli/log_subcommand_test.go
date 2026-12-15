package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/kazuph/ikesu/internal/teststate"
)

// `log rooms` and `log -f` are herdr CLI subcommands ikesu does not
// implement. They must fail with a clear "not implemented" error, not as
// "job not found: rooms" (rooms taken as a job id) or "unknown option".
func TestLogRejectsUnimplementedHerdrSubcommands(t *testing.T) {
	teststate.Lock(t)
	dir := t.TempDir()
	teststate.Setenv(t, "IKESU_STATE_DIR", dir)
	teststate.Setenv(t, "IKESU_DB_PATH", filepath.Join(dir, "absent.db"))
	for _, tc := range []struct{ arg, hint string }{
		{"rooms", "ikesu msg rooms"},
		{"-f", "ikesu log"},
	} {
		code, out, errOut := runCLI(t, Options{}, "log", tc.arg)
		if code != 2 || out != "" || !strings.Contains(errOut, "ikesu log "+tc.arg+" is not implemented") || !strings.Contains(errOut, tc.hint) {
			t.Fatalf("ikesu log %s: exit=%d stdout=%q stderr=%q", tc.arg, code, out, errOut)
		}
	}
}
