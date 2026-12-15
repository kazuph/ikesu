package runtime

import (
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/teststate"
)

// A scan in progress holds the cache lock while it probes the process table.
// ForegroundJob waits for that lock; ObservedForegroundJob must return the
// last published job at once, so the app loop never waits behind a scan
// another goroutine is running (app-loop stall stacks, 2026-12-15).
func TestObservedForegroundJobDoesNotWaitForScanInProgress(t *testing.T) {
	teststate.Lock(t)
	teststate.Setenv(t, "SHELL", "/bin/sh")
	s := NewSupervisor()
	defer s.KillAll()
	p, err := s.SpawnWith(1, t.TempDir(), 80, 24, nil, []string{"/bin/sh", "-c", "printf OBSERVED_READY; exec /bin/sleep 60"})
	if err != nil {
		t.Fatal(err)
	}
	waitReadMarker(t, p, "OBSERVED_READY")
	deadline := time.Now().Add(5 * time.Second)
	var scanned int
	for {
		job := p.ForegroundJob()
		if len(job.Processes) > 0 && job.Processes[0].Name == "sleep" {
			scanned = job.ProcessGroupID
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("foreground scan never saw sleep: %+v", job)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Model a slow scan on another goroutine: it holds the lock.
	const hold = 400 * time.Millisecond
	p.processCache.mu.Lock()
	released := make(chan struct{})
	go func() {
		time.Sleep(hold)
		p.processCache.mu.Unlock()
		close(released)
	}()

	start := time.Now()
	observed := p.ObservedForegroundJob()
	observedWait := time.Since(start)
	if observed.ProcessGroupID != scanned || len(observed.Processes) == 0 {
		t.Fatalf("observed job = %+v, want the published scan of group %d", observed, scanned)
	}
	start = time.Now()
	locked := p.ForegroundJob()
	lockedWait := time.Since(start)
	<-released
	if locked.ProcessGroupID != scanned {
		t.Fatalf("scanned job = %+v, want group %d", locked, scanned)
	}
	t.Logf("while a scan holds the cache lock for %v: ObservedForegroundJob waited %v, ForegroundJob waited %v", hold, observedWait, lockedWait)
	if observedWait > hold/4 {
		t.Fatalf("ObservedForegroundJob waited %v behind a scan in progress", observedWait)
	}
	if lockedWait < hold/2 {
		t.Fatalf("ForegroundJob waited only %v; the test did not hold the scan lock", lockedWait)
	}
}
