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
// the upgrade waits, and the keys typed before it go out before it.
func TestUpgradeWaitsForTheEndOfAPaste(t *testing.T) {
	_, stream := shutdownSocketPair(t)
	peer := endpoint.Current()
	c := &endpointConnection{writer: &writer{conn: stream, available: peer.Generation, methods: peer.Methods}, wake: make(chan struct{}, 1)}
	reader := &machineInputState{}
	reader.framer.Push([]byte("\x1b[200~first half"))
	m := &machineClient{ctx: t.Context(), settings: &localSettings{}, active: "local", endpoints: map[string]*managedEndpoint{"local": {connection: c}}}
	incoming := make(chan input.Event)
	close(incoming)
	var wait upgradeWait
	if err := m.prepareUpgrade(t.Context(), reader, incoming); !errors.As(err, &wait) {
		t.Fatalf("upgrade went on during a paste: %v", err)
	}
	if len(m.held) != 0 {
		t.Fatalf("keys left for after the paste: %+v", m.held)
	}
	if reason := upgradeFailureReason(wait); !strings.Contains(reason, "still arriving") {
		t.Fatalf("the log says %q", reason)
	}
	if got := reader.framer.Push([]byte(", second half\x1b[201~")); len(got) != 1 || got[0].Text != "first half, second half" {
		t.Fatalf("paste after the attempt = %+v", got)
	}
}

// Input an older client handed over never goes into an environment again. If
// it was the start of a paste, that client learns so much on a rollback: it
// reads the rest as a paste, whose line ends run nothing.
func TestUpgradeEnvironmentHasNoInput(t *testing.T) {
	for pending, want := range map[string]string{"\x1b[200~secret": "paste", "secret\xe3\x81": "key", "": "key"} {
		state := upgradeState{Session: "s", PendingInput: []byte(pending), Reason: "why"}
		variable, err := state.environment()
		if err != nil {
			t.Fatalf("environment %q: %v", variable, err)
		}
		var next upgradeState
		if err := json.Unmarshal([]byte(strings.TrimPrefix(variable, upgradeEnv+"=")), &next); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(next.PendingInput), "secret") || !strings.Contains(next.Reason, "why") {
			t.Fatalf("handed over %q, %q", next.PendingInput, next.Reason)
		}
		var framer input.Framer
		framer.Push(next.PendingInput)
		events := framer.Push([]byte("rm\r"))
		if want == "key" {
			if len(events) != 3 {
				t.Errorf("after %q: %+v", pending, events)
			}
			continue
		}
		if len(events) != 0 || !strings.Contains(next.Reason, "貼り付けの前半") {
			t.Errorf("the rest of a paste became keys: %+v, reason %q", events, next.Reason)
		}
		if events = framer.Push([]byte("\x1b[201~")); len(events) != 1 || events[0].Kind != input.KindPaste {
			t.Errorf("the rest of a paste = %+v", events)
		}
	}
}
