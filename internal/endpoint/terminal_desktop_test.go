package endpoint

import "testing"

// Ikesu.app starts the client with IKESU_DESKTOP_APP=1; the hello carries it
// so the server knows this screen has the browser beside it.
func TestLocalTerminalReportsDesktopApp(t *testing.T) {
	t.Setenv("IKESU_DESKTOP_APP", "1")
	if !LocalTerminal().DesktopApp {
		t.Fatal("desktop app not reported")
	}
	t.Setenv("IKESU_DESKTOP_APP", "")
	if LocalTerminal().DesktopApp {
		t.Fatal("plain terminal reported as the desktop app")
	}
}
