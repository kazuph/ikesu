package dispatch

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
)

// The app loop takes the store's lock to start a job. A list of every decision
// takes seconds, so it is read in batches and decoded with the lock free.
func TestDecisionListIsDecodedUnlocked(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "ledger.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const count = 2*decisionBatch + 1
	var want []string
	for n := range count {
		d, err := s.CreateDecision(decisionParams(), time.UnixMilli(int64(n)))
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, d.DecisionID)
	}
	decoded, locked := 0, 0
	decodeDecision = func(row decisionRow) (api.Decision, error) {
		if decoded++; decoded == 1 { // read already, so the last batch alone sees it
			for _, id := range []string{want[0], want[count-1]} {
				if _, err := s.resolveDecision(id, "cancelled", nil, time.Now()); err != nil {
					t.Error(err)
				}
			}
		}
		if s.mu.TryLock() {
			s.mu.Unlock()
		} else {
			locked++
		}
		return row.decode()
	}
	defer func() { decodeDecision = decisionRow.decode }()
	list, err := s.Decisions("")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range list {
		got = append(got, d.DecisionID)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("listed %d of %d decisions, or in another order", len(got), count)
	}
	if list[0].Status != "pending" || list[count-1].Status != "cancelled" {
		t.Fatalf("first %s, last %s", list[0].Status, list[count-1].Status)
	}
	if decoded != count || locked != 0 {
		t.Fatalf("decoded %d decisions, %d of them with the store locked", decoded, locked)
	}
}
