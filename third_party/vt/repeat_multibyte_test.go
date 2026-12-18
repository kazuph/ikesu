package vt

import (
	"strings"
	"testing"
)

// REP repeats the character printed just before it, whatever its byte length
// or width. A separator drawn as one "─" and a REP must not fill the rest of
// the line with the last ASCII character printed before the "─".
func TestRepeatUsesPreviousMultibyteCharacter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, in, want string }{
		{"box drawing", "A─\x1b[5b", "A" + strings.Repeat("─", 6)},
		{"wide", ".あ\x1b[2b", ".あああ"},
		{"dec special graphics", "A\x1b(0q\x1b[3b\x1b(B", "A────"},
		{"ascii", "ab\x1b[2b", "abbb"},
	} {
		e := NewEmulator(20, 2)
		_, _ = e.WriteString(tc.in)
		got := strings.TrimRight(strings.SplitN(e.String(), "\n", 2)[0], " ")
		if got != tc.want {
			t.Errorf("%s: %q gave %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
	// A cluster of several runes leaves nothing to repeat, rather than the
	// character printed before it.
	e := NewEmulator(20, 2)
	_, _ = e.WriteString("A👍🏽\x1b[3b")
	if got := strings.TrimRight(strings.SplitN(e.String(), "\n", 2)[0], " "); got != "A👍🏽" || e.lastChar != 0 {
		t.Errorf("multi-rune cluster: line %q lastChar %q, want %q and nothing to repeat", got, e.lastChar, "A👍🏽")
	}
	// A printed U+FFFD is a character like any other.
	e = NewEmulator(20, 2)
	_, _ = e.WriteString("A\uFFFD\x1b[2b")
	if got := strings.TrimRight(strings.SplitN(e.String(), "\n", 2)[0], " "); got != "A\uFFFD\uFFFD\uFFFD" {
		t.Errorf("U+FFFD: %q", got)
	}
}
