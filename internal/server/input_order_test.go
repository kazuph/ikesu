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
	check("unknown client", answer, 4, false)
	input(first, 5, "a")
	processed(first, 5)
	other, answer := connect("two", 0)
	check("another client", answer, 0, false)
	input(other, 1, "z")
	processed(other, 1)

	// The first connection is still open, as when the client gave it up.
	here := last(t, first, func(m clientMsg) bool { return m.InputTarget != nil }).InputTarget
	typedFor := func(c *testConn, sequence uint64, data string, target *endpoint.InputTarget) {
		c.send(t, clientMsg{Type: "input", InputSequence: sequence, InputTarget: target, Data: encode64([]byte(data))})
	}
	refused := func(c *testConn) {
		t.Helper()
		last(t, c, func(m clientMsg) bool { return m.Type == endpoint.InputResumeMethod && m.Reason != "" })
	}
	second, answer := connect("one", 7)
	check("after a", answer, 5, true)
	first.conn.Close()
	typedFor(second, 6, "b", here)
	typedFor(second, 6, "b", here)
	typedFor(second, 7, "c", here)
	processed(second, 7)
	waitRead(t, dir, pane, "azbc")

	// Another display moves the focus before the keys arrive. The answer is
	// lost with the connection, so the client sends them again.
	third, answer := connect("one", 9)
	check("after c", answer, 7, true)
	second.conn.Close()
	var split struct {
		Pane api.PaneInfo `json:"pane"`
	}
	apiOK(t, dir, api.MethodPaneSplit, api.PaneSplitParams{TargetPaneID: &pane, Direction: "right", Focus: true}, &split)
	typedFor(third, 8, "MOVED", here)
	typedFor(third, 9, "LATER", here)
	refused(third)
	third.conn.Close()
	fourth, answer := connect("one", 9)
	check("refused keys", answer, 7, true)
	typedFor(fourth, 8, "MOVED", here)
	refused(fourth)
	// Back in the pane, but the text would have a hole.
	apiOK(t, dir, api.MethodPaneClose, api.PaneTarget{PaneID: split.Pane.PaneID}, nil)
	typedFor(fourth, 9, "LATER", here)
	input(fourth, 10, "d") // typed for the new view
	waitRead(t, dir, pane, "azbcd")
	for _, id := range []string{pane} {
		var screen api.PaneReadResultEnvelope
		apiOK(t, dir, api.MethodPaneRead, api.PaneReadParams{PaneID: id, Source: "recent", Format: "text"}, &screen)
		if text := screen.Read.Text; strings.Contains(text, "MOVED") || strings.Contains(text, "LATER") || strings.Contains(text, "bb") {
			t.Fatalf("a refused or repeated key arrived:\n%s", text)
		}
	}
}
