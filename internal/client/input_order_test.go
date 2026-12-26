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
	"github.com/kazuph/ikesu/internal/machine"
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
	first.settleInput()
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
	answer(second, 2, true)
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

// answer is the server's input_resume and the first view that follows it.
func answer(c *endpointConnection, processed uint64, known bool) (unconfirmed bool) {
	c.resumeAfter, c.resumeKnown = processed, known
	unconfirmed = c.settleInput()
	c.order.shown(processed, &endpoint.InputTarget{Workspace: 1, Tab: 1, Pane: 1})
	return unconfirmed
}

func queuedTargets(c *endpointConnection) (targets []*endpoint.InputTarget) {
	c.queueMu.Lock()
	defer c.queueMu.Unlock()
	for _, m := range c.queue {
		targets = append(targets, m.InputTarget)
	}
	return targets
}

// The successor of a replaced server gets the keys its predecessor did not
// process with their numbers and the pane they were typed for, before those
// typed since, also when that connection is lost too.
func TestUnprocessedKeysFollowTheReplacedServer(t *testing.T) {
	order := newInputOrder()
	first, _ := connectOrdered(t, endpoint.Current(), order)
	if answer(first, 0, false) {
		t.Fatal("a first connection reported lost input")
	}
	typeKeys(t, first, "abcde")
	order.shown(1, &endpoint.InputTarget{Workspace: 1, Tab: 1, Pane: 1})
	order.disconnected(time.Now())

	second, hello := connectOrdered(t, endpoint.Current(), order)
	if hello.InputSequence != 5 {
		t.Fatalf("hello sequence = %d, want 5", hello.InputSequence)
	}
	typeKeys(t, second, "f") // still looking at the old view
	if got := queuedKeys(second); got != "" {
		t.Fatalf("%q was sent before the server said where to go on", got)
	}
	if answer(second, 3, true) {
		t.Fatal("resent keys were reported as lost")
	}
	typeKeys(t, second, "g")
	if got := queuedKeys(second); got != "defg" {
		t.Fatalf("second connection sends %q, want defg", got)
	}
	if got := queuedSequences(second); !slices.Equal(got, []uint64{4, 5, 6, 7}) {
		t.Fatalf("resent sequences = %v, want the original numbers", got)
	}
	for i, target := range queuedTargets(second) {
		if blind := i < 3; blind != (target != nil) || blind && target.Pane != 1 {
			t.Errorf("key %d has target %+v", i, target)
		}
	}

	// The second connection ends after the server processed d and e.
	order.disconnected(time.Now())
	third, _ := connectOrdered(t, endpoint.Current(), order)
	if answer(third, 5, true) || queuedKeys(third) != "fg" {
		t.Fatalf("third connection sends %q, want fg", queuedKeys(third))
	}
}

