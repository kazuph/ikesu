package server

import (
	"bufio"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/dispatch"
	"github.com/kazuph/ikesu/internal/platform"
	"github.com/kazuph/ikesu/internal/teststate"
)

// B10: an unmanaged job aborted at server start ends with exactly one
// completion notice, and later restarts (another abortOrphanedJobs pass over
// the same persisted state) never add a second one.
func TestAbortedOrphanJobNotifiesExactlyOnce(t *testing.T) {
	teststate.Lock(t)
	teststate.Setenv(t, dispatch.DBPathEnvVar, filepath.Join(t.TempDir(), "jobs.db"))
	s := newTestServer(t, "orphan-notice")
	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	logDir := t.TempDir()
	for _, j := range []struct{ id, status, completion string }{
		{"pane-running", "running", "summary"},
		{"pane-cancelling", "cancelling", "summary"},
		{"pane-silent", "running", "none"},
		{"pane-queued", "queued", "summary"},
	} {
		if err := store.InsertPaneCommand(j.id, j.id, "sleep 9", "/work", "p1", "p1", j.completion, filepath.Join(logDir, j.id+".log"), "gen-1"); err != nil {
			t.Fatal(err)
		}
		if j.status == "queued" {
			continue
		}
		if err := store.MarkCommandRunning(j.id, 999999); err != nil {
			t.Fatal(err)
		}
		if j.status == "cancelling" {
			if ok, err := store.MarkCommandCancelling(j.id); err != nil || !ok {
				t.Fatal(ok, err)
			}
		}
	}
	for restart := 0; restart < 2; restart++ {
		s.abortOrphanedJobs()
	}
	messages, err := store.History(dispatch.JobsRoom, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	for _, m := range messages {
		for _, id := range []string{"pane-running", "pane-cancelling", "pane-silent", "pane-queued"} {
			if strings.Contains(m.Body, "job="+id+" ") {
				count[id]++
				if m.ToAgent != "p1" || !strings.HasPrefix(m.Body, "[ikesu run] cancelled ") {
					t.Fatalf("notice %+v", m)
				}
			}
		}
	}
	if count["pane-running"] != 1 || count["pane-cancelling"] != 1 || count["pane-silent"] != 0 || count["pane-queued"] != 1 {
		t.Fatalf("notices = %v, want exactly one per notifying job: %+v", count, messages)
	}
	for _, id := range []string{"pane-running", "pane-cancelling", "pane-silent", "pane-queued"} {
		if row, err := store.CommandRow(id); err != nil || row == nil || row.Status != "cancelled" || row.FinishedMs == nil {
			t.Fatalf("%s row = %+v err=%v", id, row, err)
		}
	}
}

// An orphaned run --pane job whose process group survived the restart is
// killed and confirmed gone before its row becomes 'cancelled' (TLA+
// JobLifecycle FixOrphanNotice: only once the group is gone;
// CancelledImpliesDead).
func TestAbortedOrphanJobWithLiveGroupIsKilledBeforeCancelled(t *testing.T) {
	for _, status := range []string{"running", "cancelling"} {
		t.Run(status, func(t *testing.T) {
			teststate.Lock(t)
			s, store := unmanagedJobServer(t, "orphan-live-"+status)
			cmd := exec.Command("/bin/sh", "-c", "trap '' TERM HUP; echo ready; while :; do /bin/sleep 1; done")
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			if _, err := bufio.NewReader(out).ReadString('\n'); err != nil {
				t.Fatal(err)
			}
			exited := make(chan struct{})
			go func() { _ = cmd.Wait(); close(exited) }()
			pid := cmd.Process.Pid
			t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL); <-exited })
			identity, ok := platform.ProcessIdentity(pid)
			if !ok {
				t.Fatal("identity unavailable")
			}
			if err := store.InsertPaneCommand("pane-live", "pane-live", "loop", "/work", "p1", "p1", "summary", filepath.Join(t.TempDir(), "pane-live.log"), "gen-1"); err != nil {
				t.Fatal(err)
			}
			if err := store.MarkCommandRunningIdentity("pane-live", int64(pid), identity); err != nil {
				t.Fatal(err)
			}
			if status == "cancelling" {
				if ok, err := store.MarkCommandCancelling("pane-live"); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			s.abortOrphanedJobs()
			deadline := time.Now().Add(4 * time.Second)
			for {
				row, _ := store.CommandRow("pane-live")
				alive := processGroupAlive(pid)
				if row.Status == "cancelled" && alive {
					t.Fatal("row cancelled while the job's process group lives")
				}
				if row.Status == "cancelled" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("orphan with a live group never finished: %+v alive=%v", row, alive)
				}
				time.Sleep(10 * time.Millisecond)
			}
			s.abortOrphanedJobs() // a later start adds nothing
			messages, _ := store.History(dispatch.JobsRoom, nil, 0)
			count := 0
			for _, m := range messages {
				if strings.Contains(m.Body, "job=pane-live ") {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("notices = %d", count)
			}
		})
	}
}
