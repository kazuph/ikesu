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

// Verifies R5 single-segment pre-start contract:
//  1. A zero-progress (0, nil) write leaves started=false so a subsequent
//     valid()==false drops the entire segment with ErrPTYInputStale and 0 bytes,
//     never blocking subsequent Esc/interactive input.
//  2. Once written > 0 (started=true), a short write finishes the remaining bytes
//     of the single segment atomically without severing bracketed paste or CR.
//  3. Handoff excludes unstarted guarded segments (0 raw bytes, ErrPTYInputStale,
//     in excluded) while carrying already-started short-write remainders intact.
func TestPTYWriterZeroProgressAtomicShortWriteAndHandoff(t *testing.T) {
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
	// first check so the second iteration drops with ErrPTYInputStale and 0 bytes,
	// and subsequent Esc flows immediately without deadlock.
	zeroOnce.Store(true)
	var checks atomic.Int32
	done1, err := p.WriteMailChecked([]byte("zero-progress-body\r"), func() bool {
		return checks.Add(1) == 1
	})
	if err != nil {
		t.Fatalf("WriteMailChecked case 1: %v", err)
	}
	escDone := make(chan error, 1)
	if err := p.writer.enqueue([]byte("\x1b"), escDone, nil); err != nil {
		t.Fatalf("enqueue Esc: %v", err)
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
	select {
	case err := <-escDone:
		if err != nil {
			t.Fatalf("Esc failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Esc blocked behind dropped guarded mail")
	}
	mu.Lock()
	got1 := captured.String()
	captured.Reset()
	mu.Unlock()
	if got1 != "\x1b" {
		t.Fatalf("zero-progress dropped mail + Esc wrote %q, want %q", got1, "\x1b")
	}

	// Case 2: once written > 0 (short write of 5 bytes), even if allow flips to
	// false after the first chunk (e.g. body echo "> hello"), the remaining bytes
	// of the single segment finish atomically without severing paste or CR.
	var allow atomic.Bool
	allow.Store(true)
	maxBytes.Store(5)
	mu.Lock()
	afterWriteHook = func() {
		allow.Store(false)
		mu.Lock()
		afterWriteHook = nil
		mu.Unlock()
	}
	mu.Unlock()

	done2, err := p.WriteMailChecked([]byte("hello-world\r"), func() bool {
		return allow.Load()
	})
	if err != nil {
		t.Fatalf("WriteMailChecked case 2: %v", err)
	}
	select {
	case err := <-done2:
		if err != nil {
			t.Fatalf("atomic short-write completion failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for atomic short-write completion")
	}
	mu.Lock()
	got2 := captured.String()
	captured.Reset()
	mu.Unlock()
	if got2 != "hello-world\r" {
		t.Fatalf("atomic short-write captured = %q, want %q", got2, "hello-world\r")
	}

	// Case 3: handoff excludes unstarted guarded segments (0 raw bytes, in
	// excluded, ErrPTYInputStale) while carrying already-started remainder bytes.
	_, files3, err := sup.PauseHandoff()
	if err != nil {
		t.Fatalf("PauseHandoff 3: %v", err)
	}
	for _, f := range files3 {
		if err := f.Close(); err != nil {
			t.Fatalf("close handoff fd 3: %v", err)
		}
	}
	startedDone := make(chan error, 1)
	p.writer.mu.Lock()
	p.writer.segments = append(p.writer.segments, ptySegment{
		data:    []byte("tail\r"),
		done:    startedDone,
		valid:   func() bool { return true },
		started: true,
	})
	p.writer.queued += 5
	p.writer.mu.Unlock()

	unstartedDone, err := p.WriteMailChecked([]byte("unstarted\r"), func() bool { return true })
	if err != nil {
		t.Fatalf("WriteMailChecked 3: %v", err)
	}

	pending, carried, excluded := sup.PendingInputsForHandoff()
	if string(pending[1]) != "tail\r" || !carried[startedDone] || carried[unstartedDone] || !excluded[unstartedDone] {
		t.Fatalf("handoff classification wrong: pending=%q carriedStarted=%v carriedUnstarted=%v excludedUnstarted=%v",
			pending[1], carried[startedDone], carried[unstartedDone], excluded[unstartedDone])
	}
	taken := sup.TakePendingInputs()
	if string(taken[1]) != "tail\r" {
		t.Fatalf("TakePendingInputs = %q, want %q", taken[1], "tail\r")
	}
	select {
	case err := <-startedDone:
		if !errors.Is(err, ErrPTYInputTransferred) {
			t.Fatalf("started remainder done = %v, want ErrPTYInputTransferred", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for startedDone")
	}
	select {
	case err := <-unstartedDone:
		if !errors.Is(err, ErrPTYInputStale) {
			t.Fatalf("unstarted guarded done = %v, want ErrPTYInputStale", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for unstartedDone")
	}
}

// Verifies P2-2: WriteMailCheckedStart reports startCh=nil once written > 0
// (even mid-short-write), holds startCh across (0, nil) zero-progress retries,
// and reports ErrPTYInputStale on 0-byte drop or unstarted handoff exclusion.
func TestPTYWriterWriteMailCheckedStartNotifications(t *testing.T) {
	t.Parallel()
	sup := NewSupervisor()
	defer sup.KillAll()

	p, err := sup.SpawnWith(1, t.TempDir(), 80, 24, nil, []string{"/bin/sh", "-c", "stty raw -echo; sleep 30"})
	if err != nil {
		t.Fatal(err)
	}
	_, files, err := sup.PauseHandoff()
	if err != nil {
		t.Fatalf("PauseHandoff: %v", err)
	}
	for _, f := range files {
		if err := f.Close(); err != nil {
			t.Fatalf("close handoff fd: %v", err)
		}
	}

	var zeroOnce atomic.Bool
	var maxBytes atomic.Int32
	blockSecond := make(chan struct{})
	var writes atomic.Int32
	p.writer.mu.Lock()
	p.writer.writeFunc = func(_ *os.File, chunk []byte) (int, error) {
		if zeroOnce.Swap(false) {
			return 0, nil
		}
		if writes.Add(1) == 2 {
			<-blockSecond
		}
		n := len(chunk)
		if capN := int(maxBytes.Swap(0)); capN > 0 && capN < n {
			n = capN
		}
		return n, nil
	}
	p.writer.mu.Unlock()

	// 1. 0-byte stale drop notifies startCh with ErrPTYInputStale.
	start1, done1, err := p.WriteMailCheckedStart([]byte("stale\r"), func() bool { return false })
	if err != nil {
		t.Fatalf("WriteMailCheckedStart 1: %v", err)
	}
	sup.ResumeHandoff()
	select {
	case err := <-start1:
		if !errors.Is(err, ErrPTYInputStale) {
			t.Fatalf("start1 = %v, want ErrPTYInputStale", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for start1 stale")
	}
	if err := <-done1; !errors.Is(err, ErrPTYInputStale) {
		t.Fatalf("done1 = %v, want ErrPTYInputStale", err)
	}

	// 2. Zero-progress followed by short write notifies startCh=nil as soon as
	// the first bytes are written, even while the remainder is still blocked.
	zeroOnce.Store(true)
	maxBytes.Store(3)
	start2, done2, err := p.WriteMailCheckedStart([]byte("abcdef\r"), func() bool { return true })
	if err != nil {
		t.Fatalf("WriteMailCheckedStart 2: %v", err)
	}
	select {
	case err := <-start2:
		if err != nil {
			t.Fatalf("start2 = %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for start2 nil on first chunk")
	}
	select {
	case err := <-done2:
		t.Fatalf("done2 completed prematurely while remainder blocked: %v", err)
	default:
	}
	close(blockSecond)
	select {
	case err := <-done2:
		if err != nil {
			t.Fatalf("done2 = %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for done2 completion")
	}

	// 3. Unstarted guarded segment on handoff notifies startCh=ErrPTYInputStale.
	_, files2, err := sup.PauseHandoff()
	if err != nil {
		t.Fatalf("PauseHandoff 2: %v", err)
	}
	for _, f := range files2 {
		if err := f.Close(); err != nil {
			t.Fatalf("close handoff fd 2: %v", err)
		}
	}
	start3, done3, err := p.WriteMailCheckedStart([]byte("handoff-unstarted\r"), func() bool { return true })
	if err != nil {
		t.Fatalf("WriteMailCheckedStart 3: %v", err)
	}
	_ = sup.TakePendingInputs()
	select {
	case err := <-start3:
		if !errors.Is(err, ErrPTYInputStale) {
			t.Fatalf("start3 = %v, want ErrPTYInputStale", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for start3 handoff stale")
	}
	if err := <-done3; !errors.Is(err, ErrPTYInputStale) {
		t.Fatalf("done3 = %v, want ErrPTYInputStale", err)
	}
}
