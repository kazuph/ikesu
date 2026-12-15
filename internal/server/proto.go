package server

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
)

func encode64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func decode64(s string) ([]byte, error) { return base64.StdEncoding.DecodeString(s) }

// maxClientMsgBytes bounds one display-socket line. The largest legitimate
// client message is an input carrying what the PTY accepts at once
// (ptyInputLimit, 8 MiB, about 11 MiB as base64 JSON); the limit leaves room
// above that while keeping one connection from growing a line without bound.
const maxClientMsgBytes = 32 << 20

var errClientMsgTooLarge = fmt.Errorf("client message exceeds %d bytes", maxClientMsgBytes)

// readClientMsg reads one newline-delimited client message.
func readClientMsg(r *bufio.Reader) (clientMsg, error) {
	var m clientMsg
	line, err := readBoundedLine(r, maxClientMsgBytes)
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(line, &m); err != nil {
		return m, fmt.Errorf("invalid client message: %w", err)
	}
	return m, nil
}

// readBoundedLine reads through the next '\n' like ReadBytes, but fails with
// errClientMsgTooLarge once the line would exceed limit bytes.
func readBoundedLine(r *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(line)+len(chunk) > limit {
			return nil, errClientMsgTooLarge
		}
		// ReadSlice reuses its buffer, so always copy out.
		line = append(line, chunk...)
		if err == nil {
			return line, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
	}
}
