package runtime

import (
	"github.com/kazuph/ikesu/internal/teststate"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	// The test binary doubles as the interactive shell of
	// shell_command_test.go when a pane starts it with this variable.
	if os.Getenv(lineEditorShellEnv) != "" {
		os.Exit(runLineEditorShell())
	}
	os.Exit(teststate.Run(m.Run))
}
