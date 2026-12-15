package cellwidth

import (
	"encoding/json"
	"github.com/charmbracelet/x/ansi"
	"os"
	"testing"
)

func TestEveryUnicodeScalarMatchesRust022Oracle(t *testing.T) {
	data, err := os.ReadFile("testdata/unicode-width-0.2.2.json")
	if err != nil {
		t.Fatal(err)
	}
	var expected [][3]int
	if err := json.Unmarshal(data, &expected); err != nil {
		t.Fatal(err)
	}
	index, count := 0, 0
	for r := 0; r <= 0x10ffff; r++ {
		if r >= 0xd800 && r <= 0xdfff {
			continue
		}
		for index < len(expected) && expected[index][1] < r {
			index++
		}
		width := 1
		if index < len(expected) && expected[index][0] <= r {
			width = expected[index][2]
		}
		if got := Scalar(rune(r)); got != width {
			t.Fatalf("U+%04X got %d expected %d", r, got, width)
		}
		count++
	}
	t.Logf("compared %d Unicode scalars against unicode-width 0.2.2", count)
}

func TestUnicodeScalarWidthsAndGraphemeComparison(t *testing.T) {
	for _, test := range []struct {
		value    string
		expected int
	}{
		// String measures grapheme clusters the way the terminal emulator
		// does (see TestWidthAgreesWithEmulator), not unicode-width scalar
		// sums: a ZWJ sequence is 2 cells (scalars: 4), VS16 emoji 2 (1).
		{"ascii", 5}, {"全角", 4}, {"e\u0301", 1}, {"👩\u200d💻", 2}, {"❤️", 2}, {"┌──┐", 4},
	} {
		got := String(test.value)
		t.Logf("%q cellwidth.String=%d ansi.StringWidth=%d", test.value, got, ansi.StringWidth(test.value))
		if got != test.expected {
			t.Fatalf("%q: %d != %d", test.value, got, test.expected)
		}
	}
	if got := Cut("全角abc", 2, 5); got != "角a" {
		t.Fatal(got)
	}
}

// Cut keeps grapheme clusters whole: a combining mark never starts the
// result without its base, and a ZWJ sequence is kept or dropped as one.
func TestCutKeepsGraphemeClusters(t *testing.T) {
	for _, c := range []struct {
		text       string
		start, end int
		want       string
	}{
		{"éx", 1, 2, "x"},
		{"éx", 0, 1, "é"},
		{"👩‍💻Z", 0, 2, "👩‍💻"},
		{"👩‍💻Z", 2, 3, "Z"},
		{"👩‍💻Z", 1, 3, "Z"},
		{"⚠️x", 0, 1, ""},
		{"⚠️x", 0, 3, "⚠️x"},
		{"がX", 2, 3, "X"},
	} {
		if got := Cut(c.text, c.start, c.end); got != c.want {
			t.Fatalf("Cut(%q,%d,%d) = %q, want %q", c.text, c.start, c.end, got, c.want)
		}
	}
}
