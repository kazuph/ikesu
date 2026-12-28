package runtime

import (
	"errors"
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
		_ = f.Close()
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
		_ = f.Close()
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
