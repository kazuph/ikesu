package server

import (
	"bytes"
	"context"
	"encoding/gob"
	"errors"
	"os"
	"path/filepath"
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

// Verifies P1-B: ErrPTYInputPartialAborted must NEVER mark single messages or
// batched job notifications as delivered in the SQLite ledger.
func TestPartialAbortedMailIsNotMarkedDeliveredForSingleOrJobBatch(t *testing.T) {
	teststate.Lock(t)
	s, pane, store := newMailGateServer(t, "partial-abort-not-delivered", agentCatArgv(t, "codex"))
	gen := s.app.State().PaneGeneration(1)

	singleMsg, err := store.InsertPaneMessage("room", "", "sender", "p1", "single-partial", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}
	job1, err := store.InsertPaneMessage("jobs", "", "runner", "p1", "job-1", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}
	job2, err := store.InsertPaneMessage("jobs", "", "runner", "p1", "job-2", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}

	s.mailInFlight[singleMsg.ID] = true
	wSingle := mailWrite{pane: 1, owner: pane, payload: []byte("single-partial\r"), msgID: singleMsg.ID}
	uSingle := s.trackUnackedMail(wSingle)
	s.completeMailWrite(wSingle, runtime.ErrPTYInputPartialAborted, uSingle)

	s.mailInFlight[job1.ID] = true
	s.mailInFlight[job2.ID] = true
	s.jobInFlight[jobKey("jobs", "p1")] = true
	wJobs := mailWrite{pane: 1, owner: pane, payload: []byte("batch\r"), msgIDs: []int64{job1.ID, job2.ID}, room: "jobs", toAgent: "p1"}
	uJobs := s.trackUnackedMail(wJobs)
	s.completeMailWrite(wJobs, runtime.ErrPTYInputPartialAborted, uJobs)

	queued := queuedIDs(t, store, "p1")
	if !queued[singleMsg.ID] || !queued[job1.ID] || !queued[job2.ID] {
		t.Fatalf("partial aborted writes were wrongly marked delivered: queued=%v", queued)
	}
	if inFlight := s.mailInFlightSet(); len(inFlight) != 0 {
		t.Fatalf("in-flight markers leaked after partial abort: %v", inFlight)
	}
}

// Verifies 重大1/2:
// (1) Pre-commit rejection (rejectUnsafeTransferredMailBeforeCommit) refuses
//
//	handoff whenever TransferredMailPanes includes a pane that is foreground
//	agy, reported-only agy, or shell/unverifiable foreground, while allowing
//	a verified non-agy (codex) pane.
//
// (2) Post-commit legacy filter (filterLegacyTransferredInputs) drops unverified
//
//	mixed PendingInputs (e.g. "typed+m1\rm2\r") with 0 bytes written and keeps
//	DB pending on agy / reported-only agy / shell panes, while restoring pure
//	manual-input panes (no Transferred mail) and verified non-agy panes intact.
func TestLegacyHandoffRejectsUnsafeAgyOrUnverifiableAndPreservesManualAndNonAgy(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "legacy-handoff-filter")
	s.mailInFlight = map[int64]bool{}
	s.jobInFlight = map[string]bool{}
	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Pane 1: live agy foreground.
	p1, cap1 := spawnAgyMailTestPane(t, s, 14)
	defer s.sup.KillAll()
	// Pane 2: plain shell foreground (no agent), reported as "agy" (reported-only agy).
	cap2 := filepath.Join(t.TempDir(), "shell-rep-agy")
	p2, err := s.sup.SpawnWith(2, t.TempDir(), 80, 14, nil, []string{"/bin/sh", "-c", "stty raw -echo; printf READY; exec /bin/cat > " + cap2})
	if err != nil {
		t.Fatal(err)
	}
	waitPromptCondition(t, func() bool { return strings.Contains(p2.ScreenText(), "READY") })
	s.app.SetReported(2, "agy", "idle")
	// Pane 3: plain shell foreground (unverifiable / non-agent).
	cap3 := filepath.Join(t.TempDir(), "shell-plain")
	p3, err := s.sup.SpawnWith(3, t.TempDir(), 80, 14, nil, []string{"/bin/sh", "-c", "stty raw -echo; printf READY; exec /bin/cat > " + cap3})
	if err != nil {
		t.Fatal(err)
	}
	waitPromptCondition(t, func() bool { return strings.Contains(p3.ScreenText(), "READY") })
	// Pane 4: verified non-agy (codex) foreground.
	cap4 := filepath.Join(t.TempDir(), "codex-pty")
	p4, err := s.sup.SpawnWith(4, t.TempDir(), 80, 14, nil, []string{"/bin/sh", "-c", "stty raw -echo; printf READY; exec " + agentLink(t, "codex", "/bin/cat") + " > " + cap4})
	if err != nil {
		t.Fatal(err)
	}
	waitPromptCondition(t, func() bool { return strings.Contains(p4.ScreenText(), "READY") })
	waitForegroundAgent(t, p4, "codex")
	// Pane 5: agy pane with pure manual keystrokes (NO Transferred mail).
	cap5 := filepath.Join(t.TempDir(), "manual-only")
	p5, err := s.sup.SpawnWith(5, t.TempDir(), 80, 14, nil, []string{"/bin/sh", "-c", "stty raw -echo; printf READY; exec " + agentLink(t, "agy", "/bin/cat") + " > " + cap5})
	if err != nil {
		t.Fatal(err)
	}
	waitPromptCondition(t, func() bool { return strings.Contains(p5.ScreenText(), "READY") })
	_ = p1

	// (1) Pre-commit rejection checks.
	for _, pid := range []int{1, 2, 3} {
		if err := s.rejectUnsafeTransferredMailBeforeCommit(map[int]bool{pid: true}); err == nil {
			t.Fatalf("rejectUnsafeTransferredMailBeforeCommit allowed unsafe pane p%d", pid)
		}
	}
	if err := s.rejectUnsafeTransferredMailBeforeCommit(map[int]bool{4: true}); err != nil {
		t.Fatalf("rejectUnsafeTransferredMailBeforeCommit rejected verified codex pane p4: %v", err)
	}

	// (2) Post-commit legacy filter with app loop running.
	appDone := make(chan struct{})
	go func() { s.app.Run(); close(appDone) }()
	defer func() { s.app.Stop(); <-appDone }()

	gen := s.app.State().PaneGeneration(1)
	m1, err := store.InsertPaneMessage("room", "", "sender", "p1", "m1", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.InsertPaneMessage("room", "", "sender", "p2", "m2", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}
	m3, err := store.InsertPaneMessage("room", "", "sender", "p3", "m3", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}
	m4, err := store.InsertPaneMessage("room", "", "sender", "p4", "m4", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}

	handed := []handedOffMail{
		{Pane: 1, MsgID: m1.ID, Transferred: true},
		{Pane: 2, MsgID: m2.ID, Transferred: true},
		{Pane: 3, MsgID: m3.ID, Transferred: true},
		{Pane: 4, MsgID: m4.ID, Transferred: true},
	}
	pendingInputs := map[int][]byte{
		1: []byte("typed+m1\rm2\r"), // mixed manual + multi-mail on live agy
		2: []byte("rep-agy-mail\r"), // reported-only agy switched to shell
		3: []byte("shell-mail\r"),   // unverifiable shell foreground
		4: []byte("codex-mail\r"),   // verified non-agy codex
		5: []byte("\x1b"),           // pure manual Esc on agy (no Transferred mail)
	}
	safeInputs, rejectedDones := s.filterLegacyTransferredInputs(handed, pendingInputs)
	dones := s.sup.RestorePendingInputsDone(safeInputs)
	for pid, ch := range rejectedDones {
		dones[pid] = ch
	}
	s.adoptHandedOffMail(handed, dones)
	s.mailAckWG.Wait()

	// Unsafe panes 1, 2, 3: 0 bytes written and DB messages remain pending.
	for i, capPath := range []string{cap1, cap2, cap3} {
		if b, err := os.ReadFile(capPath); err != nil || len(b) != 0 {
			t.Fatalf("unsafe legacy pane p%d wrote %q (err=%v), want 0 bytes", i+1, b, err)
		}
	}
	if !queuedIDs(t, store, "p1")[m1.ID] || !queuedIDs(t, store, "p2")[m2.ID] || !queuedIDs(t, store, "p3")[m3.ID] {
		t.Fatal("blocked legacy carried mail was wrongly marked delivered")
	}
	// Verified non-agy pane 4: delivered & acknowledged.
	waitPromptCondition(t, func() bool {
		b, _ := os.ReadFile(cap4)
		return string(b) == "codex-mail\r"
	})
	if queuedIDs(t, store, "p4")[m4.ID] {
		t.Fatal("verified codex carried mail was not acknowledged")
	}
	// Pure manual-input pane 5 (even on agy): preserved untouched.
	select {
	case err := <-dones[5]:
		if err != nil {
			t.Fatalf("manual input on pane 5 failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for pane 5 manual input")
	}
	waitPromptCondition(t, func() bool {
		b, _ := os.ReadFile(cap5)
		return string(b) == "\x1b"
	})
}
