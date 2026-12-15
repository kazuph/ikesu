package server

import (
	"bufio"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The app loop queues a graphics frame. When the single render slot already
// holds a posted output because the writer is busy with a control write to
// a client that stopped reading, queueing the frame must not wait for the
// writer (BUG-S3); the frame still reaches the client after that output.
func TestGraphicsFrameQueueDoesNotWaitForBusyRenderSlot(t *testing.T) {
	old := clientWriteTimeout
	clientWriteTimeout = 30 * time.Second // never reached; the queue call must return first
	t.Cleanup(func() { clientWriteTimeout = old })
	local, peer := writerSocketPair(t)
	c := &clientConn{conn: local}
	t.Cleanup(func() { peer.Close(); c.close() })
	waitFor := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			runtime.Gosched()
		}
	}

	// A control write larger than the socket buffer occupies the writer.
	controlReply, err := c.queueGraphicsControl(clientMsg{Type: "error", Reason: strings.Repeat("c", 4<<20)})
	if err != nil {
		t.Fatal(err)
	}
	waitFor("the writer to take the control write", func() bool { return len(c.control) == 0 })
	// The pump hands a posted output to the render slot and waits there.
	c.post(clientMsg{Type: "output", Data: "b3V0"})
	waitFor("the output to fill the render slot", func() bool { return len(c.render) == 1 })

	queued := make(chan error, 1)
	var frameReply <-chan clientWriteResult
	go func() {
		var err error
		frameReply, err = c.queueGraphicsFrame(clientMsg{Type: "snapshot", Data: "frame"})
		queued <- err
	}()
	select {
	case err := <-queued:
		if err != nil {
			t.Fatalf("queueGraphicsFrame: %v", err)
		}
	case <-time.After(2 * time.Second):
		peer.Close() // fail the blocked write so the call returns
		<-queued
		t.Fatal("queueGraphicsFrame waited for the busy writer while holding the app loop")
	}

	// Once the client reads, everything arrives in the original order.
	rd := bufio.NewReader(peer)
	_ = peer.SetReadDeadline(time.Now().Add(3 * time.Second))
	var order []string
	for range 3 {
		m, err := readClientMsg(rd)
		if err != nil {
			t.Fatalf("read after %v: %v", order, err)
		}
		order = append(order, m.Type)
	}
	if strings.Join(order, ",") != "error,output,snapshot" {
		t.Fatalf("order = %v", order)
	}
	if result := <-controlReply; result.err != nil {
		t.Fatalf("control write: %v", result.err)
	}
	select {
	case result := <-frameReply:
		if result.err != nil {
			t.Fatalf("frame write: %v", result.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("frame write was never acknowledged")
	}
}
