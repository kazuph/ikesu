package layout

import (
	"os"
	"testing"

	"github.com/kazuph/ikesu/internal/teststate"
)

var leanOraclePath string
var leanOracleRequired bool

func TestMain(m *testing.M) {
	// Capture these test-only inputs before teststate removes IKESU_* from
	// the environment inherited by tests and their child processes.
	leanOraclePath = os.Getenv("IKESU_LEAN_ORACLE")
	leanOracleRequired = os.Getenv("IKESU_LEAN_REQUIRED") != ""
	os.Exit(teststate.Run(m.Run))
}
