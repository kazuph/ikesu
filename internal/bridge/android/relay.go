package android

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	frameOpen  byte = 0x01
	frameData  byte = 0x02
	frameClose byte = 0x03
	frameAllow byte = 0x04

	MaxFrame = 65535
)

// Transport abstracts outbound relay data/close operations for Hub testing.
type Transport interface {
	SendData(connKey string, data []byte) bool
	CloseConn(connKey string)
	SetAllow(deviceIDs [][]byte)
}

// RelayTag computes lower-hex HMAC-SHA256(relayKey, label || parts...).
func RelayTag(relayKey []byte, label string, parts ...[]byte) string {
	mac := hmac.New(sha256.New, relayKey)
	_, _ = mac.Write([]byte(label))
	for _, p := range parts {
		_, _ = mac.Write(p)
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// ExpBytes encodes a Unix timestamp (seconds) as big-endian uint64.
func ExpBytes(exp int64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(exp))
	return b[:]
}

// AppTag returns the Authorization tag for an app WebSocket connection.
func AppTag(relay RelayConfig, device16 []byte) string {
	roomBytes, _ := DecodeB64u(relay.Room, 32)
	return RelayTag(relay.RelayKey, "app", roomBytes, device16)
}

// PairTag returns the Authorization tag for a pairing WebSocket connection.
func PairTag(relay RelayConfig, pairing16 []byte, exp int64) string {
	roomBytes, _ := DecodeB64u(relay.Room, 32)
	return RelayTag(relay.RelayKey, "pair", roomBytes, pairing16, ExpBytes(exp))
}

// RelayClient maintains the single outbound WebSocket connection to Cloudflare Relay.
type RelayClient struct {
	Relay          RelayConfig
	OnOpen         func(connKey, role string, idBytes []byte)
	OnData         func(connKey string, data []byte)
	OnClose        func(connKey string)
	OnReset        func()
	Log            func(string)
	MinDelay       time.Duration
	MaxDelay       time.Duration
	PingInterval   time.Duration
	MaxMissedPongs int

	mu         sync.Mutex
	allowMu    sync.Mutex // orders ALLOW writes; held across a write (see writeAllow)
	ws         *websocket.Conn
	allowFrame []byte
	stopped    bool
	delay      time.Duration
	cancel     context.CancelFunc
	wg         sync.WaitGroup

	// afterConnect, if set by a test, runs after a new relay socket is
	// published and before the ALLOW list is resent on it.
	afterConnect func()
}

// NewRelayClient constructs a RelayClient with protocol-standard defaults (25s ping / 2 missed pongs).
func NewRelayClient(relay RelayConfig, logFn func(string)) *RelayClient {
	if logFn == nil {
		logFn = func(string) {}
	}
	return &RelayClient{
		Relay:          relay,
		Log:            logFn,
		MinDelay:       1 * time.Second,
		MaxDelay:       30 * time.Second,
		PingInterval:   25 * time.Second,
		MaxMissedPongs: 2,
		delay:          1 * time.Second,
	}
}

// Start opens the relay WebSocket loop in a background goroutine.
func (c *RelayClient) Start() {
	c.mu.Lock()
	if c.cancel != nil {
		c.mu.Unlock()
		return
	}
	c.stopped = false
	ctx, cancel := context.WithCancel(context.Background())
	c.cancel = cancel
	c.wg.Add(1)
	c.mu.Unlock()
	go c.runLoop(ctx)
}

// Stop terminates the WebSocket connection and waits for clean shutdown.
func (c *RelayClient) Stop() {
	c.mu.Lock()
	c.stopped = true
	if c.cancel != nil {
		c.cancel()
		c.cancel = nil
	}
	ws := c.ws
	c.ws = nil
	c.mu.Unlock()
	if ws != nil {
		_ = ws.CloseNow()
	}
	c.wg.Wait()
}

func (c *RelayClient) runLoop(ctx context.Context) {
	defer c.wg.Done()
	for {
		if ctx.Err() != nil {
			return
		}
		replaced := c.connectOnce(ctx)
		if c.OnReset != nil {
			c.OnReset()
		}
		if ctx.Err() != nil {
			return
		}
		if replaced {
			// BUG-B08 (docs/formal/mobile-session FixReplace): another bridge
			// connected to the same room. Reconnecting would replace it in
			// turn, and both would evict each other (and every phone) forever.
			c.Log("同じ部屋に別の bridge がつながったため、この bridge は中継から外れました。" +
				"つなぎ直しを止めます。2台の PC で同じ relay.json を使っていないか確かめてください")
			c.mu.Lock()
			c.stopped = true
			if c.cancel != nil {
				c.cancel()
				c.cancel = nil
			}
			c.mu.Unlock()
			return
		}
		c.mu.Lock()
		wait := c.delay
		c.delay = min(c.delay*2, c.MaxDelay)
		stopped := c.stopped
		c.mu.Unlock()
		if stopped {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// relayReplacedReason is the close reason the relay room gives a bridge
// socket when a newer bridge connects to the same room (apps/relay room.js).
const relayReplacedReason = "replaced"

// connectOnce runs one relay connection. It reports whether the relay closed
// it because another bridge replaced this one.
func (c *RelayClient) connectOnce(ctx context.Context) (replaced bool) {
	roomBytes, err := DecodeB64u(c.Relay.Room, 32)
	if err != nil {
		c.Log(fmt.Sprintf("中継の接続エラー: %v", err))
		return false
	}
	tag := RelayTag(c.Relay.RelayKey, "bridge", roomBytes)
	wsURL := fmt.Sprintf("%s/v1/bridge/%s", c.Relay.URL, c.Relay.Room)

	dialCtx, dialCancel := context.WithTimeout(ctx, 30*time.Second)
	ws, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization": []string{"IKESU-RELAY " + tag},
		},
	})
	dialCancel()
	if err != nil {
		if ctx.Err() == nil {
			c.Log(fmt.Sprintf("中継のエラー: %v", err))
		}
		return false
	}
	ws.SetReadLimit(MaxFrame + 17)

	c.mu.Lock()
	c.ws = ws
	c.delay = c.MinDelay
	c.mu.Unlock()

	defer func() {
		_ = ws.CloseNow()
		c.mu.Lock()
		if c.ws == ws {
			c.ws = nil
		}
		c.mu.Unlock()
	}()

	if c.afterConnect != nil {
		c.afterConnect()
	}
	if c.writeAllow(ctx, ws) != nil {
		return false
	}
	c.Log("中継につながりました")

	inbox := c.newInbox()
	defer inbox.stop()

	pingCancel := func() {}
	if c.PingInterval > 0 {
		pctx, pcancel := context.WithCancel(ctx)
		pingCancel = pcancel
		go c.pingLoop(pctx, ws)
	}
	defer pingCancel()

	for {
		msgType, data, err := ws.Read(ctx)
		if err != nil {
			var ce websocket.CloseError
			if errors.As(err, &ce) && ce.Reason == relayReplacedReason {
				return true
			}
			if ctx.Err() == nil {
				c.Log(fmt.Sprintf("中継のエラー: %v", err))
			}
			return false
		}
		if msgType != websocket.MessageBinary || len(data) < 17 {
			continue
		}
		kind := data[0]
		keyHex := hex.EncodeToString(data[1:17])
		switch kind {
		case frameOpen:
			if len(data) == 17+1+16 && (data[17] == 1 || data[17] == 2) {
				role := "app"
				if data[17] == 2 {
					role = "pair"
				}
				if c.OnOpen != nil {
					c.OnOpen(keyHex, role, append([]byte(nil), data[18:]...))
				}
			}
		case frameData:
			if c.OnData != nil {
				inbox.push(keyHex, append([]byte(nil), data[17:]...))
			}
		case frameClose:
			if len(data) == 17 {
				inbox.drop(keyHex)
				if c.OnClose != nil {
					c.OnClose(keyHex)
				}
			}
		}
	}
}

// Per-connection bounds for messages waiting behind a slow handler (an
// Answer can take 30 s per try). The relay lets one phone send 200 messages
// or 4 MiB a second; beyond these bounds the phone is out of step with the
// bridge and its connection is closed rather than buffered without limit.
const (
	maxQueuedFrames = 1024
	maxQueuedBytes  = 8 << 20
)

// relayInbox hands DATA frames to OnData off the relay read loop (BUG-B05):
// one worker per connection key delivers that connection's frames in
// arrival order, so a slow message delays only its own phone, never other
// phones or the read loop that answers the relay's pings. OPEN and CLOSE
// stay on the read loop: OPEN is handled before any DATA of its key is
// queued, and CLOSE discards what the closed connection still had queued.
type relayInbox struct {
	c       *RelayClient
	mu      sync.Mutex
	queues  map[string]*connQueue
	stopped bool
}

type connQueue struct {
	frames  [][]byte
	bytes   int
	running bool
	dead    bool // closed or overflowed: drop the rest, keep the key until the worker ends
}

func (c *RelayClient) newInbox() *relayInbox {
	return &relayInbox{c: c, queues: make(map[string]*connQueue)}
}

func (in *relayInbox) push(key string, data []byte) {
	in.mu.Lock()
	if in.stopped {
		in.mu.Unlock()
		return
	}
	q := in.queues[key]
	if q == nil {
		q = &connQueue{}
		in.queues[key] = q
	}
	if q.dead {
		in.mu.Unlock()
		return
	}
	if len(q.frames) >= maxQueuedFrames || q.bytes+len(data) > maxQueuedBytes {
		in.kill(key, q)
		in.mu.Unlock()
		in.c.Log("1台のスマホからの通信が処理に追いつかないため、その接続を切りました")
		in.c.CloseConn(key)
		if in.c.OnClose != nil {
			in.c.OnClose(key)
		}
		return
	}
	q.frames = append(q.frames, data)
	q.bytes += len(data)
	if !q.running {
		q.running = true
		in.c.wg.Add(1)
		go in.run(key, q)
	}
	in.mu.Unlock()
}

// kill drops a connection's queued frames; in.mu must be held.
func (in *relayInbox) kill(key string, q *connQueue) {
	q.frames = nil
	q.bytes = 0
	q.dead = true
	if !q.running {
		delete(in.queues, key)
	}
}

func (in *relayInbox) drop(key string) {
	in.mu.Lock()
	if q := in.queues[key]; q != nil {
		in.kill(key, q)
	}
	in.mu.Unlock()
}

func (in *relayInbox) run(key string, q *connQueue) {
	defer in.c.wg.Done()
	for {
		in.mu.Lock()
		if in.stopped || len(q.frames) == 0 {
			q.running = false
			if in.queues[key] == q {
				delete(in.queues, key)
			}
			in.mu.Unlock()
			return
		}
		data := q.frames[0]
		q.frames[0] = nil
		q.frames = q.frames[1:]
		q.bytes -= len(data)
		in.mu.Unlock()
		in.c.OnData(key, data)
	}
}

// stop discards every queued frame when the relay connection ends; the
// sessions are reset right after. A handler already running finishes.
func (in *relayInbox) stop() {
	in.mu.Lock()
	in.stopped = true
	for _, q := range in.queues {
		q.frames = nil
		q.bytes = 0
	}
	in.mu.Unlock()
}

func (c *RelayClient) pingLoop(ctx context.Context, ws *websocket.Conn) {
	maxMissed := max(1, c.MaxMissedPongs)
	missed := 0
	ticker := time.NewTicker(c.PingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pctx, cancel := context.WithTimeout(ctx, min(c.PingInterval, 15*time.Second))
			err := ws.Ping(pctx)
			cancel()
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				missed++
				if missed >= maxMissed {
					c.Log("中継から pong が来ないので、つなぎ直します")
					_ = ws.CloseNow()
					return
				}
			} else {
				missed = 0
			}
		}
	}
}

