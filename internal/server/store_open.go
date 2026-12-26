package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/kazuph/ikesu/internal/dispatch"
	"github.com/ncruces/go-sqlite3"
)

const (
	storeRetryInitial = 50 * time.Millisecond
	// A lock usually clears soon, and each attempt already waits for it.
	storeRetryLocked = time.Second
	// Other failures (permissions, a damaged file) need someone to act first.
	storeRetryOther = 10 * time.Second
)

var errStoreShutdown = errors.New("the server is shutting down")

// db opens the session database on first use. When that fails, callers get
// the error at once and one background goroutine keeps trying until the
// database opens, so a caller on the app loop waits for a lock only once.
func (s *Server) db() (*dispatch.Store, error) {
	s.storeMu.Lock()
	defer s.storeMu.Unlock()
	if s.store != nil || s.storeErr != nil {
		return s.store, s.storeErr
	}
	if s.storeClosed {
		return nil, errStoreShutdown
	}
	path := dispatch.DBPath(s.session)
	st, err := s.openStoreFile(path)
	if err == nil {
		s.store = st
		return st, nil
	}
	s.storeErr = err
	s.storeStop = make(chan struct{})
	s.reportStoreOpen(fmt.Sprintf("データベースを開けません。開けるまで自動で試します: %v", err), "error")
	go s.reopenStore(path, s.storeStop)
	return nil, err
}

func (s *Server) openStoreFile(path string) (*dispatch.Store, error) {
	if s.openStore != nil {
		return s.openStore(path)
	}
	return dispatch.Open(path)
}

// reopenStore is the only goroutine that opens the database after a failure.
func (s *Server) reopenStore(path string, stop <-chan struct{}) {
	backoff := storeRetryInitial
	for {
		timer := time.NewTimer(backoff)
		select {
		case <-stop:
			timer.Stop()
			return
		case <-timer.C:
		}
		st, err := s.openStoreFile(path)
		if err == nil {
			s.publishStore(st)
			return
		}
		s.storeMu.Lock()
		s.storeErr = err
		s.storeMu.Unlock()
		limit := storeRetryOther
		if errors.Is(err, sqlite3.BUSY) {
			limit = storeRetryLocked
		}
		backoff = min(2*backoff, limit)
	}
}

// publishStore makes a database opened after a failure available. The app
// loop reads s.store without the mutex, so the field changes on that loop;
// before the loop exists and after it ends there is no such reader.
func (s *Server) publishStore(st *dispatch.Store) {
	// Nobody can start a job in this database yet, so a job that is active now
	// was left by the previous server.
	s.seedJobSeq(st)
	leftover, jobsErr := st.CommandRows(0)

	var startup storeStartup
	published, opened := false, false
	publish := func() bool {
		s.storeMu.Lock()
		defer s.storeMu.Unlock()
		if published {
			return false
		}
		published = true
		if s.storeClosed {
			st.Close()
			return false
		}
		opened = true
		startup = s.storeStartup
		s.store, s.storeErr = st, nil
		return true
	}
	s.storeMu.Lock()
	app := s.app
	s.storeMu.Unlock()
	if app != nil {
		app.Do(func() {
			if !publish() {
				return
			}
			s.reportStoreOpen("データベースを開けました。記録を再開します", "info")
			s.resumeLedger(st, startup.ledger)
			if startup.jobs {
				s.finishStoreStartup(st)
			}
		})
	}
	if publish() {
		s.resumeLedger(st, startup.ledger)
	}
	s.storeMu.Lock()
	abort := opened && startup.abortJobs
	s.storeMu.Unlock()
	if !abort {
		return
	}
	if jobsErr != nil {
		fmt.Fprintln(os.Stderr, "ikesu jobs left by the previous server:", jobsErr)
		return
	}
	s.abortJobs(st, leftover)
}

// storeStartup lists the startup work that an unopened database left undone.
type storeStartup struct {
	ledger    bool // saved session records were not read
	jobs      bool // mail and decision state was not read
	abortJobs bool // jobs left by the previous server were not ended
}

func (s *Server) deferStoreStartup(change func(*storeStartup)) {
	s.storeMu.Lock()
	defer s.storeMu.Unlock()
	change(&s.storeStartup)
}

// finishStoreStartup runs on the app loop.
func (s *Server) finishStoreStartup(store *dispatch.Store) {
	s.migrateLegacyPaneGenerations()
	s.flushAllMail()
	s.initDecisionHub()
	s.syncDecisionAttention()
	if err := s.expireDecisions(store); err != nil {
		s.app.SetConfigWarning(err.Error())
	}
	s.restoreLateCodexQuestions()
}

// resumeLedger reads the records startup could not, then repeats the writes
// that failed while the database was closed.
func (s *Server) resumeLedger(store *dispatch.Store, load bool) {
	if load {
		s.readLedger(store)
	}
	s.ledgerMu.Lock()
	missed := s.ledgerMissed
	s.ledgerMissed = nil
	var again []ledgerWrite
	for pid, w := range missed {
		if s.ledgerVersion[pid] == w.generation {
			again = append(again, w)
		}
	}
	s.ledgerMu.Unlock()
	for _, w := range again {
		s.enqueueLedger(w)
	}
}

// awaitLedgerStore waits while another process holds the database locked,
// like a locked write does, until ctx ends. Any other error returns at once:
// it can last, and a waiting write would hold up a live handoff.
func (s *Server) awaitLedgerStore(ctx context.Context) error {
	for {
		_, err := s.db()
		if err == nil || !errors.Is(err, sqlite3.BUSY) || ctx.Err() != nil {
			return err
		}
		timer := time.NewTimer(storeRetryInitial)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
		}
	}
}

func (s *Server) reportStoreOpen(message, kind string) {
	fmt.Fprintln(os.Stderr, "ikesu:", message)
	if app := s.app; app != nil {
		s.enqueueAppCleanup(func() { app.ShowToast("database", message, kind, -1) })
	}
}

// closeStore ends the retries and closes the database. Nothing opens it again.
func (s *Server) closeStore() {
	s.storeMu.Lock()
	defer s.storeMu.Unlock()
	if s.storeStop != nil && !s.storeClosed {
		close(s.storeStop)
	}
	s.storeClosed = true
	if s.store != nil {
		s.store.Close()
	}
}
