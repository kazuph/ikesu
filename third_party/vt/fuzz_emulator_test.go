package vt

import (
	"io"
	"testing"
	"time"
)

// fuzzSeeds are byte streams that reached the bugs found by the terminal
// audit (margins past the screen, a cursor restored after shrinking, huge
// repeat counts, unterminated strings) plus ordinary output.
var fuzzSeeds = []string{
	"hello\r\nworld\x1b[31mred\x1b[0m",
	"\x1b[1;100r\x1b[3S\x1b[5L\x1b[5M\x1bM",
	"\x1b[?69h\x1b[1;500s\x1b[1;79H\x1b[5@\x1b[?6h\x1b[3S",
	"\x1b[24;80H\x1b7\x1b8abc\x1b[s\x1b[u\x1b[?1049h\x1b[?1049l",
	"a\x1b[2147483646b\x1b[2147483646I\x1b[2147483646Z\x1b[2147483646X",
	"\x1b]52;c;aGVsbG8=\x07\x1bPq#0;2;0;0;0\x1b\\\x1b_Gf=24,s=1,v=1;AAAA\x1b\\",
	"é 👩‍💻 ⚠️ がX あいう\t|\x08\x08\x1b[2K",
	"\x1b[?7l" + "0123456789abcdefghijklmnopqrstuvwxyz" + "\x1b[?7h\x1bc",
}

func checkEmulatorInvariants(t *testing.T, e *Emulator, step string) {
	t.Helper()
	w, h := e.Width(), e.Height()
	if w < 1 || h < 1 {
		t.Fatalf("%s: screen is %dx%d", step, w, h)
	}
	if p := e.CursorPosition(); p.X < 0 || p.Y < 0 || p.X >= w || p.Y >= h {
		t.Fatalf("%s: cursor %v outside %dx%d", step, p, w, h)
	}
	if s := e.scr.scroll; s.Min.X < 0 || s.Min.Y < 0 || s.Max.X > w || s.Max.Y > h || s.Min.X >= s.Max.X || s.Min.Y >= s.Max.Y {
		t.Fatalf("%s: scroll region %v outside %dx%d", step, s, w, h)
	}
	if len(e.partial) > MaxPendingSequence {
		t.Fatalf("%s: pending sequence holds %d bytes", step, len(e.partial))
	}
}

// fuzzSize maps a byte to a screen dimension, including 0 (treated as 1).
func fuzzSize(b byte, limit int) int { return int(b) % (limit + 1) }

// FuzzEmulatorWrite feeds arbitrary pane output with resizes in between.
// Every write must return (no panic, no unbounded loop), and the cursor,
// the scroll region and the pending sequence must stay within the screen
// and their bounds after each step.
func FuzzEmulatorWrite(f *testing.F) {
	for _, seed := range fuzzSeeds {
		f.Add(uint8(80), uint8(24), []byte(seed), []byte{3, 10, 5, 7, 2, 1}, []byte{})
	}
	f.Add(uint8(20), uint8(6), []byte("x"), []byte{}, []byte{0, 0, 1, 10, 0, 3, 0, 4})
	f.Fuzz(func(t *testing.T, w0, h0 uint8, data, resizes, tokens []byte) {
		// tokens adds structured control sequences with extreme parameters,
		// which raw bytes reach only rarely.
		data = append(append([]byte(nil), data...), sequenceTokens(tokens)...)
		withDeadline(t, func() { fuzzWrite(t, w0, h0, data, resizes) })
	})
}

// sequenceFinals are CSI finals (and private/intermediate forms) that move
// the cursor, scroll, edit, repeat or set margins and modes.
var sequenceFinals = []string{
	"r", "s", "u", "S", "T", "L", "M", "@", "P", "X", "b", "I", "Z", "H", "f", "A", "B", "C", "D",
	"E", "F", "G", "d", "e", "a", "`", "J", "K", "g", "n", "m", " q", "'}", "'~", "$x", "$z", "$r",
	"?6h", "?6l", "?69h", "?69l", "?7h", "?7l", "?1049h", "?1049l", "?1048h", "?1048l", "?47h", "?2027h",
}

// sequenceParams spans ordinary values, screen edges and the extremes a
// pane can send.
var sequenceParams = []string{"", "0", "1", "2", "3", "5", "24", "25", "80", "81", "100", "500", "65535", "65536", "2147483646", "2147483647", "99999999999"}

