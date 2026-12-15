package server

import (
	"bufio"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/platform"
	"github.com/kazuph/ikesu/internal/teststate"
)

// A live handoff (or its rollback) stops the cancel monitor of a run --pane
// job. The server that runs next must resume it from the persisted
// 'cancelling' row, or a member that survived SIGTERM is never killed and the
// row never ends (TLA+ JobLifecycle current-handoff-stops-pane-cancel,
// CancelCompletes; FixResumeCancel).
func TestReconcileResumesUnmanagedCancelAfterHandoff(t *testing.T) {
	teststate.Lock(t)
	s, store := unmanagedJobServer(t, "resume-cancel")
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
	identity, ok := platform.ProcessIdentity(pid)
	if !ok {
		t.Fatal("identity unavailable")
	}
	if err := store.InsertPaneCommand("pane-job", "pane-job", "sleep", "/work", "p1", "p1", "summary", t.TempDir()+"/pane-job.log", "gen-1"); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkCommandRunningIdentity("pane-job", int64(pid), identity); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.MarkCommandCancelling("pane-job"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM) // sent before the handoff; ignored
	jobs, err := store.CommandRows(0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.reconcileJobResults(store, jobs); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		row, _ := store.CommandRow("pane-job")
		if row != nil && row.Status == "cancelled" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cancelling pane job not resumed: %+v (group alive=%v)", row, processGroupAlive(pid))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if processGroupAlive(pid) {
		t.Fatal("row cancelled while the group lives")
	}
	if notices, _ := store.PendingJobMessages(); len(notices) != 1 {
		t.Fatalf("notices = %+v", notices)
	}
}
