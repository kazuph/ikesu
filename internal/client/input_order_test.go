package client

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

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
	first.settleInput(0, false)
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
	second.settleInput(2, true)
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

func typedKeys(messages []msg) string {
	var out strings.Builder
	for _, m := range messages {
		data, _ := base64.StdEncoding.DecodeString(m.Data)
		out.Write(data)
	}
	return out.String()
}

func typeKeys(t *testing.T, c *endpointConnection, keys string) {
	t.Helper()
	for _, key := range keys {
		if err := c.enqueue(msg{Type: "input", Data: base64.StdEncoding.EncodeToString([]byte(string(key)))}); err != nil {
			t.Fatal(err)
		}
	}
}

func queuedKeys(c *endpointConnection) string {
	c.queueMu.Lock()
	defer c.queueMu.Unlock()
	return typedKeys(c.queue)
}

func withoutMethod(peer endpoint.Peer, dropped ...string) endpoint.Peer {
	var methods []string
	for _, method := range peer.Methods {
		if !slices.Contains(dropped, method) {
			methods = append(methods, method)
		}
	}
	peer.Methods = methods
	return peer
}

// The successor of a replaced server gets the keys its predecessor did not
// process, before those typed since, also when that connection is lost too.
func TestUnprocessedKeysFollowTheReplacedServer(t *testing.T) {
	order := newInputOrder()
	first, _ := connectOrdered(t, endpoint.Current(), order)
	if first.settleInput(0, false) {
		t.Fatal("a first connection reported lost input")
	}
	typeKeys(t, first, "abcde")
	order.acknowledge(1)
	order.disconnected(time.Now())

	second, hello := connectOrdered(t, endpoint.Current(), order)
	if hello.InputSequence != 5 {
		t.Fatalf("hello sequence = %d, want 5", hello.InputSequence)
	}
	typeKeys(t, second, "f")
	if got := queuedKeys(second); got != "" {
		t.Fatalf("%q was sent before the server said where to go on", got)
	}
	if second.settleInput(3, true) {
		t.Fatal("resent keys were reported as lost")
	}
	if got := queuedKeys(second); got != "def" {
		t.Fatalf("second connection sends %q, want def", got)
	}
	if got := queuedSequences(second); !slices.Equal(got, []uint64{4, 5, 6}) {
		t.Fatalf("resent sequences = %v, want the original numbers", got)
	}

	// The second connection ends after the server processed d and e.
	order.disconnected(time.Now())
	third, _ := connectOrdered(t, endpoint.Current(), order)
	if third.settleInput(5, true) || queuedKeys(third) != "f" {
		t.Fatalf("third connection sends %q, want f", queuedKeys(third))
	}
	typeKeys(t, third, "g")
	if got := queuedKeys(third); got != "fg" {
		t.Fatalf("third connection sends %q, want fg", got)
	}
}

// Keys that cannot be sent again safely are given up and reported; keys
// typed on the new connection still go out.
func TestUnconfirmedKeysAreNotSentAgain(t *testing.T) {
	mouse := base64.StdEncoding.EncodeToString([]byte("\x1b[<35;3;4M"))
	for name, test := range map[string]struct {
		processed uint64
		resume    bool
		lostFor   time.Duration
		mouseOnly bool
		want      string
		notice    bool
	}{
		"resumed":                 {processed: 1, resume: true, want: "bcx"},
		"another pane":            {processed: 1, want: "x", notice: true},
		"everything processed":    {processed: 3, want: "x"},
		"unknown to the server":   {want: "x", notice: true},
		"away for too long":       {processed: 1, resume: true, lostFor: time.Minute, want: "x", notice: true},
		"only the pointer moved":  {mouseOnly: true, want: "x"},
		"all processed, long ago": {processed: 3, resume: true, lostFor: time.Minute, want: "x"},
	} {
		t.Run(name, func(t *testing.T) {
			order := newInputOrder()
			first, _ := connectOrdered(t, endpoint.Current(), order)
			first.settleInput(0, false)
			if test.mouseOnly {
				if err := first.enqueue(msg{Type: "input", Data: mouse}); err != nil {
					t.Fatal(err)
				}
			} else {
				typeKeys(t, first, "abc")
			}
			order.disconnected(time.Now().Add(-test.lostFor))
			second, _ := connectOrdered(t, endpoint.Current(), order)
			typeKeys(t, second, "x")
			if got := second.settleInput(test.processed, test.resume); got != test.notice {
				t.Errorf("unconfirmed = %v, want %v", got, test.notice)
			}
			if got := queuedKeys(second); got != test.want {
				t.Errorf("sends %q, want %q", got, test.want)
			}
		})
	}
}

