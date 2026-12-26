package client

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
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
// (docs/formal/endpoint-supervisor input-order.cfg). It also keeps the keys
// the server has not acknowledged, so that a replaced server's successor
// gets those the old one did not process. A number never changes, so a key
// sent again on several connections is still processed once.
type inputOrder struct {
	client string
	sent   atomic.Uint64

	mu      sync.Mutex
	unacked []msg
	bytes   int
	// dropped is the last typed key given up because too many were waiting.
	dropped uint64
	lostAt  time.Time
}

func isNumberedInput(kind string) bool {
	return kind == "input" || kind == "paste" || kind == "workspace_select"
}

// remember keeps a numbered message until the server acknowledges it.
func (o *inputOrder) remember(message msg) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.unacked = append(o.unacked, message)
	o.bytes += len(message.Data)
	for len(o.unacked) > unackedInputLimit || o.bytes > unackedInputBytes && len(o.unacked) > 1 {
		if isTyped(o.unacked[0]) {
			o.dropped = o.unacked[0].InputSequence
		}
		o.discard(1)
	}
}

// discard forgets the first n messages and their contents.
func (o *inputOrder) discard(n int) {
	for _, message := range o.unacked[:n] {
		o.bytes -= len(message.Data)
	}
	o.unacked = slices.Delete(o.unacked, 0, n)
}

func (o *inputOrder) acknowledge(sequence uint64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.discard(o.countThrough(sequence))
}

func (o *inputOrder) countThrough(sequence uint64) int {
	n := 0
	for n < len(o.unacked) && o.unacked[n].InputSequence <= sequence {
		n++
	}
	return n
}

// hold numbers a message typed while no connection can carry it.
func (o *inputOrder) hold(message msg) uint64 {
	message.InputSequence = o.sent.Add(1)
	o.remember(message)
	return message.InputSequence
}

func (o *inputOrder) after(sequence uint64) []msg {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.unacked[o.countThrough(sequence):])
}

func (o *inputOrder) typedWaiting() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.ContainsFunc(o.unacked, isTyped)
}

// resumable reports typed keys that a connection made soon could still carry.
func (o *inputOrder) resumable(now time.Time) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return !o.lostAt.IsZero() && now.Sub(o.lostAt) <= inputResumeWait && slices.ContainsFunc(o.unacked, isTyped)
}

// disconnected records when the connection that carried the keys was lost.
func (o *inputOrder) disconnected(now time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.lostAt.IsZero() {
		o.lostAt = now
	}
}

// settle decides what happens to the keys typed before the current
// connection. processed is the last key the server handled; resume is false
// if the server cannot tell or the keys would reach another pane. It returns
// the messages to send now, which include those typed since (above base),
// and whether a typed key was given up.
func (o *inputOrder) settle(processed, base uint64, resume bool, now time.Time) (send []msg, unconfirmed bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.discard(o.countThrough(processed))
	unconfirmed = o.dropped > processed
	if !resume || !o.lostAt.IsZero() && now.Sub(o.lostAt) > inputResumeWait {
		stale := o.countThrough(base)
		unconfirmed = unconfirmed || slices.ContainsFunc(o.unacked[:stale], isTyped)
		o.discard(stale)
	}
	o.lostAt, o.dropped = time.Time{}, 0
	return slices.Clone(o.unacked), unconfirmed
}

// isTyped tells a key or paste from mouse, focus and selection messages.
func isTyped(message msg) bool {
	if message.Type != "input" {
		return message.Type == "paste"
	}
	data, err := base64.StdEncoding.DecodeString(message.Data)
	if err != nil || len(data) == 0 {
		return false
	}
	text := string(data)
	return !strings.HasPrefix(text, "\x1b[<") && text != "\x1b[I" && text != "\x1b[O"
}

func newInputOrder() *inputOrder {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil
	}
	return &inputOrder{client: hex.EncodeToString(id[:])}
}

func (c *endpointConnection) awaitsResume() bool {
	c.queueMu.Lock()
	defer c.queueMu.Unlock()
	return c.awaitResume
}

// settleInput ends the wait for the server's answer about earlier keys.
func (c *endpointConnection) settleInput(processed uint64, resume bool) (unconfirmed bool) {
	c.queueMu.Lock()
	defer c.queueMu.Unlock()
	if c.order == nil {
		return false
	}
	send, unconfirmed := c.order.settle(processed, c.inputBase, resume, time.Now())
	if !c.awaitResume {
		// Nothing waited: keys typed on this connection are queued already.
		return unconfirmed
	}
	c.awaitResume = false
	c.queue = append(c.queue, send...)
	if c.changed != nil {
		select {
		case c.changed <- struct{}{}:
		default:
		}
	}
	select {
	case c.wake <- struct{}{}:
	default:
	}
	return unconfirmed
}
