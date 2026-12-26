package client

import (
	"context"
	"encoding/json"
	"errors"

	"io"

	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/input"
)

func TestUpgradeWaitEmptyPreservesBlockedSocketQueue(t *testing.T) {
	server, stream := shutdownSocketPair(t)
	peer := endpoint.Current()
	c := &endpointConnection{writer: &writer{conn: stream, available: peer.Generation, methods: peer.Methods}, wake: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.writeQueued(ctx) }()
	if err := c.enqueue(msg{Type: "input", Data: strings.Repeat("e", 1<<20)}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(server, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	deadline, stop := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer stop()
	m := &machineClient{ctx: ctx, settings: &localSettings{}, active: "local", endpoints: map[string]*managedEndpoint{"local": {connection: c}}}
	incoming := make(chan input.Event)
	close(incoming)
	if err := m.prepareUpgrade(deadline, &machineInputState{}, incoming); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("blocked write: %v", err)
	}
	c.queueMu.Lock()
	pending := len(c.queue)
	c.queueMu.Unlock()
	if pending != 1 {
		t.Fatalf("pending input lost: %d", pending)
	}
	cancel()
	stream.Close()
	<-done
}

func TestUpgradeWaitEmptyCompletesAfterDelivery(t *testing.T) {
	server, stream := shutdownSocketPair(t)
	peer := endpoint.Current()
	c := &endpointConnection{writer: &writer{conn: stream, available: peer.Generation, methods: peer.Methods}, wake: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.writeQueued(ctx) }()
	if err := c.enqueue(msg{Type: "input", Data: "YQ=="}); err != nil {
		t.Fatal(err)
	}
	var message msg
	if err := json.NewDecoder(server).Decode(&message); err != nil {
		t.Fatal(err)
	}
	if message.Data != "YQ==" {
		t.Fatalf("unexpected input: %+v", message)
	}
	deadline, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if err := c.waitEmpty(deadline); err != nil {
		t.Fatal(err)
	}
	cancel()
	stream.Close()
	<-done
}

// Half a paste must neither be handed to the next client nor be cut in two:
// the upgrade waits, and everything stays in this client.
func TestUpgradeWaitsForTheEndOfAPaste(t *testing.T) {
	reader := &machineInputState{unsent: []input.Event{{Kind: input.KindKey, Raw: []byte("b")}}}
	reader.framer.Push([]byte("\x1b[200~first half"))
	incoming := make(chan input.Event, 1)
	incoming <- input.Event{Kind: input.KindKey, Raw: []byte("a")}
	close(incoming)
	m := &machineClient{ctx: t.Context(), settings: &localSettings{}, active: "local", endpoints: map[string]*managedEndpoint{"local": {}}}
	var wait upgradeWait
	if err := m.prepareUpgrade(t.Context(), reader, incoming); !errors.As(err, &wait) {
		t.Fatalf("upgrade went on during a paste: %v", err)
	}
	if len(m.held) != 2 || string(m.held[0].Raw)+string(m.held[1].Raw) != "ab" {
		t.Fatalf("earlier keys = %+v", m.held)
	}
	if got := reader.framer.Push([]byte(", second half\x1b[201~")); len(got) != 1 || got[0].Text != "first half, second half" {
		t.Fatalf("paste after the attempt = %+v", got)
	}
}

func TestUpgradeEnvironmentHasNoInput(t *testing.T) {
	state := upgradeState{Session: "s", PendingInput: []byte("\x1b[200~secret"), Reason: "why"}
	variable, err := state.environment()
	if err != nil || strings.Contains(variable, "pending_input") || strings.Contains(variable, "c2VjcmV0") || !strings.Contains(variable, "why") {
		t.Fatalf("environment %q: %v", variable, err)
	}
	if string(state.PendingInput) != "\x1b[200~secret" {
		t.Fatal("the running client lost its own copy")
	}
}
