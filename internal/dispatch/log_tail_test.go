package dispatch

import (
	"bytes"
	"fmt"
	"io"
	"math/rand"
	"strings"
	"testing"
)

// wholeFileTail is how `ikesu log` and full completion notices read a log
// before: the whole file, trailing newlines trimmed, split on "\n".
func wholeFileTail(data string, n int) []string {
	lines := strings.Split(strings.TrimRight(data, "\n"), "\n")
	if n > 0 && len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}

type countingReaderAt struct {
	r    *bytes.Reader
	read int64
}

func (c *countingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.read += int64(n)
	return n, err
}

// The bounded tail returns exactly what the whole-file read returned for
// logs that fit the bound, across random line lengths and trailing newlines.
func TestTailLinesMatchesWholeFileRead(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 400; i++ {
		var b strings.Builder
		lines := rng.Intn(300)
		for j := 0; j < lines; j++ {
			b.WriteString(strings.Repeat("x", rng.Intn(2000)))
			if j < lines-1 || rng.Intn(2) == 0 {
				b.WriteString(strings.Repeat("\n", 1+rng.Intn(3)))
			}
		}
		data := b.String()
		n := 1 + rng.Intn(60)
		got, err := TailLines(bytes.NewReader([]byte(data)), int64(len(data)), n, LogTailMaxBytes)
		if err != nil {
			t.Fatal(err)
		}
		want := wholeFileTail(data, n)
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("case %d n=%d: got %d lines, want %d", i, n, len(got), len(want))
		}
		var out bytes.Buffer
		if err := CopyLogTrimmed(&out, iotestHalfReader(data)); err != nil {
			t.Fatal(err)
		}
		if whole := strings.Join(wholeFileTail(data, 0), "\n") + "\n"; out.String() != whole {
			t.Fatalf("case %d: streamed copy differs", i)
		}
	}
}

// A tail of a huge log reads only its end, never the whole file.
func TestTailLinesReadsOnlyTheEnd(t *testing.T) {
	line := strings.Repeat("y", 99) + "\n"
	data := strings.Repeat(line, 200_000) // 20 MB
	r := &countingReaderAt{r: bytes.NewReader([]byte(data))}
	got, err := TailLines(r, int64(len(data)), 40, LogTailMaxBytes)
	if err != nil || len(got) != 40 || got[39] != strings.TrimSuffix(line, "\n") {
		t.Fatalf("tail = %d lines, err=%v", len(got), err)
	}
	if r.read > 2*logTailChunk {
		t.Fatalf("read %d bytes for a 40-line tail of %d bytes", r.read, len(data))
	}
	// One enormous line stops at the bound.
	huge := strings.Repeat("z", 3*LogTailMaxBytes)
	r = &countingReaderAt{r: bytes.NewReader([]byte(huge))}
	if _, err := TailLines(r, int64(len(huge)), 5, LogTailMaxBytes); err != nil {
		t.Fatal(err)
	}
	if r.read > 2*LogTailMaxBytes {
		t.Fatalf("read %d bytes, bound %d", r.read, LogTailMaxBytes)
	}
}

// iotestHalfReader returns data in small, uneven reads.
func iotestHalfReader(data string) io.Reader {
	return &smallReads{data: data}
}

type smallReads struct {
	data string
	i    int
}

func (s *smallReads) Read(p []byte) (int, error) {
	if s.i >= len(s.data) {
		return 0, io.EOF
	}
	k := min(len(p), 1+s.i%7919, len(s.data)-s.i)
	copy(p, s.data[s.i:s.i+k])
	s.i += k
	return k, nil
}
