package runtime

import (
	"bytes"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPTYWriterGuardedMailDroppedOnTransitionWhileQueuedAndOnHandoff(t *testing.T) {
	t.Parallel()
	sup := NewSupervisor()
	defer sup.KillAll()

	p, err := sup.SpawnWith(1, t.TempDir(), 80, 24, nil, []string{"/bin/sh", "-c", "stty raw -echo; sleep 30"})
	if err != nil {
		t.Fatal(err)
	}
	// Pause the writer so we can queue guarded mail while a preceding segment waits,
	// flip the validity state from true -> false while queued, and verify handoff
	// omits unstarted guarded segments.
	_, files, err := sup.PauseHandoff()
	if err != nil {
		t.Fatalf("PauseHandoff: %v", err)
	}
	for _, f := range files {
		if err := f.Close(); err != nil {
			t.Fatalf("close handoff fd: %v", err)
		}
	}

	var allow atomic.Bool
	allow.Store(true)
	guardedDone, err := p.WriteMailChecked([]byte("guarded-ask-mail\r"), func() bool {
		return allow.Load()
	})
	if err != nil {
		t.Fatalf("WriteMailChecked: %v", err)
	}
	plainDone, err := p.WriteMail([]byte("plain-mail\r"))
	if err != nil {
		t.Fatalf("WriteMail: %v", err)
	}

	// 1. PendingInputs must omit the unstarted guarded segment and retain only plain bytes.
	pending := sup.PendingInputs()
	if string(pending[1]) != "plain-mail\r" {
		t.Fatalf("PendingInputs = %q, want only plain-mail", pending[1])
	}

	// 2. Flip allow true -> false while queued before resuming the writer;
	// the guarded segment must fail with ErrPTYInputStale while plain proceeds.
	allow.Store(false)
	sup.ResumeHandoff()
	select {
	case err := <-guardedDone:
		if !errors.Is(err, ErrPTYInputStale) {
			t.Fatalf("guarded write after transition: got %v, want ErrPTYInputStale", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for guarded write cancellation")
	}
	select {
	case err := <-plainDone:
		if err != nil {
			t.Fatalf("plain write failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for plain write completion")
	}

	// 3. TakePendingInputs during handoff must drop unstarted guarded writes with
	// ErrPTYInputStale and not include their raw bytes in transferred input.
	_, files2, err := sup.PauseHandoff()
	if err != nil {
		t.Fatalf("PauseHandoff 2: %v", err)
	}
	for _, f := range files2 {
		if err := f.Close(); err != nil {
			t.Fatalf("close handoff fd 2: %v", err)
		}
	}
	allow.Store(true)
	handoffGuardedDone, err := p.WriteMailChecked([]byte("handoff-guarded\r"), func() bool {
		return allow.Load()
	})
	if err != nil {
		t.Fatalf("WriteMailChecked for handoff: %v", err)
	}
	handoffPlainDone, err := p.WriteMail([]byte("handoff-plain\r"))
	if err != nil {
		t.Fatalf("WriteMail for handoff: %v", err)
	}
	taken := sup.TakePendingInputs()
	if string(taken[1]) != "handoff-plain\r" {
		t.Fatalf("TakePendingInputs = %q, want only handoff-plain", taken[1])
	}
	select {
	case err := <-handoffGuardedDone:
		if !errors.Is(err, ErrPTYInputStale) {
			t.Fatalf("handoff guarded done = %v, want ErrPTYInputStale", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for handoff guarded done")
	}
	select {
	case err := <-handoffPlainDone:
		if !errors.Is(err, ErrPTYInputTransferred) {
			t.Fatalf("handoff plain done = %v, want ErrPTYInputTransferred", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for handoff plain done")
	}
}

// Verifies P1-A / P1-B / P1-1 fixes:
//  1. A zero-progress (0, nil) write leaves the segment unstarted so a subsequent
//     valid()==false drops both body and trailing CR with ErrPTYInputStale and 0 bytes.
//  2. After body bytes are written, valid()==false immediately aborts the remaining
//     trailing CR with ErrPTYInputPartialAborted (never blocking head-of-line), so
//     subsequent user Esc and answer keys reach the PTY immediately without deadlock.
//  3. Partial write of general guarded input (e.g. QueueExternalInput whose
//     manualInputSeq advances mid-write) also aborts immediately so subsequent
//     interactive input is never wedged.
//  4. Handoff while a guarded segment is partially written (CR left) reports
//     HasPartialGuardedInput()==true and excludes it from raw transfer.
func TestPTYWriterZeroProgressAndSplitBodyCRRecheckAndHandoff(t *testing.T) {
	t.Parallel()
	sup := NewSupervisor()
	defer sup.KillAll()

	p, err := sup.SpawnWith(1, t.TempDir(), 80, 24, nil, []string{"/bin/sh", "-c", "stty raw -echo; sleep 30"})
	if err != nil {
		t.Fatal(err)
	}

	// Pause writer first to install a controlled writeFunc.
	_, files, err := sup.PauseHandoff()
	if err != nil {
		t.Fatalf("PauseHandoff: %v", err)
	}
	for _, f := range files {
		if err := f.Close(); err != nil {
			t.Fatalf("close handoff fd: %v", err)
		}
	}

	var mu sync.Mutex
	var captured bytes.Buffer
	var zeroOnce atomic.Bool
	var maxBytes atomic.Int32
	var afterWriteHook func()
	p.writer.mu.Lock()
	p.writer.writeFunc = func(_ *os.File, chunk []byte) (int, error) {
		if zeroOnce.Swap(false) {
			return 0, nil
		}
		n := len(chunk)
		if capN := int(maxBytes.Swap(0)); capN > 0 && capN < n {
			n = capN
		}
		mu.Lock()
		captured.Write(chunk[:n])
		hook := afterWriteHook
		mu.Unlock()
		if hook != nil {
			hook()
		}
		return n, nil
	}
	p.writer.mu.Unlock()

	// Case 1: first write returns (0, nil); valid() flips to false right after the
	// first check so the second iteration must drop with ErrPTYInputStale and 0 bytes.
	zeroOnce.Store(true)
	var checks atomic.Int32
	done1, err := p.WriteMailChecked([]byte("zero-progress-body\r"), func() bool {
		return checks.Add(1) == 1
	})
	if err != nil {
		t.Fatalf("WriteMailChecked case 1: %v", err)
	}
	sup.ResumeHandoff()
	select {
	case err := <-done1:
		if !errors.Is(err, ErrPTYInputStale) {
			t.Fatalf("zero-progress stale drop = %v, want ErrPTYInputStale", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for zero-progress stale drop")
	}
	mu.Lock()
	got1 := captured.String()
	captured.Reset()
	mu.Unlock()
	if got1 != "" {
		t.Fatalf("zero-progress dropped mail wrote %q, want empty", got1)
	}

	// Case 2 (P1-A deadlock prevention): body writes, hook flips allow=false
	// simulating an ask appearing before CR. CR must abort IMMEDIATELY with
	// ErrPTYInputPartialAborted (0 extra bytes) so subsequent Esc + answer keys
	// flow through unobstructed without external allow restoration.
	var allow atomic.Bool
	allow.Store(true)
	mu.Lock()
	afterWriteHook = func() {
		allow.Store(false)
		mu.Lock()
		afterWriteHook = nil
		mu.Unlock()
	}
	mu.Unlock()

	done2, err := p.WriteMailChecked([]byte("split-body\r"), func() bool {
		return allow.Load()
	})
	if err != nil {
		t.Fatalf("WriteMailChecked case 2: %v", err)
	}
	select {
	case err := <-done2:
		if !errors.Is(err, ErrPTYInputPartialAborted) {
			t.Fatalf("aborted CR after body = %v, want ErrPTYInputPartialAborted", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for immediate CR abort (head-of-line deadlock)")
	}
	// Follow-up Esc MUST reach PTY immediately even while allow==false.
	escDone := make(chan error, 1)
	if err := p.writer.enqueue([]byte("\x1b"), escDone, nil); err != nil {
		t.Fatalf("enqueue Esc: %v", err)
	}
	select {
	case err := <-escDone:
		if err != nil {
			t.Fatalf("Esc failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Esc blocked behind aborted guarded mail")
	}
	mu.Lock()
	got2 := captured.String()
	captured.Reset()
	mu.Unlock()
	if got2 != "split-body\x1b" {
		t.Fatalf("captured = %q, want %q (no stray CR, Esc delivered)", got2, "split-body\x1b")
	}

	// Case 3 (P1-A general guarded input): partial write of manualInputSeq-guarded
	// input interrupted by RecordExternalInput must abort immediately instead of
	// permanently wedging subsequent interactive input.
	seq := p.ManualInputSequence()
	maxBytes.Store(4)
	mu.Lock()
	afterWriteHook = func() {
		p.RecordExternalInput()
		mu.Lock()
		afterWriteHook = nil
		mu.Unlock()
	}
	mu.Unlock()
	genDone := make(chan error, 1)
	if err := p.writer.enqueue([]byte("abcdefgh"), genDone, func() bool { return p.ManualInputSequence() == seq }); err != nil {
		t.Fatalf("enqueue general guarded: %v", err)
	}
	select {
	case err := <-genDone:
		if !errors.Is(err, ErrPTYInputPartialAborted) {
			t.Fatalf("general partial abort = %v, want ErrPTYInputPartialAborted", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("general guarded input wedged after manualInputSeq advance")
	}
	afterGenDone := make(chan error, 1)
	if err := p.writer.enqueue([]byte("ok"), afterGenDone, nil); err != nil {
		t.Fatalf("enqueue post-abort input: %v", err)
	}
	select {
	case err := <-afterGenDone:
		if err != nil {
			t.Fatalf("post-abort input failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("post-abort input blocked")
	}
	mu.Lock()
	got3 := captured.String()
	captured.Reset()
	mu.Unlock()
	if got3 != "abcdok" {
		t.Fatalf("general partial + follow-up = %q, want %q", got3, "abcdok")
	}

	// Case 4 (中1 / P1-B handoff detection): distinguish all 4 states of
	// HasPartialGuardedInput():
	//   (4a) unstarted body + linked CR -> false (must NOT block handoff!)
	//   (4b) zero-progress (0, nil) -> false
	//   (4c) partially written body (started=true) -> true
	//   (4d) body finished, trailing CR alone (afterBody=true, no body left) -> true
	_, files4, err := sup.PauseHandoff()
	if err != nil {
		t.Fatalf("PauseHandoff 4: %v", err)
	}
	for _, f := range files4 {
		if err := f.Close(); err != nil {
			t.Fatalf("close handoff fd 4: %v", err)
		}
	}
	// (4a) unstarted body + linked trailing CR
	unstartedDone, err := p.WriteMailChecked([]byte("unstarted-body\r"), func() bool { return true })
	if err != nil {
		t.Fatalf("WriteMailChecked 4a: %v", err)
	}
	if sup.HasPartialGuardedInput() {
		t.Fatal("HasPartialGuardedInput() = true for unstarted body+CR, want false (中1)")
	}
	// (4b) zero-progress simulation (still started=false) -> still false
	if sup.HasPartialGuardedInput() {
		t.Fatal("HasPartialGuardedInput() = true for zero-progress body+CR, want false")
	}
	// (4c) mark body started=true -> true
	p.writer.mu.Lock()
	p.writer.segments[0].started = true
	p.writer.mu.Unlock()
	if !sup.HasPartialGuardedInput() {
		t.Fatal("HasPartialGuardedInput() = false for started partial body, want true")
	}
	// Clear 4a..4c and test (4d) trailing CR alone (afterBody=true, body already gone) -> true
	p.writer.mu.Lock()
	p.writer.segments = nil
	p.writer.queued = 0
	p.writer.mu.Unlock()
	_ = unstartedDone

	partialDone := make(chan error, 1)
	p.writer.mu.Lock()
	p.writer.segments = append(p.writer.segments, ptySegment{
		data:      []byte("\r"),
		done:      partialDone,
		valid:     func() bool { return true },
		mailGroup: 99,
		afterBody: true,
	})
	p.writer.queued++
	p.writer.mu.Unlock()

	if !sup.HasPartialGuardedInput() {
		t.Fatal("HasPartialGuardedInput() = false, want true for queued trailing CR alone")
	}
	pending, carried, excluded := sup.PendingInputsForHandoff()
	if len(pending[1]) != 0 || len(carried) != 0 || !excluded[partialDone] {
		t.Fatalf("partial guarded CR classification wrong: pending=%q carried=%d excluded=%v", pending[1], len(carried), excluded[partialDone])
	}
	taken := sup.TakePendingInputs()
	if len(taken[1]) != 0 {
		t.Fatalf("partial guarded CR leaked into TakePendingInputs: taken=%q", taken[1])
	}
	select {
	case err := <-partialDone:
		if !errors.Is(err, ErrPTYInputPartialAborted) {
			t.Fatalf("handoff partial CR done = %v, want ErrPTYInputPartialAborted", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for partialDone abort")
	}
}
