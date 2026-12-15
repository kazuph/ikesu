package server

import (
	"bytes"
	"context"
	"encoding/gob"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/dispatch"
	"github.com/kazuph/ikesu/internal/runtime"
	"github.com/kazuph/ikesu/internal/teststate"
)

func queuedIDs(t *testing.T, store *dispatch.Store, pane string) map[int64]bool {
	t.Helper()
	pending, err := store.PendingForAgentCreationOrder(pane)
	if err != nil {
		t.Fatal(err)
	}
	out := map[int64]bool{}
	for _, m := range pending {
		out[m.ID] = true
	}
	return out
}

// A live handoff moves accepted, unwritten mail bytes to the importer. The
// retiring server must not mark that mail delivered: nothing was written yet,
// and a pane that closes before the importer writes it would keep a delivered
// row for mail that never arrived (TLA+ MailDelivery handoff-lost-transferred).
func TestHandoffTransferredMailIsNotDeliveredByRetiringServer(t *testing.T) {
	teststate.Lock(t)
	s, pane, store := newMailGateServer(t, "handoff-mail-old", agentCatArgv(t, "codex"))
	waitForegroundAgent(t, pane, "codex")
	s.app.SetReported(1, "codex", "idle")
	m, err := store.InsertPaneMessage("room", "", "sender", "p1", "carried", nil, false, s.app.State().PaneGeneration(1))
	if err != nil {
		t.Fatal(err)
	}
	_, files, err := s.sup.PauseHandoffContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		f.Close()
	}
	s.mailInFlight[m.ID] = true
	if written, err := s.deliverMailWrite(mailWrite{pane: 1, owner: pane, payload: []byte("carried\r"), msgID: m.ID}); !written || err != nil {
		t.Fatalf("write not accepted: %v %v", written, err)
	}
	// transferHandoff after the importer is running.
	s.mailDelivery.Lock()
	s.mu.Lock()
	s.closing.Store(2)
	pending := s.sup.TakePendingInputs()
	s.mu.Unlock()
	mail, _ := s.handOffMailLocked(time.Second)
	s.mailDelivery.Unlock()
	s.mailAckWG.Wait()
	if !strings.Contains(string(pending[1]), "carried") {
		t.Fatalf("bytes not carried: %q", pending[1])
	}
	if !queuedIDs(t, store, "p1")[m.ID] {
		t.Fatal("retiring server marked transferred, unwritten mail delivered")
	}
	if len(mail) != 1 || mail[0].MsgID != m.ID || !mail[0].Transferred {
		t.Fatalf("handed-off mail = %+v", mail)
	}
}

// The importer marks carried mail delivered only once it is written; mail
// for a pane that is gone before the importer writes it stays undelivered.
func TestImporterAcknowledgesCarriedMailOnlyWhenWritten(t *testing.T) {
	teststate.Lock(t)
	s, pane, store := newMailGateServer(t, "handoff-mail-new", agentCatArgv(t, "codex"))
	waitForegroundAgent(t, pane, "codex")
	gen := s.app.State().PaneGeneration(1)
	written, _ := store.InsertPaneMessage("room", "", "sender", "p1", "written by the retiring server", nil, false, gen)
	carried, _ := store.InsertPaneMessage("room", "", "sender", "p1", "carried", nil, false, gen)
	lost, _ := store.InsertPaneMessage("room", "", "sender", "p1", "carried to a closed pane", nil, false, gen)
	s.adoptHandedOffMail([]handedOffMail{
		{Pane: 1, MsgID: written.ID},
		{Pane: 1, MsgID: carried.ID, Transferred: true},
		{Pane: 2, MsgID: lost.ID, Transferred: true}, // pane 2 is gone here
	}, s.sup.RestorePendingInputsDone(map[int][]byte{1: []byte("carried\r"), 2: []byte("lost\r")}))
	if inFlight := s.mailInFlightSet(); !inFlight[carried.ID] && queuedIDs(t, store, "p1")[carried.ID] {
		t.Fatal("carried mail is not kept in flight before it is written")
	}
	s.mailAckWG.Wait()
	queued := queuedIDs(t, store, "p1")
	if queued[written.ID] || queued[carried.ID] {
		t.Fatalf("written mail not acknowledged: %v", queued)
	}
	if !queued[lost.ID] {
		t.Fatal("mail never written was marked delivered")
	}
	if s.mailInFlightSet()[lost.ID] {
		t.Fatal("unwritten carried mail stays in flight forever")
	}
}

