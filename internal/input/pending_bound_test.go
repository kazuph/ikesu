package input

import (
	"bytes"
	"testing"
	"time"
)

// An unterminated string or CSI sequence arriving in many small reads is
// scanned once (linear time) and never buffered past pendingInputCap; the
// oversized sequence is dropped through its terminator so none of its
// payload becomes keys, and input after it decodes normally.
func TestUnterminatedSequenceIsBoundedAndLinear(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ intro, fill, end string }{
		{"\x1b]52;c;", "A", "\a"},
		{"\x1b]52;c;", "A", "\x1b\\"},
		{"\x1bP", "B", "\x1b\\"},
		{"\x1b[", "1", "~"},
		{"\x1b\x1b]0;", "C", "\a"},
	} {
		var f Framer
		var events []Event
		events = append(events, f.Push([]byte(c.intro))...)
		chunk := bytes.Repeat([]byte(c.fill), 1<<10)
		start := time.Now()
		for range (pendingInputCap + 1<<20) / len(chunk) {
			events = append(events, f.Push(chunk)...)
			if len(f.buf) > pendingInputCap+len(chunk) {
				t.Fatalf("%q: buffered %d bytes", c.intro, len(f.buf))
			}
			if time.Since(start) > 2*time.Second {
				t.Fatalf("%q: scanning is not linear (%d bytes buffered after 2s)", c.intro, len(f.buf))
			}
		}
		events = append(events, f.Push([]byte(c.end+"q"))...)
		for _, ev := range events[:len(events)-1] {
			if ev.Kind == KindKey || ev.Kind == KindPaste {
				t.Fatalf("%q: payload leaked as %v %q", c.intro, ev.Kind, ev.Raw)
			}
		}
		if last := events[len(events)-1]; last.Kind != KindKey || last.Key.Code != 'q' {
			t.Fatalf("%q: key after the sequence = %+v", c.intro, last)
		}
		if f.Pending() {
			t.Fatalf("%q: still pending %d bytes", c.intro, len(f.buf))
		}
	}
}

// A stalled oversized sequence ends at the idle flush like any other
// incomplete sequence, so the next key is not swallowed.
func TestOversizedSequenceEndsAtIdleFlush(t *testing.T) {
	t.Parallel()
	var f Framer
	f.Push([]byte("\x1b]52;c;"))
	f.Push(bytes.Repeat([]byte("A"), pendingInputCap+1))
	if !f.Pending() {
		t.Fatal("dropping sequence is not pending, so no idle flush would be armed")
	}
	f.FlushTimeout()
	if got := f.Push([]byte("q")); len(got) != 1 || got[0].Kind != KindKey || got[0].Key.Code != 'q' {
		t.Fatalf("key after flush = %+v", got)
	}
}

// pendingInputCap is maxPendingInput spelled out so this test also builds
// against code without the bound.
const pendingInputCap = 4 << 20
