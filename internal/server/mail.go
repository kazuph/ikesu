package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/detect"
	"github.com/kazuph/ikesu/internal/dispatch"
	"github.com/kazuph/ikesu/internal/platform"
	"github.com/kazuph/ikesu/internal/runtime"
	"github.com/kazuph/ikesu/internal/screenprompt"
)

// Durable mail is persisted by global pane ID and acknowledged after PTY writes.
// The jobs room batches notifications; ordinary mail submits each body in order.

// mailWrite is one unit of work for the serialized delivery worker.
type mailWrite struct {
	pane    int
	owner   *runtime.Pane
	payload []byte
	// rawBody (when hasRawBody is true) is re-encoded against the pane's live
	// terminal mode right before WriteMailCheckedStart so a 0-byte stale retry
	// never reuses stale bracketed-paste / flattened bytes (P2-2).
	rawBody    string
	hasRawBody bool
	// regular mail: mark this dispatch delivered on write completion.
	msgID        int64
	codexSession string
	// job mail batch: mark exactly the message ids whose bodies were
	// written. Marking by room+recipient would race a completion that
	// arrives between payload assembly and write completion — it would
	// be flagged delivered without ever reaching the pane.
	msgIDs  []int64
	room    string
	toAgent string
}

type mailDeferredPane struct {
	owner    *runtime.Pane
	sequence uint64
}

// deferMailForPane records work that must be retried without sweeping other panes.
func (s *Server) deferMailForPane(pid int, pane *runtime.Pane) {
	if pane == nil {
		return
	}
	s.mailMu.Lock()
	defer s.mailMu.Unlock()
	if s.mailDeferred == nil {
		s.mailDeferred = make(map[int]mailDeferredPane)
	}
	s.mailDeferredSeq++
	s.mailDeferred[pid] = mailDeferredPane{owner: pane, sequence: s.mailDeferredSeq}
}

func (s *Server) readyDeferredMailPanes() []int {
	s.mailMu.Lock()
	snapshot := make(map[int]mailDeferredPane, len(s.mailDeferred))
	for pid, entry := range s.mailDeferred {
		snapshot[pid] = entry
	}
	s.mailMu.Unlock()
	var ready []int
	for pid, entry := range snapshot {
		current := s.sup.Get(pid)
		if current == entry.owner && current.MailInputActive() {
			continue
		}
		s.mailMu.Lock()
		if s.mailDeferred[pid] == entry {
			delete(s.mailDeferred, pid)
			if current == entry.owner {
				ready = append(ready, pid)
			}
		}
		s.mailMu.Unlock()
	}
	return ready
}

// mailWorkerShutdownWait bounds how long mailWorker waits for in-flight
// pre-write checks to finish after mailCh closes (P2-3).
var mailWorkerShutdownWait = 2 * time.Second

// errMailHandoffPaused reports that delivery stopped because a provisional
// live handoff (closing == 2) was active; mailWorker keeps the write at the
// head of pending[pid] with its reservation so a rolled-back handoff delivers
// it cleanly once closing returns to 0 (P1-4).
var errMailHandoffPaused = errors.New("mail delivery paused for provisional handoff")

type mailDeliverResult struct {
	pane    int
	w       mailWrite
	written bool
	err     error
}

// mailWorker preserves strict FIFO order within each pane while running slow
// pre-write foreground/FD/transcript checks concurrently across independent
// panes so one slow pane never stalls another pane's delivery or ack retries.
// Every queued item (including the first and every retry) re-verifies app-loop
// blocked/status eligibility before starting (P1-6), waits for pre-start
// verification before advancing to the next message on the same pane so a
// 0-byte stale retry never breaks FIFO order (P2-2), and cancels in-flight
// checks with a bounded drain timeout on shutdown.
func (s *Server) mailWorker() {
	tick := time.NewTicker(jobActiveRefresh)
	defer tick.Stop()
	workerCtx, workerCancel := context.WithCancel(context.Background())
	defer workerCancel()

	pending := make(map[int][]mailWrite)
	running := make(map[int]bool)
	results := make(chan mailDeliverResult, 32)
	drainDone := make(chan struct{})
	active := 0

	canStartOnLoop := func(pid int, w mailWrite) bool {
		if s.closing.Load() != 0 || s.shutdownRequested.Load() {
			return false
		}
		if s.sup.Get(pid) == w.owner && w.owner != nil && w.owner.MailInputActive() {
			s.deferMailForPane(pid, w.owner)
			return false
		}
		var allowed bool
		var deferred bool
		s.app.Do(func() {
			if s.closing.Load() != 0 || s.shutdownRequested.Load() {
				return
			}
			if s.sup.Get(pid) == w.owner {
				status := s.app.PaneStatusKey(pid)
				if w.codexSession != "" {
					status = s.app.PaneAgentStatusKey(pid)
				}
				var blocked bool
				s.withAgyObsLock(pid, func() {
					var askLines []string
					var capturedAt time.Time
					var capturedRev uint64
					var knownSess string
					blocked, askLines, capturedAt, capturedRev, knownSess = s.agyMailBlockedOnLoop(pid, w.owner)
					if len(askLines) > 0 {
						s.observeVisibleAgyAsk(pid, w.owner, askLines, capturedAt, capturedRev, knownSess)
					}
				})
				if !regularMailCanSubmit(status) || blocked {
					deferred = true
					return
				}
			}
			allowed = true
		})
		if deferred {
			s.deferMailForPane(pid, w.owner)
		}
		return allowed
	}

	startHead := func(pid int) {
		if running[pid] || len(pending[pid]) == 0 || workerCtx.Err() != nil || s.closing.Load() != 0 || s.shutdownRequested.Load() {
			return
		}
		w := pending[pid][0]
		if !canStartOnLoop(pid, w) {
			return
		}
		running[pid] = true
		active++
		go func() {
			written, startCh, err := s.deliverMailWriteWithStart(workerCtx, w, true)
			if written && err == nil && startCh != nil {
				select {
				case serr := <-startCh:
					if errors.Is(serr, runtime.ErrPTYInputStale) {
						written = false
						err = runtime.ErrMailInputActive
					}
				case <-workerCtx.Done():
					written = false
					err = nil
				}
			}
			if hook := s.mailWorkerBeforeResultHook; hook != nil {
				hook(w, written, err)
			}
			select {
			case results <- mailDeliverResult{pane: pid, w: w, written: written, err: err}:
			case <-drainDone:
			}
		}()
	}

	finish := func(w mailWrite, written bool, err error) bool {
		if workerCtx.Err() != nil || s.closing.Load() == 1 {
			return true
		}
		if written && err == nil {
			// Already started in PTY writer; completeMailWrite / mailUnacked owns
			// it even if a provisional handoff (closing == 2) is active (P1-4).
			return true
		}
		if written && err != nil {
			fmt.Fprintf(os.Stderr, "ikesu mail acknowledgement: %v\n", err)
			return true
		}
		if s.closing.Load() == 2 || errors.Is(err, errMailHandoffPaused) {
			return false
		}
		if errors.Is(err, runtime.ErrMailInputActive) {
			s.deferMailForPane(w.pane, w.owner)
			return false
		}
		if err != nil {
			s.failMissingJobWrite(w)
		}
		s.mailDone(w)
		return true
	}

	drainActive := func() {
		workerCancel()
		defer close(drainDone)
		if active == 0 {
			return
		}
		timer := time.NewTimer(mailWorkerShutdownWait)
		defer timer.Stop()
		for active > 0 {
			select {
			case r := <-results:
				active--
				running[r.pane] = false
			case <-timer.C:
				return
			}
		}
	}

	for {
		select {
		case w, ok := <-s.mailCh:
			if !ok {
				drainActive()
				return
			}
			pending[w.pane] = append(pending[w.pane], w)
			startHead(w.pane)
		case r := <-results:
			active--
			running[r.pane] = false
			removed := finish(r.w, r.written, r.err)
			if removed {
				if len(pending[r.pane]) > 0 {
					pending[r.pane] = pending[r.pane][1:]
				}
				if len(pending[r.pane]) == 0 {
					delete(pending, r.pane)
				} else {
					startHead(r.pane)
				}
			}
			if hook := s.mailWorkerAfterFinishHook; hook != nil {
				hook(r.w, removed, r.err)
			}
		case <-tick.C:
			if s.closing.Load() != 0 || s.shutdownRequested.Load() {
				continue
			}
			if !s.mailDelivery.TryLock() {
				continue
			}
			if s.closing.Load() != 0 || s.shutdownRequested.Load() {
				s.mailDelivery.Unlock()
				continue
			}
			hadPending := len(s.mailAwaitingAck) > 0
			err := s.retryMailAcknowledgementsLockedCtx(s.ackContext())
			s.mailDelivery.Unlock()
			if err != nil {
				fmt.Fprintf(os.Stderr, "ikesu mail acknowledgement: %v\n", err)
			}
			if s.closing.Load() != 0 || s.shutdownRequested.Load() {
				continue
			}
			for pane, writes := range pending {
				if running[pane] || len(writes) == 0 {
					continue
				}
				startHead(pane)
			}
			if hadPending && err == nil {
				s.app.Do(s.flushAllMail)
			} else {
				for _, pid := range s.readyDeferredMailPanes() {
					s.app.Do(func() { s.flushMailForPane(pid) })
				}
			}
		}
	}
}

