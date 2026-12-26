package client

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/kazuph/ikesu/internal/endpoint"
)

const (
	// Keys the server has not acknowledged, kept to be sent again.
	unackedInputLimit = 4096
	unackedInputBytes = 4 << 20
	// A key is not sent again to a pane its user may have left long ago.
	inputResumeWait = 30 * time.Second
)

const unconfirmedInputNotice = "届いたか確認できない入力があります。画面を確かめてください"

// inputOrder numbers one endpoint's keys across its connections. A key the
// retired connection wrote can reach the server after a key typed on the
// new one; the server drops it instead of applying it out of order
// (docs/formal/endpoint-supervisor input-order.cfg).
//
// It also keeps the keys the server has not acknowledged. After a reconnect,
// those the server did not process are sent again with their numbers, so they
// are processed once. Only plain text goes again, and only with the pane it
// was typed for: the server refuses it anywhere else. A key typed after one
// that can change the view (a shortcut, a click) has no known pane until the
// server has shown the result.
type inputOrder struct {
	client string
	sent   atomic.Uint64

	mu      sync.Mutex
	unacked []msg
	bytes   int
	target  *endpoint.InputTarget // of the last view shown
	acked   uint64                // the last key that view includes
	unsure  uint64                // the last key that can have changed the view
	lost    bool                  // a typed key was given up
	lostAt  time.Time             // when the connection that carried them ended
}

func newInputOrder() *inputOrder {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil
	}
	return &inputOrder{client: hex.EncodeToString(id[:])}
}

func isNumberedInput(kind string) bool {
	return kind == "input" || kind == "paste" || kind == "workspace_select"
}

// remember keeps a numbered message until the server acknowledges it.
func (o *inputOrder) remember(message msg) {
	o.mu.Lock()
	defer o.mu.Unlock()
	switch kind := inputKind(message); {
	case kind == inputText && o.unsure <= o.acked:
		message.InputTarget = o.target
	case kind == inputCommand:
		o.unsure = message.InputSequence
	}
	o.unacked = append(o.unacked, message)
	o.bytes += len(message.Data)
	if len(o.unacked) > unackedInputLimit || o.bytes > unackedInputBytes {
		o.giveUp()
	}
}

// hold numbers a message typed while no connection can carry it.
func (o *inputOrder) hold(message msg) {
	message.InputSequence = o.sent.Add(1)
	o.remember(message)
}

// giveUp forgets every kept key. What follows would have a hole before it, so
// it has no known pane either until the server shows a view.
func (o *inputOrder) giveUp() {
	o.lost = o.lost || slices.ContainsFunc(o.unacked, isTyped)
	if n := len(o.unacked); n > 0 {
		o.unsure = o.unacked[n-1].InputSequence
	}
	o.discard(len(o.unacked))
}

// discard forgets the first n messages and their contents.
func (o *inputOrder) discard(n int) {
	for _, message := range o.unacked[:n] {
		o.bytes -= len(message.Data)
	}
	o.unacked = slices.Delete(o.unacked, 0, n)
}

func (o *inputOrder) countThrough(sequence uint64) int {
	n := 0
	for n < len(o.unacked) && o.unacked[n].InputSequence <= sequence {
		n++
	}
	return n
}

// shown records a view and the last key the server processed before it.
func (o *inputOrder) shown(sequence uint64, target *endpoint.InputTarget) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.acked, o.target = sequence, target
	o.discard(o.countThrough(sequence))
}

// disconnected records when the connection that carried the keys was lost.
func (o *inputOrder) disconnected(now time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.lostAt.IsZero() {
		o.lostAt = now
	}
}

// expire forgets the text of keys that are too old to be sent again.
func (o *inputOrder) expire(now time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.lostAt.IsZero() && now.Sub(o.lostAt) > inputResumeWait {
		o.giveUp()
	}
}

