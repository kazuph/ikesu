package vt

import (
	"fmt"
	"testing"
)

// cursorInside fails the test when the cursor left the screen.
func cursorInside(t *testing.T, e *Emulator, label string) {
	t.Helper()
	p := e.CursorPosition()
	if p.X < 0 || p.Y < 0 || p.X >= e.Width() || p.Y >= e.Height() {
		t.Fatalf("%s: cursor %v outside %dx%d", label, p, e.Width(), e.Height())
	}
}

func writeNoPanic(t *testing.T, e *Emulator, label, s string) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("%s: panic %v", label, r)
		}
	}()
	_, _ = e.WriteString(s)
}

// DECSTBM and DECSLRM margins beyond the screen are clamped to its edge, so
// the scroll operations that follow stay inside the buffer.
func TestOversizedMarginsAreClampedToTheScreen(t *testing.T) {
	t.Parallel()
	vertical := []string{"\x1b[3S", "\x1b[5L", "\x1b[5M", "\x1b[3T", "\x1bM", "\x1b[24;1H\x1bD", "\x1b[24;1H\n\n"}
	for _, margins := range []string{"\x1b[1;100r", "\x1b[3;100r", "\x1b[1;65535r", "\x1b[30;40r"} {
		for _, op := range vertical {
			e := NewEmulator(80, 24)
			label := fmt.Sprintf("%q+%q", margins, op)
			writeNoPanic(t, e, label, margins+op)
			cursorInside(t, e, label)
		}
	}
	horizontal := []string{
		"\x1b[1;79H\x1b[5@", "\x1b[1;79H\x1b[5P", "\x1b[1;79H\x1b[5X",
		"\x1b[?6h\x1b[1;1H\x1b[3S", "\x1b[?6h\x1b[1;1H\x1b[5L", "\x1b[1;79Habcdefgh",
		"\x1b[1;79H\x1b[3'}", "\x1b[1;79H\x1b[3'~",
	}
	for _, margins := range []string{"\x1b[?69h\x1b[1;500s", "\x1b[?69h\x1b[70;500s"} {
		for _, op := range horizontal {
			e := NewEmulator(80, 24)
			label := fmt.Sprintf("%q+%q", margins, op)
			writeNoPanic(t, e, label, margins+op)
			cursorInside(t, e, label)
		}
	}
	e := NewEmulator(80, 24)
	_, _ = e.WriteString("\x1b[1;100r")
	if got := e.scr.scroll.Max.Y; got != 24 {
		t.Fatalf("bottom margin = %d, want clamped to 24", got)
	}
	e = NewEmulator(80, 24)
	_, _ = e.WriteString("\x1b[?69h\x1b[1;500s")
	if got := e.scr.scroll.Max.X; got != 80 {
		t.Fatalf("right margin = %d, want clamped to 80", got)
	}
}

// A cursor saved before the screen shrank is restored inside the new screen.
func TestRestoredCursorIsClampedAfterShrinking(t *testing.T) {
	t.Parallel()
	for _, save := range []string{"\x1b7", "\x1b[s", "\x1b[?1048h"} {
		restore := map[string]string{"\x1b7": "\x1b8", "\x1b[s": "\x1b[u", "\x1b[?1048h": "\x1b[?1048l"}[save]
		for _, size := range [][2]int{{10, 24}, {10, 5}, {80, 5}, {1, 1}} {
			e := NewEmulator(80, 24)
			_, _ = e.WriteString("\x1b[24;80H" + save)
			e.Resize(size[0], size[1])
			label := fmt.Sprintf("%q resize %v", save, size)
			writeNoPanic(t, e, label, restore+"abc")
			cursorInside(t, e, label)
		}
	}
}

// Zero sizes are treated as one cell so a pane that briefly has no rows does
// not index an empty screen.
func TestZeroSizedEmulatorToleratesOutput(t *testing.T) {
	t.Parallel()
	for _, size := range [][2]int{{10, 0}, {0, 5}, {0, 0}} {
		e := NewEmulator(size[0], size[1])
		label := fmt.Sprintf("new %v", size)
		writeNoPanic(t, e, label, "hello\r\n\x1b[3S\x1b[5L\x1b7\x1b8world")
		cursorInside(t, e, label)
		e = NewEmulator(10, 5)
		e.Resize(size[0], size[1])
		label = fmt.Sprintf("resize %v", size)
		writeNoPanic(t, e, label, "hello\r\nworld\x1b[2J")
		cursorInside(t, e, label)
	}
}
