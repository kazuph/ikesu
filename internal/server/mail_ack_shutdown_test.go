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