// settle returns the keys to send on a new connection: the text that follows
// the last key the server processed, up to the first one with no known pane.
// The rest is given up. base is the last key numbered before the connection:
// a workspace the client selected on it goes out in any case.
func (o *inputOrder) settle(processed, base uint64, resume bool, now time.Time) (send []msg, unconfirmed bool) {
	o.expire(now)
	o.mu.Lock()
	defer o.mu.Unlock()
	if resume {
		o.discard(o.countThrough(processed))
	}
	cut := !resume || o.lost
	for _, message := range o.unacked {
		switch {
		case message.Type == "workspace_select" && message.InputSequence > base:
			send = append(send, message)
		case inputKind(message) == inputPassing:
		case !cut && message.InputTarget != nil:
			send = append(send, message)
		default:
			cut = true
			o.lost = o.lost || isTyped(message)
			o.unsure = message.InputSequence
		}
	}
	unconfirmed = o.lost
	o.discard(len(o.unacked))
	for _, message := range send {
		o.unacked = append(o.unacked, message)
		o.bytes += len(message.Data)
	}
	o.lostAt, o.lost = time.Time{}, false
	return send, unconfirmed
}

func (o *inputOrder) typedWaiting() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.ContainsFunc(o.unacked, isTyped)
}

// resumable reports typed keys that a connection made soon could still carry.
func (o *inputOrder) resumable(now time.Time) bool {
	o.expire(now)
	o.mu.Lock()
	lost := !o.lostAt.IsZero()
	o.mu.Unlock()
	return lost && o.typedWaiting()
}

const (
	inputPassing = iota // the pointer moved, the terminal's focus, a key released
	inputText           // reaches the pane and leaves the view as it is
	inputCommand        // anything else
)

var passingInput = regexp.MustCompile(`^(\x1b\[<(3[2-9]|[4-6][0-9]);[0-9;]*[Mm]|\x1b\[[IO]|\x1b\[[0-9:;]*:3[u~A-Z])+$`)

func inputKind(message msg) int {
	if message.Type == "paste" {
		return inputText
	}
	if message.Type != "input" || message.ViewAction != "" || message.EndPrefix || message.SidebarJobs != nil {
		return inputCommand
	}
	data, err := base64.StdEncoding.DecodeString(message.Data)
	if err != nil {
		return inputCommand
	}
	text := string(data)
	if passingInput.MatchString(text) {
		return inputPassing
	}
	if strings.HasPrefix(text, "\x1b[200~") && strings.HasSuffix(text, "\x1b[201~") {
		return inputText
	}
	if text == "" || strings.ContainsFunc(text, func(r rune) bool {
		return unicode.IsControl(r) && r != '\r' && r != '\t' && r != 0x7f
	}) {
		return inputCommand
	}
	return inputText
}

// isTyped tells what a user expects to arrive from pointer and selection
// messages.
func isTyped(message msg) bool {
	if message.Type == "workspace_select" || message.EndPrefix || inputKind(message) == inputPassing {
		return false
	}
	data, _ := base64.StdEncoding.DecodeString(message.Data)
	return message.Type == "paste" || !strings.HasPrefix(string(data), "\x1b[<")
}

func (c *endpointConnection) awaitsResume() bool {
	c.queueMu.Lock()
	defer c.queueMu.Unlock()
	return c.awaitResume
}

// settleInput runs when the connection shows its first view. It decides about
// the keys typed until now and reports whether one may not have arrived.
func (c *endpointConnection) settleInput() bool {
	c.queueMu.Lock()
	defer c.queueMu.Unlock()
	if !c.awaitResume {
		return false
	}
	c.awaitResume = false
	send, unconfirmed := c.order.settle(c.resumeAfter, c.inputBase, c.resumeKnown, time.Now())
	c.queue = append(c.queue, send...)
	for _, signal := range []chan struct{}{c.wake, c.changed} {
		select {
		case signal <- struct{}{}:
		default: // also when nobody waits for a change
		}
	}
	return unconfirmed
}
