package server

import (
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/dispatch"
	"github.com/kazuph/ikesu/internal/platform"
	"github.com/kazuph/ikesu/internal/teststate"
)

// startGroupLeader starts a process that leads its own process group, as a
// pane-run wrapper (or an unrelated process that reused its pid) would.
func startGroupLeader(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("/bin/sleep", "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-exited
	})
	return cmd
}

func unmanagedJobServer(t *testing.T, name string) (*Server, *dispatch.Store) {
	t.Helper()
	teststate.Setenv(t, dispatch.DBPathEnvVar, filepath.Join(t.TempDir(), "jobs.db"))
	s := newTestServer(t, name)
	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	appDone := make(chan struct{})
	go func() { s.app.Run(); close(appDone) }()
	t.Cleanup(func() { s.stopJobMonitors(); s.app.Stop(); <-appDone; _ = store.Close() })
	return s, store
}

// B8: an unmanaged (run --pane) job whose recorded runner pid now belongs to
// another process must never have that process group signalled. A row from a
// release that recorded no identity is told apart by start time: the stranger
// started after the job did.
func TestUnmanagedCancelNeverSignalsReusedPID(t *testing.T) {
	for _, tc := range []struct{ name, identity string }{
		{"no-recorded-identity", ""},
		{"other-process-identity", "1:2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			teststate.Lock(t)
			s, store := unmanagedJobServer(t, "unmanaged-"+tc.name)
			stranger := startGroupLeader(t)
			pid := stranger.Process.Pid
			if err := store.InsertPaneCommand("pane-job", "pane-job", "sleep", "/work", "p1", "p1", "summary", filepath.Join(t.TempDir(), "pane-job.log"), "gen-1"); err != nil {
				t.Fatal(err)
			}
			var err error
			if tc.identity == "" {
				err = store.MarkCommandRunning("pane-job", int64(pid))
				backdateJobStart(t, "pane-job", time.Hour)
			} else {
				err = store.MarkCommandRunningIdentity("pane-job", int64(pid), tc.identity)
			}
			if err != nil {
				t.Fatal(err)
			}
			resp := s.runCancel("cancel", api.RunCancelParams{JobID: "pane-job"})
			if resp.Err != nil {
				t.Fatalf("cancel response %+v", resp)
			}
			// The stranger must not have received TERM (nor a later KILL).
			time.Sleep(50 * time.Millisecond)
			if err := syscall.Kill(pid, 0); err != nil {
				t.Fatalf("unrelated process group was signalled: %v", err)
			}
			row, _ := store.CommandRow("pane-job")
			if row.Status != "cancelled" {
				t.Fatalf("reused-pid job not finished: %+v", row)
			}
			notices, _ := store.PendingJobMessages()
			if len(notices) != 1 {
				t.Fatalf("notices = %+v", notices)
			}
		})
	}
}

// B8: the runner whose identity matches is still cancelled normally.
func TestUnmanagedCancelSignalsMatchingRunner(t *testing.T) {
	teststate.Lock(t)
	s, store := unmanagedJobServer(t, "unmanaged-match")
	runner := startGroupLeader(t)
	pid := runner.Process.Pid
	identity, ok := platform.ProcessIdentity(pid)
	if !ok {
		t.Fatal("identity unavailable")
	}
	if err := store.InsertPaneCommand("pane-job", "pane-job", "sleep", "/work", "p1", "p1", "summary", filepath.Join(t.TempDir(), "pane-job.log"), "gen-1"); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkCommandRunningIdentity("pane-job", int64(pid), identity); err != nil {
		t.Fatal(err)
	}
	resp := s.runCancel("cancel", api.RunCancelParams{JobID: "pane-job"})
	if resp.Err != nil {
		t.Fatal(resp.Err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		row, _ := store.CommandRow("pane-job")
		if row != nil && row.Status == "cancelled" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("matching runner not cancelled: %+v", row)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
