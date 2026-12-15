package dispatch

import (
	"bytes"
	"io"
	"os"
	"strings"
)

// Log tails read only the end of a job log: logs are unbounded (the job's
// whole output), while a tail needs a few lines.
const (
	logTailChunk = 64 << 10
	// LogTailMaxBytes bounds one tail read. A tail whose lines do not fit
	// starts with the last complete line inside the bound.
	LogTailMaxBytes = 8 << 20
)

// TailLogLines returns the last n (> 0) lines of the log at path, with the
// same line splitting as reading the whole file, trimming trailing newlines
// and splitting on "\n", while reading at most maxBytes from its end.
func TailLogLines(path string, n int, maxBytes int64) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return TailLines(f, info.Size(), n, maxBytes)
}

// TailLines is TailLogLines over any random-access reader of size bytes.
func TailLines(r io.ReaderAt, size int64, n int, maxBytes int64) ([]string, error) {
	if maxBytes <= 0 || maxBytes > size {
		maxBytes = size
	}
	window := min(int64(logTailChunk), maxBytes)
	for {
		buf := make([]byte, window)
		if _, err := r.ReadAt(buf, size-window); err != nil && err != io.EOF {
			return nil, err
		}
		trimmed := bytes.TrimRight(buf, "\n")
		whole := window == size
		if whole || bytes.Count(trimmed, []byte{'\n'}) >= n || window == maxBytes {
			lines := strings.Split(string(trimmed), "\n")
			if !whole {
				lines = lines[1:] // the first line may start before the window
			}
			if n > 0 && len(lines) > n {
				lines = lines[len(lines)-n:]
			}
			return lines, nil
		}
		window = min(window*2, maxBytes)
	}
}

// CopyLogTrimmed writes the whole log like printing every line of it: the
// content without its trailing newlines, then one newline. It streams, so
// the log is never held in memory at once.
func CopyLogTrimmed(w io.Writer, r io.Reader) error {
	buf := make([]byte, logTailChunk)
	held := 0 // trailing newlines held back until more content follows
	newline := []byte{'\n'}
	for {
		k, err := r.Read(buf)
		chunk := buf[:k]
		if last := bytes.LastIndexFunc(chunk, func(c rune) bool { return c != '\n' }); last < 0 {
			held += len(chunk)
		} else {
			for ; held > 0; held-- {
				if _, werr := w.Write(newline); werr != nil {
					return werr
				}
			}
			if _, werr := w.Write(chunk[:last+1]); werr != nil {
				return werr
			}
			held = len(chunk) - last - 1
		}
		if err == io.EOF {
			_, werr := w.Write(newline)
			return werr
		}
		if err != nil {
			return err
		}
	}
}
