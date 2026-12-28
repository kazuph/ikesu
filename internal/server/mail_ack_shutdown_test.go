package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sqlite3 "github.com/ncruces/go-sqlite3"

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

// Verifies R9 P2-1:
//  1. With a real SQLite BEGIN IMMEDIATE write lock held by another connection
//     and multiple pending ACKs, releasing the lock during shutdown lets
//     closeStoreAfterMailAcks recover and mark all rows delivered with 0 extra
//     PTY bytes written.
//  2. With the SQLite BEGIN IMMEDIATE write lock held continuously across
//     multiple pending ACKs, closeStoreAfterMailAcks enforces the bounded
//     deadline (far below 2 * 5s busy_timeout) without extra PTY bytes.
//  3. When mailAckWG.Wait() already exhausts the deadline, retryPendingAcksUntil
//     does not enter DB wait at all and returns promptly.
func TestShutdownRetriesFailedAckUntilRecoveryAndBoundsPersistentFailure(t *testing.T) {
	spawnCaptureServer := func(t *testing.T, name string) (*Server, *dispatch.Store, string) {
		t.Helper()
		teststate.Lock(t)
		s := newTestServer(t, name)
		s.mailCh = make(chan mailWrite, 8)
		s.mailInFlight = map[int64]bool{}
		s.jobInFlight = map[string]bool{}
		capPath := filepath.Join(t.TempDir(), "pty-out")
		p, err := s.sup.SpawnWith(1, t.TempDir(), 80, 24, nil, []string{"/bin/sh", "-c", "stty raw -echo; printf READY; exec " + agentLink(t, "codex", "/bin/cat") + " > " + capPath})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.sup.KillAll)
		waitPromptCondition(t, func() bool { return strings.Contains(p.ScreenText(), "READY") })
		waitForegroundAgent(t, p, "codex")
		store, err := s.db()
		if err != nil {
			t.Fatal(err)
		}
		return s, store, capPath
	}

	t.Run("recovers_after_real_sqlite_write_lock_release", func(t *testing.T) {
		s, store, capPath := spawnCaptureServer(t, "mail-ack-recover-p2-1")
		pane := s.sup.Get(1)
		gen := s.app.State().PaneGeneration(1)
		m1, err := store.InsertPaneMessage("room", "", "sender", "p1", "written-1", nil, false, gen)
		if err != nil {
			t.Fatal(err)
		}
		m2, err := store.InsertPaneMessage("room", "", "sender", "p1", "written-2", nil, false, gen)
		if err != nil {
			t.Fatal(err)
		}

		// Acquire a real SQLite write lock from a second connection.
		blocker, err := sqlite3.OpenFlags(dispatch.DBPath(s.session), sqlite3.OPEN_READWRITE|sqlite3.OPEN_URI)
		if err != nil {
			t.Fatal(err)
		}
		defer blocker.Close()
		if err := blocker.Exec("BEGIN IMMEDIATE"); err != nil {
			t.Fatalf("BEGIN IMMEDIATE: %v", err)
		}

		// Queue both already-written messages in mailAwaitingAck (simulating
		// prior transient ACK failure).
		s.mailDelivery.Lock()
		s.mailInFlight[m1.ID] = true
		s.mailInFlight[m2.ID] = true
		s.mailAwaitingAck = append(s.mailAwaitingAck,
			mailWrite{pane: 1, owner: pane, msgID: m1.ID},
			mailWrite{pane: 1, owner: pane, msgID: m2.ID},
		)
		s.mailDelivery.Unlock()

		s.beginNormalShutdown()
		done := make(chan struct{})
		go func() {
			s.closeStoreAfterMailAcks(2 * time.Second)
			close(done)
		}()

		// Release the real SQLite write lock after 150ms.
		time.Sleep(150 * time.Millisecond)
		if err := blocker.Exec("ROLLBACK"); err != nil {
			t.Fatalf("ROLLBACK: %v", err)
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("closeStoreAfterMailAcks hung after SQLite lock released")
		}
		if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
			t.Fatalf("ACK recovery unexpectedly wrote PTY bytes: %q err=%v", b, err)
		}
		reopened, err := dispatch.Open(dispatch.DBPath(s.session))
		if err != nil {
			t.Fatal(err)
		}
		defer reopened.Close()
		pending, err := reopened.PendingForAgentCreationOrder("p1")
		if err != nil {
			t.Fatalf("PendingForAgentCreationOrder: %v", err)
		}
		if len(pending) != 0 {
			t.Fatalf("failed ACKs were not recovered during normal shutdown (P2-1): %+v", pending)
		}
	})

	t.Run("bounds_persistent_real_sqlite_write_lock_multi_id", func(t *testing.T) {
		s, store, capPath := spawnCaptureServer(t, "mail-ack-bound-p2-1")
		pane := s.sup.Get(1)
		gen := s.app.State().PaneGeneration(1)
		m1, err := store.InsertPaneMessage("room", "", "sender", "p1", "locked-1", nil, false, gen)
		if err != nil {
			t.Fatal(err)
		}
		m2, err := store.InsertPaneMessage("room", "", "sender", "p1", "locked-2", nil, false, gen)
		if err != nil {
			t.Fatal(err)
		}

		blocker, err := sqlite3.OpenFlags(dispatch.DBPath(s.session), sqlite3.OPEN_READWRITE|sqlite3.OPEN_URI)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = blocker.Exec("ROLLBACK")
			_ = blocker.Close()
		}()
		if err := blocker.Exec("BEGIN IMMEDIATE"); err != nil {
			t.Fatalf("BEGIN IMMEDIATE: %v", err)
		}

		s.mailDelivery.Lock()
		s.mailInFlight[m1.ID] = true
		s.mailInFlight[m2.ID] = true
		s.mailAwaitingAck = append(s.mailAwaitingAck,
			mailWrite{pane: 1, owner: pane, msgID: m1.ID},
			mailWrite{pane: 1, owner: pane, msgID: m2.ID},
		)
		s.mailDelivery.Unlock()

		s.beginNormalShutdown()
		start := time.Now()
		s.closeStoreAfterMailAcks(250 * time.Millisecond)
		elapsed := time.Since(start)
		// Shared Store busy_timeout is 5s per ID (=10s for 2 IDs); bounded ctx
		// MUST return well below 1.2s!
		if elapsed > 1200*time.Millisecond {
			t.Fatalf("closeStoreAfterMailAcks exceeded bounded deadline under SQLite write lock: %v", elapsed)
		}
		if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
			t.Fatalf("bounded ACK shutdown unexpectedly wrote PTY bytes: %q err=%v", b, err)
		}
		s.mailDelivery.Lock()
		remaining := len(s.mailAwaitingAck)
		s.mailDelivery.Unlock()
		if remaining != 2 {
			t.Fatalf("expected 2 unacknowledged writes remaining, got %d", remaining)
		}
	})

	t.Run("zero_remaining_budget_after_wg_timeout_skips_db_wait", func(t *testing.T) {
		s, store, _ := spawnCaptureServer(t, "mail-ack-zero-budget-p2-1")
		pane := s.sup.Get(1)
		gen := s.app.State().PaneGeneration(1)
		m1, err := store.InsertPaneMessage("room", "", "sender", "p1", "zero-budget", nil, false, gen)
		if err != nil {
			t.Fatal(err)
		}
		blocker, err := sqlite3.OpenFlags(dispatch.DBPath(s.session), sqlite3.OPEN_READWRITE|sqlite3.OPEN_URI)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = blocker.Exec("ROLLBACK")
			_ = blocker.Close()
		}()
		if err := blocker.Exec("BEGIN IMMEDIATE"); err != nil {
			t.Fatalf("BEGIN IMMEDIATE: %v", err)
		}

		s.mailDelivery.Lock()
		s.mailInFlight[m1.ID] = true
		s.mailAwaitingAck = append(s.mailAwaitingAck, mailWrite{pane: 1, owner: pane, msgID: m1.ID})
		s.mailDelivery.Unlock()

		// Exhaust mailAckWG wait so remaining budget is 0 when retryPendingAcksUntil begins.
		s.mailAckWG.Add(1)
		defer s.mailAckWG.Done()
		s.beginNormalShutdown()
		start := time.Now()
		s.closeStoreAfterMailAcks(100 * time.Millisecond)
		elapsed := time.Since(start)
		if elapsed > 600*time.Millisecond {
			t.Fatalf("zero-remaining-budget shutdown waited on locked DB: %v", elapsed)
		}
	})
}