// When the final handoff message cannot be sent the retiring server keeps
// serving, so the mail it carried for the importer is its own again: a write
// that completes afterwards is acknowledged here as usual.
func TestHandoffMailUndoneWhenFinalMessageFails(t *testing.T) {
	teststate.Lock(t)
	s, pane, store := newMailGateServer(t, "handoff-mail-undo", agentCatArgv(t, "codex"))
	waitForegroundAgent(t, pane, "codex")
	m, err := store.InsertPaneMessage("room", "", "sender", "p1", "kept", nil, false, s.app.State().PaneGeneration(1))
	if err != nil {
		t.Fatal(err)
	}
	s.mailInFlight[m.ID] = true
	w := mailWrite{pane: 1, owner: pane, payload: []byte("kept\r"), msgID: m.ID}
	u := s.trackUnackedMail(w)
	s.mailDelivery.Lock()
	mail, pending := s.handOffMailLocked(10 * time.Millisecond)
	if len(mail) != 1 || len(pending) != 1 || !mail[0].Transferred {
		s.mailDelivery.Unlock()
		t.Fatalf("handed-off mail = %+v", mail)
	}
	s.undoMailHandOffLocked(pending)
	s.mailDelivery.Unlock()
	if s.mailHandedOff {
		t.Fatal("mailHandedOff still set after the hand-off was undone")
	}
	// The write this server kept completes after the failed handoff.
	s.completeMailWrite(w, nil, u)
	if queuedIDs(t, store, "p1")[m.ID] {
		t.Fatal("mail written by the server that kept serving was never acknowledged")
	}
}

// Several unresolved writes share one deadline. A timer channel fires once,
// so the second unresolved write used to wait forever with the app loop held
// (live handoff with stopped pane writers and mail queued for two panes).
func TestHandOffMailBoundsEveryUnresolvedWrite(t *testing.T) {
	s := &Server{}
	var us []*unackedMailWrite
	for i := range 3 {
		us = append(us, s.trackUnackedMail(mailWrite{pane: i + 1, msgID: int64(i + 1)}))
	}
	done := make(chan []handedOffMail, 1)
	go func() {
		mail, _ := s.handOffMailLocked(50 * time.Millisecond)
		done <- mail
	}()
	select {
	case mail := <-done:
		if len(mail) != 3 {
			t.Fatalf("handed-off mail = %+v", mail)
		}
		for _, m := range mail {
			if !m.Transferred {
				t.Fatalf("unresolved write not carried as transferred: %+v", m)
			}
		}
	case <-time.After(3 * time.Second):
		t.Fatal("handOffMailLocked waits forever on the second unresolved write")
	}
	_ = us
}

// legacyImporterIdentity decodes the identity a released importer (0.4.318
// and earlier) sends: it has no CarriedMail field.
func legacyImporterIdentity(t *testing.T) handoffIdentity {
	t.Helper()
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(struct {
		Protocol int
		Version  string
	}{api.Protocol, "0.4.318"}); err != nil {
		t.Fatal(err)
	}
	var identity handoffIdentity
	if err := gob.NewDecoder(&buf).Decode(&identity); err != nil {
		t.Fatal(err)
	}
	return identity
}

