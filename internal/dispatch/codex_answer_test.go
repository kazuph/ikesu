package dispatch

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
)

func TestCodexAnswerMailSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	params := decisionParams()
	params.Kind = "agent_prompt"
	params.Origin = &api.DecisionOrigin{Reason: "screen_prompt", Agent: "codex", PaneID: "p3"}
	d, err := store.CreateScreenDecision(params, time.Now(), "p3", `["original","call","question"]`)
	if err != nil {
		t.Fatal(err)
	}
	sessionID, err := store.CodexQuestionSession(d.DecisionID)
	if err != nil || sessionID != "original" {
		t.Fatal(sessionID, err)
	}
	a := api.DecisionAnswerParams{DecisionID: d.DecisionID, OptionID: &params.Options[0].ID}
	if _, err = store.QueueCodexAnswer(d.DecisionID, &a, time.Now(), sessionID, "g", "answer"); err != nil {
		t.Fatal(err)
	}
	store.Close()
	store, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	got, err := store.Decision(d.DecisionID)
	if err != nil || got.Status != "answered" || got.Delivery == nil || got.Delivery.Status != "pending" {
		t.Fatal(got, err)
	}
	msgs, err := store.PendingForAgentCreationOrder("p3")
	if err != nil || len(msgs) != 1 || msgs[0].CodexSession != "original" || msgs[0].PaneGeneration != "g" {
		t.Fatal(msgs, err)
	}
	if _, err = store.QueueCodexAnswer(d.DecisionID, nil, time.Now(), sessionID, "g", "again"); err == nil {
		t.Fatal("duplicate recovery")
	}
	if ok, err := store.MarkMessageDelivered(msgs[0].ID); err != nil || !ok {
		t.Fatal(ok, err)
	}
	answered, err := store.Decisions("answered")
	if err != nil || len(answered) != 1 || answered[0].Delivery == nil || answered[0].Delivery.Status != "delivered" {
		t.Fatal(answered, err)
	}
	hist, err := store.History(DefaultRoom, nil, 10)
	if err != nil || len(hist) != 1 {
		t.Fatal(hist, err)
	}
}
