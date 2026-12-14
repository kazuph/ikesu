package server

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/teststate"
)

func TestTimeoutMSBounds(t *testing.T) {
	if d, ok := timeoutMS(nil, 7*time.Second); !ok || d != 7*time.Second {
		t.Fatalf("absent timeout = %v %v", d, ok)
	}
	limit := maxTimeoutMS
	if d, ok := timeoutMS(&limit, 0); !ok || d <= 0 {
		t.Fatalf("largest timeout = %v %v", d, ok)
	}
	for _, ms := range []uint64{maxTimeoutMS + 1, math.MaxUint64} {
		if d, ok := timeoutMS(&ms, 0); ok {
			t.Fatalf("timeout_ms %d accepted as %v", ms, d)
		}
	}
}

// events.wait and pane.wait_for_output must refuse a timeout_ms that would
// overflow time.Duration instead of timing out at once on a negative
// duration (BUG-S4), the same way decision.wait and agent.prompt do.
func TestEventWaitsRejectOverflowingTimeout(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "timeout-overflow")
	appDone := make(chan struct{})
	go func() { s.app.Run(); close(appDone) }()
	defer func() { s.app.Stop(); <-appDone }()
	huge := uint64(math.MaxUint64)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	for name, call := range map[string]func() api.Response{
		"events.wait": func() api.Response {
			return s.eventsWait(ctx, &api.Request{ID: "w", Method: api.MethodEventsWait, Params: api.MarshalParams(api.EventsWaitParams{
				MatchEvent: map[string]any{"event": "pane_agent_status_changed"}, TimeoutMs: &huge})})
		},
		"pane.wait_for_output": func() api.Response {
			return s.waitForOutput(ctx, &api.Request{ID: "w", Method: api.MethodPaneWaitForOutput, Params: api.MarshalParams(api.PaneWaitForOutputParams{
				PaneID: "p1", Match: api.OutputMatch{Type: "substring", Value: "never"}, TimeoutMs: &huge})})
		},
	} {
		response := call()
		if response.Err == nil || response.Err.Code != api.ErrInvalidRequest || response.Err.Message != timeoutMSTooLarge {
			t.Errorf("%s with timeout_ms=%d: %+v", name, huge, response.Err)
		}
	}
}
