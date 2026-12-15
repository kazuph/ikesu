package runtime

import (
	"fmt"
	"strings"
	"testing"
)

func feedNoPanic(t *testing.T, p *Pane, label string, chunks ...string) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("%s: panic %v", label, r)
		}
	}()
	for _, c := range chunks {
		p.flushPTYBatch([]byte(c))
	}
}

// A zero-row pane still records output: the emulator keeps at least one row.
func TestZeroHeightPaneRecordsOutput(t *testing.T) {
	t.Parallel()
	for _, size := range [][2]int{{10, 0}, {0, 3}, {0, 0}} {
		p := NewSupervisor().newPane(1, "/tmp", size[0], size[1])
		feedNoPanic(t, p, fmt.Sprint(size), "hello\r\nworld\x1b[3S\x1b7\x1b8")
		if p.emu.Width() < 1 || p.emu.Height() < 1 {
			t.Fatalf("%v: emulator is %dx%d", size, p.emu.Width(), p.emu.Height())
		}
	}
}

// DECRC after shrinking restores the cursor inside the smaller screen, also
// through the recorded read buffer that indexes rows by the cursor row.
func TestRestoredCursorAfterShrinkStaysInsideRecordedRows(t *testing.T) {
	t.Parallel()
	for _, size := range [][2]int{{10, 24}, {10, 5}, {80, 5}} {
		p := NewSupervisor().newPane(1, "/tmp", 80, 24)
		feedNoPanic(t, p, "save", "\x1b[24;80H\x1b7")
		p.mu.Lock()
		p.resizeTerminal(size[0], size[1])
		p.read.resize(size[0], size[1])
		p.mu.Unlock()
		feedNoPanic(t, p, fmt.Sprint(size), "\x1b8abc", "\x1b[1;100r\x1b[3S")
		pos := p.emu.CursorPosition()
		if pos.X >= size[0] || pos.Y >= size[1] {
			t.Fatalf("%v: cursor %v outside", size, pos)
		}
	}
}

// The recorded read buffer keeps a bounded head of an unterminated sequence.
func TestRecordedUnterminatedSequenceIsBounded(t *testing.T) {
	t.Parallel()
	p := NewSupervisor().newPane(1, "/tmp", 10, 3)
	feedNoPanic(t, p, "open", "\x1b]52;c;")
	chunk := strings.Repeat("A", 1<<20)
	for range 6 {
		feedNoPanic(t, p, "payload", chunk)
	}
	if got := len(p.read.partial); got > pendingCap {
		t.Fatalf("read buffer partial holds %d bytes, cap %d", got, pendingCap)
	}
	feedNoPanic(t, p, "close", "\x1b\\ok")
	if len(p.read.partial) != 0 || !strings.HasPrefix(p.ScreenText(), "ok") {
		t.Fatalf("after ST: partial=%d screen=%q", len(p.read.partial), p.ScreenText())
	}
}

// pendingCap is MaxPendingSequence spelled out so this test also builds
// against code without the bound.
const pendingCap = 4<<20 + 64<<10
