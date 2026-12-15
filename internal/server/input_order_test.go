package server

import (
	"io"
	"strings"
	"testing"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/teststate"
)

// docs/formal/endpoint-supervisor input-order.cfg (InputsInOrder): a
// display client numbers its keys across reconnects. A key still in a
// retired connection that arrives after a later key from the new one is
// dropped, so the pane receives the client's keys at most once and in order.
func TestDisplayInputOrderAcrossConnections(t *testing.T) {
	teststate.Lock(t)
	useTestShellPrompt(t)
	dir, done := startTestServer(t)
	defer stopServer(t, dir, done)
	pane := firstPaneID(t, dir)
	waitRead(t, dir, pane, "ikesu-test-ready")

	connect := func() *testConn {
		c := dialClient(t, dir)
		c.send(t, clientMsg{Type: "hello", Cols: 80, Rows: 24, InputClient: "order-test"})
		go func() { _, _ = io.Copy(io.Discard, c.conn) }()
		t.Cleanup(func() { c.conn.Close() })
		return c
	}
	key := func(c *testConn, seq uint64, word string) {
		c.send(t, clientMsg{Type: "input", InputSequence: seq, Data: encode64([]byte("printf 'ORD-%s\\n' " + word + "\n"))})
	}
	old, current := connect(), connect()
	// The new connection's key is processed first.
	key(current, 2, "B")
	waitRead(t, dir, pane, "ORD-B")
	// The retired connection's earlier key arrives late, followed on the
	// same connection by a later one.
	key(old, 1, "A")
	key(old, 3, "C")
	waitRead(t, dir, pane, "ORD-C")
	var screen api.PaneReadResultEnvelope
	apiOK(t, dir, api.MethodPaneRead, api.PaneReadParams{PaneID: pane, Source: "recent", Format: "text"}, &screen)
	if strings.Contains(screen.Read.Text, "ORD-A") {
		t.Fatalf("a key older than one already processed reached the pane:\n%s", screen.Read.Text)
	}
}