// sequenceTokens turns each group of four bytes into one sequence: the
// kind, a variant (CSI final, escape, text or OSC) and two parameters.
func sequenceTokens(tokens []byte) []byte {
	var out []byte
	for i := 0; i+3 < len(tokens); i += 4 {
		kind, variant := int(tokens[i]), int(tokens[i+1])
		p1 := sequenceParams[int(tokens[i+2])%len(sequenceParams)]
		p2 := sequenceParams[int(tokens[i+3])%len(sequenceParams)]
		switch kind % 6 {
		case 0, 1:
			final := sequenceFinals[variant%len(sequenceFinals)]
			private := ""
			if final[0] == '?' {
				private, final = "?", final[1:]
			}
			out = append(out, "\x1b["+private+p1+";"+p2+final...)
		case 2:
			out = append(out, []string{"\x1b7", "\x1b8", "\x1bD", "\x1bM", "\x1bE", "\x1bc", "\x1b#8", "\x1bH"}[variant%8]...)
		case 3:
			out = append(out, []string{"a", "あ", "é", "👩‍💻", "⚠️", "\t", "\r\n", "\x08"}[variant%8]...)
		case 4:
			out = append(out, "\x1b_Ga=T,f=24,s=1,v=1,c="+p1+",r="+p2+";AAAA\x1b\\"...)
		case 5:
			out = append(out, "\x1b]"+p1+";"+p2+"\x07"...)
		}
	}
	return out
}

// withDeadline fails the input when fn runs longer than any terminal input
// should take, so a hang is reported (and saved) instead of stalling the
// fuzzer silently.
func withDeadline(t *testing.T, fn func()) {
	t.Helper()
	done := make(chan any, 1)
	go func() {
		defer func() { done <- recover() }()
		fn()
	}()
	select {
	case r := <-done:
		if r != nil {
			t.Fatalf("panic: %v", r)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("input did not finish within 10s")
	}
}

func fuzzWrite(t *testing.T, w0, h0 uint8, data, resizes []byte) {
	{
		e := NewEmulator(fuzzSize(w0, 120), fuzzSize(h0, 40))
		e.SetResponseWriter(io.Discard)
		checkEmulatorInvariants(t, e, "new")
		// resizes holds (cut, width, height) triples: write the next cut
		// bytes, then resize.
		rest := data
		for i := 0; len(rest) > 0; i += 3 {
			n := len(rest)
			if i+2 < len(resizes) {
				n = min(n, int(resizes[i])+1)
			}
			start := time.Now()
			_, _ = e.Write(rest[:n])
			if d := time.Since(start); d > 2*time.Second {
				t.Fatalf("write of %d bytes took %v", n, d)
			}
			rest = rest[n:]
			checkEmulatorInvariants(t, e, "write")
			if i+2 < len(resizes) {
				e.Resize(fuzzSize(resizes[i+1], 120), fuzzSize(resizes[i+2], 40))
				checkEmulatorInvariants(t, e, "resize")
			}
		}
	}
}

// FuzzEmulatorChunking feeds the same bytes in one write and in pieces cut
// at fuzz-chosen points: the screen, styles and cursor must be identical.
//
// Cuts are only placed before an ASCII byte. A grapheme cluster split across
// two writes is flushed when the first write ends (by design, so the last
// character of a write is visible at once: TestLastCharacterIsFlushedWhen
// TheWriteEnds), and no ASCII character extends the cluster before it, so
// these are exactly the cuts at which the screen cannot depend on chunking.
// In broken UTF-8 the ASCII byte can be taken as the rest of a character cut
// short; a cluster that would join that character is kept for the next write.
func FuzzEmulatorChunking(f *testing.F) {
	for _, seed := range fuzzSeeds {
		f.Add(uint8(40), uint8(10), []byte(seed), []byte{1, 5, 9}, []byte{})
	}
	f.Fuzz(func(t *testing.T, w0, h0 uint8, data, cuts, tokens []byte) {
		data = append(append([]byte(nil), data...), sequenceTokens(tokens)...)
		withDeadline(t, func() { fuzzChunking(t, w0, h0, data, cuts) })
	})
}

func fuzzChunking(t *testing.T, w0, h0 uint8, data, cuts []byte) {
	{
		w, h := fuzzSize(w0, 60), fuzzSize(h0, 20)
		whole := NewEmulator(w, h)
		whole.SetResponseWriter(io.Discard)
		_, _ = whole.Write(data)
		pieces := NewEmulator(w, h)
		pieces.SetResponseWriter(io.Discard)
		rest, last := data, 0
		for _, c := range cuts {
			at := last + int(c)
			if at > len(data) {
				break
			}
			for at < len(data) && data[at] >= 0x80 {
				at++
			}
			_, _ = pieces.Write(rest[:at-last])
			rest, last = rest[at-last:], at
		}
		_, _ = pieces.Write(rest)
		if a, b := whole.CursorPosition(), pieces.CursorPosition(); a != b {
			t.Fatalf("cursor %v in one write, %v in pieces", a, b)
		}
		for y := range whole.Height() {
			for x := range whole.Width() {
				a, b := whole.CellAt(x, y), pieces.CellAt(x, y)
				if (a == nil) != (b == nil) || a != nil && (a.Content != b.Content || a.Width != b.Width || !a.Style.Equal(&b.Style) || a.Link != b.Link) {
					t.Fatalf("cell (%d,%d): %+v in one write, %+v in pieces", x, y, a, b)
				}
			}
		}
	}
}
