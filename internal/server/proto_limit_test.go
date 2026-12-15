package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/teststate"
)

// countingFiller yields an endless line of 'x' and counts what was consumed.
type countingFiller struct{ n int }

func (f *countingFiller) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	f.n += len(p)
	return len(p), nil
}

// The display socket reader must stop at maxClientMsgBytes instead of growing
// one line without bound, while the largest legitimate message still passes
// (BUG-S1).
func TestReadClientMsgBoundsLineLength(t *testing.T) {
	src := &countingFiller{}
	done := make(chan error, 1)
	go func() {
		_, err := readClientMsg(bufio.NewReader(io.LimitReader(src, 2*maxClientMsgBytes)))
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, errClientMsgTooLarge) {
			t.Fatalf("oversized line: err = %v, want errClientMsgTooLarge", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("oversized line was not rejected")
	}
	if src.n > maxClientMsgBytes+64<<10 {
		t.Fatalf("read %d bytes past the %d byte limit", src.n, maxClientMsgBytes)
	}

	// The PTY accepts at most ptyInputLimit (8 MiB) of input at once; one
	// such input message must still be read whole.
	legit, err := json.Marshal(clientMsg{Type: "input", Data: encode64(bytes.Repeat([]byte("e"), 8<<20))})
	if err != nil {
		t.Fatal(err)
	}
	legit = append(legit, '\n')
	if len(legit) > maxClientMsgBytes/2 {
		t.Fatalf("limit %d is not comfortably above the largest input message %d", maxClientMsgBytes, len(legit))
	}
	m, err := readClientMsg(bufio.NewReader(bytes.NewReader(append(legit, legit...))))
	if err != nil || m.Type != "input" || len(m.Data) != len(encode64(bytes.Repeat([]byte("e"), 8<<20))) {
		t.Fatalf("legitimate 8 MiB input was not read: type=%q err=%v", m.Type, err)
	}
}

// A real display connection that sends an oversized line is closed by the
// server instead of being buffered forever (BUG-S1).
func TestDisplaySocketClosesOversizedLine(t *testing.T) {
	teststate.Lock(t)
	dir, done := startTestServer(t)
	defer stopServer(t, dir, done)
	c := dialClient(t, dir)
	defer c.conn.Close()
	go func() {
		chunk := []byte(strings.Repeat("x", 1<<20))
		for written := 0; written <= maxClientMsgBytes; written += len(chunk) {
			if _, err := c.conn.Write(chunk); err != nil {
				return
			}
		}
	}()
	_ = c.conn.SetReadDeadline(time.Now().Add(4 * time.Second))
	_, err := c.rd.ReadByte()
	if err == nil {
		t.Fatal("server answered an oversized hello line")
	}
	var timeout interface{ Timeout() bool }
	if errors.As(err, &timeout) && timeout.Timeout() {
		t.Fatal("server kept the connection open while buffering an oversized line")
	}
}