func buildFrame(kind byte, keyHex string, body []byte) ([]byte, error) {
	connBytes, err := hex.DecodeString(keyHex)
	if err != nil || len(connBytes) != 16 {
		return nil, fmt.Errorf("invalid conn key %q", keyHex)
	}
	buf := make([]byte, 1+16+len(body))
	buf[0] = kind
	copy(buf[1:17], connBytes)
	copy(buf[17:], body)
	return buf, nil
}

// SetAllow sends the full permitted device ID list (frame 0x04) to the relay room.
func (c *RelayClient) SetAllow(ids [][]byte) {
	if len(ids) > MaxAllow {
		c.Log("登録端末が多すぎて中継へ一覧を送れません。中継ではすべての端末を断ります")
		ids = nil
	}
	frame := make([]byte, 17+len(ids)*16)
	frame[0] = frameAllow
	offset := 17
	for _, id := range ids {
		if len(id) != 16 {
			continue
		}
		copy(frame[offset:offset+16], id)
		offset += 16
	}
	frame = frame[:offset]

	c.allowMu.Lock()
	defer c.allowMu.Unlock()
	c.mu.Lock()
	c.allowFrame = frame
	ws := c.ws
	c.mu.Unlock()
	if ws != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = ws.Write(ctx, websocket.MessageBinary, frame)
		cancel()
	}
}