func agentProcessStarts(job platform.ForegroundJob, agent string) (map[int]time.Time, bool) {
	if job.Incomplete || job.ProcessGroupID <= 0 || agent == "" {
		return nil, false
	}
	starts := map[int]time.Time{}
	for _, proc := range job.Processes {
		arg0 := ""
		if len(proc.Argv) > 0 {
			arg0 = proc.Argv[0]
		}
		if detect.Identify(proc.Name, arg0) != agent {
			continue
		}
		st, ok := platform.ProcStart(proc.PID)
		if !ok {
			return nil, false
		}
		starts[proc.PID] = st
	}
	return starts, len(starts) > 0
}

func sameAgentProcessStarts(job platform.ForegroundJob, agent string, expectedPGID int, expected map[int]time.Time) bool {
	if job.Incomplete || job.ProcessGroupID != expectedPGID {
		return false
	}
	now, ok := agentProcessStarts(job, agent)
	if !ok || len(now) != len(expected) {
		return false
	}
	for pid, wantStart := range expected {
		gotStart, exists := now[pid]
		if !exists || !gotStart.Equal(wantStart) {
			return false
		}
	}
	return true
}

// No app-loop callback is allowed while holding the delivery fence: handoff
// acquires it on that loop. Slow foreground/FD/transcript checks run outside
// mailDelivery so a slow pane cannot stall other panes or live handoff; the
// fence re-verifies ownership and screen state right before queueing.
func (s *Server) deliverMailWrite(w mailWrite) (bool, error) {
	written, _, err := s.deliverMailWriteWithStart(context.Background(), w, false)
	return written, err
}

func (s *Server) deliverMailWriteWithStart(ctx context.Context, w mailWrite, keepInFlightOnStale bool) (bool, <-chan error, error) {
	if ctx.Err() != nil || s.closing.Load() == 1 || s.shutdownRequested.Load() {
		return false, nil, nil
	}
	if s.closing.Load() == 2 {
		return false, nil, errMailHandoffPaused
	}
	if s.mailDeliverBeforeCheck != nil {
		if err := s.mailDeliverBeforeCheck(ctx, w); err != nil {
			return false, nil, nil
		}
	}
	if ctx.Err() != nil || s.closing.Load() == 1 || s.shutdownRequested.Load() {
		return false, nil, nil
	}
	if s.closing.Load() == 2 {
		return false, nil, errMailHandoffPaused
	}
	p := s.sup.Get(w.pane)
	if p == nil || p != w.owner {
		return false, nil, fmt.Errorf("mail destination missing")
	}
	if w.codexSession != "" {
		// Generation alone cannot distinguish two Codex conversations in one pane.
		// Recheck at the last write, including a delayed or restored mailbox flush.
		current := currentCodexSession(p)
		if current == "" && foregroundAgent(p) == "codex" {
			return false, nil, runtime.ErrMailInputActive
		}
		if current != w.codexSession {
			if s.mailDeliverBeforeDBFailHook != nil {
				s.mailDeliverBeforeDBFailHook()
			}
			s.mailDelivery.Lock()
			defer s.mailDelivery.Unlock()
			if ctx.Err() != nil || s.closing.Load() == 1 || s.shutdownRequested.Load() {
				return false, nil, nil
			}
			if s.closing.Load() == 2 {
				return false, nil, errMailHandoffPaused
			}
			if s.mailDeliverAfterLockCheckHook != nil {
				s.mailDeliverAfterLockCheckHook()
			}
			if ctx.Err() != nil || s.closing.Load() == 1 || s.shutdownRequested.Load() {
				return false, nil, nil
			}
			store, err := s.db()
			if err != nil {
				return false, nil, err
			}
			if err = store.FailMessage(w.msgID, "元の Codex セッションが変わりました"); err != nil {
				return false, nil, err
			}
			return false, nil, fmt.Errorf("Codex session changed")
		}
		visible, _ := p.ReadLines("visible", true)
		if screenprompt.Parse("codex", visible) != nil {
			return false, nil, runtime.ErrMailInputActive
		}
	}
	// Codex-session mail is bound to its session above; everything else needs
	// a live agent foreground at the moment of the write.
	if w.codexSession == "" && !mailForegroundReady(p) {
		return false, nil, errMailTargetNotAgent
	}
	revBefore := p.OutputRevision()
	expectedAgent := foregroundAgent(p)
	isAgy := isAgyMailTarget(p)
	jobBefore := p.LiveForegroundJob()
	expectedPGID := jobBefore.ProcessGroupID
	var expectedStarts map[int]time.Time
	hasProcessIdentity := false
	if expectedAgent != "" {
		if starts, ok := agentProcessStarts(jobBefore, expectedAgent); ok {
			expectedStarts = starts
			hasProcessIdentity = true
		} else if isAgy {
			return false, nil, runtime.ErrMailInputActive
		}
	}
	// Hold mail/nudges whenever an agy pane is displaying or awaiting an
	// ask_question so Enter cannot auto-confirm the highlighted choice.
	var wantAgySess string
	if isAgy {
		sid, blocked := s.agyAskBlockingDeliveryBound(w.pane, p, expectedPGID, expectedStarts, "", false)
		if blocked {
			return false, nil, runtime.ErrMailInputActive
		}
		wantAgySess = sid
	}
	if ctx.Err() != nil || s.closing.Load() == 1 || s.shutdownRequested.Load() {
		return false, nil, nil
	}
	if s.closing.Load() == 2 {
		return false, nil, errMailHandoffPaused
	}

	// Encode outside mailDelivery so the delivery fence avoids process/FD
	// enumeration and payload re-encoding, and recheck the negotiated terminal
	// mode under mailDelivery and at every success exit of valid() (P2-2).
	wantBracketed := p.BracketedPasteMode()
	payload := encodeMailPayloadForMode(w, wantBracketed)

	s.mailDelivery.Lock()
	defer s.mailDelivery.Unlock()
	if ctx.Err() != nil || s.closing.Load() == 1 || s.shutdownRequested.Load() {
		return false, nil, nil
	} // shutting down cleanly (synchronized with beginNormalShutdown via mailDelivery)
	if s.closing.Load() == 2 {
		return false, nil, errMailHandoffPaused
	} // provisional or committed handoff
	if s.sup.Get(w.pane) != p || p.Snapshot().Dead {
		return false, nil, fmt.Errorf("mail destination missing")
	}
	// Keep mailDelivery free of process/FD enumeration and payload re-encoding.
	if w.hasRawBody && p.BracketedPasteMode() != wantBracketed {
		return false, nil, runtime.ErrMailInputActive
	}
	if isAgy {
		if p.OutputRevision() != revBefore {
			return false, nil, runtime.ErrMailInputActive
		}
		if s.observeAgyScreenAskLocked(w.pane, p, wantAgySess) {
			return false, nil, runtime.ErrMailInputActive
		}
	}
	// Pre-start (0-byte) post-POLLOUT guard: verify foreground process
	// generation, agent kind, agy session continuity, agy/codex prompt safety,
	// and terminal mode both before AND after slow session/FD checks (P2-2).
	paneID, paneRef, codexSess := w.pane, p, w.codexSession
	wantAgent, wantPGID, wantStarts, checkIdentity := expectedAgent, expectedPGID, expectedStarts, hasProcessIdentity
	wasAgy := isAgy
	checkMode := w.hasRawBody
	valid := func() bool {
		if s.closing.Load() == 1 || s.shutdownRequested.Load() {
			return false
		}
		if paneRef.Snapshot().Dead {
			return false
		}
		if checkMode && paneRef.BracketedPasteMode() != wantBracketed {
			return false
		}
		if codexSess != "" {
			if currentCodexSession(paneRef) != codexSess {
				return false
			}
			if s.mailValidAfterCodexCheckHook != nil {
				s.mailValidAfterCodexCheckHook()
			}
			visible, _ := paneRef.ReadLines("visible", true)
			if screenprompt.Parse("codex", visible) != nil {
				return false
			}
			return !checkMode || paneRef.BracketedPasteMode() == wantBracketed
		}
		fg := foregroundAgent(paneRef)
		if fg == "" {
			return false
		}
		if wantAgent != "" && fg != wantAgent {
			return false
		}
		if checkIdentity {
			if !sameAgentProcessStarts(paneRef.LiveForegroundJob(), wantAgent, wantPGID, wantStarts) {
				return false
			}
		}
		if isAgyMailTarget(paneRef) {
			if !wasAgy {
				// Target switched into agy after enqueue: reject immediately.
				return false
			}
			_, blocked := s.agyAskBlockingDeliveryBound(paneID, paneRef, wantPGID, wantStarts, wantAgySess, true)
			if blocked {
				return false
			}
			return !checkMode || paneRef.BracketedPasteMode() == wantBracketed
		}
		if wasAgy {
			return false
		}
		return !checkMode || paneRef.BracketedPasteMode() == wantBracketed
	}
	if s.mailDeliverAfterLockCheckHook != nil {
		s.mailDeliverAfterLockCheckHook()
	}
	if ctx.Err() != nil || s.closing.Load() == 1 || s.shutdownRequested.Load() {
		return false, nil, nil
	}
	startCh, done, err := p.WriteMailCheckedStart(payload, valid)
	if err != nil {
		return false, nil, err
	}
	// The pane writer reports when every byte reached the PTY. The message is
	// marked delivered only then, outside this fence, and stays in flight
	// meanwhile so no flush writes it twice.
	// written=true with no error means accepted: completeMailWrite records
	// delivery and releases the in-flight markers when the bytes are written.
	u := s.trackUnackedMailWithDone(w, done)
	s.mailAckWG.Add(1)
	go func() {
		defer s.mailAckWG.Done()
		err := <-done
		u.resolve(err)
		if keepInFlightOnStale && errors.Is(err, runtime.ErrPTYInputStale) {
			// mailWorker retains w at the head of pending[pid] and defers the
			// pane; keep mailInFlight set so flushes do not stage a duplicate.
			s.untrackUnackedMail(u)
			return
		}
		s.completeMailWrite(w, err, u)
	}()
	return true, startCh, nil
}

