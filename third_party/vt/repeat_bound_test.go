package vt

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Pane-supplied repeat counts are bounded by the screen, so one short
// sequence cannot hold the pane for seconds to minutes.
func TestHugeRepeatCountsFinishQuickly(t *testing.T) {
	t.Parallel()
	for _, seq := range []string{
		"a\x1b[2147483646b", // REP
		"\x1b[2147483646I",  // CHT
		"\x1b[2147483646Z",  // CBT
		"\x1b[2147483646X",  // ECH
	} {
		e := NewEmulator(80, 24)
		start := time.Now()
		writeNoPanic(t, e, seq, seq)
		if d := time.Since(start); d > 500*time.Millisecond {
			t.Fatalf("%q took %v", seq, d)
		}
		cursorInside(t, e, seq)
	}
	// A bounded REP leaves the same screen and cursor as the full count.
	for _, n := range []int{8, 9, 10, 11, 12, 13, 1003} {
		e := NewEmulator(4, 2)
		_, _ = e.WriteString(fmt.Sprintf("xa\x1b[%db", n))
		want := NewEmulator(4, 2)
		_, _ = want.WriteString("x" + strings.Repeat("a", 1+n))
		if got, w := e.String(), want.String(); got != w || e.CursorPosition() != want.CursorPosition() {
			t.Fatalf("REP %d: screen %q cursor %v, want %q %v", n, got, e.CursorPosition(), w, want.CursorPosition())
		}
	}
	// A wide character on an odd width leaves one cell unused per line, so its
	// cycle is the characters per line; the bound must keep the same screen.
	for _, n := range []int{4, 5, 6, 7, 15, 16, 1001} {
		e := NewEmulator(5, 2)
		_, _ = e.WriteString(fmt.Sprintf("あ\x1b[%dbX", n))
		want := NewEmulator(5, 2)
		_, _ = want.WriteString(strings.Repeat("あ", 1+n) + "X")
		if got, w := e.String(), want.String(); got != w || e.CursorPosition() != want.CursorPosition() {
			t.Fatalf("wide REP %d: screen %q cursor %v, want %q %v", n, got, e.CursorPosition(), w, want.CursorPosition())
		}
	}
}
