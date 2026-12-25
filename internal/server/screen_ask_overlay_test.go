package server

import (
	"encoding/json"
	"testing"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/teststate"
)

// 入力待ちの Claude が、番号付きの確認項目で終わる報告を表示している画面。
const idleReportWithNumberedList = `⏺ できた物を作りました。

  確認していただきたい事

  1. 台本の調子は、このまま絵に進んでよいですか。
  2. 上の時刻の読みに違和感はありませんか。
  3. 曲が大きすぎて声の邪魔になっていませんか。

✻ Cooked for 1m 54s

────────────────────────────────────────────────────────────────────────────────
❯ 
────────────────────────────────────────────────────────────────────────────────
  ? for shortcuts
`

// ikesu ask の返事待ちでペインに注意の印が付いただけでは、画面の番号付きの文を
// 選択メニューとして取り込まない。
func TestAskAttentionDoesNotReadNumberedReportAsPrompt(t *testing.T) {
	teststate.Lock(t)
	s, p, _ := screenTerminal(t, "claude-single", "claude")
	s.app.Do(func() { s.app.SetReported(1, "claude", "idle") })
	paintScreen(p, idleReportWithNumberedList)
	scanScreen(s)
	scanScreen(s)
	var askID string
	s.app.Do(func() {
		if s.screenPrompts.watches[1] != nil {
			t.Fatal("idle report was read as a prompt before any ask")
		}
		resp := s.decisionRequest(&api.Request{ID: "create", Method: api.MethodDecisionCreate, Params: api.MarshalParams(api.DecisionCreateParams{Kind: "ask", Title: "確認をお願いします", Origin: &api.DecisionOrigin{PaneID: "p1"}, Options: []api.DecisionOption{{ID: "ok", Label: "これでよい", Role: "other"}}})})
		if resp.Err != nil {
			t.Fatal(resp.Err)
		}
		var result api.DecisionResult
		if err := json.Unmarshal(resp.Result, &result); err != nil {
			t.Fatal(err)
		}
		askID = result.Decision.DecisionID
		if s.app.PaneStatusKey(1) != "blocked" {
			t.Fatal("ask did not mark the pane")
		}
	})
	scanScreen(s)
	scanScreen(s)
	all, err := s.store.Decisions("")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range all {
		if d.Origin != nil && d.Origin.Reason == "screen_prompt" {
			t.Fatalf("numbered report became a second decision: kind=%s title=%q options=%d", d.Kind, d.Title, len(d.Options))
		}
	}
	if len(all) != 1 || all[0].DecisionID != askID || askID == "" {
		t.Fatalf("decisions = %d, want only the ask %q", len(all), askID)
	}
}

// 質問に答えた直後は、画面を読んだ時刻の都合で「質問が出ている」という古い観測が残る事がある。
// その間に番号付きの報告が出ても、入力欄が見えている画面からは判断待ちを作らない。
func TestIdleReportIsNotReadWhileThePaneStillCountsAsBlocked(t *testing.T) {
	teststate.Lock(t)
	s, p, _ := screenTerminal(t, "claude-single", "claude")
	paintScreen(p, idleReportWithNumberedList)
	scanScreen(s)
	scanScreen(s)
	s.app.Do(func() {
		if got := s.app.PaneAgentStatusKey(1); got != "blocked" {
			t.Errorf("pane status = %q, want blocked", got)
		}
		if s.screenPrompts.watches[1] != nil {
			t.Error("an idle report was read as a prompt")
		}
	})
}
