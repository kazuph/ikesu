package runtime

import (
	"strings"
	"testing"
)

// A panic while the emulator handles one pane's output is contained: the
// pane's screen is reset and later output is shown, instead of the panic
// unwinding through the pump goroutine and taking down the server.
func TestEmulatorPanicIsContainedToThePane(t *testing.T) {
	t.Parallel()
	p := NewSupervisor().newPane(1, "/tmp", 20, 3)
	p.emu.RegisterOscHandler(9999, func([]byte) bool { panic("forced emulator failure") })
	feedNoPanic(t, p, "panicking output", "before\x1b]9999;x\a")
	feedNoPanic(t, p, "next output", "after")
	if got := strings.TrimSpace(p.ScreenText()); got != "after" {
		t.Fatalf("screen after the reset = %q", got)
	}
}