// unackedMailWrite is a write the PTY writer accepted. result is set once
// the writer reports it (written, handed to the next server, or not written).
type unackedMailWrite struct {
	w        mailWrite
	done     <-chan error
	resolved chan struct{}
	result   error
	// ackedAtHandoff is set under mailDelivery when a handoff to a legacy
	// importer acknowledged this write; its completion only clears markers.
	ackedAtHandoff bool
}

func (u *unackedMailWrite) resolve(err error) {
	u.result = err
	close(u.resolved)
}

func (s *Server) trackUnackedMail(w mailWrite) *unackedMailWrite {
	return s.trackUnackedMailWithDone(w, nil)
}

func (s *Server) trackUnackedMailWithDone(w mailWrite, done <-chan error) *unackedMailWrite {
	u := &unackedMailWrite{w: w, done: done, resolved: make(chan struct{})}
	s.mailMu.Lock()
	if s.mailUnacked == nil {
		s.mailUnacked = make(map[*unackedMailWrite]struct{})
	}
	s.mailUnacked[u] = struct{}{}
	s.mailMu.Unlock()
	return u
}

func (s *Server) untrackUnackedMail(u *unackedMailWrite) {
	if u == nil {
		return
	}
	s.mailMu.Lock()
	delete(s.mailUnacked, u)
	s.mailMu.Unlock()
}

// handedOffMail is one accepted but unacknowledged mail write given to the
// importer of a live handoff. Transferred writes were still unwritten and
// move with the pane's pending input; the others were written here.
type handedOffMail struct {
	Pane         int
	MsgID        int64
	MsgIDs       []int64
	Room         string
	ToAgent      string
	CodexSession string
	Transferred  bool
}

// handOffMailLocked runs with mailDelivery held, after the pane writers are
// paused. carriedDones is the exact set of writer completion channels whose
// bytes will be transferred by PendingInputs/TakePendingInputs; unresolved
// guarded writes excluded from carriedDones are NOT included in handedOffMail
// so another segment's completion on the importer can never acknowledge them.
func (s *Server) handOffMailLocked(wait time.Duration) ([]handedOffMail, []*unackedMailWrite) {
	return s.handOffMailWithCarriedLocked(wait, nil, nil)
}

func (s *Server) handOffMailWithCarriedLocked(wait time.Duration, carriedDones, excludedDones map[<-chan error]bool) ([]handedOffMail, []*unackedMailWrite) {
	s.mailHandedOff = true
	s.mailMu.Lock()
	pending := make([]*unackedMailWrite, 0, len(s.mailUnacked))
	for u := range s.mailUnacked {
		pending = append(pending, u)
	}
	s.mailUnacked = nil
	s.mailMu.Unlock()
	// One deadline for all writes: a channel closed when it passes, so every
	// later wait sees it (a timer's channel fires once, which left the
	// second unresolved write waiting forever with the app loop held).
	expired := make(chan struct{})
	deadline := time.AfterFunc(wait, func() { close(expired) })
	defer deadline.Stop()
	var out []handedOffMail
	for _, u := range pending {
		// Guarded writes still paused in the writer cannot resolve until
		// TakePendingInputs runs and are explicitly excluded from raw transfer;
		// skip waiting for the shared handoff deadline on them (P2-I).
		if excludedDones != nil && u.done != nil && excludedDones[u.done] {
			continue
		}
		transferred := true // unresolved: either still unwritten or partially written with remaining bytes carried to the importer
		resolved := false
		select {
		case <-u.resolved: // prefer a known result over an expired wait
			resolved = true
		default:
			select {
			case <-u.resolved:
				resolved = true
			case <-expired:
			}
		}
		if resolved {
			if u.result != nil && !errors.Is(u.result, runtime.ErrPTYInputTransferred) {
				continue // not fully written anywhere; it stays queued
			}
			transferred = errors.Is(u.result, runtime.ErrPTYInputTransferred)
		} else if carriedDones != nil && !carriedDones[u.done] {
			// Excluded from raw-byte handoff transfer: never tie to importer's dones[pane].
			continue
		}
		out = append(out, handedOffMail{Pane: u.w.pane, MsgID: u.w.msgID, MsgIDs: u.w.msgIDs, Room: u.w.room, ToAgent: u.w.toAgent, CodexSession: u.w.codexSession, Transferred: transferred})
	}
	return out, pending
}

// undoMailHandOffLocked reverses handOffMailLocked when the final handoff
// message could not be sent: this server keeps serving, so it acknowledges
// its own writes again. It runs with mailDelivery held, so no completion
// has observed mailHandedOff in between.
func (s *Server) undoMailHandOffLocked(pending []*unackedMailWrite) {
	s.mailHandedOff = false
	s.mailMu.Lock()
	if s.mailUnacked == nil {
		s.mailUnacked = make(map[*unackedMailWrite]struct{})
	}
	for _, u := range pending {
		s.mailUnacked[u] = struct{}{}
	}
	s.mailMu.Unlock()
}