// Only text whose pane is known goes again. The rest is given up and
// reported, and nothing typed blindly follows a gap.
func TestUnconfirmedKeysAreNotSentAgain(t *testing.T) {
	for name, test := range map[string]struct {
		keys      []string
		processed uint64
		unknown   bool
		noTarget  bool // a menu, a dialog or the prefix took the keys
		lostFor   time.Duration
		want      string
		notice    bool
	}{
		"text":                    {keys: []string{"a", "b", "\r", "語"}, processed: 1, want: "b\r語x"},
		"everything processed":    {keys: []string{"a", "b"}, processed: 2, want: "x"},
		"unknown to the server":   {keys: []string{"a"}, unknown: true, notice: true},
		"away for too long":       {keys: []string{"a", "b"}, processed: 1, lostFor: time.Minute, notice: true},
		"in a menu":               {keys: []string{"a"}, noTarget: true, notice: true},
		"after a shortcut":        {keys: []string{"a", "\x02", "b"}, notice: true, want: "a"},
		"shortcut was processed":  {keys: []string{"\x02", "b"}, processed: 1, notice: true},
		"after a click":           {keys: []string{"\x1b[<0;3;4M", "b"}, notice: true},
		"pointer, focus, release": {keys: []string{"\x1b[<35;3;4M", "\x1b[I", "\x1b[97;1:3u"}, want: "x"},
	} {
		t.Run(name, func(t *testing.T) {
			order := newInputOrder()
			first, _ := connectOrdered(t, endpoint.Current(), order)
			answer(first, 0, false)
			if test.noTarget {
				order.shown(0, nil)
			}
			for _, key := range test.keys {
				if err := first.enqueue(msg{Type: "input", Data: base64.StdEncoding.EncodeToString([]byte(key))}); err != nil {
					t.Fatal(err)
				}
			}
			order.disconnected(time.Now().Add(-test.lostFor))
			second, _ := connectOrdered(t, endpoint.Current(), order)
			typeKeys(t, second, "x") // before the new view
			if got := answer(second, test.processed, !test.unknown); got != test.notice {
				t.Errorf("unconfirmed = %v, want %v", got, test.notice)
			}
			if got := queuedKeys(second); got != test.want {
				t.Errorf("sends %q, want %q", got, test.want)
			}
			// From the new view on, typing works as ever.
			before := queuedKeys(second)
			typeKeys(t, second, "y")
			if got := queuedKeys(second); got != before+"y" {
				t.Errorf("sends %q after the new view", got)
			}
		})
	}
}

// A workspace the client selects on the new connection is never held back.
func TestSelectionOnTheNewConnectionGoesOut(t *testing.T) {
	order := newInputOrder()
	first, _ := connectOrdered(t, endpoint.Current(), order)
	answer(first, 0, false)
	for _, message := range []msg{{Type: "workspace_select", Workspace: 1}, {Type: "input", Data: "YQ=="}} {
		if err := first.enqueue(message); err != nil {
			t.Fatal(err)
		}
	}
	order.disconnected(time.Now())
	second, _ := connectOrdered(t, endpoint.Current(), order)
	if err := second.enqueue(msg{Type: "workspace_select", Workspace: 2}); err != nil {
		t.Fatal(err)
	}
	if !answer(second, 0, true) {
		t.Error("a key typed after the lost selection was not reported")
	}
	if len(second.queue) != 1 || second.queue[0].Workspace != 2 {
		t.Fatalf("sends %+v", second.queue)
	}
}