// writeAllow resends the ALLOW list on a new relay socket (BUG-B06,
// docs/formal/mobile-session FixAllow). It reads the list and writes it
// under allowMu, the lock SetAllow holds from storing a list until its write
// finishes. So the list resent here is the newest one at the time of the
// write, and a later SetAllow writes after it: the last ALLOW the relay
// stores is always the newest list.
func (c *RelayClient) writeAllow(ctx context.Context, ws *websocket.Conn) error {
	c.allowMu.Lock()
	defer c.allowMu.Unlock()
	c.mu.Lock()
	allow := c.allowFrame
	c.mu.Unlock()
	if len(allow) == 0 {
		return nil
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return ws.Write(wctx, websocket.MessageBinary, allow)
}

// SendData frames a Noise packet (frame 0x02) over the open relay WebSocket.
func (c *RelayClient) SendData(connKey string, data []byte) bool {
	if len(data) > MaxFrame {
		c.Log("1通が 65,535 バイトを超えています")
		return false
	}
	c.mu.Lock()
	ws := c.ws
	c.mu.Unlock()
	if ws == nil {
		return false
	}
	frame, err := buildFrame(frameData, connKey, data)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	err = ws.Write(ctx, websocket.MessageBinary, frame)
	cancel()
	return err == nil
}

// CloseConn requests the relay to close an app/pair WebSocket (frame 0x03).
func (c *RelayClient) CloseConn(connKey string) {
	c.mu.Lock()
	ws := c.ws
	c.mu.Unlock()
	if ws == nil {
		return
	}
	frame, err := buildFrame(frameClose, connKey, nil)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = ws.Write(ctx, websocket.MessageBinary, frame)
	cancel()
}
