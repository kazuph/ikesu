package client

import (
	"context"
	"fmt"
	"time"

	"github.com/kazuph/ikesu/internal/input"
)

type upgradeWait string

func (w upgradeWait) Error() string { return string(w) }

// upgradeEnded is the end of the session while the upgrade was prepared.
type upgradeEnded struct{ result pumpResult }

func (upgradeEnded) Error() string { return "the session ended during client upgrade" }

// upgradeInputWait bounds the wait for a busy server to process the last keys.
const upgradeInputWait = 2 * time.Second

// settleUpgradeInput waits until the servers have processed every typed key.
// A key only written is lost when this client closes the connection before
// the server read it.
func (m *machineClient) settleUpgradeInput(ctx context.Context) error {
	timeout := time.NewTimer(upgradeInputWait)
	defer timeout.Stop()
	for {
		awaiting, typed := false, false
		for _, e := range m.endpoints {
			switch {
			case e.inputOrder == nil:
			case e.connection == nil:
				awaiting = awaiting || e.inputOrder.resumable(time.Now())
			case e.connection.order != nil:
				awaiting = awaiting || e.connection.awaitsResume()
				typed = typed || e.inputOrder.typedWaiting()
			}
		}
		if !awaiting && !typed {
			return nil
		}
		select {
		case event := <-m.events:
			if result, done := m.event(event); done {
				return upgradeEnded{result}
			}
		case <-timeout.C:
			if awaiting {
				return upgradeWait("input is waiting for reconnection before client upgrade")
			}
			// The next client asks its user to look.
			m.settings.upgrade.state.Unconfirmed = true
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// prepareUpgrade runs after the terminal reader has stopped, while writers
// and the selected endpoints are still alive.
func (m *machineClient) prepareUpgrade(ctx context.Context, reader *machineInputState, incoming <-chan input.Event) error {
	pending := append([]input.Event(nil), m.held...)
	m.held = nil
	for event := range incoming {
		pending = append(pending, event)
	}
	pending = append(pending, reader.unsent...)
	reader.unsent = nil
	if m.pending != nil || len(m.settings.retryQueued) != 0 || len(m.endpoints["local"].restartInput) != 0 || (len(pending) != 0 && (m.regions == nil || m.endpoints[m.active].connection == nil)) {
		m.held = pending
		return upgradeWait("cannot send pending input before client upgrade")
	}
	for i, event := range pending {
		if err := ctx.Err(); err != nil {
			m.held = append(m.held, pending[i:]...)
			return err
		}
		if err := m.input(event); err != nil {
			m.held = append(m.held, pending[i:]...)
			return fmt.Errorf("send input before client upgrade: %w", err)
		}
		if m.pending != nil {
			m.held = append(m.held, pending[i+1:]...)
			return upgradeWait("input destination is changing during client upgrade")
		}
	}
	if err := m.settleUpgradeInput(ctx); err != nil {
		return err
	}
	local := m.endpoints["local"]
	if local.restarting || len(local.restartInput) != 0 {
		return upgradeWait("local input is waiting for reconnection before client upgrade")
	}
	for id, endpoint := range m.endpoints {
		if endpoint.paste != nil {
			return upgradeWait("clipboard input is pending before client upgrade")
		}
		if endpoint.connection != nil {
			if err := endpoint.connection.waitEmpty(ctx); err != nil {
				return fmt.Errorf("drain %s input before client upgrade: %w", id, err)
			}
		}
	}
	return nil
}