// keepMailAcksForLegacyImporterLocked runs with mailDelivery held, right
// after handOffMailLocked. An importer that does not announce CarriedMail
// (released up to 0.4.318) ignores handoffResult.Mail, so it would type every
// accepted write again from the ledger. This server then keeps acknowledging
// its own writes as those releases do: written here, and transferred bytes
// that the importer writes before its own input. Writes already reported are
// acknowledged now, before the final message lets the importer sweep mail.
func (s *Server) keepMailAcksForLegacyImporterLocked(importer handoffIdentity, pending []*unackedMailWrite) {
	if importer.CarriedMail {
		return
	}
	s.undoMailHandOffLocked(pending)
	for _, u := range pending {
		select {
		case <-u.resolved:
		default:
			continue // its completion acknowledges it once the writer reports
		}
		if u.result != nil && !errors.Is(u.result, runtime.ErrPTYInputTransferred) {
			continue // not written anywhere; it stays queued
		}
		if err := s.acknowledgeMailWrite(u.w); err != nil {
			fmt.Fprintf(os.Stderr, "ikesu mail acknowledgement: %v\n", err)
			continue // its completion retries it
		}
		u.ackedAtHandoff = true
	}
}

// adoptHandedOffMail runs in the importer before its first mail sweep: the
// carried writes stay in flight so no flush stages them again, and each is
// tracked in s.mailUnacked so consecutive live handoffs (A -> B -> C) and
// rollbacks carry and acknowledge each write exactly once (P1-7).
func (s *Server) adoptHandedOffMail(mail []handedOffMail, dones map[int]<-chan error) {
	type adoptedEntry struct {
		w mailWrite
		u *unackedMailWrite
	}
	byPane := map[int][]adoptedEntry{}
	for _, m := range mail {
		w := mailWrite{pane: m.Pane, owner: s.sup.Get(m.Pane), msgID: m.MsgID, msgIDs: m.MsgIDs, room: m.Room, toAgent: m.ToAgent, codexSession: m.CodexSession}
		s.mailMu.Lock()
		if w.msgID != 0 {
			s.mailInFlight[w.msgID] = true
		}
		for _, id := range w.msgIDs {
			s.mailInFlight[id] = true
		}
		if w.room != "" {
			s.jobInFlight[jobKey(w.room, w.toAgent)] = true
		}
		s.mailMu.Unlock()
		if !m.Transferred {
			u := s.trackUnackedMail(w)
			u.resolve(nil)
			s.mailAckWG.Add(1)
			go func() { defer s.mailAckWG.Done(); s.completeMailWrite(w, nil, u) }()
			continue
		}
		done := dones[m.Pane]
		u := s.trackUnackedMailWithDone(w, done)
		byPane[m.Pane] = append(byPane[m.Pane], adoptedEntry{w: w, u: u})
	}
	for pane, entries := range byPane {
		done := dones[pane]
		s.mailAckWG.Add(1)
		go func() {
			defer s.mailAckWG.Done()
			err := errors.New("carried mail input was not restored")
			if done != nil {
				err = <-done
			}
			for _, e := range entries {
				e.u.resolve(err)
			}
			for _, e := range entries {
				s.completeMailWrite(e.w, err, e.u)
			}
		}()
	}
}

func (s *Server) completeMailWrite(w mailWrite, err error, u *unackedMailWrite) {
	if err == nil || errors.Is(err, runtime.ErrPTYInputTransferred) {
		s.mailDelivery.Lock()
		if u != nil && u.ackedAtHandoff {
			s.untrackUnackedMail(u)
			s.mailDelivery.Unlock()
			s.mailDone(w)
			return
		}
		if s.mailHandedOff {
			// The importer of the committed handoff acknowledges it.
			s.mailDelivery.Unlock()
			return
		}
		s.untrackUnackedMail(u)
		ackErr := s.acknowledgeMailWriteCtx(s.ackContext(), w)
		if ackErr != nil {
			s.mailAwaitingAck = append(s.mailAwaitingAck, w)
		}
		s.mailDelivery.Unlock()
		if ackErr != nil {
			fmt.Fprintf(os.Stderr, "ikesu mail acknowledgement: %v\n", ackErr)
			return
		}
		s.mailDone(w)
		return
	}
	// Not written: the message stays queued in the ledger for redelivery.
	s.untrackUnackedMail(u)
	s.failMissingJobWrite(w)
	s.mailDone(w)
	if errors.Is(err, runtime.ErrPTYInputStale) {
		s.deferMailForPane(w.pane, w.owner)
	}
}

// mailAckShutdownWait bounds how long shutdown waits for acknowledgements.
// The panes are killed first, so every waiter already has its result; the
// bound only guards a database that stopped answering.
var mailAckShutdownWait = 5 * time.Second

// ackContext returns the shared cancellable context used by mail ACK DB writes
// so beginNormalShutdown and closeStoreAfterMailAcks enforce one common
// deadline across already-running tick/completeMailWrite calls and retries (P2-1).
func (s *Server) ackContext() context.Context {
	s.shutdownAckMu.Lock()
	defer s.shutdownAckMu.Unlock()
	if s.shutdownAckRootCtx == nil {
		s.shutdownAckRootCtx, s.shutdownAckCancel = context.WithCancel(context.Background())
		s.shutdownAckCtx = s.shutdownAckRootCtx
	}
	return s.shutdownAckCtx
}

func (s *Server) ensureShutdownAckDeadline(wait time.Duration) (context.Context, time.Time) {
	s.shutdownAckMu.Lock()
	defer s.shutdownAckMu.Unlock()
	if s.shutdownAckRootCtx == nil {
		s.shutdownAckRootCtx, s.shutdownAckCancel = context.WithCancel(context.Background())
		s.shutdownAckCtx = s.shutdownAckRootCtx
	}
	candidate := time.Now().Add(wait)
	if s.shutdownAckDeadline.IsZero() || candidate.Before(s.shutdownAckDeadline) {
		s.shutdownAckDeadline = candidate
		if s.shutdownAckTimer != nil {
			s.shutdownAckTimer.Stop()
			s.shutdownAckTimer = nil
		}
		prevCancel := s.shutdownAckDeadlineCancel
		rootCancel := s.shutdownAckCancel
		ctx, cancel := context.WithDeadline(s.shutdownAckRootCtx, candidate)
		s.shutdownAckCtx = ctx
		s.shutdownAckDeadlineCancel = cancel
		if prevCancel != nil {
			prevCancel()
		}
		if rem := time.Until(candidate); rem <= 0 {
			rootCancel()
		} else {
			s.shutdownAckTimer = time.AfterFunc(rem, rootCancel)
		}
	}
	return s.shutdownAckCtx, s.shutdownAckDeadline
}

func (s *Server) stopShutdownAckDeadline() {
	s.shutdownAckMu.Lock()
	timer := s.shutdownAckTimer
	s.shutdownAckTimer = nil
	dlCancel := s.shutdownAckDeadlineCancel
	s.shutdownAckDeadlineCancel = nil
	rootCancel := s.shutdownAckCancel
	s.shutdownAckMu.Unlock()
	if timer != nil {
		timer.Stop()
	}
	if dlCancel != nil {
		dlCancel()
	}
	if rootCancel != nil {
		rootCancel()
	}
}

// closeStoreAfterMailAcks closes the store once every write the PTY writers
// finished is acknowledged (and any temporarily failed ACKs in mailAwaitingAck
// have been retried within the shared shutdown budget, P2-1), so the next
// server does not deliver it again.
func (s *Server) closeStoreAfterMailAcks(wait time.Duration) {
	ackCtx, deadline := s.ensureShutdownAckDeadline(wait)
	defer s.stopShutdownAckDeadline()

	acked := make(chan struct{})
	go func() { s.mailAckWG.Wait(); close(acked) }()
	timedOut := false
	select {
	case <-acked:
	case <-ackCtx.Done():
		timedOut = true
		fmt.Fprintln(os.Stderr, "ikesu mail acknowledgement: shutdown did not wait for every acknowledgement")
	}
	if !timedOut && !s.handedOff {
		s.retryPendingAcksUntil(ackCtx, deadline)
	}
	if s.store != nil {
		s.store.Close()
	}
}

