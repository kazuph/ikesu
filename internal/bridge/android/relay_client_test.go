package android

import (
	"bytes"
	"context"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// fakeRelay is a local WebSocket server standing in for the relay room: each
// accepted bridge socket is handed to the test through conns.
type fakeRelay struct {
	srv   *httptest.Server
	conns chan *websocket.Conn
	done  chan struct{}
}

func newFakeRelay(t *testing.T) *fakeRelay {
	t.Helper()
	f := &fakeRelay{conns: make(chan *websocket.Conn, 8), done: make(chan struct{})}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ws.SetReadLimit(1 << 20)
		f.conns <- ws
		<-f.done
	}))
	t.Cleanup(func() {
		close(f.done)
		f.srv.Close()
	})
	return f
}

func (f *fakeRelay) client(t *testing.T) (*RelayClient, *logSink) {
	t.Helper()
	room := make([]byte, 32)
	logs := &logSink{}
	c := NewRelayClient(RelayConfig{
		URL:      "ws" + strings.TrimPrefix(f.srv.URL, "http"),
		Room:     EncodeB64u(room),
		RelayKey: make([]byte, 32),
	}, logs.add)
	c.MinDelay = 5 * time.Millisecond
	c.MaxDelay = 5 * time.Millisecond
	c.PingInterval = 0
	return c, logs
}

func (f *fakeRelay) accept(t *testing.T) *websocket.Conn {
	t.Helper()
	select {
	case ws := <-f.conns:
		return ws
	case <-time.After(3 * time.Second):
		t.Fatal("bridge did not connect to the fake relay")
		return nil
	}
}

type logSink struct {
	mu   sync.Mutex
	logs []string
}

func (l *logSink) add(s string) {
	l.mu.Lock()
	l.logs = append(l.logs, s)
	l.mu.Unlock()
}

