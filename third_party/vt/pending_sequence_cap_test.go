package vt

import (
	"bytes"
	"testing"
)

// An unterminated string sequence keeps at most pendingCap bytes,
// however much payload follows it, and the handoff carries the same bound.
func TestUnterminatedSequenceKeepsBoundedPartial(t *testing.T) {
	t.Parallel()
	for _, intro := range []string{"\x1b]52;c;", "\x1bP", "\x1b_G"} {
		e := NewEmulator(10, 3)
		_, _ = e.WriteString(intro)
		chunk := bytes.Repeat([]byte("A"), 1<<20)
		for range 6 {
			_, _ = e.Write(chunk)
		}
		if len(e.partial) > pendingCap {
			t.Fatalf("%q: partial holds %d bytes, cap %d", intro, len(e.partial), pendingCap)
		}
		if !bytes.HasPrefix(e.partial, []byte(intro)) {
			t.Fatalf("%q: partial lost its introducer", intro)
		}
		state, err := e.MarshalHandoff()
		if err != nil {
			t.Fatal(err)
		}
		if len(state) > pendingCap+1<<20 {
			t.Fatalf("%q: handoff is %d bytes", intro, len(state))
		}
		// The sequence still ends normally and the screen keeps working.
		_, _ = e.WriteString("\x1b\\ok")
		if len(e.partial) != 0 {
			t.Fatalf("%q: partial kept %d bytes after ST", intro, len(e.partial))
		}
		if got := e.CellAt(0, 0); got == nil || got.Content != "o" {
			t.Fatalf("%q: screen after ST = %+v", intro, got)
		}
	}
}

// pendingCap is MaxPendingSequence spelled out so this test also builds
// against code without the bound.
const pendingCap = 4<<20 + 64<<10
