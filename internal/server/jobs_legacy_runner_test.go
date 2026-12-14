package server

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/dispatch"
	"github.com/kazuph/ikesu/internal/teststate"
	"github.com/ncruces/go-sqlite3"
)

// backdateJobStart moves a job's started_at into the past, so a process
// started now began after the job did (its pid was reused).
func backdateJobStart(t *testing.T, jobID string, by time.Duration) {
	t.Helper()
	db, err := sqlite3.Open(os.Getenv(dispatch.DBPathEnvVar))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stmt, _, err := db.Prepare(`UPDATE dispatches SET started_at=? WHERE kind='command' AND external_id=?`)
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	if err := stmt.BindText(1, time.Now().Add(-by).UTC().Format("2006-01-02T15:04:05.000Z")); err != nil {
		t.Fatal(err)
	}
	if err := stmt.BindText(2, jobID); err != nil {
		t.Fatal(err)
	}
	if err := stmt.Exec(); err != nil {
		t.Fatal(err)
	}
}

// startTermIgnoringLeader starts a process group leader that survives
// SIGTERM, like a pane-run wrapper whose command ignores it.
func startTermIgnoringLeader(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", "trap '' TERM; echo ready; while :; do /bin/sleep 1; done")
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
	return pid
}

// legacyPaneJob records a run --pane job the way a release up to 0.4.318
// did: the runner's pid and start time, but no runner_identity.
func legacyPaneJob(t *testing.T, store *dispatch.Store, pid int) {
	t.Helper()
	if err := store.InsertPaneCommand("pane-job", "pane-job", "sleep", "/work", "p1", "p1", "summary", filepath.Join(t.TempDir(), "pane-job.log"), "gen-1"); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkCommandRunning("pane-job", int64(pid)); err != nil {
		t.Fatal(err)
	}
}

func waitJobStatus(t *testing.T, store *dispatch.Store, want string, within time.Duration) *dispatch.Job {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		row, _ := store.CommandRow("pane-job")
		if row != nil && row.Status == want {
			return row
		}
		if time.Now().After(deadline) {
			t.Fatalf("job status = %+v, want %s", row, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func cancelNotice(t *testing.T, store *dispatch.Store) string {
	t.Helper()
	notices, err := store.PendingJobMessages()
	if err != nil || len(notices) != 1 {
		t.Fatalf("notices = %+v (%v)", notices, err)
	}
	return notices[0].Body
}

// A run --pane job started before the upgrade has no recorded identity. The
// runner proven by its start time is cancelled as usual.
func TestLegacyPaneJobCancelSignalsVerifiedRunner(t *testing.T) {
	teststate.Lock(t)
	s, store := unmanagedJobServer(t, "legacy-cancel-verified")
	runner := startGroupLeader(t)
	pid := runner.Process.Pid
	legacyPaneJob(t, store, pid)
	resp := s.runCancel("cancel", api.RunCancelParams{JobID: "pane-job"})
	if resp.Err != nil {
		t.Fatalf("cancel refused: %+v", resp.Err)
	}
	waitJobStatus(t, store, "cancelled", 4*time.Second)
	if processGroupAlive(pid) {
		t.Fatal("row cancelled while the runner's group lives")
	}
}

// A legacy row left 'cancelling' across a handoff reaches SIGKILL once the
// runner is proven by its start time.
func TestLegacyPaneJobResumedCancelKillsVerifiedRunner(t *testing.T) {
	teststate.Lock(t)
	s, store := unmanagedJobServer(t, "legacy-resume-verified")
	pid := startTermIgnoringLeader(t)
	legacyPaneJob(t, store, pid)
	if ok, err := store.MarkCommandCancelling("pane-job"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM) // sent by the released server; ignored
	jobs, err := store.CommandRows(0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.reconcileJobResults(store, jobs); err != nil {
		t.Fatal(err)
	}
	waitJobStatus(t, store, "cancelled", 4*time.Second)
	if processGroupAlive(pid) {
		t.Fatal("row cancelled while the group lives")
	}
}

// A legacy 'cancelling' row whose pid now belongs to a process started after
// the job cannot be verified: it ends cancelled with a note, and the stranger
// is never signalled.
func TestLegacyPaneJobResumedCancelEndsUnverifiableRow(t *testing.T) {
	teststate.Lock(t)
	s, store := unmanagedJobServer(t, "legacy-resume-unverified")
	stranger := startGroupLeader(t)
	pid := stranger.Process.Pid
	legacyPaneJob(t, store, pid)
	backdateJobStart(t, "pane-job", time.Hour)
	if ok, err := store.MarkCommandCancelling("pane-job"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	jobs, err := store.CommandRows(0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.reconcileJobResults(store, jobs); err != nil {
		t.Fatal(err)
	}
	waitJobStatus(t, store, "cancelled", 4*time.Second)
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("unrelated process group was signalled: %v", err)
	}
	if body := cancelNotice(t, store); !strings.Contains(body, "could not be verified") {
		t.Fatalf("notice does not say why: %q", body)
	}
}
