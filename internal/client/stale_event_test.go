package client

import (
	"errors"
	"testing"

	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/render"
)

func staleTestConnection() *endpointConnection {
	peer := endpoint.Current()
	return &endpointConnection{writer: &writer{available: peer.Generation, methods: peer.Methods}, wake: make(chan struct{}, 1)}
}

// After the supervisor retires a connection with fail(), the EOF that the
// closed transport still delivers carries the old attempt. It must be ignored:
// backoff advances once per disconnect and the shown reason stays the real
// cause (BUG-C1).
func TestFailRetiresAttemptSoLateEOFIsIgnored(t *testing.T) {
	remote := &managedEndpoint{connection: staleTestConnection(), attempt: 7, status: "online"}
	m := &machineClient{active: "local", settings: &localSettings{}, endpoints: map[string]*managedEndpoint{
		"local": {}, "remote": remote,
	}}
	oldAttempt := remote.attempt

	m.fail("remote", errors.New("render stalled"))
	delay, next, reason := remote.retry.delay, remote.retry.next, remote.reason
	if reason != "render stalled" || remote.connection != nil {
		t.Fatalf("fail did not retire the connection: reason=%q connection=%v", reason, remote.connection)
	}

	// The reader goroutine of the closed transport posts its EOF late.
	m.event(endpointEvent{id: "remote", attempt: oldAttempt, err: errors.New("use of closed network connection")})
	if remote.reason != reason {
		t.Fatalf("stale EOF overwrote the reason: got %q want %q", remote.reason, reason)
	}
	if remote.retry.delay != delay || !remote.retry.next.Equal(next) {
		t.Fatalf("stale EOF advanced backoff again: delay %s -> %s", delay, remote.retry.delay)
	}
}

// A RequestAck snapshot for a non-active machine may retire its own connection
// while it is handled (the pending switch request fails on a broken writer).
// The upgrade replay and the rendered ack must then be skipped instead of
// dereferencing the nil connection and crashing the display client (BUG-C2).
func TestRequestAckSnapshotAfterConnectionFailureDoesNotPanic(t *testing.T) {
	for _, replay := range []bool{false, true} {
		name := "rendered ack"
		if replay {
			name = "upgrade replay"
		}
		t.Run(name, func(t *testing.T) {
			conn := staleTestConnection()
			conn.writeErr = errors.New("broken pipe")
			remote := &managedEndpoint{connection: conn, attempt: 3, status: "online"}
			settings := &localSettings{}
			if replay {
				settings.retryQueued = map[string]queuedUpgradeInput{"remote": {messages: []msg{{Type: "input", Data: "x"}}}}
			}
			m := &machineClient{active: "local", settings: settings, endpoints: map[string]*managedEndpoint{
				"local": {}, "remote": remote,
			}}
			// The switch is not finished yet (input not processed), so the
			// snapshot handler asks for it again and that request hits the
			// broken writer.
			m.pending = &pendingMachine{id: "remote", inputSequence: 1}

			snapshot := render.Input{State: model.New(t.TempDir(), 80, 24)}
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("RequestAck snapshot panicked after the connection failed: %v", r)
					}
				}()
				m.event(endpointEvent{id: "remote", attempt: remote.attempt, message: msg{Type: "snapshot", RequestAck: true, snapshot: &snapshot}})
			}()
			if remote.connection != nil || remote.status != "reconnecting" || remote.reason != "broken pipe" {
				t.Fatalf("the broken connection was not retired: status=%q reason=%q", remote.status, remote.reason)
			}
			if replay && len(m.settings.retryQueued["remote"].messages) != 1 {
				t.Fatalf("queued upgrade input was lost: %+v", m.settings.retryQueued)
			}
		})
	}
}
