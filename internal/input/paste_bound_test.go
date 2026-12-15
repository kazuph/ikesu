package input

import (
	"bytes"
	"testing"
)

// A bracketed paste whose end marker never arrives ends after the paste
// idle wait: what arrived is delivered as a paste and later keys are keys
// again instead of being swallowed forever.
func TestUnterminatedPasteEndsAtPasteIdle(t *testing.T) {
	t.Parallel()
	var f Framer
	if events := f.Push([]byte("\x1b[200~abc")); len(events) != 1 || events[0].Kind != KindUnknown {
		t.Fatalf("paste start: %+v", events)
	}
	if ms := f.TimeoutMs(); ms != 5000 {
		t.Fatalf("idle wait inside a paste = %dms", ms)
	}
	events := f.FlushTimeout() // called by the loop after TimeoutMs of silence
	if len(events) != 1 || events[0].Kind != KindPaste || events[0].Text != "abc" {
		t.Fatalf("stalled paste: %+v", events)
	}
	events = f.Push([]byte("q"))
	if len(events) != 1 || events[0].Kind != KindKey || events[0].Key.Code != 'q' || f.Pending() {
		t.Fatalf("key after the stalled paste: %+v pending=%v", events, f.Pending())
	}
}

// A paste larger than the pane writer accepts is dropped up to its end
// marker instead of being held, and input after it decodes normally.
func TestOversizedPasteIsDropped(t *testing.T) {
	t.Parallel()
	var f Framer
	f.Push([]byte("\x1b[200~"))
	chunk := bytes.Repeat([]byte("x"), 64<<10)
	for range (8<<20)/len(chunk) + 2 {
		if events := f.Push(chunk); len(events) != 0 {
			t.Fatalf("paste body emitted %d events", len(events))
		}
		if len(f.pasteBuf) > 8<<20+len(chunk) {
			t.Fatalf("paste holds %d bytes", len(f.pasteBuf))
		}
	}
	// The end marker split across reads is still found after dropping.
	f.Push([]byte("tail\x1b[20"))
	events := f.Push([]byte("1~q"))
	if len(events) != 1 || events[0].Kind != KindKey || events[0].Key.Code != 'q' || f.Pending() {
		t.Fatalf("after oversized paste: %+v pending=%v", events, f.Pending())
	}
	// A normal paste afterwards is delivered whole.
	events = f.Push([]byte("\x1b[200~ok\x1b[201~"))
	if len(events) != 2 || events[1].Kind != KindPaste || events[1].Text != "ok" {
		t.Fatalf("next paste: %+v", events)
	}
}
