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

// Verifies P1-1 fixes:
//  1. A zero-progress (0, nil) write leaves the segment unstarted so a subsequent
//     valid()==false drops both body and trailing CR with ErrPTYInputStale and 0 bytes.
//  2. After body bytes are written, valid()==false holds trailing CR without writing
//     any bytes until valid() becomes true again, then writes CR exactly once.
//  3. Handoff with remaining trailing CR (after body already wrote) transfers 0 raw
//     bytes and reports ErrPTYInputPartialAborted instead of replaying body or leaking CR.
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
	var afterBodyHook func()
	p.writer.mu.Lock()
	p.writer.writeFunc = func(_ *os.File, chunk []byte) (int, error) {
		if zeroOnce.Swap(false) {
			return 0, nil
		}
		mu.Lock()
		captured.Write(chunk)
		hook := afterBodyHook
		mu.Unlock()
		if hook != nil {
			hook()
		}
		return len(chunk), nil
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

	// Case 2: body writes, hook flips allow=false before CR segment's valid(),
	// CR must not be written while allow==false, then writes exactly once when
	// allow flips back to true.
	var allow atomic.Bool
	allow.Store(true)
	bodyWrote := make(chan struct{}, 1)
	mu.Lock()
	afterBodyHook = func() {
		allow.Store(false)
		select {
		case bodyWrote <- struct{}{}:
		default:
		}
	}
	mu.Unlock()

	done2, err := p.WriteMailChecked([]byte("split-body\r"), func() bool {
		return allow.Load()
	})
	if err != nil {
		t.Fatalf("WriteMailChecked case 2: %v", err)
	}
	select {
	case <-bodyWrote:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for body write")
	}
	// While allow==false, CR must stay held for several recheck intervals.
	time.Sleep(4 * ptyPartialRecheckWait)
	mu.Lock()
	mid := captured.String()
	afterBodyHook = nil
	mu.Unlock()
	if mid != "split-body" {
		t.Fatalf("while ask active after body, wrote %q, want only %q", mid, "split-body")
	}
	select {
	case err := <-done2:
		t.Fatalf("done2 resolved early while CR was blocked: %v", err)
	default:
	}
	// Release guard -> CR writes once and done2 resolves nil.
	allow.Store(true)
	select {
	case err := <-done2:
		if err != nil {
			t.Fatalf("done2 failed after guard cleared: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for CR after guard cleared")
	}
	mu.Lock()
	got2 := captured.String()
	captured.Reset()
	mu.Unlock()
	if got2 != "split-body\r" {
		t.Fatalf("final split write = %q, want %q", got2, "split-body\r")
	}

	// Case 3: handoff while CR is held after body wrote must NOT transfer raw CR
	// and must resolve done with ErrPTYInputPartialAborted.
	allow.Store(true)
	bodyWrote3 := make(chan struct{}, 1)
	mu.Lock()
	afterBodyHook = func() {
		allow.Store(false)
		select {
		case bodyWrote3 <- struct{}{}:
		default:
		}
	}
	mu.Unlock()

	done3, err := p.WriteMailChecked([]byte("handoff-partial\r"), func() bool {
		return allow.Load()
	})
	if err != nil {
		t.Fatalf("WriteMailChecked case 3: %v", err)
	}
	select {
	case <-bodyWrote3:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for case 3 body write")
	}
	_, files3, err := sup.PauseHandoff()
	if err != nil {
		t.Fatalf("PauseHandoff 3: %v", err)
	}
	for _, f := range files3 {
		if err := f.Close(); err != nil {
			t.Fatalf("close handoff fd 3: %v", err)
		}
	}
	pending, carried := sup.PendingInputsForHandoff()
	if len(pending[1]) != 0 || len(carried) != 0 {
		t.Fatalf("partial guarded CR leaked into PendingInputsForHandoff: pending=%q carried=%d", pending[1], len(carried))
	}
	taken := sup.TakePendingInputs()
	if len(taken[1]) != 0 {
		t.Fatalf("partial guarded CR leaked into TakePendingInputs: taken=%q", taken[1])
	}
	select {
	case err := <-done3:
		if !errors.Is(err, ErrPTYInputPartialAborted) {
			t.Fatalf("handoff partial CR done = %v, want ErrPTYInputPartialAborted", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for done3 partial abort")
	}
}
