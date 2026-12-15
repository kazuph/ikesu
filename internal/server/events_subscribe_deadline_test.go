package server

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/teststate"
)

// A subscriber that stops reading must not keep its goroutine and
// subscription forever: event writes have a deadline, and a missed deadline
// drops the subscriber (BUG-S5).
func TestEventsSubscribeDropsSubscriberThatStopsReading(t *testing.T) {
	teststate.Lock(t)
	old := eventWriteTimeout
	eventWriteTimeout = 200 * time.Millisecond
	t.Cleanup(func() { eventWriteTimeout = old })
	s := newTestServer(t, "events-stalled")
	// More journal than a socket buffer holds, so the replay must block.
	data, _ := json.Marshal(map[string]string{"name": strings.Repeat("w", 4<<10)})
	s.evMu.Lock()
	for range eventJournalCap {
		s.journal = append(s.journal, api.EventEnvelope{Event: "workspace_renamed", Data: data})
	}
	s.evMu.Unlock()

	local, peer := writerSocketPair(t)
	served := make(chan struct{})
	go func() {
		defer close(served)
		s.serveEvents(local, &api.Request{ID: "ev", Method: api.MethodEventsSubscribe,
			Params: api.MarshalParams(api.EventsSubscribeParams{Subscriptions: []api.Subscription{{Type: "workspace.renamed"}}})})
	}()
	select {
	case <-served:
	case <-time.After(3 * time.Second):
		peer.Close() // let the blocked write fail so the goroutine ends
		<-served
		t.Fatal("serveEvents kept writing to a subscriber that stopped reading")
	}
	s.evMu.Lock()
	remaining := len(s.subs)
	s.evMu.Unlock()
	if remaining != 0 {
		t.Fatalf("%d subscriptions left after the stalled subscriber was dropped", remaining)
	}
}