func (s *Server) retryPendingAcksUntil(ctx context.Context, deadline time.Time) {
	for {
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			fmt.Fprintf(os.Stderr, "ikesu mail acknowledgement: shutdown closed store before retrying pending acknowledgements: %v\n", context.DeadlineExceeded)
			return
		}
		s.mailDelivery.Lock()
		remaining := len(s.mailAwaitingAck)
		var err error
		if remaining > 0 {
			err = s.retryMailAcknowledgementsLockedCtx(ctx)
			remaining = len(s.mailAwaitingAck)
		}
		s.mailDelivery.Unlock()
		if remaining == 0 {
			return
		}
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			fmt.Fprintf(os.Stderr, "ikesu mail acknowledgement: shutdown closed store with %d unacknowledged write(s): %v\n", remaining, err)
			return
		}
		sleep := 50 * time.Millisecond
		if left := time.Until(deadline); left < sleep {
			sleep = left
		}
		if sleep > 0 {
			time.Sleep(sleep)
		}
	}
}

func (s *Server) acknowledgeMailWrite(w mailWrite) error {
	return s.acknowledgeMailWriteCtx(context.Background(), w)
}

func (s *Server) acknowledgeMailWriteCtx(ctx context.Context, w mailWrite) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	store, err := s.db()
	if err != nil {
		return err
	}
	if w.msgID != 0 {
		_, err = store.MarkMessageDeliveredContext(ctx, w.msgID)
	} else if len(w.msgIDs) > 0 {
		_, err = store.MarkDeliveredByIDsContext(ctx, w.msgIDs)
	}
	return err
}

// Caller holds mailDelivery. Pending writes retain their in-flight keys so
// neither a periodic flush nor another batch may write their payload again.
func (s *Server) retryMailAcknowledgementsLocked() error {
	return s.retryMailAcknowledgementsLockedCtx(context.Background())
}

func (s *Server) retryMailAcknowledgementsLockedCtx(ctx context.Context) error {
	var pending []mailWrite
	var failures []error
	for i, w := range s.mailAwaitingAck {
		if ctx != nil && ctx.Err() != nil {
			pending = append(pending, s.mailAwaitingAck[i:]...)
			failures = append(failures, ctx.Err())
			break
		}
		if err := s.acknowledgeMailWriteCtx(ctx, w); err != nil {
			pending = append(pending, w)
			failures = append(failures, err)
		} else {
			s.mailDone(w)
		}
	}
	s.mailAwaitingAck = pending
	return errors.Join(failures...)
}

func jobKey(room, toAgent string) string { return room + "\x00" + toAgent }

// errMailTargetNotAgent keeps typed mail queued while the pane's foreground
// process group is not a recognised agent.
var errMailTargetNotAgent = errors.New("mail destination foreground is not an agent")

// mailForegroundReady applies agent.prompt's liveness check at delivery time:
// typed mail and job notices reach only a pane whose current foreground job is
// an identified agent, never a shell left behind by an exited agent.
func mailForegroundReady(p *runtime.Pane) bool {
	return p != nil && foregroundAgent(p) != ""
}

// mailDone releases the in-flight markers of a completed write.
func (s *Server) mailDone(w mailWrite) {
	s.mailMu.Lock()
	defer s.mailMu.Unlock()
	if w.msgID != 0 {
		delete(s.mailInFlight, w.msgID)
	}
	for _, id := range w.msgIDs {
		delete(s.mailInFlight, id)
	}
	if w.room != "" {
		delete(s.jobInFlight, jobKey(w.room, w.toAgent))
	}
	s.advanceMailEpochLocked(w.pane)
}

func (s *Server) advanceMailEpochLocked(pid int) {
	if s.mailEpoch == nil {
		s.mailEpoch = make(map[int]uint64)
	}
	s.mailEpoch[pid]++
}

// enqueueMail stages one message or job batch for delivery. It returns
// false when the delivery queue is full — the message stays queued and a
// later flush retries it.
func (s *Server) enqueueMail(w mailWrite) bool {
	ok, _ := s.enqueueMailAtEpoch(w, nil)
	return ok
}

// enqueueMailAtEpoch reserves the message IDs atomically with the snapshot check.
func (s *Server) enqueueMailAtEpoch(w mailWrite, epoch *uint64) (bool, bool) {
	s.mailMu.Lock()
	if epoch != nil && s.mailEpoch[w.pane] != *epoch {
		s.mailMu.Unlock()
		return false, true
	}
	if w.msgID != 0 {
		if s.mailInFlight[w.msgID] {
			s.markMailSendLocked(w)
			s.mailMu.Unlock()
			return true, false // already staged
		}
		s.mailInFlight[w.msgID] = true
	}
	if w.room != "" {
		k := jobKey(w.room, w.toAgent)
		if s.jobInFlight[k] {
			s.markMailSendLocked(w)
			s.mailMu.Unlock()
			s.deferMailForPane(w.pane, w.owner)
			return true, false // batch for this recipient already staged
		}
		s.jobInFlight[k] = true
		for _, id := range w.msgIDs {
			s.mailInFlight[id] = true
		}
	}
	s.mailMu.Unlock()
	select {
	case s.mailCh <- w:
		s.mailMu.Lock()
		s.markMailSendLocked(w)
		s.mailMu.Unlock()
		return true, false
	default:
		s.mailDone(w)
		s.deferMailForPane(w.pane, w.owner)
		return false, false
	}
}

func (s *Server) markMailSendLocked(w mailWrite) {
	if pending := s.mailSendPending[w.msgID]; pending != nil {
		*pending = true
	}
	for _, id := range w.msgIDs {
		if pending := s.mailSendPending[id]; pending != nil {
			*pending = true
		}
	}
}

func (s *Server) mailInFlightSet() map[int64]bool {
	s.mailMu.Lock()
	defer s.mailMu.Unlock()
	out := make(map[int64]bool, len(s.mailInFlight))
	for id := range s.mailInFlight {
		out[id] = true
	}
	return out
}

// db lazily opens the shared dispatch store. After a failure the next use tries again.
func (s *Server) db() (*dispatch.Store, error) {
	if s.isPaneStarting() && !s.store.Opened() {
		return nil, dispatch.ErrNotYet // openDB would find out only after opening it
	}
	return s.openDB()
}

func (s *Server) openDB() (*dispatch.Store, error) {
	s.dbOnce.Do(func() {
		s.store = dispatch.Later(dispatch.DBPath(s.session), s.checkUncheckedPanes)
	})
	if err := s.store.EnsureOpen(); err != nil {
		return nil, err
	}
	return s.store, nil
}

// --- target resolution ---

// paneTarget is a resolved pane inside the model.
type paneTarget struct {
	pid, wsIdx, tabIdx int
}

// isAgentPane reports whether the pane has a detected or reported agent
// identity (mirrors herdr's is_agent_terminal).
func (s *Server) isAgentPane(pid int) bool {
	if rep, _, ok := s.app.Reported(pid); ok && rep != "" {
		return true
	}
	if p := s.sup.Get(pid); p != nil && p.Snapshot().AgentID != "" {
		return true
	}
	return false
}

// agentNameOf returns the pane's user-facing agent name: the manual label
// when set (pane rename / agent rename), else the detected/reported agent
// kind (herdr's effective_agent_label).
func (s *Server) agentNameOf(pid int) string {
	if label := s.app.State().PaneLabels[pid]; label != "" {
		return label
	}
	if rep, _, ok := s.app.Reported(pid); ok && rep != "" {
		return rep
	}
	if p := s.sup.Get(pid); p != nil {
		return p.Snapshot().AgentID
	}
	return ""
}

