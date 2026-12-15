package runtime

import "testing"

// A UTF-8 character whose last byte is 0x9d (そ, ポ, 丝 ...) does not start
// an 8-bit OSC, so the OSC 9 progress that follows it is still observed.
func TestOSCTapSkipsUTF8ContinuationBytes(t *testing.T) {
	t.Parallel()
	for r := rune(0x80); r <= 0xffff; r++ {
		if r >= 0xd800 && r <= 0xdfff {
			continue
		}
		var tap oscTap
		got := tap.observe([]byte(string(r) + "\r\n\x1b]9;4;1;50\x1b\\"))
		if len(got) != 1 || got[0] != [2]string{"9", "4;1;50"} {
			t.Fatalf("U+%04X: got %q", r, got)
		}
	}
	// The 8-bit OSC introducer outside a character still opens an OSC.
	var tap oscTap
	if got := tap.observe([]byte("x\x9d0;title\a")); len(got) != 1 || got[0] != [2]string{"0", "title"} {
		t.Fatalf("C1 OSC: got %q", got)
	}
	p := NewSupervisor().newPane(1, "/tmp", 80, 4)
	p.flushPTYBatch([]byte("そ\r\n\x1b]9;4;1;50\x1b\\"))
	if got := p.Snapshot().OSCProgress; got != "4;1;50" {
		t.Fatalf("pane progress after そ = %q", got)
	}
}