func (l *logSink) has(sub string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.logs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func (l *logSink) wait(t *testing.T, sub string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !l.has(sub) {
		if time.Now().After(deadline) {
			t.Fatalf("log %q did not appear", sub)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func readFrame(t *testing.T, ws *websocket.Conn) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, data, err := ws.Read(ctx)
	if err != nil {
		t.Fatalf("read from bridge: %v", err)
	}
	return data
}

// BUG-B06 (docs/formal/mobile-session allow-current.cfg / allow-fixed.cfg):
// a revoke's SetAllow that runs while the bridge is (re)connecting must not
// be overwritten by the resend of the list the connection saw earlier. The
// last ALLOW frame the relay receives is the newest list.
func TestAllowResendOnConnectNeverOverwritesNewerList(t *testing.T) {
	f := newFakeRelay(t)
	c, logs := f.client(t)
	oldID := bytes.Repeat([]byte{1}, 16)
	newID := bytes.Repeat([]byte{2}, 16)
	c.SetAllow([][]byte{oldID, newID}) // before connecting: only stored
	c.afterConnect = func() {
		c.afterConnect = nil
		c.SetAllow([][]byte{newID}) // revoke oldID while the connection starts
	}
	c.Start()
	defer c.Stop()
	ws := f.accept(t)
	logs.wait(t, "中継につながりました")

	want := append(append([]byte{frameAllow}, make([]byte, 16)...), newID...)
	first := readFrame(t, ws)
	second := readFrame(t, ws)
	if !bytes.Equal(second, want) {
		t.Fatalf("last ALLOW frame lists %d device(s), want only the newer list (first frame %d bytes)", (len(second)-17)/16, len(first))
	}
}

// BUG-B08 (docs/formal/mobile-session two-bridges-current.cfg /
// two-bridges-fixed.cfg): two bridges configured for the same room replaced
// each other every second forever, dropping every phone each time. A bridge
// whose relay socket is closed as "replaced" stops reconnecting and says why.
func TestReplacedBridgeStopsReconnecting(t *testing.T) {
	f := newFakeRelay(t)
	c, logs := f.client(t)
	c.Start()
	defer c.Stop()
	ws := f.accept(t)
	logs.wait(t, "中継につながりました")
	// What room.js does when another bridge connects to the same room.
	if err := ws.Close(websocket.StatusNormalClosure, "replaced"); err != nil {
		t.Fatalf("close: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for !logs.has("別の bridge") {
		select {
		case <-f.conns:
			t.Fatal("a bridge replaced by another one reconnected and would evict it again")
		case <-time.After(5 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatal("replaced bridge did not report the conflict")
		}
	}
	c.wg.Wait() // the run loop has ended: there will be no later reconnect
	select {
	case <-f.conns:
		t.Fatal("replaced bridge reconnected")
	default:
	}
}

func dataFrame(key byte, body ...byte) []byte {
	f := make([]byte, 17, 17+len(body))
	f[0] = frameData
	f[1] = key
	return append(f, body...)
}

func openFrame(key byte) []byte {
	f := make([]byte, 34)
	f[0] = frameOpen
	f[1] = key
	f[17] = 1
	return f
}

func keyOf(key byte) string {
	k := make([]byte, 16)
	k[0] = key
	return hex.EncodeToString(k)
}

func writeFrame(t *testing.T, ws *websocket.Conn, f []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := ws.Write(ctx, websocket.MessageBinary, f); err != nil {
		t.Fatalf("write to bridge: %v", err)
	}
}

// BUG-B05: a slow handler for one phone's message (an Answer can take up to
// 30 s per try) ran on the relay read loop, so every other phone and the
// relay's pongs waited behind it. Messages now run off the read loop, still
// in order for each connection.
func TestSlowMessageDoesNotStallOtherConnectionsOrPongs(t *testing.T) {
	f := newFakeRelay(t)
	c, logs := f.client(t)
	release := make(chan struct{})
	started := make(chan struct{})
	otherGot := make(chan struct{})
	var mu sync.Mutex
	var order []byte
	c.OnOpen = func(string, string, []byte) {}
	c.OnData = func(key string, data []byte) {
		switch key {
		case keyOf(1):
			mu.Lock()
			order = append(order, data[0])
			mu.Unlock()
			if data[0] == 1 {
				close(started)
				<-release
			}
		case keyOf(2):
			close(otherGot)
		}
	}
	c.Start()
	defer c.Stop()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	ws := f.accept(t)
	logs.wait(t, "中継につながりました")
	writeFrame(t, ws, openFrame(1))
	writeFrame(t, ws, openFrame(2))
	writeFrame(t, ws, dataFrame(1, 1))
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first message was not delivered")
	}
	writeFrame(t, ws, dataFrame(1, 2))
	writeFrame(t, ws, dataFrame(1, 3))
	writeFrame(t, ws, dataFrame(2, 9))
	select {
	case <-otherGot:
	case <-time.After(2 * time.Second):
		t.Fatal("another connection's message waited behind a slow handler")
	}
	// The bridge sends nothing more here; CloseRead keeps reading so the
	// server side can see the bridge's pong.
	_ = ws.CloseRead(context.Background())
	pctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	err := ws.Ping(pctx)
	cancel()
	if err != nil {
		t.Fatalf("bridge did not answer a ping while a handler was slow: %v", err)
	}
	close(release)
	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		got := append([]byte(nil), order...)
		mu.Unlock()
		if len(got) == 3 {
			if !bytes.Equal(got, []byte{1, 2, 3}) {
				t.Fatalf("messages of one connection out of order: %v", got)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("queued messages not delivered: %v", got)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A connection whose queue behind a slow handler passes the bound is closed
// (CLOSE to the relay, OnClose to the hub) instead of growing without limit.
func TestQueueOverflowClosesOnlyThatConnection(t *testing.T) {
	f := newFakeRelay(t)
	c, logs := f.client(t)
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	closed := make(chan string, 4)
	c.OnOpen = func(string, string, []byte) {}
	c.OnData = func(key string, data []byte) {
		if len(data) == 1 && data[0] == 1 {
			started <- struct{}{}
			<-release
		}
	}
	c.OnClose = func(key string) { closed <- key }
	c.Start()
	defer c.Stop()
	defer close(release)
	ws := f.accept(t)
	logs.wait(t, "中継につながりました")
	writeFrame(t, ws, openFrame(1))
	writeFrame(t, ws, dataFrame(1, 1))
	<-started
	for i := 0; i <= maxQueuedFrames; i++ {
		writeFrame(t, ws, dataFrame(1, 2))
	}
	want := make([]byte, 17)
	want[0] = frameClose
	want[1] = 1
	if got := readFrame(t, ws); !bytes.Equal(got, want) {
		t.Fatalf("relay got %x, want CLOSE for the overflowing connection", got)
	}
	select {
	case key := <-closed:
		if key != keyOf(1) {
			t.Fatalf("closed %s, want %s", key, keyOf(1))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("hub was not told to close the overflowing connection")
	}
}