// mailboxName is the durable recipient for the jobs room: the pane's
// label if any, else its pane id when it hosts an agent. A pane with no
// reported agent identity has no mailbox.
func (s *Server) mailboxName(pid int) (string, bool) {
	if label := s.app.State().PaneLabels[pid]; label != "" {
		return label, true
	}
	if s.isAgentPane(pid) {
		return fmtPaneID(pid), true
	}
	return "", false
}

// eachPane iterates live panes with their model location.
func (s *Server) eachPane(fn func(pid, wsIdx, tabIdx int)) {
	st := s.app.State()
	for i, ws := range st.Workspaces {
		for j, t := range ws.Tabs {
			for _, pid := range t.Layout.PaneIDs() {
				fn(pid, i, j)
			}
		}
	}
}

// resolveTarget maps a user target (pane id or agent/label name) to a
// pane. agentOnly mirrors resolve_agent_target: pane ids must point at an
// agent pane; name matches consider every pane's label/agent name. The
// lookup fails closed on not-found and ambiguity.
func (s *Server) resolveTarget(target string, agentOnly bool) (paneTarget, *api.Error) {
	target = strings.TrimSpace(target)
	if n, ok := parsePaneID(target); ok {
		// Pane ids win for the id syntax; labels in that form are rejected
		// when set. One left over from older saved state makes the target
		// ambiguous rather than silently naming the pane with that id.
		var labelled []string
		for pid, label := range s.app.State().PaneLabels {
			if int(pid) != n && strings.TrimSpace(label) == target {
				labelled = append(labelled, fmtPaneID(int(pid)))
			}
		}
		if len(labelled) > 0 {
			return paneTarget{}, &api.Error{Code: api.ErrAmbiguous,
				Message: fmt.Sprintf("target %q is both pane %s and the label of %s; rename that pane", target, fmtPaneID(n), strings.Join(labelled, ", "))}
		}
		wsIdx, tabIdx := s.app.State().FindPane(n)
		if wsIdx >= 0 {
			if agentOnly && !s.isAgentPane(n) {
				return paneTarget{}, &api.Error{Code: api.ErrAgentNotFound,
					Message: fmt.Sprintf("agent target %s is not an agent pane", target)}
			}
			return paneTarget{pid: n, wsIdx: wsIdx, tabIdx: tabIdx}, nil
		}
		return paneTarget{}, &api.Error{Code: api.ErrAgentNotFound, Message: fmt.Sprintf("pane target not found: %s", target)}
	}
	var matches []paneTarget
	s.eachPane(func(pid, wsIdx, tabIdx int) {
		if s.agentNameOf(pid) == target {
			matches = append(matches, paneTarget{pid, wsIdx, tabIdx})
		}
	})
	switch len(matches) {
	case 0:
		return paneTarget{}, &api.Error{Code: api.ErrAgentNotFound,
			Message: fmt.Sprintf("agent target not found: %s", target)}
	case 1:
		return matches[0], nil
	default:
		panes := make([]string, len(matches))
		for i, m := range matches {
			panes[i] = fmtPaneID(m.pid)
		}
		return paneTarget{}, &api.Error{Code: api.ErrAmbiguous,
			Message: fmt.Sprintf("agent target %q is ambiguous: %s", target, strings.Join(panes, ", "))}
	}
}

// --- msg handlers ---

type mailSendQuery struct {
	pid       int
	target    mailQueryTarget
	recipient string
	room      string
	message   api.MsgMessage
	ready     bool
	nudged    bool
}

func (s *Server) prepareMsgSend(id string, p api.MsgSendParams, query *mailSendQuery) api.Response {
	room := strings.TrimSpace(p.Room)
	if room == "" {
		return api.Failure(id, api.ErrInvalidMsgRoom, "room must not be empty")
	}
	from := strings.TrimSpace(p.FromAgent)
	if from == "" {
		return api.Failure(id, api.ErrInvalidMsgAgent, "from_agent must not be empty")
	}
	if strings.TrimSpace(p.Body) == "" {
		return api.Failure(id, api.ErrInvalidMsgBody, "message body must not be empty")
	}
	if p.To == "*" {
		return api.Failure(id, api.ErrMsgWildcard,
			"wildcard recipient '*' is not supported; specify one agent or pane target")
	}
	store, derr := s.db()
	if derr != nil {
		return api.Failure(id, api.ErrMsgStore, derr.Error())
	}
	recipient, err := s.resolveMsgRecipient(room, p.To)
	if room == dispatch.JobsRoom && p.FromAgent == dispatch.RunShellActor && !dispatch.IsGlobalPaneID(p.To) {
		err = &api.Error{Code: api.ErrInvalidMsgAgent, Message: "job notification requires immutable global caller pane ID"}
	}
	if err != nil {
		if e := store.InsertFailedMessage(room, p.Project, from, p.To, p.Body, err.Message, p.ReplyTo); e != nil {
			return api.Failure(id, api.ErrMsgStore, e.Error())
		}
		return api.Failure(id, err.Code, err.Message)
	}
	pid, _ := parsePaneID(recipient)
	m, derr := store.InsertPaneMessage(room, p.Project, from, recipient, p.Body, p.ReplyTo, false, s.app.State().PaneGeneration(pid))
	if derr != nil {
		return api.Failure(id, api.ErrMsgStore, derr.Error())
	}
	s.invalidateJobCache()
	*query = mailSendQuery{pid: pid, target: mailQueryTarget{owner: s.sup.Get(pid), generation: s.app.State().PaneGeneration(pid)}, recipient: recipient, room: room, message: toWireMessage(m), ready: true}
	s.mailMu.Lock()
	if s.mailSendPending == nil {
		s.mailSendPending = make(map[int64]*bool)
	}
	s.mailSendPending[m.ID] = &query.nudged
	s.mailMu.Unlock()
	return api.Success(id, api.MsgSendResult{Type: "msg_send", Messages: []api.MsgMessage{query.message}})
}

// resolveMsgRecipient resolves the recipient for a message: the pane id
// for regular rooms, the mailbox name for the jobs room.
func (s *Server) resolveMsgRecipient(room, target string) (string, *api.Error) {
	t, err := s.resolveTarget(target, true)
	if err != nil {
		return "", err
	}

	return fmtPaneID(t.pid), nil
}

// recipientAliases expands an inbox query: the pane id always; for the
// jobs room also the mailbox name when it resolves to the same pane.
func (s *Server) recipientAliases(room, toAgent string) []string {
	t, err := s.resolveTarget(toAgent, false)
	if err != nil {
		return []string{toAgent}
	}
	aliases := []string{fmtPaneID(t.pid)}

	return aliases
}

func (s *Server) msgInbox(id string, p api.MsgInboxParams) api.Response {
	room := strings.TrimSpace(p.Room)
	if room == "" {
		return api.Failure(id, api.ErrInvalidMsgRoom, "room must not be empty")
	}
	toAgent := strings.TrimSpace(p.ToAgent)
	if toAgent == "" {
		return api.Failure(id, api.ErrInvalidMsgAgent, "to_agent must not be empty")
	}
	store, err := s.db()
	if err != nil {
		return api.Failure(id, api.ErrMsgStore, err.Error())
	}
	var generation *string
	var resolvedPID int
	if target, resolveErr := s.resolveTarget(toAgent, false); resolveErr == nil {
		resolvedPID = target.pid
		value := s.app.State().PaneGeneration(target.pid)
		generation = &value
	} else if dispatch.IsGlobalPaneID(toAgent) {
		value := ""
		generation = &value
	}
	msgs, err := store.MessagesForInboxRecipients(room,
		s.recipientAliases(room, toAgent), s.mailInFlightSet(), generation)
	if err != nil {
		return api.Failure(id, api.ErrMsgStore, err.Error())
	}
	if resolvedPID != 0 && len(msgs) != 0 {
		s.mailMu.Lock()
		s.advanceMailEpochLocked(resolvedPID)
		s.mailMu.Unlock()
	}
	out := make([]api.MsgMessage, len(msgs))
	for i, m := range msgs {
		out[i] = toWireMessage(m)
	}
	return api.Success(id, api.MsgInboxResult{Type: "msg_inbox", Messages: out})
}

