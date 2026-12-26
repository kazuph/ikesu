package client

import (
	"bytes"
	"encoding/base64"
	"time"

	"github.com/kazuph/ikesu/internal/endpoint"
)

// Longer than any replacement: 17.3 s measured with 40 panes and six handoffs
// in a row, 120 s if every wait of the server and the reconnect runs out.
const inputHoldLimit, inputHoldBytes = 3 * time.Minute, 64 << 10

// inputHold keeps what is typed while a server is replaced, in memory only. It
// is sent once, after the replacement, or dropped with a notice.
type inputHold struct {
	expires   time.Time
	asked     bool // by "input_hold"; an older server only says "restart"
	restarted bool // "restart" came: the next connection gets the keys
	lost      bool // some of it may not be sent, so none of it is
	size      int
	items     []clipboardItem
}

// holdInput takes a key or a paste. Mouse and focus go their usual way.
func (e *managedEndpoint) holdInput(item clipboardItem) bool {
	mouse := bytes.HasPrefix(item.data, []byte("\x1b[<")) || bytes.HasPrefix(item.data, []byte("\x1b[M"))
	if e.hold == nil || mouse || string(item.data) == "\x1b[I" || string(item.data) == "\x1b[O" {
		return false
	}
	item.data, item.pane = bytes.Clone(item.data), e.shownPane
	e.hold.size += len(item.data)
	e.hold.items = append(e.hold.items, item)
	e.hold.drop(e.hold.lost || e.hold.size > inputHoldBytes)
	return true
}

func (h *inputHold) drop(all bool) {
	if h != nil && all {
		h.lost, h.items = h.lost || len(h.items) != 0, nil
	}
}

// holdDisconnected runs when a connection ends. Without "restart" nobody knows
// what the server handled, and keys already sent on are not sent again.
func (m *machineClient) holdDisconnected(e *managedEndpoint) {
	lost := e.heldSent > e.processedInput
	if e.heldSent = 0; e.hold != nil && !e.hold.restarted {
		lost = lost || e.hold.lost || len(e.hold.items) != 0
		e.hold = nil
	}
	if lost {
		m.notify(endpoint.HeldInputLost)
	}
}

// endHold queues what was typed meanwhile, before any later key is read.
func (m *machineClient) endHold(id string) (err error) {
	e := m.endpoints[id]
	h, w := e.hold, e.connection.writer
	if h == nil {
		return nil
	}
	e.hold = nil
	h.drop(h.asked && (e.guardApproval.takesKeys() || !endpoint.Allows(w.available, 1, w.methods, endpoint.InputHeldMessage)))
	for _, item := range h.items {
		if !h.asked {
			err = m.sendKeyAction(id, item.data, item.action, item.actionIndex)
		} else if h.lost = item.action != "" || item.pane <= 0; h.lost { // a shortcut may move the focus
			break
		} else {
			err = e.connection.enqueue(msg{Type: "input", Data: base64.StdEncoding.EncodeToString(item.data), TargetPane: item.pane})
			e.heldSent = e.connection.lastSentInput()
		}
		if err != nil {
			return err
		}
	}
	if h.lost {
		m.notify(endpoint.HeldInputLost)
	}
	return nil
}
