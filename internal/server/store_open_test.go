package server

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/dispatch"
	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/teststate"
	"github.com/kazuph/ikesu/internal/tui"
	"github.com/ncruces/go-sqlite3"
)

func runTestApp(t *testing.T, s *Server) {
	t.Helper()
	done := make(chan struct{})
	go func() { s.app.Run(); close(done) }()
	t.Cleanup(func() { s.app.Stop(); <-done })
}

func putTestSession(s *Server, pid int, id string) {
	s.app.Do(func() {
		s.ledgerPut(pid, tui.AgentRecord{Agent: "codex", Kind: "id", Value: id, Source: "report:test"})
	})
}

func waitStoreOpen(t *testing.T, s *Server) *dispatch.Store {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for {
		st, err := s.db()
		if err == nil {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("database stayed closed after the failure ended: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Slower than five seconds because SQLite itself waits that long for a lock
// before the first open fails; the lock and the server are the real ones.
func TestServerReopensDatabaseLockedDuringCreation(t *testing.T) {
	if teststate.RunIsolatedParallel(t) {
		return
	}
	teststate.Lock(t)
	logFile := captureLedgerStderr(t)
	var writer *sqlite3.Conn
	dir, done := startTestEndpointWithSetup(t, endpoint.Current(), wallReceiptClock{}, func() {
		// Another process has created the file but not the tables yet.
		path := dispatch.DBPath("test")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		var err error
		if writer, err = sqlite3.Open(path); err != nil {
			t.Fatal(err)
		}
		if err := writer.Exec("PRAGMA journal_mode=WAL; BEGIN IMMEDIATE"); err != nil {
			t.Fatal(err)
		}
	})
	defer writer.Close()
	defer stopServer(t, dir, done)
	id := "recorded-while-locked"
	apiOK(t, dir, api.MethodPaneReportAgent, api.PaneReportAgentParams{PaneID: "p1", Agent: "codex", State: "idle", Source: "test", SessionID: &id}, nil)
	waitLedgerLog(t, logFile, "database is locked", 1, 4*time.Second)
	if err := writer.Exec("COMMIT"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		var rows []dispatch.PaneSession
		reader, err := dispatch.OpenLedger(dispatch.DBPath("test"))
		if err == nil {
			rows, err = reader.PaneSessions("test") // no table until the server opens it
			reader.Close()
		}
		if len(rows) == 1 && rows[0].SessionID == id {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("session not saved after the lock ended: %+v %v", rows, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	waitLedgerLog(t, logFile, "データベースを開けました", 1, time.Second)
}

func TestDatabaseReopenHasOneOpenerAndOneHandle(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "reopen-once")
	runTestApp(t, s)
	var opening, overlap, attempts, opened atomic.Int32
	var recovered atomic.Bool
	s.openStore = func(path string) (*dispatch.Store, error) {
		if opening.Add(1) > 1 {
			overlap.Add(1)
		}
		defer opening.Add(-1)
		attempts.Add(1)
		time.Sleep(2 * time.Millisecond)
		if !recovered.Load() {
			return nil, sqlite3.BUSY
		}
		opened.Add(1)
		return dispatch.Open(path)
	}
	stores := make([]*dispatch.Store, 50)
	var failed atomic.Int32
	var wg sync.WaitGroup
	for i := range stores {
		wg.Add(1)
		go func() {
			defer wg.Done()
			deadline := time.Now().Add(4 * time.Second)
			for time.Now().Before(deadline) {
				st, err := s.db()
				if err == nil {
					stores[i] = st
					return
				}
				failed.Add(1)
				time.Sleep(time.Millisecond)
			}
		}()
	}
	for attempts.Load() < 3 {
		time.Sleep(time.Millisecond)
	}
	recovered.Store(true)
	wg.Wait()
	if overlap.Load() != 0 || opened.Load() != 1 {
		t.Fatalf("overlapping opens=%d successful opens=%d", overlap.Load(), opened.Load())
	}
	for i, st := range stores {
		if st == nil || st != stores[0] {
			t.Fatalf("caller %d got %p, caller 0 got %p", i, st, stores[0])
		}
	}
	if failed.Load() == 0 {
		t.Fatal("no caller saw the failure")
	}
	// The app loop reads the field directly.
	s.app.Do(func() {
		if s.store != stores[0] {
			t.Error("the app loop sees another database handle")
		}
	})
}

// A failure that is not a lock can last, so it must not keep the ledger busy
// (a live handoff waits for it), but nothing is lost once the database opens.
func TestLedgerRepeatsWritesThatFailedWhileDatabaseWasClosed(t *testing.T) {
	if teststate.RunIsolatedParallel(t) {
		return
	}
	teststate.Lock(t)
	logFile := captureLedgerStderr(t)
	s := newTestServer(t, "reopen-missed")
	runTestApp(t, s)
	var recovered atomic.Bool
	s.openStore = func(path string) (*dispatch.Store, error) {
		if !recovered.Load() {
			return nil, errors.New("disk is not readable")
		}
		return dispatch.Open(path)
	}
	putTestSession(s, 1, "old")
	s.ledgerWG.Wait()
	putTestSession(s, 1, "new")
	putTestSession(s, 2, "closed")
	s.app.Do(func() { s.ledgerDel(2) })
	s.ledgerWG.Wait()
	if rows := s.ledgerRows(); len(rows) != 0 {
		t.Fatalf("unsaved rows shown as saved: %+v", rows)
	}
	log, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(log), "save session ledger pane"); got != 4 {
		t.Fatalf("reported %d failed writes, want 4:\n%s", got, log)
	}
	recovered.Store(true)
	st := waitStoreOpen(t, s)
	s.app.Do(func() {}) // the loop finishes the reopen before it runs this
	s.ledgerWG.Wait()
	rows, err := st.PaneSessions(s.session)
	if err != nil || len(rows) != 1 || rows[0].PaneID != 1 || rows[0].SessionID != "new" {
		t.Fatalf("rows after reopen: %+v %v", rows, err)
	}
	if row, ok := s.ledgerEntry(1); !ok || row.SessionID != "new" {
		t.Fatalf("server's own row after reopen: %+v %v", row, ok)
	}
}

func TestReopenedDatabaseFinishesStartup(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "reopen-startup")
	before, err := dispatch.Open(dispatch.DBPath(s.session))
	if err != nil {
		t.Fatal(err)
	}
	for pid, id := range map[int]string{1: "stale", 2: "saved"} {
		if err := before.PutPaneSession(dispatch.PaneSession{Session: s.session, PaneID: pid, Agent: "codex", SessionKind: "id", SessionID: id}); err != nil {
			t.Fatal(err)
		}
	}
	const job = "j0007"
	if err := before.InsertPaneCommand(job, job, "sleep 9", "/work", "p1", "p1", "summary", filepath.Join(t.TempDir(), "job.log"), "gen-1"); err != nil {
		t.Fatal(err)
	}
	if err := before.Close(); err != nil {
		t.Fatal(err)
	}
	var recovered atomic.Bool
	s.openStore = func(path string) (*dispatch.Store, error) {
		if !recovered.Load() {
			return nil, sqlite3.BUSY
		}
		return dispatch.Open(path)
	}
	s.loadLedger()
	s.deferStoreStartup(func(d *storeStartup) { d.jobs, d.abortJobs = true, true })
	runTestApp(t, s)
	putTestSession(s, 1, "current")
	recovered.Store(true)
	st := waitStoreOpen(t, s)
	s.app.Do(func() {})
	s.ledgerWG.Wait()
	for pid, want := range map[int]string{1: "current", 2: "saved"} {
		if row, ok := s.ledgerEntry(pid); !ok || row.SessionID != want {
			t.Errorf("pane %d: %+v %v, want %s", pid, row, ok, want)
		}
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		row, err := st.CommandRow(job)
		if err != nil {
			t.Fatal(err)
		}
		if row.Status == "cancelled" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job left by the previous server: %+v", row)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if next := s.jobProcs.nextID(); next != "j0008" {
		t.Fatalf("next job id %s would repeat a saved one", next)
	}
}

func TestClosedServerStopsReopeningDatabase(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "reopen-closed")
	var attempts atomic.Int32
	s.openStore = func(string) (*dispatch.Store, error) {
		attempts.Add(1)
		return nil, sqlite3.BUSY
	}
	if _, err := s.db(); !errors.Is(err, sqlite3.BUSY) {
		t.Fatalf("first open: %v", err)
	}
	for attempts.Load() < 2 {
		time.Sleep(time.Millisecond)
	}
	s.closeStore()
	time.Sleep(20 * time.Millisecond) // an attempt already running may finish
	after := attempts.Load()
	time.Sleep(4 * storeRetryInitial)
	if got := attempts.Load(); got != after {
		t.Fatalf("opened %d more times after close", got-after)
	}
	fresh := newTestServer(t, "reopen-never-opened")
	fresh.closeStore()
	if st, err := fresh.db(); st != nil || err == nil {
		t.Fatalf("opened after close: %v %v", st, err)
	}
}

// Stopping the server while the first open is still locked keeps the queued
// record until the shutdown deadline, and says so when the deadline passes.
func TestLedgerWaitsForFirstOpenDuringShutdown(t *testing.T) {
	if teststate.RunIsolatedParallel(t) {
		return
	}
	teststate.Lock(t)
	logFile := captureLedgerStderr(t)
	for _, unlocked := range []bool{true, false} {
		s := newTestServer(t, "reopen-shutdown")
		runTestApp(t, s)
		var recovered atomic.Bool
		s.openStore = func(path string) (*dispatch.Store, error) {
			if !recovered.Load() {
				return nil, sqlite3.BUSY
			}
			return dispatch.Open(path)
		}
		putTestSession(s, 1, "last")
		wait := 200 * time.Millisecond
		if unlocked {
			wait = 4 * time.Second
		}
		s.ledgerMu.Lock()
		if !s.ledgerRunning {
			t.Fatal("the write did not wait for the lock")
		}
		s.ledgerGiveUpAt = time.Now().Add(wait) // as cleanup does
		timer := time.AfterFunc(wait, s.ledgerCancel)
		s.ledgerMu.Unlock()
		s.app.Stop() // the app loop ends before cleanup
		recovered.Store(unlocked)
		s.ledgerWG.Wait()
		timer.Stop()
		if !unlocked {
			waitLedgerLog(t, logFile, "dropped 1 writes", 1, time.Second)
			continue
		}
		rows, err := waitStoreOpen(t, s).PaneSessions(s.session)
		if err != nil || len(rows) != 1 || rows[0].SessionID != "last" {
			t.Fatalf("rows after shutdown: %+v %v", rows, err)
		}
	}
}
