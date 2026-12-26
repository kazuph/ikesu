package server

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/endpoint"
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

// A display client that reconnects learns the last key the server processed
// and whether the following ones would still reach the same pane.
func TestInputResumeAnswer(t *testing.T) {
	teststate.Lock(t)
	useTestShellPrompt(t)
	dir, done := startTestServer(t)
	defer stopServer(t, dir, done)
	pane := firstPaneID(t, dir)
	waitRead(t, dir, pane, "ikesu-test-ready")

	var open []*testConn
	defer func() {
		for _, c := range open {
			c.conn.Close()
		}
	}()
	last := func(t *testing.T, c *testConn, pred func(clientMsg) bool) clientMsg {
		t.Helper()
		got := c.readUntil(t, 10*time.Second, pred)
		if len(got) == 0 || !pred(got[len(got)-1]) {
			t.Fatal("the expected message never came")
		}
		return got[len(got)-1]
	}
	connect := func(client string, sequence uint64) (*testConn, clientMsg) {
		c := dialClient(t, dir)
		open = append(open, c)
		c.send(t, clientMsg{Type: "hello", Cols: 80, Rows: 24, InputClient: client, InputSequence: sequence})
		return c, last(t, c, func(m clientMsg) bool { return m.Type == endpoint.InputResumeMethod })
	}
	processed := func(c *testConn, sequence uint64) {
		t.Helper()
		last(t, c, func(m clientMsg) bool { return m.ProcessedInput >= sequence })
	}
	check := func(what string, got clientMsg, sequence uint64, resume bool) {
		t.Helper()
		if got.InputSequence != sequence || got.InputResume != resume {
			t.Fatalf("%s: last %d resume %v, want %d %v", what, got.InputSequence, got.InputResume, sequence, resume)
		}
	}
	input := func(c *testConn, sequence uint64, data string) {
		c.send(t, clientMsg{Type: "input", InputSequence: sequence, Data: encode64([]byte(data))})
	}

	first, answer := connect("one", 4)
	check("unknown client", answer, 0, false)
	input(first, 5, "a")
	processed(first, 5)
	other, answer := connect("two", 0)
	check("another client", answer, 0, false)
	input(other, 1, "z")
	processed(other, 1)

	// The first connection is still open, as when the client gave it up.
	second, answer := connect("one", 7)
	check("after a", answer, 5, true)
	first.conn.Close()
	input(second, 6, "b")
	input(second, 6, "b")
	input(second, 7, "c")
	processed(second, 7)
	var screen api.PaneReadResultEnvelope
	apiOK(t, dir, api.MethodPaneRead, api.PaneReadParams{PaneID: pane, Source: "recent", Format: "text"}, &screen)
	if !strings.Contains(screen.Read.Text, "azbc") {
		waitRead(t, dir, pane, "azbc")
	}
	if text := screen.Read.Text; strings.Contains(text, "bb") {
		t.Fatalf("a key sent twice was applied twice:\n%s", text)
	}

	// After the prefix, the next key means something else.
	input(second, 8, "\x02")
	processed(second, 8)
	second.conn.Close()
	third, answer := connect("one", 9)
	check("after the prefix", answer, 8, false)

	// Keys follow the pane they were typed for.
	var split struct {
		Pane api.PaneInfo `json:"pane"`
	}
	apiOK(t, dir, api.MethodPaneSplit, api.PaneSplitParams{TargetPaneID: &pane, Direction: "right", Focus: true}, &split)
	input(third, 10, "d")
	processed(third, 10)
	third.conn.Close()
	_, answer = connect("one", 11)
	check("the new pane", answer, 10, true)
}