// Servers before input_resume cannot say how far they or their predecessor
// got, so nothing is sent again, also not what was typed meanwhile.
func TestOlderServerGetsNoKeysAgain(t *testing.T) {
	for name, peer := range map[string]endpoint.Peer{
		"without input_resume": withoutMethod(endpoint.Current(), endpoint.InputResumeMethod),
		"without input_order":  withoutMethod(endpoint.Current(), endpoint.InputResumeMethod, endpoint.InputOrderMethod),
	} {
		t.Run(name, func(t *testing.T) {
			e := &managedEndpoint{inputOrder: newInputOrder(), attempt: 1, profile: machine.Profile{ID: "remote"}}
			m := &machineClient{active: "local", settings: &localSettings{}, endpoints: map[string]*managedEndpoint{"local": {}, "remote": e}}
			first, _ := connectOrdered(t, endpoint.Current(), e.inputOrder)
			answer(first, 0, false)
			typeKeys(t, first, "abc")
			c, _ := connectOrdered(t, peer, e.inputOrder)
			e.inputOrder.hold(msg{Type: "input", Data: "ZA=="}) // while it connected
			m.event(endpointEvent{id: "remote", attempt: 1, connection: c})
			if c.awaitResume {
				t.Fatal("waits for an answer an older server never sends")
			}
			if m.notice != unconfirmedInputNotice || e.inputOrder.typedWaiting() {
				t.Fatalf("notice %q, still keeps keys: %v", m.notice, e.inputOrder.typedWaiting())
			}
			typeKeys(t, c, "x")
			if got := queuedKeys(c); got != "x" {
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
}

// A key typed after a write failed, before the loss is reported, is kept.
func TestKeyTypedOnABrokenConnectionIsKept(t *testing.T) {
	order := newInputOrder()
	first, _ := connectOrdered(t, endpoint.Current(), order)
	answer(first, 0, false)
	typeKeys(t, first, "a")
	first.queueMu.Lock()
	first.writeErr = errors.New("broken pipe")
	first.queueMu.Unlock()
	typeKeys(t, first, "b")
	second, _ := connectOrdered(t, endpoint.Current(), order)
	answer(second, 1, true)
	if got := queuedKeys(second); got != "b" {
		t.Fatalf("sends %q, want b", got)
	}
}

// Beyond the limit everything is forgotten, not only the first keys: what
// follows a hole must not arrive alone. Old keys do not stay in memory.
func TestUnackedInputIsBounded(t *testing.T) {
	order := newInputOrder()
	order.shown(0, &endpoint.InputTarget{Pane: 1})
	for range unackedInputLimit + 10 {
		order.hold(msg{Type: "input", Data: "aw=="})
	}
	if len(order.unacked) > 10 || order.bytes > 40 {
		t.Fatalf("keeps %d keys, %d bytes", len(order.unacked), order.bytes)
	}
	if send, unconfirmed := order.settle(0, order.sent.Load(), true, time.Now()); !unconfirmed || len(send) != 0 {
		t.Fatalf("sends %d keys after a hole, reported %v", len(send), unconfirmed)
	}
	order.hold(msg{Type: "paste", Data: "cGFzc3dvcmQ="})
	lost := time.Now()
	order.disconnected(lost)
	if !order.resumable(lost.Add(time.Second)) {
		t.Fatal("a fresh key cannot be sent again")
	}
	if order.resumable(lost.Add(inputResumeWait+time.Second)) || len(order.unacked) != 0 || order.bytes != 0 {
		t.Fatalf("keeps %d old keys", len(order.unacked))
	}
	if _, unconfirmed := order.settle(0, 0, true, lost.Add(time.Hour)); !unconfirmed {
		t.Fatal("the forgotten paste was not reported")
	}
}

// The client replaces itself only after the server processed the last key.
func TestUpgradeWaitsForProcessedKeys(t *testing.T) {
	e := &managedEndpoint{inputOrder: newInputOrder(), attempt: 1}
	e.connection, _ = connectOrdered(t, endpoint.Current(), e.inputOrder)
	m := &machineClient{endpoints: map[string]*managedEndpoint{"local": e}, events: make(chan endpointEvent), settings: &localSettings{upgrade: &upgradeCandidate{}}}
	answer(e.connection, 0, false)
	typeKeys(t, e.connection, "a")
	settled := make(chan error, 1)
	go func() { settled <- m.settleUpgradeInput(t.Context()) }()
	select {
	case err := <-settled:
		t.Fatalf("settled with an unprocessed key: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	e.inputOrder.shown(1, nil)
	m.events <- endpointEvent{id: "local", attempt: 0}
	if err := <-settled; err != nil || m.settings.upgrade.state.Unconfirmed {
		t.Fatal(err, m.settings.upgrade.state.Unconfirmed)
	}

	// A server that stays busy does not hold the upgrade up, but the next
	// client says that a key may be missing.
	typeKeys(t, e.connection, "b")
	if err := m.settleUpgradeInput(t.Context()); err != nil || !m.settings.upgrade.state.Unconfirmed {
		t.Fatal(err, m.settings.upgrade.state.Unconfirmed)
	}
}

func TestUpgradeWaitsForAReplacedServer(t *testing.T) {
	e := &managedEndpoint{inputOrder: newInputOrder()}
	e.inputOrder.hold(msg{Type: "paste", Data: "eA=="})
	e.inputOrder.disconnected(time.Now())
	m := &machineClient{endpoints: map[string]*managedEndpoint{"remote": e}, events: make(chan endpointEvent), settings: &localSettings{upgrade: &upgradeCandidate{}}}
	var wait upgradeWait
	if err := m.settleUpgradeInput(t.Context()); !errors.As(err, &wait) {
		t.Fatalf("upgrade went on without the held key: %v", err)
	}
}