func (s *Server) msgHistory(id string, p api.MsgHistoryParams) api.Response {
	room := strings.TrimSpace(p.Room)
	if room == "" {
		return api.Failure(id, api.ErrInvalidMsgRoom, "room must not be empty")
	}
	store, err := s.db()
	if err != nil {
		return api.Failure(id, api.ErrMsgStore, err.Error())
	}
	limit := int(p.Limit)
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	msgs, err := store.History(room, p.Project, limit)
	if err != nil {
		return api.Failure(id, api.ErrMsgStore, err.Error())
	}
	out := make([]api.MsgMessage, len(msgs))
	for i, m := range msgs {
		out[i] = toWireMessage(m)
	}
	return api.Success(id, api.MsgHistoryResult{Type: "msg_history", Messages: out})
}

func (s *Server) msgRooms(id string) api.Response {
	store, err := s.db()
	if err != nil {
		return api.Failure(id, api.ErrMsgStore, err.Error())
	}
	rooms, err := store.Rooms()
	if err != nil {
		return api.Failure(id, api.ErrMsgStore, err.Error())
	}
	return api.Success(id, api.MsgRoomsResult{Type: "msg_rooms", Rooms: rooms})
}

func toWireMessage(m dispatch.Message) api.MsgMessage {
	return api.MsgMessage{
		ID: m.ID, Room: m.Room, Project: m.Project,
		FromAgent: m.FromAgent, ToAgent: m.ToAgent, Body: m.Body,
		CreatedAt: m.CreatedAt, DeliveredAt: m.DeliveredAt, ReadAt: m.ReadAt,
	}
}

// --- delivery flushes (run on the app loop) ---

type paneMailSnapshot struct {
	regular []dispatch.Message
	jobs    []dispatch.Message
	epoch   uint64
}

type mailQueryTarget struct {
	owner      *runtime.Pane
	generation string
}

type mailQueryRequest struct {
	pid       int
	recipient string
	invalid   bool
}

func (s *Server) requestJobMail(recipient string) {
	if pid, ok := parsePaneID(recipient); ok && dispatch.IsGlobalPaneID(recipient) {
		s.requestPaneMail(pid)
		return
	}
	s.mailQueryMu.Lock()
	defer s.mailQueryMu.Unlock()
	if s.mailQueryClosed {
		return
	}
	if s.mailInvalidPending == nil {
		s.mailInvalidPending = make(map[string]struct{})
	}
	if _, exists := s.mailInvalidPending[recipient]; !exists {
		s.mailQueryOrder = append(s.mailQueryOrder, mailQueryRequest{recipient: recipient, invalid: true})
		s.mailInvalidPending[recipient] = struct{}{}
	}
	s.startMailQueryLocked()
}

func (s *Server) requestMailSweep() {
	s.mailQueryMu.Lock()
	defer s.mailQueryMu.Unlock()
	if s.mailQueryClosed {
		return
	}
	s.mailSweepPending = true
	s.startMailQueryLocked()
}

// requestPaneMail coalesces repeated availability changes while a read runs.
// It is called on the app loop and never waits for SQLite.
func (s *Server) requestPaneMail(pid int) {
	target := mailQueryTarget{owner: s.sup.Get(pid), generation: s.app.State().PaneGeneration(pid)}
	s.mailQueryMu.Lock()
	defer s.mailQueryMu.Unlock()
	if s.mailQueryClosed {
		return
	}
	if s.mailQueryPending == nil {
		s.mailQueryPending = make(map[int]mailQueryTarget)
	}
	if _, exists := s.mailQueryPending[pid]; !exists {
		s.mailQueryOrder = append(s.mailQueryOrder, mailQueryRequest{pid: pid})
	}
	s.mailQueryPending[pid] = target
	s.startMailQueryLocked()
}

func (s *Server) startMailQueryLocked() {
	if !s.mailQueryRunning {
		s.mailQueryRunning = true
		s.mailQueryWG.Add(1)
		go s.readPendingPaneMail()
	}
}

// beginMailQuery registers an API read before shutdown can wait for readers.
func (s *Server) beginMailQuery() bool {
	s.mailQueryMu.Lock()
	defer s.mailQueryMu.Unlock()
	if s.mailQueryClosed {
		return false
	}
	select {
	case <-s.app.Done():
		return false
	default:
	}
	s.mailQueryWG.Add(1)
	return true
}

func (s *Server) stopMailQueries() {
	s.mailQueryMu.Lock()
	s.mailQueryClosed = true
	s.mailQueryMu.Unlock()
}

func (s *Server) mailQueriesStopped() bool {
	s.mailQueryMu.Lock()
	stopped := s.mailQueryClosed
	s.mailQueryMu.Unlock()
	if stopped {
		return true
	}
	select {
	case <-s.app.Done():
		return true
	default:
		return false
	}
}

func (s *Server) readPendingPaneMail() {
	defer s.mailQueryWG.Done()
	lastWasSweep := false
	for {
		s.mailQueryMu.Lock()
		select {
		case <-s.app.Done():
			s.mailQueryRunning = false
			s.mailQueryMu.Unlock()
			return
		default:
		}
		if len(s.mailQueryPending) == 0 && len(s.mailInvalidPending) == 0 && !s.mailSweepPending || s.mailQueryClosed {
			s.mailQueryRunning = false
			s.mailQueryMu.Unlock()
			return
		}
		if s.mailSweepPending && (!lastWasSweep || len(s.mailQueryOrder) == 0) {
			s.mailSweepPending = false
			s.mailQueryMu.Unlock()
			s.readMailSweep()
			lastWasSweep = true
			continue
		}
		request := s.mailQueryOrder[0]
		s.mailQueryOrder = s.mailQueryOrder[1:]
		if request.invalid {
			delete(s.mailInvalidPending, request.recipient)
			s.mailQueryMu.Unlock()
			s.failJobQueue(dispatch.PendingNudge{Room: dispatch.JobsRoom, ToAgent: request.recipient}, "job notification requires immutable global caller pane ID")
			lastWasSweep = false
			continue
		}
		pid := request.pid
		target := s.mailQueryPending[pid]
		delete(s.mailQueryPending, pid)
		s.mailQueryMu.Unlock()
		lastWasSweep = false
		snapshot := s.readPaneMail(pid)
		failures := make(map[int64]string)
		s.app.Do(func() {
			if _, err := s.resolveTarget(fmtPaneID(pid), false); err != nil {
				for _, m := range append(append([]dispatch.Message(nil), snapshot.regular...), snapshot.jobs...) {
					if reason, gone := s.mailDestinationGone(m); gone {
						failures[m.ID] = reason
					}
				}
				return
			}
			if s.applyPaneMailSnapshot(pid, target, snapshot, nil) {
				s.requestPaneMail(pid)
			}
		})
		s.failMessages(failures)
	}
}

func (s *Server) readMailSweep() {
	if s.mailQueriesStopped() {
		return
	}
	var messages []dispatch.Message
	if dispatch.DBExists(s.session) {
		if store, err := s.db(); err == nil && !s.mailQueriesStopped() {
			messages, _ = store.PendingMessages()
		}
	}
	failed := make(map[int64]string)
	s.app.Do(func() {
		for _, m := range messages {
			if reason, gone := s.mailDestinationGone(m); gone {
				failed[m.ID] = reason
			}
		}
		s.eachPane(func(pid, _, _ int) {
			if regularMailCanSubmit(s.app.PaneAgentStatusKey(pid)) {
				s.requestPaneMail(pid)
			}
		})
	})
	s.failMessages(failed)
}

