package client

import (
	"bufio"
	"encoding/json"
	"net"
	"testing"

	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/tui"
)

// connectOrdered connects through a fake server that advertises peer and
// returns the hello it received.
func connectOrdered(t *testing.T, peer endpoint.Peer, order *inputOrder) (*endpointConnection, msg) {
	t.Helper()
	client, server := net.Pipe()
	t.Cleanup(func() { client.Close(); server.Close() })
	hello := make(chan msg, 1)
	go func() {
		var m msg
		if err := json.NewDecoder(bufio.NewReader(server)).Decode(&m); err != nil {
			close(hello)
			return
		}
		hello <- m
		_ = json.NewEncoder(server).Encode(msg{Type: "welcome", Peer: peer})
	}()
	c, err := connectEndpoint(client, false, tui.Winsize{Cols: 80, Rows: 24}, &localSettings{}, "", nil, order)
	if err != nil {
		t.Fatal(err)
	}
	return c, <-hello
}

func queuedSequences(c *endpointConnection) []uint64 {
	c.queueMu.Lock()
	defer c.queueMu.Unlock()
	var out []uint64
	for _, m := range c.queue {
		out = append(out, m.InputSequence)
	}
	return out
}

// docs/formal/endpoint-supervisor input-order.cfg: an endpoint numbers its
// keys across reconnects and tells the new connection where it left off, so
// the server can drop a late key from the retired connection.
func TestInputSequenceContinuesAcrossReconnect(t *testing.T) {
	order := newInputOrder()
	first, hello := connectOrdered(t, endpoint.Current(), order)
	if hello.InputClient == "" || hello.InputClient != order.client || hello.InputSequence != 0 {
		t.Fatalf("first hello = client %q sequence %d", hello.InputClient, hello.InputSequence)
	}
	for _, key := range []string{"a", "b"} {
		if err := first.enqueue(msg{Type: "input", Data: key}); err != nil {
			t.Fatal(err)
		}
	}
	if got := queuedSequences(first); len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("first connection sequences = %v", got)
	}

	second, hello := connectOrdered(t, endpoint.Current(), order)
	if hello.InputClient != order.client || hello.InputSequence != 2 {
		t.Fatalf("reconnect hello = client %q sequence %d, want %q 2", hello.InputClient, hello.InputSequence, order.client)
	}
	if got := second.lastSentInput(); got != 2 {
		t.Fatalf("receipts restart at %d, want 2", got)
	}
	if err := second.enqueue(msg{Type: "paste", Data: "c"}); err != nil {
		t.Fatal(err)
	}
	if got := queuedSequences(second); len(got) != 1 || got[0] != 3 {
		t.Fatalf("reconnected sequences = %v, want [3]", got)
	}
}

// A server without InputOrderMethod keeps per-connection receipts.
func TestInputSequencePerConnectionWithoutInputOrder(t *testing.T) {
	order := newInputOrder()
	order.sent.Store(7)
	peer := endpoint.Current()
	var methods []string
	for _, method := range peer.Methods {
		if method != endpoint.InputOrderMethod {
			methods = append(methods, method)
		}
	}
	peer.Methods = methods
	c, _ := connectOrdered(t, peer, order)
	if err := c.enqueue(msg{Type: "input", Data: "x"}); err != nil {
		t.Fatal(err)
	}
	if got := queuedSequences(c); len(got) != 1 || got[0] != 1 {
		t.Fatalf("sequences without input_order = %v, want [1]", got)
	}
	if order.sent.Load() != 7 {
		t.Fatalf("shared numbering advanced without input_order: %d", order.sent.Load())
	}
}
