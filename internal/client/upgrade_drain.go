package client

import (
	"context"
	"fmt"
	"time"

	"github.com/kazuph/ikesu/internal/input"
)

type upgradeWait string

func (w upgradeWait) Error() string { return string(w) }

const upgradeInputWait, upgradeInputLimit = upgradeWait("input is still arriving before client upgrade"), 5 * time.Second

// awaitUpgradeInput reports whether to wait for the rest of the input. A paste
// or an escape sequence ends by itself; half a character is given up.
func (m *machineClient) awaitUpgradeInput(reader *machineInputState) bool {
	if !m.upgradeInputNoted {
		m.upgradeInputNoted = true
		logUpgradeFailure(m.session, m.clientVersion, m.settings.upgrade.identity, upgradeInputWait)
	}
	at := reader.stuckAt.Load()
	return at == 0 || time.Since(time.Unix(0, at)) < upgradeInputLimit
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
	reader.pending.Store(reader.framer.Pending()) // it stopped before it could say so
	reader.noteStuck(false)
	if m.pending != nil || len(m.settings.retryQueued) != 0 || len(m.endpoints["local"].restartInput) != 0 || len(m.endpoints["local"].restartHeld) != 0 || (len(pending) != 0 && (m.regions == nil || m.endpoints[m.active].connection == nil)) {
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
	if reader.framer.Pending() { // the keys before it were just sent
		if m.awaitUpgradeInput(reader) {
			return upgradeInputWait
		}
		m.settings.upgrade.state.Dropped = ": 入力途中の文字を捨てました。打ち直してください"
	}
	m.upgradeInputNoted = false
	local := m.endpoints["local"]
	if local.restarting || len(local.restartInput) != 0 || len(local.restartHeld) != 0 {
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
	m.awaitInputRead(ctx)
	return nil
}

const inputReadWait, inputReadMark = 2 * time.Second, "client-upgrade"

// awaitInputRead waits until the servers handled the keys sent to them. A
// server that writes to a display that is gone closes the connection, and with
// it the keys it has not read. It answers this check after everything before.
func (m *machineClient) awaitInputRead(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, inputReadWait)
	defer cancel()
	waiting, unknown := map[string]bool{}, false
	for id, e := range m.endpoints {
		if e.connection == nil || e.processedInput >= e.connection.lastSentInput() {
			continue
		}
		if err := e.connection.enqueue(msg{Type: "oyagoi_check", WorkspaceGeneration: inputReadMark}); err != nil {
			unknown = true // a server without the check
			continue
		}
		waiting[id] = true
	}
	for len(waiting) != 0 {
		select {
		case event := <-m.events: // the next client gets a new screen
			if !waiting[event.id] || event.attempt != m.endpoints[event.id].attempt {
				continue
			}
			read := event.message.Type == "oyagoi_check_result" && event.message.WorkspaceGeneration == inputReadMark
			if read || event.err != nil {
				unknown = unknown || !read
				delete(waiting, event.id)
			}
		case <-ctx.Done():
			unknown = true
			clear(waiting)
		}
	}
	if unknown {
		m.settings.upgrade.state.Dropped += ": 直前に打った文字が届いたか確認できません。画面を確かめてください"
	}
}
