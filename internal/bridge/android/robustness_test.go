package android

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// readyNoisePair returns an initiator/responder pair that already finished
// the Noise IK handshake, so the responder can decrypt transport frames.
func readyNoisePair(t *testing.T) (*NoiseInitiator, *NoiseResponder) {
	t.Helper()
	pc, err := GenerateStaticKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	phone, err := GenerateStaticKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	room := make([]byte, 32)
	init := NewNoiseInitiator(phone, pc.PublicKey, room)
	resp := NewNoiseResponder(pc, room, nil)
	first, err := init.WriteFirst(pc.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resp.ReceiveFirst(first); err != nil {
		t.Fatal(err)
	}
	reply, err := resp.Reply()
	if err != nil {
		t.Fatal(err)
	}
	if err := init.Finish(reply); err != nil {
		t.Fatal(err)
	}
	return init, resp
}

// An authenticated peer that sends an empty plaintext must only lose its own
// session; it must not panic the whole bridge daemon (BUG-B01).
func TestReadySessionRejectsEmptyPlaintextWithoutPanic(t *testing.T) {
	init, resp := readyNoisePair(t)
	tr := newMemTransport()
	tr.init["phone"] = init
	h := &MobileHub{opts: HubOptions{Transport: tr, Log: func(string) {}, Now: time.Now}, sessions: map[string]*session{}}
	s := &session{hub: h, key: "phone", role: "app", noise: resp, ready: true,
		assembler: NewAssembler(), chunkBeats: map[uint32]int{}, activeMedia: map[string]context.CancelFunc{}}
	h.sessions["phone"] = s

	ct, err := init.Encrypt(nil)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("empty plaintext panicked: %v", r)
			}
		}()
		s.onData(ct)
	}()

	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if !closed {
		t.Fatal("session with an empty plaintext frame must be closed")
	}
	tr.mu.Lock()
	relayClosed := tr.closed["phone"]
	tr.mu.Unlock()
	if !relayClosed {
		t.Fatal("relay connection for the offending peer must be closed")
	}
	h.mu.Lock()
	_, still := h.sessions["phone"]
	h.mu.Unlock()
	if still {
		t.Fatal("closed session must be removed from the hub")
	}
}

// Stopping pair.sock must not wait forever for a connected client that stays
// idle: the stop function has to close live connections too (BUG-B02).
func TestPairControlStopClosesIdleClientConnections(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "ikesu-pairstop-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	stop, err := ListenPairControl(filepath.Join(dir, "pair.sock"), &MobileHub{})
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("unix", filepath.Join(dir, "pair.sock"))
	if err != nil {
		stop()
		t.Fatal(err)
	}
	defer c.Close()
	// One round trip proves the handler goroutine owns this connection.
	if _, err := c.Write([]byte(`{"op":"pair_cancel"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	r := bufio.NewReader(c)
	if _, err := r.ReadBytes('\n'); err != nil {
		t.Fatalf("handler did not answer: %v", err)
	}

	done := make(chan struct{})
	go func() { stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		_ = c.Close()
		<-done
		t.Fatal("stop did not return while an idle client stayed connected")
	}
	// The server side must have closed the client connection.
	if _, err := r.ReadBytes('\n'); err == nil {
		t.Fatal("client connection still open after stop")
	}
}

// A pair_start with an unknown permission must get exactly one error reply and
// must not also start pairing; the next request's reply must stay its own
// (BUG-B03).
func TestPairControlInvalidPermissionGetsExactlyOneReply(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	h, err := NewMobileHub(HubOptions{Relay: RelayConfig{Room: EncodeB64u(make([]byte, 32))}})
	if err != nil {
		t.Fatal(err)
	}
	handlerDone := make(chan struct{})
	go func() {
		defer close(handlerDone)
		handlePairControlConn(a, h)
	}()
	go func() {
		_, _ = b.Write([]byte(`{"op":"pair_start","name":"pc","permissions":["bogus"]}` + "\n" +
			`{"op":"pair_cancel"}` + "\n"))
	}()
	_ = b.SetReadDeadline(time.Now().Add(3 * time.Second))
	r := bufio.NewReader(b)
	readReply := func() map[string]any {
		t.Helper()
		line, err := r.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read reply: %v", err)
		}
		var m map[string]any
		if err := json.Unmarshal(line, &m); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		return m
	}
	first := readReply()
	if first["ok"] != false {
		t.Fatalf("invalid permission must be rejected, got %v", first)
	}
	second := readReply()
	if _, hasQR := second["qr"]; hasQR || second["ok"] != true || len(second) != 1 {
		t.Fatalf("second reply must be pair_cancel's {ok:true}, got %v", second)
	}
	if p := h.CurrentPairing(); p != nil {
		t.Fatal("rejected pair_start must not start pairing")
	}
	_ = b.Close()
	<-handlerDone
}

// Concurrent media_fetch requests must never run more than
// MaxActiveMediaFetches fetches at once: the limit check and the registration
// have to happen in one critical section (BUG-B04). The race window is narrow,
// so the burst is repeated over many fresh sessions; each round is ~1ms.
func TestMediaFetchConcurrentLimitHoldsUnderRace(t *testing.T) {
	const rounds = 200
	const requests = 64
	deadline := time.Now().Add(2 * time.Second)
	for round := range rounds {
		if time.Now().After(deadline) {
			t.Logf("stopped after %d rounds to stay within the time budget", round)
			return
		}
		if got := mediaFetchBurstPeak(t, requests, deadline); got > MaxActiveMediaFetches {
			t.Fatalf("round %d: peak concurrent fetches = %d, limit %d", round, got, MaxActiveMediaFetches)
		}
	}
}

func mediaFetchBurstPeak(t *testing.T, requests int32, deadline time.Time) int32 {
	t.Helper()
	init, resp := readyNoisePair(t)
	tr := newMemTransport()
	tr.init["phone"] = init
	var inFlight, peak, finished atomic.Int32
	release := make(chan struct{})
	h := &MobileHub{opts: HubOptions{Transport: tr, Log: func(string) {}, Now: time.Now, IdleTimeout: time.Minute,
		FetchLocalMedia: func(ctx context.Context, p string) (*MediaPayload, error) {
			n := inFlight.Add(1)
			for {
				o := peak.Load()
				if n <= o || peak.CompareAndSwap(o, n) {
					break
				}
			}
			<-release
			inFlight.Add(-1)
			return nil, errors.New("released")
		}}, sessions: map[string]*session{}}
	s := &session{hub: h, key: "phone", role: "app", noise: resp, ready: true, operating: true,
		device:    &DeviceRecord{Device: "d", Permissions: []string{"screen"}},
		assembler: NewAssembler(), chunkBeats: map[uint32]int{}, activeMedia: map[string]context.CancelFunc{}}

	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range requests {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer finished.Add(1)
			<-start
			s.handleMediaFetch(fmt.Appendf(nil, `{"type":"media_fetch","request_id":"r%d","path":"/tmp/x"}`, i))
		}()
	}
	close(start)
	// Every request either got rejected (finished) or is parked in the fetch.
	for finished.Load()+inFlight.Load() < requests {
		if time.Now().After(deadline.Add(500 * time.Millisecond)) {
			close(release)
			wg.Wait()
			t.Fatalf("requests did not settle: finished=%d inFlight=%d", finished.Load(), inFlight.Load())
		}
		runtime.Gosched()
	}
	got := peak.Load()
	close(release)
	wg.Wait()
	if got == 0 {
		t.Fatal("no fetch ran at all")
	}
	return got
}
