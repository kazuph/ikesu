package server

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/teststate"
	"github.com/ncruces/go-sqlite3"
)

// A server-side step of the start handshake fails after the command was
// spawned. The row must not become 'cancelled' while the command's process
// group still lives (TLA+ JobLifecycle current-start-fail-race,
// CancelledImpliesDead): the group is killed and confirmed gone first.
func TestFailedStartKillsCommandBeforeCancelledRow(t *testing.T) {
	teststate.Lock(t)
	s, store := unmanagedJobServer(t, "start-abort")
	dir := t.TempDir()
	if err := store.InsertCommand("start-fail", "start-fail", "sleep", dir, "p1", "p1", "summary", filepath.Join(dir, "start-fail.log")); err != nil {
		t.Fatal(err)
	}
	// MarkCommandRunning fails after the runner spawned the command.
	db, err := sqlite3.Open(os.Getenv("IKESU_DB_PATH"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Exec(`PRAGMA busy_timeout=5000; CREATE TRIGGER reject_running BEFORE UPDATE OF status ON dispatches WHEN NEW.status='running' BEGIN SELECT RAISE(ABORT,'running rejected'); END`); err != nil {
		t.Fatal(err)
	}
	argv := []string{"/bin/sh", "-c", "exec /bin/sleep 30"}
	err = s.startJobRunner(store, "start-fail", filepath.Join(dir, "start-fail.log"), dir, argv, nil, guardBridgeProcess{}, 0)
	if err == nil {
		t.Fatal("start unexpectedly succeeded")
	}
	var startErr *jobStartError
	if !errors.As(err, &startErr) || startErr.PID <= 0 {
		t.Fatalf("start error does not name the spawned command: %v", err)
	}
	pid := startErr.PID
	{
		t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
		if processGroupAlive(pid) {
			t.Fatalf("start failed (%v) but command group %d still lives", err, pid)
		}
	}
	s.finishJob(store, "start-fail", nil)
	if row, _ := store.CommandRow("start-fail"); row == nil || row.Status != "cancelled" {
		t.Fatalf("row = %+v", row)
	}
	// The supervisor's exit record is the last file it writes; wait for it so
	// that nothing is still writing while the test's directory is removed.
	exit := filepath.Join(dir, "start-fail.log.monitor-exit.json")
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(exit); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the supervisor did not record the monitor's exit")
		}
	}
}