// Servers before input_resume cannot say how far they or their predecessor
// got, so nothing is sent again.
func TestOlderServerGetsNoKeysAgain(t *testing.T) {
	for name, peer := range map[string]endpoint.Peer{
		"without input_resume": withoutMethod(endpoint.Current(), endpoint.InputResumeMethod),
		"without input_order":  withoutMethod(endpoint.Current(), endpoint.InputResumeMethod, endpoint.InputOrderMethod),
	} {
		t.Run(name, func(t *testing.T) {
			e := &managedEndpoint{inputOrder: newInputOrder()}
			first, _ := connectOrdered(t, endpoint.Current(), e.inputOrder)
			first.settleInput(0, false)
			typeKeys(t, first, "abc")
			e.connection, _ = connectOrdered(t, peer, e.inputOrder)
			if e.connection.awaitResume {
				t.Fatal("waits for an answer an older server never sends")
			}
			if !(&machineClient{}).settleInput(e, 0, false) {
				t.Fatal("unconfirmed keys were not reported")
			}
			typeKeys(t, e.connection, "x")
			if got := queuedKeys(e.connection); got != "x" {
				t.Fatalf("sends %q, want x", got)
			}
		})
	}
}

// Two terminals on one server number their keys apart.
func TestInputClientsAreSeparate(t *testing.T) {
	one, other := newInputOrder(), newInputOrder()
	if one.client == other.client {
		t.Fatal("two clients share an identity")
	}
	a, _ := connectOrdered(t, endpoint.Current(), one)
	b, _ := connectOrdered(t, endpoint.Current(), other)
	typeKeys(t, a, "aa")
	typeKeys(t, b, "b")
	a.settleInput(1, true)
	b.settleInput(0, true)
	if queuedKeys(a) != "a" || queuedKeys(b) != "b" {
		t.Fatalf("sends %q and %q", queuedKeys(a), queuedKeys(b))
	}
}

// A key typed after a write failed, before the loss is reported, is kept.
func TestKeyTypedOnABrokenConnectionIsKept(t *testing.T) {
	order := newInputOrder()
	first, _ := connectOrdered(t, endpoint.Current(), order)
	first.settleInput(0, false)
	typeKeys(t, first, "a")
	first.queueMu.Lock()
	first.writeErr = errors.New("broken pipe")
	first.queueMu.Unlock()
	typeKeys(t, first, "b")
	second, _ := connectOrdered(t, endpoint.Current(), order)
	second.settleInput(1, true)
	if got := queuedKeys(second); got != "b" {
		t.Fatalf("sends %q, want b", got)
	}
}

func TestUnackedInputIsBounded(t *testing.T) {
	order := newInputOrder()
	for range unackedInputLimit + 10 {
		order.hold(msg{Type: "input", Data: base64.StdEncoding.EncodeToString([]byte("k"))})
	}
	if len(order.unacked) != unackedInputLimit {
		t.Fatalf("keeps %d keys", len(order.unacked))
	}
	if _, unconfirmed := order.settle(0, order.sent.Load(), true, time.Now()); !unconfirmed {
		t.Fatal("keys given up at the limit were not reported")
	}
	order.acknowledge(order.sent.Load())
	order.hold(msg{Type: "paste", Data: strings.Repeat("p", unackedInputBytes)})
	order.hold(msg{Type: "paste", Data: "q"})
	if len(order.unacked) != 1 || order.bytes != 1 {
		t.Fatalf("keeps %d messages, %d bytes", len(order.unacked), order.bytes)
	}
}

// The client replaces itself only after the server processed the last key.
func TestUpgradeWaitsForProcessedKeys(t *testing.T) {
	e := &managedEndpoint{inputOrder: newInputOrder(), attempt: 1}
	e.connection, _ = connectOrdered(t, endpoint.Current(), e.inputOrder)
	m := &machineClient{endpoints: map[string]*managedEndpoint{"local": e}, events: make(chan endpointEvent, 1)}
	typeKeys(t, e.connection, "a")
	settled := make(chan error, 1)
	go func() { settled <- m.settleUpgradeInput(t.Context()) }()
	m.events <- endpointEvent{id: "local", attempt: 1, message: msg{Type: endpoint.InputResumeMethod}}
	select {
	case err := <-settled:
		t.Fatalf("settled with an unprocessed key: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	e.inputOrder.acknowledge(1)
	m.events <- endpointEvent{id: "local", attempt: 0}
	if err := <-settled; err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeWaitsForAReplacedServer(t *testing.T) {
	e := &managedEndpoint{inputOrder: newInputOrder()}
	e.inputOrder.hold(msg{Type: "paste", Data: "eA=="})
	e.inputOrder.disconnected(time.Now())
	m := &machineClient{endpoints: map[string]*managedEndpoint{"remote": e}, events: make(chan endpointEvent)}
	var wait upgradeWait
	if err := m.settleUpgradeInput(t.Context()); !errors.As(err, &wait) {
		t.Fatalf("upgrade went on without the held key: %v", err)
	}
}