// A released importer ignores handoffResult.Mail and sweeps the ledger as
// soon as it gets the final message. The retiring server therefore keeps
// acknowledging its own writes for it: one it wrote, and one whose bytes the
// importer writes first. Both are delivered before the final message, so the
// importer never types them again.
func TestHandoffToLegacyImporterAcknowledgesWrittenMail(t *testing.T) {
	teststate.Lock(t)
	s, pane, store := newMailGateServer(t, "handoff-mail-legacy", agentCatArgv(t, "codex"))
	waitForegroundAgent(t, pane, "codex")
	gen := s.app.State().PaneGeneration(1)
	written, _ := store.InsertPaneMessage("room", "", "sender", "p1", "written here", nil, false, gen)
	carried, _ := store.InsertPaneMessage("room", "", "sender", "p1", "carried", nil, false, gen)
	failed, _ := store.InsertPaneMessage("room", "", "sender", "p1", "not written", nil, false, gen)
	type write struct {
		w   mailWrite
		u   *unackedMailWrite
		err error
	}
	var writes []write
	for _, c := range []struct {
		id  int64
		err error
	}{{written.ID, nil}, {carried.ID, runtime.ErrPTYInputTransferred}, {failed.ID, errors.New("pane closed")}} {
		s.mailInFlight[c.id] = true
		w := mailWrite{pane: 1, owner: pane, payload: []byte("x\r"), msgID: c.id}
		u := s.trackUnackedMail(w)
		// The writer reported; its completion waits for the handoff's fence.
		u.resolve(c.err)
		writes = append(writes, write{w, u, c.err})
	}
	identity := legacyImporterIdentity(t)
	s.mailDelivery.Lock()
	_, pending := s.handOffMailLocked(10 * time.Millisecond)
	s.keepMailAcksForLegacyImporterLocked(identity, pending)
	// The final message is sent here; the importer may sweep at once.
	queued := queuedIDs(t, store, "p1")
	s.mailDelivery.Unlock()
	if queued[written.ID] || queued[carried.ID] {
		t.Fatalf("legacy importer would type acknowledged-by-nobody mail again: queued %v", queued)
	}
	if !queued[failed.ID] {
		t.Fatal("mail written nowhere was marked delivered")
	}
	for _, w := range writes {
		s.completeMailWrite(w.w, w.err, w.u)
	}
	if inFlight := s.mailInFlightSet(); len(inFlight) != 0 {
		t.Fatalf("in-flight markers left: %v", inFlight)
	}
	if s.mailHandedOff {
		t.Fatal("a legacy importer does not acknowledge mail, but the retiring server stopped doing so")
	}
}

// An importer that announces CarriedMail keeps the new contract: the
// retiring server acknowledges nothing it handed off.
func TestHandoffToCurrentImporterLeavesMailToImporter(t *testing.T) {
	teststate.Lock(t)
	s, pane, store := newMailGateServer(t, "handoff-mail-current", agentCatArgv(t, "codex"))
	waitForegroundAgent(t, pane, "codex")
	m, _ := store.InsertPaneMessage("room", "", "sender", "p1", "written here", nil, false, s.app.State().PaneGeneration(1))
	s.mailInFlight[m.ID] = true
	w := mailWrite{pane: 1, owner: pane, payload: []byte("x\r"), msgID: m.ID}
	u := s.trackUnackedMail(w)
	u.resolve(nil)
	s.mailDelivery.Lock()
	mail, pending := s.handOffMailLocked(10 * time.Millisecond)
	s.keepMailAcksForLegacyImporterLocked(handoffIdentity{Protocol: api.Protocol, CarriedMail: true}, pending)
	s.mailDelivery.Unlock()
	s.completeMailWrite(w, nil, u)
	if !queuedIDs(t, store, "p1")[m.ID] {
		t.Fatal("retiring server acknowledged mail the importer acknowledges")
	}
	if len(mail) != 1 || mail[0].MsgID != m.ID || mail[0].Transferred {
		t.Fatalf("handed-off mail = %+v", mail)
	}
}
