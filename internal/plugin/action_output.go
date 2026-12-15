package plugin

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// actionOutputLimit bounds how much stdout and stderr of an action or event
// hook is kept in its command log, per stream. It matches the sidebar plugin
// and build output caps; the rest is read and dropped so the child never
// blocks on a full pipe.
const actionOutputLimit = 64 << 10

// cappedOutput keeps the first actionOutputLimit bytes and counts the rest.
type cappedOutput struct {
	data    []byte
	dropped int64
}

func (c *cappedOutput) Write(p []byte) (int, error) {
	room := actionOutputLimit - len(c.data)
	if room > 0 {
		c.data = append(c.data, p[:min(len(p), room)]...)
	}
	if len(p) > room {
		c.dropped += int64(len(p) - max(room, 0))
	}
	return len(p), nil
}

func (c *cappedOutput) String() string {
	if c.dropped == 0 {
		return string(c.data)
	}
	data, dropped := c.data, c.dropped
	// Do not end the kept part inside a multi-byte character.
	for back := 1; back <= utf8.UTFMax && back <= len(data); back++ {
		if utf8.RuneStart(data[len(data)-back]) {
			if !utf8.FullRune(data[len(data)-back:]) {
				dropped += int64(back)
				data = data[:len(data)-back]
			}
			break
		}
	}
	var out strings.Builder
	out.Write(data)
	fmt.Fprintf(&out, "\n[ikesu: output truncated; %d more bytes were dropped (limit %d bytes)]\n", dropped, actionOutputLimit)
	return out.String()
}
