package dispatch

import (
	"maps"
	"path/filepath"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
)

// A watch needs the record of a decision only while it is pending, or when its
// answer has a delivery. The others stay in the store, and are named by status.
func TestBriefDecisionsReadOnlyTheRecordsInUse(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "ledger.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	yes, now := "yes", time.Now()
	create := func() string {
		t.Helper()
		d, err := s.CreateDecision(decisionParams(), now)
		if err != nil {
			t.Fatal(err)
		}
		return d.DecisionID
	}
	answered, cancelled, pending := create(), create(), create()
	if _, err := s.AnswerDecision(api.DecisionAnswerParams{DecisionID: answered, OptionID: &yes}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CancelDecision(cancelled, now); err != nil {
		t.Fatal(err)
	}
	p := decisionParams()
	p.Kind, p.Origin = "agent_prompt", &api.DecisionOrigin{Reason: "screen_prompt", Agent: "codex", PaneID: "p3"}
	mailed, err := s.CreateScreenDecision(p, now, "p3", `["session","call","question"]`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.QueueCodexAnswer(mailed.DecisionID, &api.DecisionAnswerParams{DecisionID: mailed.DecisionID, OptionID: &yes}, now, "session", "g", "answer"); err != nil {
		t.Fatal(err)
	}

	decoded := 0
	decodeDecision = func(row decisionRow) (api.Decision, error) { decoded++; return row.decode() }
	defer func() { decodeDecision = decisionRow.decode }()
	list, resolved, err := s.BriefDecisions(nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{answered: "answered", cancelled: "cancelled"}; !maps.Equal(resolved, want) {
		t.Errorf("resolved %v, want %v", resolved, want)
	}
	got := map[string]api.Decision{}
	for _, d := range list {
		got[d.DecisionID] = d
	}
	if len(list) != 2 || decoded != 2 || got[pending].Title == "" || got[mailed.DecisionID].Delivery == nil {
		t.Errorf("read %d records: %+v", decoded, list)
	}
	if d, err := s.Decision(answered); err != nil || d.Title == "" || d.Answer == nil {
		t.Errorf("the record left out is not kept: %+v %v", d, err)
	}
}
