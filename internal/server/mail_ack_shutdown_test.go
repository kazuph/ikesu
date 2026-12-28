package server

import (
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/dispatch"
	"github.com/kazuph/ikesu/internal/teststate"
)

// B5 (restart): shutdown closes the store only after a finished PTY write is
// acknowledged; otherwise the row stays queued and the next server types the
// mail again (TLA+ MailDelivery b5-restart-dup).
func TestShutdownAcknowledgesWrittenMailBeforeClosingStore(t *testing.T) {
	teststate.Lock(t)
	s, pane, store := newMailGateServer(t, "mail-ack-shutdown", agentCatArgv(t, "codex"))
	waitForegroundAgent(t, pane, "codex")
	m, err := store.InsertPaneMessage("room", "", "sender", "p1", "written before shutdown", nil, false, s.app.State().PaneGeneration(1))
	if err != nil {
		t.Fatal(err)
	}
	s.mailInFlight[m.ID] = true
	// Hold the acknowledgement until shutdown has begun.
	s.mailDelivery.RLock()
	gate := true
	defer func() {
		if gate {
			s.mailDelivery.RUnlock()
		}
	}()
	done, err := pane.WriteMail([]byte("written before shutdown\r"))
	if err != nil {
		t.Fatal(err)
	}
	u := s.trackUnackedMail(mailWrite{pane: 1, owner: pane, msgID: m.ID})
	s.mailAckWG.Add(1)
	go func() {
		defer s.mailAckWG.Done()
		err := <-done
		u.resolve(err)
		s.completeMailWrite(u.w, err, u)
	}()
	<-u.resolved
	if u.result != nil {
		t.Fatal(u.result)
	}
	closed := make(chan struct{})
	go func() { s.closeStoreAfterMailAcks(5 * time.Second); close(closed) }()
	select {
	case <-closed:
		t.Fatal("store closed while a written mail was still unacknowledged")
	case <-time.After(50 * time.Millisecond):
	}
	s.mailDelivery.RUnlock()
	gate = false
	<-closed
	reopened, err := dispatch.Open(dispatch.DBPath(s.session))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if pending, _ := reopened.PendingForAgentCreationOrder("p1"); len(pending) != 0 {
		t.Fatalf("written mail left queued for the next server: %+v", pending)
	}
}

// Verifies P2-2:
//  1. When an initial ACK temporarily fails and lands in mailAwaitingAck,
//     normal shutdown (closeStoreAfterMailAcks) retries until DB recovery so
//     the ledger is marked delivered without writing any extra PTY bytes.
//  2. When DB failure persists throughout shutdown, closeStoreAfterMailAcks
//     returns within its bounded deadline instead of hanging forever.
func TestShutdownRetriesFailedAckUntilRecoveryAndBoundsPersistentFailure(t *testing.T) {
	t.Run("recovers_during_shutdown", func(t *testing.T) {
		teststate.Lock(t)
		s, pane, goodStore := newMailGateServer(t, "mail-ack-recover-p2-2", agentCatArgv(t, "codex"))
		waitForegroundAgent(t, pane, "codex")
		m, err := goodStore.InsertPaneMessage("room", "", "sender", "p1", "written once", nil, false, s.app.State().PaneGeneration(1))
		if err != nil {
			t.Fatal(err)
		}
		// Force the initial ACK to fail via an unwritable path so completeMailWrite
		// places the write into mailAwaitingAck.
		badPath := t.TempDir() // directory path cannot be opened as a SQLite file
		badStore := dispatch.Later(badPath, nil)
		s.store = badStore
		s.mailInFlight[m.ID] = true
		w := mailWrite{pane: 1, owner: pane, msgID: m.ID}
		u := s.trackUnackedMail(w)
		u.resolve(nil)
		s.completeMailWrite(w, nil, u)

		s.mailDelivery.Lock()
		awaiting := len(s.mailAwaitingAck)
		s.mailDelivery.Unlock()
		if awaiting != 1 {
			t.Fatalf("expected 1 failed ACK in mailAwaitingAck, got %d", awaiting)
		}

		s.beginNormalShutdown()
		done := make(chan struct{})
		go func() {
			s.closeStoreAfterMailAcks(2 * time.Second)
			close(done)
		}()
		// Simulate transient DB outage lasting ~100ms, then restore healthy store.
		time.Sleep(100 * time.Millisecond)
		s.mailDelivery.Lock()
		s.store = goodStore
		s.mailDelivery.Unlock()

		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("closeStoreAfterMailAcks hung after DB recovered")
		}
		reopened, err := dispatch.Open(dispatch.DBPath(s.session))
		if err != nil {
			t.Fatal(err)
		}
		defer reopened.Close()
		if pending, _ := reopened.PendingForAgentCreationOrder("p1"); len(pending) != 0 {
			t.Fatalf("failed ACK was not recovered during normal shutdown (P2-2): %+v", pending)
		}
	})

	t.Run("bounds_persistent_failure", func(t *testing.T) {
		teststate.Lock(t)
		s, pane, _ := newMailGateServer(t, "mail-ack-bound-p2-2", agentCatArgv(t, "codex"))
		waitForegroundAgent(t, pane, "codex")
		s.store = dispatch.Later(t.TempDir(), nil)
		s.mailInFlight[99] = true
		w := mailWrite{pane: 1, owner: pane, msgID: 99}
		u := s.trackUnackedMail(w)
		u.resolve(nil)
		s.completeMailWrite(w, nil, u)

		s.beginNormalShutdown()
		start := time.Now()
		s.closeStoreAfterMailAcks(150 * time.Millisecond)
		elapsed := time.Since(start)
		if elapsed > time.Second {
			t.Fatalf("closeStoreAfterMailAcks exceeded bound on persistent DB failure: %v", elapsed)
		}
		s.mailDelivery.Lock()
		remaining := len(s.mailAwaitingAck)
		s.mailDelivery.Unlock()
		if remaining != 1 {
			t.Fatalf("expected 1 unacknowledged write recorded on persistent failure, got %d", remaining)
		}
	})
}
