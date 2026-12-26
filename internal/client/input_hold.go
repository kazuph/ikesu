package client

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"errors"
	"time"

	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/render"
)

// Longer than any replacement: 17.3 s measured with 40 panes and six handoffs
// in a row, 120 s if every wait of the server and the reconnect runs out.
const inputHoldLimit, inputHoldBytes = 3 * time.Minute, 64 << 10

var errInputLost = errors.New(endpoint.HeldInputLost)

// inputHold keeps what is typed while a server is replaced, in memory only. It
// is sent once, after the replacement, or dropped with a notice.
type inputHold struct {
	expires   time.Time
	restarted bool // "restart" came: the next connection gets the keys
	pane      int  // where the server, all keys before the hold handled, puts a letter: -1 nowhere, 0 it is too old to say
	lost      bool // some of it may not be sent, so none of it is
	size      int
	items     []clipboardItem
}

func (e *managedEndpoint) beginHold() {
	e.holds, e.hold = e.holds+1, &inputHold{expires: time.Now().Add(inputHoldLimit)}
}

// answered takes what the server says about the keys before the hold. Two in a
// row that name different panes: nobody knows.
func (h *inputHold) answered(message msg) {
	if h != nil {
		pane := cmp.Or(message.TargetPane, -1)
		h.lost, h.pane = h.lost || !message.InputHeld || h.pane != 0 && h.pane != pane, pane
	}
}

// plainPane is the pane a letter typed on this screen goes to, -1 if a prefix,
// a mode, a menu or a dialog takes it.
func plainPane(in *render.Input) int {
	if in.Prefix || in.ModeHint != "" || in.Copy != nil || in.Dialog != nil || in.Menu != nil || in.Help != nil || in.Settings != nil || in.Navigator != nil || in.State.Mobile() && in.MobileSwitcher {
		return -1
	}
	return in.State.FocusedManagedPane()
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
	if e.hold.lost = e.hold.lost || e.hold.size > inputHoldBytes; e.hold.lost {
		e.hold.items = nil
	}
	return true
}

// holdDisconnected runs when a connection ends. Without "restart" nobody knows
// what the server handled, and keys already sent on are not sent again. With
// all, the next connection is not for the keys either.
func (m *machineClient) holdDisconnected(e *managedEndpoint, all bool) {
	lost := e.heldSent > e.processedInput
	if e.heldSent = 0; e.hold != nil && (all || !e.hold.restarted) {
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
	h := e.hold
	if e.hold = nil; h == nil || len(h.items) == 0 && !h.lost {
		return nil
	}
	if h.lost || e.guardApproval.takesKeys() || !time.Now().Before(h.expires) {
		err = errInputLost
	}
	for i := 0; err == nil && i < len(h.items); i++ {
		if err = errInputLost; h.pane == 0 || h.pane == h.items[i].pane { // else typed on a screen that was out of date
			err = m.sendHeld(e, h.items[i])
		}
	}
	if err != nil {
		m.notify(endpoint.HeldInputLost)
	}
	if errors.Is(err, errInputLost) {
		return nil
	}
	return err
}

// sendHeld sends input to its pane or nowhere. A shortcut may move the focus.
func (m *machineClient) sendHeld(e *managedEndpoint, item clipboardItem) error {
	if w := e.connection.writer; item.action != "" || item.pane <= 0 || !endpoint.Allows(w.available, 1, w.methods, endpoint.InputHeldMessage) {
		return errInputLost
	}
	err := e.connection.enqueue(msg{Type: "input", Data: base64.StdEncoding.EncodeToString(item.data), TargetPane: item.pane})
	e.heldSent = e.connection.lastSentInput()
	return err
}