// mailDestinationGone decides on the app loop whether a queued message can
// never be delivered: its pane was closed, or the pane id now names a newer
// pane generation. Such mail fails instead of staying queued and reserving
// the pane id. A pane that still exists keeps its queue even without a ready
// runtime. Job notices to a target that no longer resolves fail as before.
func (s *Server) mailDestinationGone(m dispatch.Message) (string, bool) {
	if _, err := s.resolveTarget(m.ToAgent, false); err != nil {
		if m.Room == dispatch.JobsRoom || dispatch.IsGlobalPaneID(m.ToAgent) {
			return err.Message, true
		}
		return "", false
	}
	pid, ok := parsePaneID(m.ToAgent)
	if !ok || !dispatch.IsGlobalPaneID(m.ToAgent) {
		return "", false
	}
	if m.PaneGeneration != "" && m.PaneGeneration != s.app.State().PaneGeneration(pid) {
		return "pane was replaced before delivery: " + m.ToAgent, true
	}
	return "", false
}

func (s *Server) failMessages(failed map[int64]string) {
	if len(failed) == 0 {
		return
	}
	if store, err := s.db(); err == nil {
		for id, reason := range failed {
			_ = store.FailMessage(id, reason)
		}
	}
}

// applyPaneMailSnapshot returns true when a delivery or inbox read made the
// snapshot stale and the pane needs a fresh read.
func (s *Server) applyPaneMailSnapshot(pid int, target mailQueryTarget, snapshot paneMailSnapshot, delivered *bool) bool {
	if ws, _ := s.app.State().FindPane(pid); ws < 0 || s.sup.Get(pid) != target.owner || s.app.State().PaneGeneration(pid) != target.generation {
		return false
	}
	status := s.app.PaneStatusKey(pid)
	live, liveChecked := false, false
	foregroundReady := func() bool {
		if !liveChecked {
			live, liveChecked = mailForegroundReady(target.owner), true
		}
		return live
	}
	var agyBlocked bool
	s.withAgyObsLock(pid, func() {
		var askLines []string
		var capturedAt time.Time
		var capturedRev uint64
		var knownSess string
		agyBlocked, askLines, capturedAt, capturedRev, knownSess = s.agyMailBlockedOnLoop(pid, target.owner)
		if len(askLines) > 0 {
			s.observeVisibleAgyAsk(pid, target.owner, askLines, capturedAt, capturedRev, knownSess)
		}
	})
	if agyBlocked {
		if len(snapshot.regular) > 0 || len(snapshot.jobs) > 0 {
			s.deferMailForPane(pid, target.owner)
		}
		return false
	}
	if regularMailCanSubmit(status) || len(snapshot.regular) > 0 && regularMailCanSubmit(s.app.PaneAgentStatusKey(pid)) {
		for _, m := range snapshot.regular {
			if !regularMailCanSubmit(status) && m.CodexSession == "" {
				continue
			}
			// A report can outlive its agent: ordinary mail waits for a live
			// agent foreground instead of being typed into the shell.
			if m.CodexSession == "" && !foregroundReady() {
				continue
			}
			if m.PaneGeneration == "" || m.PaneGeneration != target.generation {
				continue
			}
			if target.owner != nil && target.owner.MailInputActive() {
				s.deferMailForPane(pid, target.owner)
				return false
			}
			w := mailWrite{pane: pid, owner: target.owner, rawBody: m.Body, hasRawBody: true, msgID: m.ID, codexSession: m.CodexSession}
			w.payload = encodeMailPayload(target.owner, w)
			ok, stale := s.enqueueMailAtEpoch(w, &snapshot.epoch)
			if !ok {
				return stale
			}
			if delivered != nil {
				*delivered = true
			}
		}
	}
	// Job notices wait for a ready, live agent: an unknown or blocked state or
	// a non-agent foreground keeps them queued without typing into a shell.
	if !regularMailCanSubmit(status) || target.owner == nil {
		return false
	}
	var bodies []string
	var ids []int64
	for _, m := range snapshot.jobs {
		if m.PaneGeneration == "" || m.PaneGeneration != target.generation {
			continue
		}
		bodies = append(bodies, m.Body)
		ids = append(ids, m.ID)
	}
	if len(ids) == 0 || !foregroundReady() {
		return false
	}
	if target.owner.MailInputActive() {
		s.deferMailForPane(pid, target.owner)
		return false
	}
	jw := mailWrite{pane: pid, owner: target.owner, rawBody: strings.Join(bodies, "\n"), hasRawBody: true, msgIDs: ids, room: dispatch.JobsRoom, toAgent: fmtPaneID(pid)}
	jw.payload = encodeMailPayload(target.owner, jw)
	ok, stale := s.enqueueMailAtEpoch(jw, &snapshot.epoch)
	if ok && delivered != nil {
		*delivered = true
	}
	return stale
}

// readPaneMail performs database reads without requiring app state.
func (s *Server) readPaneMail(pid int) paneMailSnapshot {
	var snapshot paneMailSnapshot
	if s.mailQueriesStopped() {
		return snapshot
	}
	s.mailMu.Lock()
	snapshot.epoch = s.mailEpoch[pid]
	s.mailMu.Unlock()
	if !dispatch.DBExists(s.session) {
		return snapshot
	}
	store, err := s.db()
	if err != nil || s.mailQueriesStopped() {
		return snapshot
	}
	recipient := fmtPaneID(pid)
	if messages, err := store.PendingForAgentCreationOrder(recipient); err == nil {
		snapshot.regular = messages
	}
	if s.mailQueriesStopped() {
		return snapshot
	}
	if messages, err := store.PendingMessagesForAgent(dispatch.JobsRoom, recipient); err == nil {
		snapshot.jobs = messages
	}
	return snapshot
}

func regularMailCanSubmit(status string) bool {
	return status == "idle" || status == "working" || status == "done"
}

// flushMailForPane flushes regular and job mail for one pane; invoked by
// the app's availability hook on status transitions.
func (s *Server) flushMailForPane(pid int) {
	s.requestPaneMail(pid)
}

// flushAllMail runs once at server start.
func (s *Server) flushAllMail() {
	s.requestMailSweep()
}

// encodeMailBody renders a message body plus a submit Enter as PTY bytes,
// wrapped in bracketed-paste markers when the pane negotiated that mode.
func encodeMailBody(body string, bracketed bool) []byte {
	var b bytes.Buffer
	if bracketed {
		b.WriteString(string(ansi.BracketedPasteStart))
	}
	b.WriteString(body)
	if bracketed {
		b.WriteString(string(ansi.BracketedPasteEnd))
	}
	b.WriteByte('\r')
	return b.Bytes()
}

// encodeMailPayload encodes w against the pane's current negotiated input mode
// when w carries rawBody, ensuring 0-byte stale retries reflect mode changes (P2-2).
func encodeMailPayload(p *runtime.Pane, w mailWrite) []byte {
	return encodeMailPayloadForMode(w, p != nil && p.BracketedPasteMode())
}

func encodeMailPayloadForMode(w mailWrite, bracketed bool) []byte {
	if !w.hasRawBody {
		return w.payload
	}
	body := w.rawBody
	if w.codexSession != "" && !bracketed {
		body = strings.NewReplacer("\n", " / ", "\t", " ").Replace(body)
	}
	return encodeMailBody(body, bracketed)
}

func (s *Server) failJobQueue(n dispatch.PendingNudge, reason string) {
	if s.mailQueriesStopped() {
		return
	}
	if store, err := s.db(); err == nil && !s.mailQueriesStopped() {
		if msgs, err := store.PendingMessagesForAgent(n.Room, n.ToAgent); err == nil {
			for _, m := range msgs {
				_ = store.FailMessage(m.ID, reason)
			}
		}
	}
}

// A pane closed after enqueue is a failed destination, while a surviving
// owner with no ready runtime must retain its durable queue.
func (s *Server) failMissingJobWrite(w mailWrite) {
	if w.room != dispatch.JobsRoom {
		return
	}
	s.app.Do(func() { s.failMissingJobWriteOnLoop(w) })
}
func (s *Server) failMissingJobWriteOnLoop(w mailWrite) {
	if _, err := s.resolveTarget(fmtPaneID(w.pane), false); err != nil {
		if store, e := s.db(); e == nil {
			for _, id := range w.msgIDs {
				_ = store.FailMessage(id, err.Message)
			}
		}
	}
}
