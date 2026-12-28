package server

import (
	"bytes"
	"context"
	"encoding/gob"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

// A live handoff moves accepted, unwritten unguarded mail bytes to the importer
// while keeping unstarted guarded mail in the ledger for post-handoff re-verification.
// In both cases the retiring server must not mark unwritten mail delivered: nothing
// was written yet, and a pane that closes before the importer writes it would keep
// a delivered row for mail that never arrived (TLA+ MailDelivery handoff-lost-transferred).
func TestHandoffTransferredMailIsNotDeliveredByRetiringServer(t *testing.T) {
	teststate.Lock(t)
	s, pane, store := newMailGateServer(t, "handoff-mail-old", agentCatArgv(t, "codex"))
	waitForegroundAgent(t, pane, "codex")
	s.app.SetReported(1, "codex", "idle")
	gen := s.app.State().PaneGeneration(1)
	carriedMsg, err := store.InsertPaneMessage("room", "", "sender", "p1", "carried", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}
	guardedMsg, err := store.InsertPaneMessage("room", "", "sender", "p1", "guarded", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}
	_, files, err := s.sup.PauseHandoffContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := f.Close(); err != nil {
			t.Fatalf("close handoff fd: %v", err)
		}
	}
	// Unguarded write is carried raw to the importer.
	s.mailInFlight[carriedMsg.ID] = true
	wCarried := mailWrite{pane: 1, owner: pane, payload: []byte("carried\r"), msgID: carriedMsg.ID}
	doneCarried, err := pane.WriteMail(wCarried.payload)
	if err != nil {
		t.Fatalf("WriteMail: %v", err)
	}
	uCarried := s.trackUnackedMailWithDone(wCarried, doneCarried)
	s.mailAckWG.Add(1)
	go func() {
		defer s.mailAckWG.Done()
		cerr := <-doneCarried
		uCarried.resolve(cerr)
		s.completeMailWrite(wCarried, cerr, uCarried)
	}()

	// Guarded deliverMailWrite is excluded from raw handoff transfer and remains
	// undelivered so the importer re-verifies foreground/ask state before writing.
	s.mailInFlight[guardedMsg.ID] = true
	if written, err := s.deliverMailWrite(mailWrite{pane: 1, owner: pane, payload: []byte("guarded\r"), msgID: guardedMsg.ID}); !written || err != nil {
		t.Fatalf("guarded write not accepted: %v %v", written, err)
	}
	// transferHandoff after the importer is running.
	s.mailDelivery.Lock()
	s.mu.Lock()
	s.closing.Store(2)
	_, carried, excluded := s.sup.PendingInputsForHandoff()
	pending := s.sup.TakePendingInputs()
	s.mu.Unlock()
	mail, _ := s.handOffMailWithCarriedLocked(time.Second, carried, excluded)
	s.mailDelivery.Unlock()
	s.mailAckWG.Wait()
	if string(pending[1]) != "carried\r" {
		t.Fatalf("carried bytes mismatch: %q, want only carried", pending[1])
	}
	queued := queuedIDs(t, store, "p1")
	if !queued[carriedMsg.ID] {
		t.Fatal("retiring server marked transferred, unwritten mail delivered")
	}
	if !queued[guardedMsg.ID] {
		t.Fatal("retiring server marked excluded guarded mail delivered")
	}
	if len(mail) != 1 || mail[0].MsgID != carriedMsg.ID || !mail[0].Transferred {
		t.Fatalf("handed-off mail = %+v, want only carriedMsg transferred", mail)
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

// Mixed handoff with one guarded mail (excluded from raw transfer) and one
// plain mail (transferred) exercised in PRODUCTION ORDER:
// PendingInputsForHandoff -> handOffMailWithCarriedLocked (must NOT wait the
// 2-second deadline for excluded guarded mail: P2-I) -> TakePendingInputs ->
// importer RestorePendingInputsDone + adoptHandedOffMail sharing the SAME DB.
func TestHandoffMixedGuardedAndPlainMailConsistencyAndUndo(t *testing.T) {
	teststate.Lock(t)
	sOld, paneOld, store := newMailGateServer(t, "handoff-mixed-old", agentCatArgv(t, "codex"))
	waitForegroundAgent(t, paneOld, "codex")
	gen := sOld.app.State().PaneGeneration(1)

	guardedMsg, err := store.InsertPaneMessage("room", "", "sender", "p1", "guarded-body", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}
	plainMsg, err := store.InsertPaneMessage("room", "", "sender", "p1", "plain-body", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}

	_, files, err := sOld.sup.PauseHandoffContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := f.Close(); err != nil {
			t.Fatalf("close pause fd: %v", err)
		}
	}

	// Enqueue one guarded mail (excluded from transfer) and one plain mail
	// (transferred as raw bytes), registering completion goroutines on mailAckWG
	// with u.resolve just like production deliverMailWrite.
	sOld.mailInFlight[guardedMsg.ID] = true
	wGuarded := mailWrite{pane: 1, owner: paneOld, payload: []byte("guarded-body\r"), msgID: guardedMsg.ID}
	doneGuarded, err := paneOld.WriteMailChecked(wGuarded.payload, func() bool { return true })
	if err != nil {
		t.Fatalf("WriteMailChecked: %v", err)
	}
	uGuarded := sOld.trackUnackedMailWithDone(wGuarded, doneGuarded)
	sOld.mailAckWG.Add(1)
	go func() {
		defer sOld.mailAckWG.Done()
		cerr := <-doneGuarded
		uGuarded.resolve(cerr)
		sOld.completeMailWrite(wGuarded, cerr, uGuarded)
	}()

	sOld.mailInFlight[plainMsg.ID] = true
	wPlain := mailWrite{pane: 1, owner: paneOld, payload: []byte("plain-body\r"), msgID: plainMsg.ID}
	donePlain, err := paneOld.WriteMail(wPlain.payload)
	if err != nil {
		t.Fatalf("WriteMail: %v", err)
	}
	uPlain := sOld.trackUnackedMailWithDone(wPlain, donePlain)
	sOld.mailAckWG.Add(1)
	go func() {
		defer sOld.mailAckWG.Done()
		cerr := <-donePlain
		uPlain.resolve(cerr)
		sOld.completeMailWrite(wPlain, cerr, uPlain)
	}()

	// 1. Snapshot + undo path: if final handoff fails before TakePendingInputs,
	// only plainMsg is carried, excluded guarded mail is skipped immediately,
	// and undoMailHandOffLocked restores normal completion on the retiring server.
	sOld.mailDelivery.Lock()
	pendingPreview, carriedPreview, excludedPreview := sOld.sup.PendingInputsForHandoff()
	if string(pendingPreview[1]) != "plain-body\r" {
		sOld.mailDelivery.Unlock()
		t.Fatalf("PendingInputsForHandoff bytes = %q, want plain-body only", pendingPreview[1])
	}
	if !carriedPreview[donePlain] || carriedPreview[doneGuarded] || !excludedPreview[doneGuarded] {
		sOld.mailDelivery.Unlock()
		t.Fatalf("classification mismatch: carriedPlain=%v carriedGuarded=%v excludedGuarded=%v", carriedPreview[donePlain], carriedPreview[doneGuarded], excludedPreview[doneGuarded])
	}
	mailPreview, pendingUnacked := sOld.handOffMailWithCarriedLocked(20*time.Millisecond, carriedPreview, excludedPreview)
	if len(mailPreview) != 1 || mailPreview[0].MsgID != plainMsg.ID || !mailPreview[0].Transferred {
		sOld.mailDelivery.Unlock()
		t.Fatalf("preview handed-off mail = %+v, want only plainMsg transferred", mailPreview)
	}
	sOld.undoMailHandOffLocked(pendingUnacked)
	sOld.mailDelivery.Unlock()
	if sOld.mailHandedOff {
		t.Fatal("mailHandedOff remained true after undo")
	}

	// 2. Production order: handOffMailWithCarriedLocked BEFORE TakePendingInputs!
	// Also verify P2-I: excluded guarded mail does NOT stall for a long deadline.
	sOld.mailDelivery.Lock()
	_, carried, excluded := sOld.sup.PendingInputsForHandoff()
	// Give plainMsg a short resolve window; excluded guardedMsg must not add wait.
	handedMail, _ := sOld.handOffMailWithCarriedLocked(30*time.Millisecond, carried, excluded)
	sOld.mu.Lock()
	sOld.closing.Store(2)
	takenBytes := sOld.sup.TakePendingInputs()
	sOld.mu.Unlock()
	sOld.mailDelivery.Unlock()
	sOld.mailAckWG.Wait()

	if string(takenBytes[1]) != "plain-body\r" {
		t.Fatalf("takenBytes = %q, want plain-body only", takenBytes[1])
	}
	if len(handedMail) != 1 || handedMail[0].MsgID != plainMsg.ID || !handedMail[0].Transferred {
		t.Fatalf("handedMail = %+v, want only plainMsg transferred", handedMail)
	}
	// Retiring server must have left both pending in the shared DB.
	queuedBeforeImport := queuedIDs(t, store, "p1")
	if !queuedBeforeImport[guardedMsg.ID] || !queuedBeforeImport[plainMsg.ID] {
		t.Fatalf("retiring server unexpectedly acknowledged mail: %v", queuedBeforeImport)
	}

	// 3. Importer restores takenBytes on a live PTY sharing the SAME SQLite store,
	// and adopts handedMail -> plainMsg writes and is acknowledged while
	// guardedMsg remains pending in the same ledger.
	sNew := newTestServer(t, sOld.session)
	sNew.store = store
	sNew.mailInFlight = map[int64]bool{}
	sNew.jobInFlight = map[string]bool{}
	capture := filepath.Join(t.TempDir(), "importer-pty")
	script := "stty raw -echo; printf READY; exec " + agentLink(t, "codex", "/bin/cat") + " > " + capture
	paneNew, err := sNew.sup.SpawnWith(1, t.TempDir(), 80, 24, nil, []string{"/bin/sh", "-c", script})
	if err != nil {
		t.Fatal(err)
	}
	defer sNew.sup.KillAll()
	waitPromptCondition(t, func() bool { return strings.Contains(paneNew.ScreenText(), "READY") })

	sNew.adoptHandedOffMail(handedMail, sNew.sup.RestorePendingInputsDone(takenBytes))
	sNew.mailAckWG.Wait()

	waitPromptCondition(t, func() bool {
		b, _ := os.ReadFile(capture)
		return string(b) == "plain-body\r"
	})
	queuedAfterImport := queuedIDs(t, store, "p1")
	if queuedAfterImport[plainMsg.ID] {
		t.Fatal("transferred plain mail was not acknowledged in shared DB after importer write")
	}
	if !queuedAfterImport[guardedMsg.ID] {
		t.Fatal("excluded guarded mail was wrongly marked delivered in shared DB")
	}

	// 4. P2-I: with ONLY excluded guarded mail (no unresolved carried mail),
	// handOffMailWithCarriedLocked with a 2-second deadline returns immediately.
	sFast, paneFast, _ := newMailGateServer(t, "handoff-fast-exclude", agentCatArgv(t, "codex"))
	_, filesFast, err := sFast.sup.PauseHandoffContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range filesFast {
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	doneFast, err := paneFast.WriteMailChecked([]byte("fast-excluded\r"), func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	sFast.trackUnackedMailWithDone(mailWrite{pane: 1, owner: paneFast, msgID: 777}, doneFast)
	_, cFast, eFast := sFast.sup.PendingInputsForHandoff()
	start := time.Now()
	sFast.mailDelivery.Lock()
	fastMail, _ := sFast.handOffMailWithCarriedLocked(2*time.Second, cFast, eFast)
	sFast.mailDelivery.Unlock()
	if elapsed := time.Since(start); elapsed > 300*time.Millisecond {
		t.Fatalf("handOffMailWithCarriedLocked waited %v on excluded guarded mail, want immediate skip", elapsed)
	}
	if len(fastMail) != 0 {
		t.Fatalf("fastMail = %+v, want empty", fastMail)
	}
}

// Verifies P1-7: consecutive live handoffs (A -> B -> C) carrying an
// already-started remainder (R), plus an intermediate failed handoff rollback
// on B, preserve mail ID tracking so the message is never re-delivered and is
// acknowledged in the shared DB exactly once when C finishes writing R.
func TestHandoffConsecutiveABCAndRollbackDeliversAndAcksOnce(t *testing.T) {
	teststate.Lock(t)
	sA, paneA, store := newMailGateServer(t, "handoff-abc-chain", agentCatArgv(t, "codex"))
	waitForegroundAgent(t, paneA, "codex")
	gen := sA.app.State().PaneGeneration(1)

	msg, err := store.InsertPaneMessage("room", "", "sender", "p1", "part1part2", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate server A having already written "part1" and paused with remainder
	// "part2\r" still pending as a carried write.
	_, filesA, err := sA.sup.PauseHandoffContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range filesA {
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	sA.mailInFlight[msg.ID] = true
	wA := mailWrite{pane: 1, owner: paneA, payload: []byte("part2\r"), msgID: msg.ID}
	doneA, err := paneA.WriteMail(wA.payload)
	if err != nil {
		t.Fatalf("A WriteMail remainder: %v", err)
	}
	uA := sA.trackUnackedMailWithDone(wA, doneA)
	sA.mailAckWG.Add(1)
	go func() {
		defer sA.mailAckWG.Done()
		cerr := <-doneA
		uA.resolve(cerr)
		sA.completeMailWrite(wA, cerr, uA)
	}()

	// Handoff A -> B.
	sA.mailDelivery.Lock()
	_, carriedA, excludedA := sA.sup.PendingInputsForHandoff()
	mailAB, _ := sA.handOffMailWithCarriedLocked(30*time.Millisecond, carriedA, excludedA)
	sA.mu.Lock()
	sA.closing.Store(2)
	takenAB := sA.sup.TakePendingInputs()
	sA.mu.Unlock()
	sA.mailDelivery.Unlock()
	sA.mailAckWG.Wait()

	if string(takenAB[1]) != "part2\r" || len(mailAB) != 1 || mailAB[0].MsgID != msg.ID || !mailAB[0].Transferred {
		t.Fatalf("A->B handoff mismatch: bytes=%q mail=%+v", takenAB[1], mailAB)
	}
	if !queuedIDs(t, store, "p1")[msg.ID] {
		t.Fatal("A wrongly acknowledged transferred mail")
	}

	// Server B imports and keeps its writer paused while another handoff arrives.
	sB := newTestServer(t, sA.session)
	sB.store = store
	sB.mailInFlight = map[int64]bool{}
	sB.jobInFlight = map[string]bool{}
	capB := filepath.Join(t.TempDir(), "b-pty")
	paneB, err := sB.sup.SpawnWith(1, t.TempDir(), 80, 24, nil, []string{"/bin/sh", "-c", "stty raw -echo; printf READY; exec " + agentLink(t, "codex", "/bin/cat") + " > " + capB})
	if err != nil {
		t.Fatal(err)
	}
	defer sB.sup.KillAll()
	waitPromptCondition(t, func() bool { return strings.Contains(paneB.ScreenText(), "READY") })
	_, filesB, err := sB.sup.PauseHandoffContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range filesB {
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	sB.adoptHandedOffMail(mailAB, sB.sup.RestorePendingInputsDone(takenAB))

	// First B -> C attempt fails and rolls back on B; B must retain tracking.
	sB.mailDelivery.Lock()
	previewBytesB, carriedPreviewB, excludedPreviewB := sB.sup.PendingInputsForHandoff()
	mailPreviewBC, pendingB := sB.handOffMailWithCarriedLocked(30*time.Millisecond, carriedPreviewB, excludedPreviewB)
	if string(previewBytesB[1]) != "part2\r" || len(mailPreviewBC) != 1 || mailPreviewBC[0].MsgID != msg.ID || !mailPreviewBC[0].Transferred {
		sB.mailDelivery.Unlock()
		t.Fatalf("B->C rollback preview mismatch: bytes=%q mail=%+v", previewBytesB[1], mailPreviewBC)
	}
	sB.undoMailHandOffLocked(pendingB)
	sB.mailDelivery.Unlock()
	if sB.mailHandedOff {
		t.Fatal("B mailHandedOff stayed true after rollback")
	}

	// Second B -> C attempt commits: B transfers remainder + msg ID to C and
	// does NOT acknowledge in DB.
	sB.mailDelivery.Lock()
	_, carriedB, excludedB := sB.sup.PendingInputsForHandoff()
	mailBC, _ := sB.handOffMailWithCarriedLocked(30*time.Millisecond, carriedB, excludedB)
	sB.mu.Lock()
	sB.closing.Store(2)
	takenBC := sB.sup.TakePendingInputs()
	sB.mu.Unlock()
	sB.mailDelivery.Unlock()
	sB.mailAckWG.Wait()

	if string(takenBC[1]) != "part2\r" || len(mailBC) != 1 || mailBC[0].MsgID != msg.ID || !mailBC[0].Transferred {
		t.Fatalf("B->C committed handoff lost mail tracking (P1-7): bytes=%q mail=%+v", takenBC[1], mailBC)
	}
	if !queuedIDs(t, store, "p1")[msg.ID] {
		t.Fatal("B wrongly acknowledged mail transferred to C")
	}
	if b, err := os.ReadFile(capB); err != nil && !os.IsNotExist(err) || len(b) != 0 {
		t.Fatalf("paused B unexpectedly wrote bytes: %q err=%v", b, err)
	}

	// Server C adopts mailBC, writes remainder "part2\r" once, and acknowledges
	// msg in DB once (with mailInFlight keeping any sweep from redelivering).
	sC := newTestServer(t, sA.session)
	sC.store = store
	sC.mailInFlight = map[int64]bool{}
	sC.jobInFlight = map[string]bool{}
	capC := filepath.Join(t.TempDir(), "c-pty")
	paneC, err := sC.sup.SpawnWith(1, t.TempDir(), 80, 24, nil, []string{"/bin/sh", "-c", "stty raw -echo; printf READY; exec " + agentLink(t, "codex", "/bin/cat") + " > " + capC})
	if err != nil {
		t.Fatal(err)
	}
	defer sC.sup.KillAll()
	waitPromptCondition(t, func() bool { return strings.Contains(paneC.ScreenText(), "READY") })

	sC.adoptHandedOffMail(mailBC, sC.sup.RestorePendingInputsDone(takenBC))
	if !sC.mailInFlightSet()[msg.ID] && queuedIDs(t, store, "p1")[msg.ID] {
		t.Fatal("C did not hold adopted mail in flight while writing remainder")
	}
	sC.mailAckWG.Wait()

	waitPromptCondition(t, func() bool {
		b, _ := os.ReadFile(capC)
		return string(b) == "part2\r"
	})
	if queuedIDs(t, store, "p1")[msg.ID] {
		t.Fatal("C did not acknowledge mail after writing remainder")
	}
	if sC.mailInFlightSet()[msg.ID] {
		t.Fatal("C left mailInFlight marker after acknowledgement")
	}
}

// Verifies P1-5: when two independent messages (M1, M2) from a legacy server
// share one restored done channel on server B and the segment completes right
// after B->C acquires mailDelivery, B MUST resolve BOTH M1 and M2 before
// blocking on completeMailWrite's mailDelivery lock so M2 is handed off as
// already-written (not omitted and re-delivered by C).
func TestHandoffSharedDoneTwoMessagesResolveBothBeforeBlockingAck(t *testing.T) {
	teststate.Lock(t)
	sB, paneB, store := newMailGateServer(t, "handoff-shared-done-p1-5", agentCatArgv(t, "codex"))
	waitForegroundAgent(t, paneB, "codex")
	gen := sB.app.State().PaneGeneration(1)

	m1, err := store.InsertPaneMessage("room", "", "sender", "p1", "msg-one", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.InsertPaneMessage("room", "", "sender", "p1", "msg-two", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}

	sharedDone := make(chan error, 1)
	sB.adoptHandedOffMail([]handedOffMail{
		{Pane: 1, MsgID: m1.ID, Transferred: true},
		{Pane: 1, MsgID: m2.ID, Transferred: true},
	}, map[int]<-chan error{1: sharedDone})

	// B->C handoff acquires mailDelivery FIRST, then sharedDone reports nil
	// (segment finished writing on B right before writer pause). M1's
	// completeMailWrite blocks on mailDelivery, yet BOTH M1 and M2 must be
	// resolved immediately so handOffMailWithCarriedLocked carries both as
	// Transferred:false (already written) instead of dropping M2.
	sB.mailDelivery.Lock()
	sharedDone <- nil
	// Empty carriedDones reflects that the segment already finished writing.
	mailBC, _ := sB.handOffMailWithCarriedLocked(200*time.Millisecond, map[<-chan error]bool{}, map[<-chan error]bool{})
	sB.mailDelivery.Unlock()
	sB.mailAckWG.Wait()

	if len(mailBC) != 2 {
		t.Fatalf("B->C dropped a shared-done message (P1-5): got %+v, want both m1 and m2", mailBC)
	}
	gotIDs := map[int64]bool{}
	for _, hm := range mailBC {
		if hm.Transferred {
			t.Fatalf("already-written shared-done message marked Transferred=true: %+v", hm)
		}
		gotIDs[hm.MsgID] = true
	}
	if !gotIDs[m1.ID] || !gotIDs[m2.ID] {
		t.Fatalf("missing message in B->C handoff: %+v", mailBC)
	}
	// B saw mailHandedOff=true and left DB acknowledgement to C.
	queuedBeforeC := queuedIDs(t, store, "p1")
	if !queuedBeforeC[m1.ID] || !queuedBeforeC[m2.ID] {
		t.Fatalf("B wrongly acknowledged handed-off messages: %v", queuedBeforeC)
	}

	// Server C adopts mailBC (Transferred=false for both) and acknowledges both
	// in DB without typing any extra bytes.
	sC := newTestServer(t, sB.session)
	sC.store = store
	sC.mailInFlight = map[int64]bool{}
	sC.jobInFlight = map[string]bool{}
	sC.adoptHandedOffMail(mailBC, map[int]<-chan error{})
	sC.mailAckWG.Wait()

	queuedAfterC := queuedIDs(t, store, "p1")
	if queuedAfterC[m1.ID] || queuedAfterC[m2.ID] {
		t.Fatalf("C failed to acknowledge both shared-done messages: %v", queuedAfterC)
	}
}

// Verifies P1-4: when a mail write is in pre-write check inside mailWorker,
// provisional handoff sets closing=2 causing deliverMailWriteWithStart to return
// without enqueueing, and the final handoff send fails and rolls back closing
// back to 0, mailWorker MUST keep the write at the head of pending[pid] so it
// is delivered exactly once after rollback rather than stranded in mailInFlight.
func TestMailWorkerProvisionalHandoffRollbackDeliversStrandedWriteOnce(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "mail-worker-handoff-rollback-p1-4")
	s.mailCh = make(chan mailWrite, 8)
	s.mailInFlight = map[int64]bool{}
	s.jobInFlight = map[string]bool{}
	cap1 := filepath.Join(t.TempDir(), "p1-rollback")
	p1, err := s.sup.SpawnWith(1, t.TempDir(), 80, 24, nil, []string{"/bin/sh", "-c", "stty raw -echo; printf READY; exec " + agentLink(t, "codex", "/bin/cat") + " > " + cap1})
	if err != nil {
		t.Fatal(err)
	}
	defer s.sup.KillAll()
	waitPromptCondition(t, func() bool { return strings.Contains(p1.ScreenText(), "READY") })
	waitForegroundAgent(t, p1, "codex")
	s.app.SetReported(1, "codex", "idle")

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	msg, err := store.InsertPaneMessage("default", "", "sender", "p1", "after-rollback-once", nil, false, s.app.State().PaneGeneration(1))
	if err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	firstCall := true
	s.mailDeliverBeforeCheck = func(_ context.Context, _ mailWrite) error {
		if firstCall {
			firstCall = false
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
		}
		return nil
	}

	// Deterministically wait for mailWorker to consume {written:false, err:errMailHandoffPaused}
	// under closing==2 (no Sleep assumption) before rolling back closing to 0.
	consumedPaused := make(chan struct{}, 1)
	s.mailWorkerAfterFinishHook = func(w mailWrite, removed bool, err error) {
		if w.msgID == msg.ID && !removed && errors.Is(err, errMailHandoffPaused) {
			select {
			case consumedPaused <- struct{}{}:
			default:
			}
		}
	}

	appDone := make(chan struct{})
	go func() { s.app.Run(); close(appDone) }()
	workerDone := make(chan struct{})
	go func() { s.mailWorker(); close(workerDone) }()

	s.mailInFlight[msg.ID] = true
	s.mailCh <- mailWrite{pane: 1, owner: p1, rawBody: "after-rollback-once", hasRawBody: true, msgID: msg.ID}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for pre-write check to start")
	}

	// Simulate provisional handoff (closing=2) while pre-write check returns,
	// synchronize on mailWorker actually consuming the result under closing=2,
	// then roll back closing=0.
	prev := s.closing.Swap(2)
	close(release)
	select {
	case <-consumedPaused:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for mailWorker to consume errMailHandoffPaused under closing=2")
	}
	s.closing.Store(prev)

	waitPromptCondition(t, func() bool {
		b, _ := os.ReadFile(cap1)
		return string(b) == "after-rollback-once\r" && !queuedIDs(t, store, "p1")[msg.ID]
	})
	time.Sleep(150 * time.Millisecond)
	b, err := os.ReadFile(cap1)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "after-rollback-once\r" {
		t.Fatalf("expected exactly one delivery after handoff rollback, got %q", b)
	}

	close(s.mailCh)
	<-workerDone
	s.mailAckWG.Wait()
	s.app.Stop()
	<-appDone
}

// Verifies P1-4 (started-success rollback side): if a write already started in
// the PTY writer (written=true, err=nil) and its result is consumed by
// mailWorker while closing==2 (provisional handoff), rolling back closing to 0
// and letting tick run MUST NOT re-enqueue or duplicate the message (total PTY
// output remains exactly one copy).
func TestMailWorkerProvisionalHandoffRollbackDoesNotDuplicateStartedSuccess(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "mail-worker-handoff-rollback-started-p1-4")
	s.mailCh = make(chan mailWrite, 8)
	s.mailInFlight = map[int64]bool{}
	s.jobInFlight = map[string]bool{}
	cap1 := filepath.Join(t.TempDir(), "p1-started-rollback")
	p1, err := s.sup.SpawnWith(1, t.TempDir(), 80, 24, nil, []string{"/bin/sh", "-c", "stty raw -echo; printf READY; exec " + agentLink(t, "codex", "/bin/cat") + " > " + cap1})
	if err != nil {
		t.Fatal(err)
	}
	defer s.sup.KillAll()
	waitPromptCondition(t, func() bool { return strings.Contains(p1.ScreenText(), "READY") })
	waitForegroundAgent(t, p1, "codex")
	s.app.SetReported(1, "codex", "idle")

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	msg, err := store.InsertPaneMessage("default", "", "sender", "p1", "started-once-only", nil, false, s.app.State().PaneGeneration(1))
	if err != nil {
		t.Fatal(err)
	}

	// Pause writer so M enqueues and blocks on startCh inside mailWorker's
	// goroutine; then set closing=2, resume writer so startCh receives nil
	// (written=true, err=nil) WHILE closing==2 is active, wait for PTY write
	// and DB ack, then roll back closing to 0 and let multiple ticks pass.
	_, files, err := s.sup.PauseHandoff()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	// Deterministically wait for mailWorker to consume {written:true, err:nil}
	// under closing==2 (removed==true) — zero Sleep assumptions — and also
	// exercise handOffMailWithCarriedLocked + undoMailHandOffLocked rollback.
	consumedStarted := make(chan bool, 1)
	s.mailWorkerAfterFinishHook = func(w mailWrite, removed bool, err error) {
		if w.msgID == msg.ID && err == nil {
			select {
			case consumedStarted <- removed:
			default:
			}
		}
	}

	appDone := make(chan struct{})
	go func() { s.app.Run(); close(appDone) }()
	workerDone := make(chan struct{})
	go func() { s.mailWorker(); close(workerDone) }()

	s.mailMu.Lock()
	s.mailInFlight[msg.ID] = true
	s.mailMu.Unlock()
	s.mailCh <- mailWrite{pane: 1, owner: p1, rawBody: "started-once-only", hasRawBody: true, msgID: msg.ID}
	waitPromptCondition(t, func() bool { return p1.InputBacklog() > 0 })

	// Hold mailDelivery across the entire provisional handoff -> rollback window
	// (matching production server/handoff.go:547-568): handOffMailWithCarriedLocked
	// + closing=2, resume writer so M writes and mailWorker deterministically
	// consumes {written:true, err:nil} WHILE closing==2 is active (completeMailWrite
	// waits on mailDelivery), then undo + rollback closing=0 and unlock mailDelivery
	// so completeMailWrite finishes the single DB ACK cleanly.
	s.mailDelivery.Lock()
	_, carried, excluded := s.sup.PendingInputsForHandoff()
	_, pendingUnacked := s.handOffMailWithCarriedLocked(20*time.Millisecond, carried, excluded)
	prev := s.closing.Swap(2)

	s.sup.ResumeHandoff()
	select {
	case removed := <-consumedStarted:
		if !removed {
			s.mailDelivery.Unlock()
			t.Fatal("mailWorker retained started-success write under closing==2 (P1-4)")
		}
	case <-time.After(3 * time.Second):
		s.mailDelivery.Unlock()
		t.Fatal("timed out waiting for mailWorker to consume started-success result under closing==2")
	}

	// Simulate final handoff Encode failure -> undo + rollback closing=0.
	s.undoMailHandOffLocked(pendingUnacked)
	s.closing.Store(prev)
	s.mailDelivery.Unlock()

	waitPromptCondition(t, func() bool {
		b, _ := os.ReadFile(cap1)
		return string(b) == "started-once-only\r" && !queuedIDs(t, store, "p1")[msg.ID]
	})
	// Wait past more than one jobActiveRefresh tick to confirm no duplicate send.
	time.Sleep(jobActiveRefresh + 250*time.Millisecond)

	b, err := os.ReadFile(cap1)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "started-once-only\r" {
		t.Fatalf("started write duplicated after provisional handoff rollback (P1-4): got %q", b)
	}

	close(s.mailCh)
	<-workerDone
	s.mailAckWG.Wait()
	s.app.Stop()
	<-appDone
}

// Verifies R10 (R9 test gap #1): exercises the REAL production MethodServerLiveHandoff
// -> transferHandoff failure path (writer paused -> handOffMailWithCarriedLocked ->
// closing=2 -> final Encode fails -> undoMailHandOffLocked -> closing=0 ->
// defer ResumeHandoff AFTER undo -> defer mailDelivery.Unlock) with BOTH:
//   - M1 (started/carried write queued in the paused writer before final Encode)
//   - M2 (unstarted write hitting errMailHandoffPaused under closing==2,
//     synchronously confirmed via mailWorkerAfterFinishHook before Encode fails)
//
// After rollback, both M1 and M2 are delivered to their PTYs strictly once
// (0 duplicates, 0 drops) and both IDs are marked delivered in SQLite.
func TestLiveHandoffFinalSendFailurePreservesStartedAndUnstartedMailOnce(t *testing.T) {
	if runIsolatedParallel(t) {
		return
	}
	teststate.Lock(t)
	useTestShellPrompt(t)
	dir, done := startTestServer(t)
	defer stopServer(t, dir, done)

	pane1 := firstPaneID(t, dir)
	waitRead(t, dir, pane1, "ikesu-test-ready")

	var split api.PaneInfoResult
	apiOK(t, dir, api.MethodPaneSplit, api.PaneSplitParams{TargetPaneID: &pane1, Direction: "right"}, &split)
	pane2 := split.Pane.PaneID
	waitRead(t, dir, pane2, "ikesu-test-ready")

	cap1 := filepath.Join(t.TempDir(), "p1-live-rollback")
	cap2 := filepath.Join(t.TempDir(), "p2-live-rollback")
	codexCat := agentLink(t, "codex", "/bin/cat")
	apiOK(t, dir, api.MethodPaneSendText, api.PaneSendTextParams{
		PaneID: pane1,
		Text:   "stty raw -echo; printf READY1; exec " + codexCat + " > " + cap1 + "\n",
	}, nil)
	apiOK(t, dir, api.MethodPaneSendText, api.PaneSendTextParams{
		PaneID: pane2,
		Text:   "stty raw -echo; printf READY2; exec " + codexCat + " > " + cap2 + "\n",
	}, nil)
	waitRead(t, dir, pane1, "READY1")
	waitRead(t, dir, pane2, "READY2")

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	// Step 1: capture the live *Server pointer via one rolled-back handoff so we
	// can install deterministic synchronization hooks without adding production hooks.
	var liveSrv *Server
	handoffTestAfterRunning = func(s *Server, _ net.Conn) {
		liveSrv = s
	}
	handoffTestBeforeFinal = func(control net.Conn) {
		_ = control.SetWriteDeadline(time.Now().Add(-time.Second))
	}
	resp1 := apiReq(t, dir, api.MethodServerLiveHandoff, api.ServerLiveHandoffParams{ImportExe: &exe})
	handoffTestAfterRunning, handoffTestBeforeFinal = nil, nil
	if resp1.Err == nil {
		t.Fatal("probe handoff unexpectedly succeeded")
	}
	if liveSrv == nil {
		t.Fatal("failed to capture live server reference")
	}
	p1 := liveSrv.sup.Get(1)
	p2 := liveSrv.sup.Get(2)
	if p1 == nil || p2 == nil {
		t.Fatalf("expected panes 1 and 2, got p1=%v p2=%v", p1, p2)
	}
	waitForegroundAgent(t, p1, "codex")
	waitForegroundAgent(t, p2, "codex")
	// Clear the 10s external-input quiet window caused by setup MethodPaneSendText.
	liveSrv.sup.RestoreMailInputTimes(map[int]int64{1: 1, 2: 1})
	liveSrv.app.Do(func() {
		liveSrv.app.SetReported(1, "codex", "idle")
		liveSrv.app.SetReported(2, "codex", "idle")
	})

	// Step 2:
	//   - Stage M1 (started guarded mail) via real MethodMsgSend -> mailWorker ->
	//     deliverMailWriteWithStart -> WriteMailCheckedStart BEFORE pausing the
	//     writer, and hold ONLY its {written:true, err:nil} result delivery in
	//     mailWorkerBeforeResultHook until closing==2 is active.
	//   - Stage M2 (unstarted control) via real MethodMsgSend and pause it in
	//     mailDeliverBeforeCheck until closing==2 is active.
	m1StartedReady := make(chan struct{}, 1)
	m1AllowResult := make(chan struct{})
	m1ConsumedUnderClosing2 := make(chan bool, 1)

	m2Entered := make(chan struct{}, 1)
	m2Release := make(chan struct{})
	m2PausedUnderClosing2 := make(chan bool, 1)

	var idMu sync.Mutex
	var m1ID, m2ID int64
	var firstM1Result = true
	var firstM2Check = true

	liveSrv.mailDeliverBeforeCheck = func(_ context.Context, w mailWrite) error {
		if w.pane == 2 && firstM2Check {
			firstM2Check = false
			idMu.Lock()
			m2ID = w.msgID
			idMu.Unlock()
			select {
			case m2Entered <- struct{}{}:
			default:
			}
			<-m2Release
		}
		return nil
	}
	liveSrv.mailWorkerBeforeResultHook = func(w mailWrite, written bool, err error) {
		if w.pane == 1 && written && err == nil && firstM1Result {
			firstM1Result = false
			idMu.Lock()
			m1ID = w.msgID
			idMu.Unlock()
			select {
			case m1StartedReady <- struct{}{}:
			default:
			}
			<-m1AllowResult
		}
	}
	liveSrv.mailWorkerAfterFinishHook = func(w mailWrite, removed bool, err error) {
		idMu.Lock()
		wantM1, wantM2 := m1ID, m2ID
		idMu.Unlock()
		if wantM1 != 0 && w.msgID == wantM1 && err == nil {
			select {
			case m1ConsumedUnderClosing2 <- (removed && liveSrv.closing.Load() == 2):
			default:
			}
		}
		if wantM2 != 0 && w.msgID == wantM2 && errors.Is(err, errMailHandoffPaused) {
			select {
			case m2PausedUnderClosing2 <- (!removed && liveSrv.closing.Load() == 2):
			default:
			}
		}
	}
	defer func() {
		handoffTestAfterRunning = nil
		handoffTestBeforeFinal = nil
	}()

	var sendM1 api.MsgSendResult
	apiOK(t, dir, api.MethodMsgSend, api.MsgSendParams{
		Room: "default", FromAgent: "sender", To: pane1, Body: "started-m1",
	}, &sendM1)
	if len(sendM1.Messages) != 1 {
		t.Fatalf("unexpected M1 MsgSendResult: %+v", sendM1)
	}
	m1MsgID := sendM1.Messages[0].ID
	select {
	case <-m1StartedReady:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for guarded M1 to start writing before handoff")
	}
	// Confirm M1's guarded write actually wrote its bytes to p1 BEFORE writer pause.
	waitPromptCondition(t, func() bool {
		b, _ := os.ReadFile(cap1)
		return string(b) == "started-m1\r"
	})

	var sendM2 api.MsgSendResult
	apiOK(t, dir, api.MethodMsgSend, api.MsgSendParams{
		Room: "default", FromAgent: "sender", To: pane2, Body: "unstarted-m2",
	}, &sendM2)
	if len(sendM2.Messages) != 1 {
		t.Fatalf("unexpected M2 MsgSendResult: %+v", sendM2)
	}
	m2MsgID := sendM2.Messages[0].ID
	select {
	case <-m2Entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for unstarted M2 to enter deliverMailWriteWithStart")
	}

	// Step 3: run the REAL production MethodServerLiveHandoff where
	// handoffTestBeforeFinal runs AFTER PauseAndDupHandoffContext,
	// handOffMailWithCarriedLocked, and closing.Swap(2) (writer STILL paused)
	// and BEFORE the final Encode fails:
	//   - Release M1's already-started {written:true, err:nil} result and
	//     synchronously verify mailWorker consumes it (removed==true) UNDER closing==2.
	//   - Release M2 and synchronously verify mailWorker consumes errMailHandoffPaused
	//     (removed==false, kept at head of pending[2]) UNDER closing==2.
	//   - Expire the control socket write deadline so production fails final Encode
	//     -> undoMailHandOffLocked -> closing=0 -> defer ResumeHandoff -> defer Unlock.
	var sawClosing2 bool
	var syncErr error
	handoffTestBeforeFinal = func(control net.Conn) {
		sawClosing2 = liveSrv.closing.Load() == 2
		close(m1AllowResult)
		select {
		case ok := <-m1ConsumedUnderClosing2:
			if !ok {
				syncErr = errors.New("M1 started-success was not removed under closing==2")
			}
		case <-time.After(3 * time.Second):
			syncErr = errors.New("timed out waiting for M1 started-success consumption under closing==2")
		}
		if syncErr == nil {
			close(m2Release)
			select {
			case ok := <-m2PausedUnderClosing2:
				if !ok {
					syncErr = errors.New("M2 errMailHandoffPaused was not retained under closing==2")
				}
			case <-time.After(3 * time.Second):
				syncErr = errors.New("timed out waiting for M2 errMailHandoffPaused consumption under closing==2")
			}
		} else {
			close(m2Release)
		}
		_ = control.SetWriteDeadline(time.Now().Add(-time.Second))
	}

	resp2 := apiReq(t, dir, api.MethodServerLiveHandoff, api.ServerLiveHandoffParams{ImportExe: &exe})
	if resp2.Err == nil {
		t.Fatal("live handoff succeeded despite expired final send deadline")
	}
	if !sawClosing2 {
		t.Fatal("closing was not 2 at handoffTestBeforeFinal")
	}
	if syncErr != nil {
		t.Fatal(syncErr)
	}

	// Both M1 (started before pause, result consumed under closing==2) and
	// M2 (paused under closing==2, retried after rollback) must be delivered
	// strictly once with both IDs marked delivered in SQLite.
	store, err := liveSrv.db()
	if err != nil {
		t.Fatal(err)
	}
	waitPromptCondition(t, func() bool {
		b1, _ := os.ReadFile(cap1)
		b2, _ := os.ReadFile(cap2)
		return string(b1) == "started-m1\r" && string(b2) == "unstarted-m2\r" &&
			!queuedIDs(t, store, pane1)[m1MsgID] && !queuedIDs(t, store, pane2)[m2MsgID]
	})
	// Wait past a full mailWorker tick to confirm zero duplicate deliveries.
	time.Sleep(jobActiveRefresh + 250*time.Millisecond)

	b1, err := os.ReadFile(cap1)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := os.ReadFile(cap2)
	if err != nil {
		t.Fatal(err)
	}
	if string(b1) != "started-m1\r" {
		t.Fatalf("M1 (started guarded) PTY output = %q, want exactly one started-m1\\r", b1)
	}
	if string(b2) != "unstarted-m2\r" {
		t.Fatalf("M2 (unstarted paused) PTY output = %q, want exactly one unstarted-m2\\r", b2)
	}
	hist, err := store.History("default", nil, 50)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[int64]dispatch.Message{}
	for _, m := range hist {
		byID[m.ID] = m
	}
	for _, id := range []int64{m1MsgID, m2MsgID} {
		m, ok := byID[id]
		if !ok || m.DeliveredAt == nil || *m.DeliveredAt == "" {
			t.Fatalf("message id %d not marked delivered after rollback: %+v", id, m)
		}
	}
}
