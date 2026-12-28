package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/charmbracelet/x/vt"
	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/runtime"
	"github.com/kazuph/ikesu/internal/screenprompt"
	"github.com/kazuph/ikesu/internal/session"
	"github.com/kazuph/ikesu/internal/teststate"
	"github.com/kazuph/ikesu/internal/tui"
)

func screenAgyTerminalWithPresence(t *testing.T, cols, rows int, home, sessionID string) (*Server, *runtime.Pane, string) {
	t.Helper()
	s := newTestServer(t, "screen-agy")
	teststate.Setenv(t, "SHELL", "/bin/sh")
	dir := t.TempDir()
	capture := filepath.Join(dir, "keys")
	presenceDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
	if err := os.MkdirAll(presenceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(presenceDir, sessionID+".lock")
	if err := os.WriteFile(lockPath, []byte("lock"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("stty raw -echo; printf READY; exec 9<%q; exec %q > %q", lockPath, agentLink(t, "agy", "/bin/cat"), capture)
	p, err := s.sup.SpawnWith(1, dir, cols, rows, []string{"HOME=" + home}, []string{agentLink(t, "agy", "/bin/sh"), "-c", script})
	if err != nil {
		t.Fatal(err)
	}
	p.SetAgent("agy")
	s.app.SetReported(1, "agy", "blocked")
	s.initDecisionHub()
	s.app.SetQuitHook(s.stopDecisions)
	done := make(chan struct{})
	go func() { defer close(done); s.app.Run() }()
	t.Cleanup(func() {
		s.app.Stop()
		<-done
		s.sup.KillAll()
		select {
		case <-p.Exited():
		case <-time.After(5 * time.Second):
		}
		if s.store != nil {
			_ = s.store.Close()
		}
	})
	waitPromptCondition(t, func() bool { return strings.Contains(p.ScreenText(), "READY") })
	waitForegroundAgent(t, p, "agy")
	return s, p, capture
}

func writeServerAgyTranscript(t *testing.T, home, sessionID string, lines []string) {
	t.Helper()
	dir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", sessionID, ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "transcript_full.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func agyTranscriptAskJSON(t *testing.T, step int, questions []map[string]any) string {
	t.Helper()
	return agyTranscriptAskJSONAt(t, step, time.Time{}, questions)
}

func agyTranscriptAskJSONAt(t *testing.T, step int, createdAt time.Time, questions []map[string]any) string {
	t.Helper()
	payload := map[string]any{
		"step_index": step,
		"source":     "MODEL",
		"type":       "PLANNER_RESPONSE",
		"status":     "DONE",
		"tool_calls": []map[string]any{
			{"name": "ask_question", "args": map[string]any{"questions": questions}},
		},
	}
	if !createdAt.IsZero() {
		payload["created_at"] = createdAt.UTC().Format(time.RFC3339Nano)
	}
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestReadAgyTranscriptRecoversClippedTallQuestion(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	id := "00000000-0000-4000-8000-000000000003"
	fullQuestion := strings.Join([]string{
		"見本キャラショート動画の確認リンクと動画直リンク（HTTP 200 / Range 206 確認済み）です。内容を見て、この見本を表示してよいか選んでください。",
		"",
		"【動画直リンク・確認ページ】",
		"・動画直リンク（MP4）：https://mac-3.tail00000.ts.net:8891/samplech-x01/output.mp4",
		"・ローカル動画ファイル：/tmp/samplech-x01/output.mp4",
		"",
		"【公開設定】",
		"・子ども向け：いいえ",
		"",
		"【題名（全文）】",
		"Sampleの資料アプリが自動で図解に！？Sample Notebook × Demo Banana 3を実機検証なのだ",
	}, "\n")

	writeServerAgyTranscript(t, home, id, []string{
		agyTranscriptAskJSON(t, 711, []map[string]any{
			{
				"question": fullQuestion,
				"options": []string{
					"(Recommended) この内容で見本キャラ動画を見本として表示する",
					"修正したい点があるので公開を止める（修正内容をチャットで伝える）",
				},
				"is_multi_select": false,
			},
		}),
	})

	// Simulate the clipped 54-row agy viewport where Question 1/1: and the top URLs scrolled off.
	clippedScreen := []string{
		"・子ども向け：いいえ",
		"",
		"【題名（全文）】",
		"Sampleの資料アプリが自動で図解に！？Sample Notebook × Demo Banana 3を実機検証なのだ",
		"",
		"> 1. (Recommended) この内容で見本キャラ動画を見本として表示する",
		"  2. 修正したい点があるので公開を止める（修正内容をチャットで伝える）",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                          auto · Gemini 4 Neon · medium",
		"Gemini 5h 26% (1h22m) · wk 41% (5d19h)",
	}
	parsed := screenprompt.Parse("agy", clippedScreen)
	if parsed == nil || !parsed.AgyQuestion || !parsed.Truncated {
		t.Fatalf("expected clipped agy prompt, got %+v", parsed)
	}
	if !strings.HasPrefix(parsed.Params.Title, screenprompt.TruncatedNotice) {
		t.Fatalf("expected TruncatedNotice before recovery, got %q", parsed.Params.Title)
	}

	identity, params, ok := readAgyTranscript(home, id, parsed, nil)
	if !ok || identity == "" {
		t.Fatalf("readAgyTranscript failed to recover clipped question")
	}
	if strings.Contains(params.Title, screenprompt.TruncatedNotice) {
		t.Fatalf("recovered Title still contains TruncatedNotice: %q", params.Title)
	}
	if !strings.HasPrefix(params.Title, "見本キャラショート動画の確認リンク") {
		t.Fatalf("unexpected recovered Title: %q", params.Title)
	}
	if params.Body == nil || !strings.Contains(*params.Body, "/tmp/samplech-x01/output.mp4") || !strings.Contains(*params.Body, "https://mac-3.tail00000.ts.net:8891/samplech-x01/output.mp4") {
		t.Fatalf("recovered Body missing full header/links: %v", params.Body)
	}
	if params.QuestionLabel == nil || *params.QuestionLabel != "Question 1/1" {
		t.Fatalf("unexpected QuestionLabel: %v", params.QuestionLabel)
	}
}

func TestReadAgyTranscriptDisambiguatesMultiQuestionAndRejectsMismatch(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	id := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	writeServerAgyTranscript(t, home, id, []string{
		agyTranscriptAskJSON(t, 42, []map[string]any{
			{
				"question":        "1問目の冒頭背景。\n\n共通の末尾文です。",
				"options":         []string{"はい", "いいえ"},
				"is_multi_select": false,
			},
			{
				"question":        "2問目の冒頭背景。\n\n共通の末尾文です。",
				"options":         []string{"はい", "いいえ"},
				"is_multi_select": false,
			},
		}),
	})

	// Non-final clipped screen ("→ Next") must match question 1/2 only.
	q1Screen := []string{
		"共通の末尾文です。",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
		"esc to cancel                          auto · Gemini 4 Neon · medium",
		"Gemini 5h 26% (1h22m) · wk 41% (5d19h)",
	}
	p1 := screenprompt.Parse("agy", q1Screen)
	_, params1, ok := readAgyTranscript(home, id, p1, nil)
	if !ok || !strings.Contains(params1.Title, "1問目の冒頭背景") || params1.QuestionLabel == nil || *params1.QuestionLabel != "Question 1/2" {
		t.Fatalf("expected Q1/2 recovery, got ok=%v title=%q label=%v", ok, params1.Title, params1.QuestionLabel)
	}

	// Final clipped screen ("enter Submit All") must match question 2/2 only.
	q2Screen := []string{
		"共通の末尾文です。",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · ← Prev · enter Submit All · esc Skip",
		"esc to cancel                          auto · Gemini 4 Neon · medium",
		"Gemini 5h 26% (1h22m) · wk 41% (5d19h)",
	}
	p2 := screenprompt.Parse("agy", q2Screen)
	_, params2, ok := readAgyTranscript(home, id, p2, nil)
	if !ok || !strings.Contains(params2.Title, "2問目の冒頭背景") || params2.QuestionLabel == nil || *params2.QuestionLabel != "Question 2/2" {
		t.Fatalf("expected Q2/2 recovery, got ok=%v title=%q label=%v", ok, params2.Title, params2.QuestionLabel)
	}

	// Different options must NOT match.
	badScreen := []string{
		"共通の末尾文です。",
		"",
		"> 1. 全く別の選択肢",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                          auto · Gemini 4 Neon · medium",
		"Gemini 5h 26% (1h22m) · wk 41% (5d19h)",
	}
	pBad := screenprompt.Parse("agy", badScreen)
	if _, _, ok := readAgyTranscript(home, id, pBad, nil); ok {
		t.Fatal("mismatched options must not match transcript")
	}
}

func TestServerScanRecoversFullAgyQuestionFromTranscript(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "99999999-8888-7777-6666-555555555555"
	fullQuestion := "動画とHTMLの確認をお願いします。先頭の背景説明と確認用のリンクをここに並べています。\n\n動画: /tmp/demo-video.mp4\n確認ページ: https://example.com/check.html\n\n最後の段落だけ画面に残っています。"
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSON(t, 12, []map[string]any{
			{
				"question":        fullQuestion,
				"options":         []string{"公開する", "止める"},
				"is_multi_select": false,
			},
		}),
	})

	s, p, _ := screenAgyTerminalWithPresence(t, 160, 60, home, sessionID)
	s.app.Do(func() {
		s.app.SetReported(1, "agy", "blocked")
		s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessionID, Source: "observed:file"})
	})
	paintScreen(p, strings.Join([]string{
		"最後の段落だけ画面に残っています。",
		"",
		"> 1. 公開する",
		"  2. 止める",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                          auto · Gemini 4 Neon · medium",
		"Gemini 5h 26% (1h22m) · wk 41% (5d19h)",
	}, "\n"))

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	// First scan kicks off async read; wait briefly and scan again to consume result.
	scanScreen(s)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		all, err := store.Decisions("pending")
		if err != nil {
			t.Fatal(err)
		}
		if len(all) == 1 {
			d := all[0]
			if strings.Contains(d.Title, screenprompt.TruncatedNotice) {
				t.Fatalf("decision Title still has TruncatedNotice: %q", d.Title)
			}
			if d.Title != "動画とHTMLの確認をお願いします。先頭の背景説明と確認用のリンクをここに並べています。" {
				t.Fatalf("decision Title = %q, want first paragraph", d.Title)
			}
			if d.Body == nil || !strings.Contains(*d.Body, "/tmp/demo-video.mp4") {
				t.Fatalf("decision Body = %v, want full text with video path", d.Body)
			}
			// Subsequent scans must reuse the same single decision without duplicates.
			scanScreen(s)
			again, err := store.Decisions("pending")
			if err != nil || len(again) != 1 || again[0].DecisionID != d.DecisionID {
				t.Fatalf("expected single reused decision, got %d (%v)", len(again), err)
			}
			return
		}
		time.Sleep(15 * time.Millisecond)
		scanScreen(s)
	}
	t.Fatal("timed out waiting for recovered agy decision")
}

func TestServerScanUpgradesExistingClippedAgyDecisionInPlace(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "12345678-1234-1234-1234-1234567890ab"
	fullQuestion := "背景の全文です。ここは画面の高さからはみ出して先頭が消えていた確認事項の説明になります。\n\n確認URL: https://example.com/preview.html\n\n末尾だけ画面に残っています。"

	s, p, _ := screenAgyTerminalWithPresence(t, 160, 60, home, sessionID)
	s.app.Do(func() {
		s.app.SetReported(1, "agy", "blocked")
	})
	paintScreen(p, strings.Join([]string{
		"末尾だけ画面に残っています。",
		"",
		"> 1. 進める",
		"  2. 止める",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                          auto · Gemini 4 Neon · medium",
		"Gemini 5h 26% (1h22m) · wk 41% (5d19h)",
	}, "\n"))

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	// Without an agy session record, scan creates the clipped fallback decision immediately.
	scanScreen(s)
	all, err := store.Decisions("pending")
	if err != nil || len(all) != 1 {
		t.Fatalf("expected 1 clipped decision, got %d (%v)", len(all), err)
	}
	origID := all[0].DecisionID
	if !strings.Contains(all[0].Title, screenprompt.TruncatedNotice) {
		t.Fatalf("expected initial clipped decision to contain TruncatedNotice, got %q", all[0].Title)
	}

	// Once the session ID and transcript become available, the same decision upgrades in place.
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSON(t, 5, []map[string]any{
			{
				"question":        fullQuestion,
				"options":         []string{"進める", "止める"},
				"is_multi_select": false,
			},
		}),
	})
	s.app.Do(func() {
		s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessionID, Source: "observed:file"})
	})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		scanScreen(s)
		d, err := store.Decision(origID)
		if err != nil {
			t.Fatal(err)
		}
		if d.Title == "背景の全文です。ここは画面の高さからはみ出して先頭が消えていた確認事項の説明になります。" && d.Body != nil && strings.Contains(*d.Body, "https://example.com/preview.html") {
			if identity, err := store.ScreenQuestionIdentity(origID); err != nil || identity == "" {
				t.Fatalf("expected upgraded decision to be bound in screen_questions, got identity=%q err=%v", identity, err)
			}
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("timed out waiting for in-place upgrade of clipped agy decision")
}

// Reproduces the 14-row narrow pane incident: long question body scrolls completely
// off screen (0 visible body lines) while queued messages replace "esc to cancel".
// Must recover full title/body/options from pending transcript and deliver answer.
func TestServerScanRecoversBodylessNarrowAgyPromptAndDeliversAnswer(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "33333333-4444-4555-8666-777777777777"
	fullQuestion := "狭いペイン（14行）で長文質問を出した時の再現テストです。\n\n確認ファイル: /tmp/sample-check.mp4\n\n推奨案を選んでよいか確認してください。"
	opts := []string{
		"(Recommended) この内容で進める",
		"修正を入れてから再確認する",
		"まだ保留する",
	}
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSON(t, 42, []map[string]any{
			{
				"question":        fullQuestion,
				"options":         opts,
				"is_multi_select": false,
			},
		}),
	})

	s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sessionID)
	s.app.Do(func() {
		s.app.SetReported(1, "agy", "blocked")
		s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessionID, Source: "observed:file"})
	})
	// 0 lines of question body remain above option 1, and queued-messages hint replaces esc to cancel.
	paintScreen(p, strings.Join([]string{
		"● Ran (echo previous-command)",
		"",
		"> 1. (Recommended) この内容で進める",
		"  2. 修正を入れてから再確認する",
		"  3. まだ保留する",
		"  4. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"  Press up to edit queued messages    auto · Gemini Neon · high",
		"Gemini 5h 39% (2h35m) · wk 50% (1h21m) │ Claude/GPT 5h 0% · wk 0%",
	}, "\n"))

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	var decision api.Decision
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		scanScreen(s)
		all, err := store.Decisions("pending")
		if err != nil {
			t.Fatal(err)
		}
		if len(all) == 1 {
			d := all[0]
			if d.Title != "狭いペイン（14行）で長文質問を出した時の再現テストです。" {
				t.Fatalf("unexpected Title: %q", d.Title)
			}
			if d.Body == nil || !strings.Contains(*d.Body, "/tmp/sample-check.mp4") {
				t.Fatalf("missing recovered Body: %v", d.Body)
			}
			if len(d.Options) != 3 || d.Options[0].Label != opts[0] || d.Options[2].Label != opts[2] {
				t.Fatalf("unexpected Options: %+v", d.Options)
			}
			decision = d
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if decision.DecisionID == "" {
		t.Fatal("timed out waiting for bodyless narrow agy decision")
	}

	// Answer option 1 (already selected at Cursor=0) and verify Enter ("\r") is delivered.
	ans := answerScreen(s, decision, "1", nil)
	if ans.Err != nil {
		t.Fatalf("answer failed: %+v", ans.Err)
	}
	waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
}

// A bodyless/top-clipped agy candidate MUST fail closed (create no decision) when
// no matching pending transcript exists, and when cursor is off-screen it must
// refuse answering rather than guessing arrow/Enter keys.
func TestServerScanBodylessAgyFailClosedWithoutTranscriptAndOffscreenCursor(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "44444444-5555-4666-8777-888888888888"

	s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sessionID)
	s.app.Do(func() {
		s.app.SetReported(1, "agy", "blocked")
		s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessionID, Source: "observed:file"})
	})
	paintScreen(p, strings.Join([]string{
		"> 1. 案A",
		"  2. 案B",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n"))

	// Without transcript, no decision may be created.
	for range 5 {
		scanScreen(s)
		time.Sleep(20 * time.Millisecond)
	}
	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	all, err := store.Decisions("pending")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 0 {
		t.Fatalf("bodyless agy prompt without transcript created %d decision(s)", len(all))
	}

	// Now write a pending transcript, but paint a top-clipped screen where option 1
	// (and the cursor) scrolled off the top edge. Decision is recovered with full
	// options, yet answering must fail closed with screen_prompt_unsupported because
	// cursor position is unknown.
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSON(t, 50, []map[string]any{
			{
				"question":        "1番が上に切れた極狭ペインの質問です。",
				"options":         []string{"案A", "案B", "案C"},
				"is_multi_select": false,
			},
		}),
	})
	paintScreen(p, strings.Join([]string{
		"  2. 案B",
		"  3. 案C",
		"  4. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n"))

	var decision api.Decision
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		scanScreen(s)
		all, err := store.Decisions("pending")
		if err != nil {
			t.Fatal(err)
		}
		if len(all) == 1 {
			decision = all[0]
			if len(all[0].Options) != 3 || all[0].Options[0].Label != "案A" {
				t.Fatalf("recovered options incomplete: %+v", all[0].Options)
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if decision.DecisionID == "" {
		t.Fatal("timed out waiting for top-clipped agy decision")
	}

	ans := answerScreen(s, decision, "1", nil)
	if ans.Err == nil || ans.Err.Code != "screen_prompt_unsupported" {
		t.Fatalf("expected screen_prompt_unsupported for off-screen cursor, got %+v", ans.Err)
	}
	if got := readTestInput(t, written); got != "" {
		t.Fatalf("must not write any bytes when cursor is unknown, wrote %q", got)
	}
}

// Verifies that navigating up to a previously scrolled-off option (which changes
// the visible option subset and raw screen signature) succeeds when transcript
// identity stays unchanged, and aborts before Enter if the transcript transitions
// to a different question with identical visible options.
func TestAgyTranscriptNavigationScrollAndIdentityChangeBeforeSubmit(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "66666666-7777-4888-8999-aaaaaaaaaaaa"

	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSON(t, 60, []map[string]any{
			{
				"question":        "スクロール追従テストの質問です。",
				"options":         []string{"案A", "案B", "案C"},
				"is_multi_select": false,
			},
		}),
	})

	s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sessionID)
	s.app.Do(func() {
		s.app.SetReported(1, "agy", "blocked")
		s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessionID, Source: "observed:file"})
	})
	// Initially option 1 is scrolled off above top and cursor is on option 2.
	paintScreen(p, strings.Join([]string{
		"> 2. 案B",
		"  3. 案C",
		"  4. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n"))

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	var decision api.Decision
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		scanScreen(s)
		all, err := store.Decisions("pending")
		if err != nil {
			t.Fatal(err)
		}
		if len(all) == 1 {
			decision = all[0]
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if decision.DecisionID == "" {
		t.Fatal("timed out waiting for scrolled agy decision")
	}

	// Answer option 1: ikesu sends Up arrow; simulate agy scrolling option 1 into view.
	done1 := make(chan api.Response, 1)
	go func() { done1 <- answerScreen(s, decision, "1", nil) }()
	waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\x1b[A" })
	paintScreen(p, strings.Join([]string{
		"> 1. 案A",
		"  2. 案B",
		"  3. 案C",
		"  4. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n"))
	select {
	case ans := <-done1:
		if ans.Err != nil {
			t.Fatalf("answer option 1 failed: %+v", ans.Err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for option 1 delivery")
	}
	waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\x1b[A\r" })

	// Now verify abort before Enter when a different step_index with identical visible
	// options replaces the transcript mid-navigation.
	sessionID2 := "77777777-8888-4999-8aaa-bbbbbbbbbbbb"
	writeServerAgyTranscript(t, home, sessionID2, []string{
		agyTranscriptAskJSON(t, 70, []map[string]any{
			{
				"question":        "元の質問です。",
				"options":         []string{"はい", "いいえ"},
				"is_multi_select": false,
			},
		}),
	})
	s2, p2, written2 := screenAgyTerminalWithPresence(t, 120, 14, home, sessionID2)
	s2.app.Do(func() {
		s2.app.SetReported(1, "agy", "blocked")
		s2.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessionID2, Source: "observed:file"})
	})
	paintScreen(p2, strings.Join([]string{
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n"))
	store2, err := s2.db()
	if err != nil {
		t.Fatal(err)
	}
	var d2 api.Decision
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		scanScreen(s2)
		all, err := store2.Decisions("pending")
		if err != nil {
			t.Fatal(err)
		}
		if len(all) == 1 {
			d2 = all[0]
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if d2.DecisionID == "" {
		t.Fatal("timed out waiting for d2")
	}
	// Request option 2 (needs Down arrow), then replace transcript with step 72 before Enter.
	done2 := make(chan api.Response, 1)
	go func() { done2 <- answerScreen(s2, d2, "2", nil) }()
	waitPromptCondition(t, func() bool { return readTestInput(t, written2) == "\x1b[B" })
	writeServerAgyTranscript(t, home, sessionID2, []string{
		agyTranscriptAskJSON(t, 70, []map[string]any{
			{"question": "元の質問です。", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
		`{"step_index":71,"source":"MODEL","type":"GENERIC","status":"DONE","content":"A1: skip"}`,
		agyTranscriptAskJSON(t, 72, []map[string]any{
			{"question": "全く別の新しい質問です。", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})
	paintScreen(p2, strings.Join([]string{
		"  1. はい",
		"> 2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n"))
	select {
	case <-done2:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for d2 answer abort")
	}
	waitPromptCondition(t, func() bool {
		var done bool
		var derr error
		s2.app.Do(func() {
			if w := s2.screenPrompts.watches[1]; w != nil {
				done, derr = w.deliveryFinished, w.deliveryErr
			}
		})
		return done && derr != nil
	})
	if got := readTestInput(t, written2); got != "\x1b[B" {
		t.Fatalf("must abort before Enter when transcript identity changed, wrote %q", got)
	}
}

// Verifies that live agy presence takes precedence over a stale stored
// SessionRecord during answer verification so switching conversations inside
// the pane cannot deliver an answer to a different conversation with matching
// visible options.
func TestVerifyAgyTranscriptPrefersLivePresenceOverStaleRecord(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	oldSession := "88888888-1111-4222-8333-444444444444"
	liveSession := "99999999-1111-4222-8333-555555555555"

	writeServerAgyTranscript(t, home, oldSession, []string{
		agyTranscriptAskJSON(t, 10, []map[string]any{
			{"question": "旧会話の質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})
	writeServerAgyTranscript(t, home, liveSession, []string{
		agyTranscriptAskJSON(t, 10, []map[string]any{
			{"question": "新会話の別質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})

	s := newTestServer(t, "agy-live-presence-override")
	s.mailCh = make(chan mailWrite, 4)
	s.mailInFlight = map[int64]bool{}
	s.jobInFlight = map[string]bool{}
	p, _ := spawnAgyMailTestPaneWithPresence(t, s, 14, home, liveSession)
	defer s.sup.KillAll()

	// Stored session record still points to oldSession while the live agy process
	// holds presence/<liveSession>.lock.
	s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: oldSession, Source: "observed:file"})
	appDone := make(chan struct{})
	go func() { s.app.Run(); close(appDone) }()
	defer func() { s.app.Stop(); <-appDone }()

	cand := screenprompt.ParseAgyTranscriptCandidate([]string{
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	})
	if cand == nil {
		t.Fatal("expected transcript candidate")
	}
	oldIDBytes, err := json.Marshal([]any{"agy", oldSession, 10, 1})
	if err != nil {
		t.Fatal(err)
	}
	liveIDBytes, err := json.Marshal([]any{"agy", liveSession, 10, 1})
	if err != nil {
		t.Fatal(err)
	}
	if s.verifyAgyTranscriptLive(1, cand, string(oldIDBytes)) {
		t.Fatal("verifyAgyTranscriptLive accepted stale oldSession despite liveSession presence lock")
	}
	if !s.verifyAgyTranscriptLive(1, cand, string(liveIDBytes)) {
		t.Fatal("verifyAgyTranscriptLive rejected matching liveSession presence lock")
	}
	// Also confirm direct resolution returns liveSession, not stale oldSession.
	_, resolved, ok := resolveAgyLiveHomeAndSession(p)
	if !ok || resolved != liveSession {
		t.Fatalf("resolveAgyLiveHomeAndSession = (%q, %v), want live (%q, true)", resolved, ok, liveSession)
	}
}

// Verifies P1-5: in a real 14-row PTY where "> 1. 案A" scrolled into scrollback
// history and only "  2. 案B /   3. 案C /   4. Write-in..." remain on the 14
// visible rows (no visible cursor), the decision is recovered from transcript
// but answering fails closed with screen_prompt_unsupported and 0 bytes written.
func TestAgy14RowHistoryCursorNotUsedForOffscreenViewport(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "a1111111-2222-4333-8444-555555555555"
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSON(t, 80, []map[string]any{
			{
				"question":        "14行ペインで1番のカーソル行だけ履歴へ流れた質問です。",
				"options":         []string{"案A", "案B", "案C"},
				"is_multi_select": false,
			},
		}),
	})

	s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sessionID)
	// Write >14 lines without clearing so "> 1. 案A" scrolls into history above
	// the 14-row viewport while lines 2..4 + footer fill the visible 14 rows.
	stream := strings.Join([]string{
		"Question 1/1: 14行ペインで1番のカーソル行だけ履歴へ流れた質問です。",
		"",
		"> 1. 案A",
		"  2. 案B",
		"  3. 案C",
		"  4. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
		"Gemini 5h 39% (2h35m) · wk 50% (1h21m)",
		"",
		"",
		"",
		"",
		"",
		"",
		"",
	}, "\r\n")
	// First push "> 1. 案A" into scrollback, then draw the visible 14 rows starting at "  2. 案B".
	p.WithEmu(func(e *vt.Emulator) {
		_, _ = e.Write([]byte("\x1b[2J\x1b[H" + stream))
		// Overwrite the visible 14 rows without erasing scrollback history.
		vis := strings.Join([]string{
			"  2. 案B",
			"  3. 案C",
			"  4. Write-in...",
			"",
			"  ↑/↓ Navigate · enter Select · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
			"Gemini 5h 39% (2h35m) · wk 50% (1h21m)",
		}, "\r\n")
		_, _ = e.Write([]byte("\x1b[H\x1b[J" + vis))
	})
	// Sanity-check that history actually still has "> 1. 案A" while visible does not.
	if !strings.Contains(strings.Join(p.DetectionLines(), "\n"), "> 1. 案A") {
		t.Fatal("test setup failed: scrollback does not contain '> 1. 案A'")
	}
	if strings.Contains(strings.Join(p.DetectionScreenLines(), "\n"), "> 1. 案A") {
		t.Fatal("test setup failed: visible screen unexpectedly contains '> 1. 案A'")
	}

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	var decision api.Decision
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		scanScreen(s)
		all, err := store.Decisions("pending")
		if err != nil {
			t.Fatal(err)
		}
		if len(all) == 1 {
			decision = all[0]
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if decision.DecisionID == "" {
		t.Fatal("timed out waiting for recovered 14-row agy decision")
	}

	ans := answerScreen(s, decision, "1", nil)
	if ans.Err == nil || ans.Err.Code != "screen_prompt_unsupported" {
		t.Fatalf("expected screen_prompt_unsupported when cursor is only in scrollback, got %+v", ans.Err)
	}
	if got := readTestInput(t, written); got != "" {
		t.Fatalf("must write 0 bytes when cursor is off-screen in scrollback, wrote %q", got)
	}
}

// Verifies P1-6: when two questions in the same ask_question step share the
// exact same options ("はい", "いいえ"):
// (1) Q1's "→ Next · enter Write-in" footer matches ONLY Question 1/2, never 2/2.
// (2) In Write-in editing mode, switching to Question 2/2 ("enter Submit All · esc Back"
//
//	or Question 2/2 header/body) is rejected by verifyAgyTranscriptEditLive.
func TestAgySameOptionsTwoQuestionsNextDetectionAndEditGuard(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "a2222222-3333-4444-8555-666666666666"
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSON(t, 90, []map[string]any{
			{"question": "第1問の固有本文です。", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			{"question": "第2問の固有本文です。", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})

	// (1) Clipped Q1 with "→ Next · enter Write-in" must match Question 1/2 only.
	q1WriteInHover := []string{
		"  1. はい",
		"  2. いいえ",
		"> 3. Write-in...",
		"",
		"  ↑/↓ Navigate · → Next · enter Write-in · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}
	candQ1 := screenprompt.ParseAgyTranscriptCandidate(q1WriteInHover)
	if candQ1 == nil || candQ1.Final {
		t.Fatalf("expected non-final Q1 candidate, got %+v", candQ1)
	}
	idQ1, paramsQ1, ok := readAgyTranscript(home, sessionID, candQ1, nil)
	if !ok || paramsQ1.QuestionLabel == nil || *paramsQ1.QuestionLabel != "Question 1/2" || !strings.Contains(paramsQ1.Title, "第1問") {
		t.Fatalf("Q1 Next+Write-in mis-matched: ok=%v label=%v title=%q", ok, paramsQ1.QuestionLabel, paramsQ1.Title)
	}

	// (2) Live Write-in edit verification must accept Q1 edit screen and reject Q2 edit screen.
	s, p, _ := screenAgyTerminalWithPresence(t, 120, 24, home, sessionID)
	q1Edit := screenprompt.Parse("agy", []string{
		"────────────────────────────────────────",
		"Question 1/2: 第1問の固有本文です。",
		"",
		"  1. はい",
		"  2. いいえ",
		"> 3. Write-in...",
		"",
		"Your answer:",
		"自由記述",
		"enter Submit · esc Back",
		"esc to cancel                         auto · Gemini Neon · high",
	})
	if q1Edit == nil || !q1Edit.TextOpen {
		t.Fatalf("expected Q1 edit prompt, got %+v", q1Edit)
	}
	if !s.verifyAgyTranscriptEditLiveForPane(1, p, q1Edit, idQ1) {
		t.Fatal("verifyAgyTranscriptEditLiveForPane rejected valid Q1 edit screen")
	}

	// Switch to Q2 edit screen ("Question 2/2" + "enter Submit All · esc Back"): must reject!
	q2Edit := screenprompt.Parse("agy", []string{
		"────────────────────────────────────────",
		"Question 2/2: 第2問の固有本文です。",
		"",
		"  1. はい",
		"  2. いいえ",
		"> 3. Write-in...",
		"",
		"Your answer:",
		"自由記述",
		"enter Submit All · esc Back",
		"esc to cancel                         auto · Gemini Neon · high",
	})
	if q2Edit == nil || !q2Edit.TextOpen || !q2Edit.IsEditorSubmitAll() {
		t.Fatalf("expected Q2 Submit All edit prompt, got %+v", q2Edit)
	}
	if s.verifyAgyTranscriptEditLiveForPane(1, p, q2Edit, idQ1) {
		t.Fatal("verifyAgyTranscriptEditLiveForPane accepted Q2 edit screen for Q1 identity")
	}

	// Even a clipped Q2 edit screen (header scrolled off, only "enter Submit All · esc Back"
	// visible) must reject Q1 identity because non-final Q1 cannot show Submit All.
	q2EditClipped := screenprompt.ParseAgyTranscriptCandidate([]string{
		"  1. はい",
		"  2. いいえ",
		"> 3. Write-in...",
		"",
		"Your answer:",
		"自由記述",
		"enter Submit All · esc Back",
		"esc to cancel                         auto · Gemini Neon · high",
	})
	if q2EditClipped == nil || !q2EditClipped.TextOpen || !q2EditClipped.IsEditorSubmitAll() {
		t.Fatalf("expected clipped Q2 Submit All edit candidate, got %+v", q2EditClipped)
	}
	if s.verifyAgyTranscriptEditLiveForPane(1, p, q2EditClipped, idQ1) {
		t.Fatal("verifyAgyTranscriptEditLiveForPane accepted clipped Submit All edit screen for non-final Q1")
	}

	// (3) P1-F: 3-question ask where BOTH Q1 and Q2 are non-final with identical
	// options ("はい", "いいえ"). When editing with clipped header/body (showing
	// only "enter Submit · esc Back"), both Q1 and Q2 match, so verification MUST
	// refuse as ambiguous (never assume Q1).
	sessionID3 := "a2222222-3333-4444-8555-777777777777"
	writeServerAgyTranscript(t, home, sessionID3, []string{
		agyTranscriptAskJSON(t, 95, []map[string]any{
			{"question": "3問中の第1問です。", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			{"question": "3問中の第2問です。", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			{"question": "3問中の第3問です。", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})
	s3, p3, _ := screenAgyTerminalWithPresence(t, 120, 24, home, sessionID3)
	q1Of3IDBytes, err := json.Marshal([]any{"agy", sessionID3, 95, 1})
	if err != nil {
		t.Fatal(err)
	}
	ambigClippedEdit := screenprompt.ParseAgyTranscriptCandidate([]string{
		"  1. はい",
		"  2. いいえ",
		"> 3. Write-in...",
		"",
		"Your answer:",
		"自由記述",
		"enter Submit · esc Back",
		"esc to cancel                         auto · Gemini Neon · high",
	})
	if ambigClippedEdit == nil || !ambigClippedEdit.TextOpen || ambigClippedEdit.IsEditorSubmitAll() {
		t.Fatalf("expected non-final clipped edit candidate, got %+v", ambigClippedEdit)
	}
	if s3.verifyAgyTranscriptEditLiveForPane(1, p3, ambigClippedEdit, string(q1Of3IDBytes)) {
		t.Fatal("verifyAgyTranscriptEditLiveForPane accepted ambiguous clipped non-final edit matching both Q1 and Q2")
	}
}

// Verifies P1-7: if the question changes while the final Enter key is queued in
// a paused PTY writer (or if a handoff takes place before Enter is written),
// 0 bytes are written and delivery reports an error.
func TestAgyFinalEnterAbortedWhenQuestionChangesWhileWriterPausedOrOnHandoff(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)

	// Subcase 1: question changes in transcript while writer is paused before Enter writes.
	sessionID1 := "a3333333-4444-4555-8666-777777777777"
	writeServerAgyTranscript(t, home, sessionID1, []string{
		agyTranscriptAskJSON(t, 100, []map[string]any{
			{"question": "キュー待機前の質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})
	s1, p1, written1 := screenAgyTerminalWithPresence(t, 120, 14, home, sessionID1)
	paintScreen(p1, strings.Join([]string{
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n"))
	store1, err := s1.db()
	if err != nil {
		t.Fatal(err)
	}
	var d1 api.Decision
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		scanScreen(s1)
		all, err := store1.Decisions("pending")
		if err != nil {
			t.Fatal(err)
		}
		if len(all) == 1 {
			d1 = all[0]
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if d1.DecisionID == "" {
		t.Fatal("timed out waiting for d1")
	}

	// Pause writer BEFORE answering so the final Enter waits in the PTY queue.
	_, files1, err := s1.sup.PauseHandoff()
	if err != nil {
		t.Fatalf("PauseHandoff 1: %v", err)
	}
	for _, f := range files1 {
		if err := f.Close(); err != nil {
			t.Fatalf("close pause fd 1: %v", err)
		}
	}
	ansDone1 := make(chan api.Response, 1)
	go func() { ansDone1 <- answerScreen(s1, d1, "1", nil) }()
	// Wait until the delivery goroutine has queued the Enter segment.
	waitPromptCondition(t, func() bool {
		return p1.InputBacklog() > 0
	})
	// Now swap the transcript to a brand-new step_index with identical visible options,
	// then resume the writer -> post-POLLOUT extraValid must drop Enter with 0 bytes.
	writeServerAgyTranscript(t, home, sessionID1, []string{
		agyTranscriptAskJSON(t, 100, []map[string]any{
			{"question": "キュー待機前の質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
		`{"step_index":101,"source":"MODEL","type":"GENERIC","status":"DONE","content":"Duration: 1s\nA1: はい"}`,
		agyTranscriptAskJSON(t, 102, []map[string]any{
			{"question": "キュー待機中に差し替わった新質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})
	s1.sup.ResumeHandoff()
	select {
	case <-ansDone1:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for answerScreen 1")
	}
	waitPromptCondition(t, func() bool {
		var finished bool
		var derr error
		s1.app.Do(func() {
			if w := s1.screenPrompts.watches[1]; w != nil {
				finished, derr = w.deliveryFinished, w.deliveryErr
			}
		})
		return finished && derr != nil
	})
	if got := readTestInput(t, written1); got != "" {
		t.Fatalf("late Enter leaked after transcript swapped while queued: %q", got)
	}

	// Subcase 2: handoff occurs while final Enter is queued -> 0 raw bytes transferred
	// and delivery finishes with error.
	sessionID2 := "a4444444-5555-4666-8777-888888888888"
	writeServerAgyTranscript(t, home, sessionID2, []string{
		agyTranscriptAskJSON(t, 110, []map[string]any{
			{"question": "handoff直前の質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})
	s2, p2, written2 := screenAgyTerminalWithPresence(t, 120, 14, home, sessionID2)
	paintScreen(p2, strings.Join([]string{
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n"))
	store2, err := s2.db()
	if err != nil {
		t.Fatal(err)
	}
	var d2 api.Decision
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		scanScreen(s2)
		all, err := store2.Decisions("pending")
		if err != nil {
			t.Fatal(err)
		}
		if len(all) == 1 {
			d2 = all[0]
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if d2.DecisionID == "" {
		t.Fatal("timed out waiting for d2")
	}
	_, files2, err := s2.sup.PauseHandoff()
	if err != nil {
		t.Fatalf("PauseHandoff 2: %v", err)
	}
	for _, f := range files2 {
		if err := f.Close(); err != nil {
			t.Fatalf("close pause fd 2: %v", err)
		}
	}
	ansDone2 := make(chan api.Response, 1)
	go func() { ansDone2 <- answerScreen(s2, d2, "1", nil) }()
	waitPromptCondition(t, func() bool {
		return p2.InputBacklog() > 0
	})
	pending, carried, _ := s2.sup.PendingInputsForHandoff()
	if len(pending[1]) != 0 || len(carried) != 0 {
		t.Fatalf("guarded screen answer Enter leaked into PendingInputsForHandoff: pending=%q carried=%d", pending[1], len(carried))
	}
	taken := s2.sup.TakePendingInputs()
	if len(taken[1]) != 0 {
		t.Fatalf("guarded screen answer Enter leaked into TakePendingInputs: taken=%q", taken[1])
	}
	select {
	case <-ansDone2:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for answerScreen 2")
	}
	waitPromptCondition(t, func() bool {
		var finished bool
		var derr error
		s2.app.Do(func() {
			if w := s2.screenPrompts.watches[1]; w != nil {
				finished, derr = w.deliveryFinished, w.deliveryErr
			}
		})
		return finished && derr != nil
	})
	if got := readTestInput(t, written2); got != "" {
		t.Fatalf("handoff dropped Enter unexpectedly wrote bytes: %q", got)
	}
}

// Verifies P2: on a normal (non-clipped, body-visible) agy question screen,
// when a new ask_question step_index with identical visible text and options
// appears, pollAgyTranscript detects the identity change and creates a fresh
// decision rather than reusing the stale watch.
func TestAgyNormalScreenSameTextNewStepUpdatesDecision(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "a5555555-6666-4777-8888-999999999999"
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSON(t, 200, []map[string]any{
			{"question": "続行してよいですか？", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})

	s, p, _ := screenAgyTerminalWithPresence(t, 120, 24, home, sessionID)
	paintScreen(p, strings.Join([]string{
		"────────────────────────────────────────",
		"Question 1/1: 続行してよいですか？",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n"))

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	var firstID string
	var firstAgyID string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		scanScreen(s)
		var aid string
		s.app.Do(func() {
			if w := s.screenPrompts.watches[1]; w != nil {
				firstID = w.decisionID
				aid = w.agyIdentity
			}
		})
		if firstID != "" && strings.Contains(aid, ",200,") {
			firstAgyID = aid
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if firstID == "" || firstAgyID == "" {
		t.Fatalf("timed out waiting for normal agy decision with step 200: id=%q agyID=%q", firstID, firstAgyID)
	}

	// Replace transcript with a NEW step_index (202) having identical visible text.
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSON(t, 200, []map[string]any{
			{"question": "続行してよいですか？", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
		`{"step_index":201,"source":"MODEL","type":"GENERIC","status":"DONE","content":"Duration: 1s\nA1: はい"}`,
		agyTranscriptAskJSON(t, 202, []map[string]any{
			{"question": "続行してよいですか？", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		scanScreen(s)
		var curID, curAgyID string
		s.app.Do(func() {
			if w := s.screenPrompts.watches[1]; w != nil {
				curID = w.decisionID
				curAgyID = w.agyIdentity
			}
		})
		if curID != "" && curID != firstID && strings.Contains(curAgyID, ",202,") {
			all, err := store.Decisions("pending")
			if err != nil {
				t.Fatal(err)
			}
			if len(all) != 1 || all[0].DecisionID != curID {
				t.Fatalf("expected 1 fresh pending decision %q, got %+v", curID, all)
			}
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("timed out waiting for normal agy decision to update on new step_index 202")
}

// Verifies P1-G: if external input arrives OR the visible cursor moves while
// the post-POLLOUT extraValid is blocked on st.mu (slow transcript I/O),
// the automated Enter is dropped with 0 bytes written and delivery reports error.
func TestAgyFinalVerifyAbortsWhenInputOrCursorChangesDuringSlowTranscriptLock(t *testing.T) {
	for _, mode := range []string{"external_input", "cursor_moved"} {
		t.Run(mode, func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessionID := "a6666666-7777-4888-8999-bbbbbbbbbbbb"
			writeServerAgyTranscript(t, home, sessionID, []string{
				agyTranscriptAskJSON(t, 300, []map[string]any{
					{"question": "遅い照合中の変化テスト", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
				}),
			})
			s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sessionID)
			paintScreen(p, strings.Join([]string{
				"> 1. はい",
				"  2. いいえ",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"))
			store, err := s.db()
			if err != nil {
				t.Fatal(err)
			}
			var decision api.Decision
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				scanScreen(s)
				all, err := store.Decisions("pending")
				if err != nil {
					t.Fatal(err)
				}
				if len(all) == 1 {
					decision = all[0]
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if decision.DecisionID == "" {
				t.Fatal("timed out waiting for decision")
			}

			// Pause writer so deliverScreenAnswer finishes its pre-enqueue check and
			// queues Enter, then hold st.mu before resuming and synchronize with
			// agyVerifyBeforeLockHook so extraValid deterministically reaches st.mu.
			_, files, err := s.sup.PauseHandoff()
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range files {
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
			}
			ansDone := make(chan api.Response, 1)
			go func() { ansDone <- answerScreen(s, decision, "1", nil) }()
			waitPromptCondition(t, func() bool { return p.InputBacklog() > 0 })

			enteredLockWait := make(chan struct{}, 1)
			s.agyVerifyBeforeLockHook = func() {
				select {
				case enteredLockWait <- struct{}{}:
				default:
				}
			}
			st := s.mailAgyState(1)
			st.mu.Lock()
			s.sup.ResumeHandoff()
			select {
			case <-enteredLockWait:
			case <-time.After(3 * time.Second):
				st.mu.Unlock()
				t.Fatal("timed out waiting for extraValid to reach st.mu")
			}

			switch mode {
			case "external_input":
				p.RecordExternalInput()
			case "cursor_moved":
				paintScreen(p, strings.Join([]string{
					"  1. はい",
					"> 2. いいえ",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"))
				// Advance OutputRevision just as real PTY output does.
				p.ReplayHistory("")
			}
			st.mu.Unlock()

			select {
			case <-ansDone:
			case <-time.After(4 * time.Second):
				t.Fatal("timed out waiting for answerScreen")
			}
			waitPromptCondition(t, func() bool {
				var finished bool
				var derr error
				s.app.Do(func() {
					if w := s.screenPrompts.watches[1]; w != nil {
						finished, derr = w.deliveryFinished, w.deliveryErr
					}
				})
				return finished && derr != nil
			})
			if got := readTestInput(t, written); got != "" {
				t.Fatalf("mode=%s leaked Enter bytes %q despite mid-verify change", mode, got)
			}
		})
	}
}

// Verifies P2-J: for non-agy prompts (e.g. Claude), an unrelated OSC/title
// update advancing OutputRevision while the key is queued MUST still deliver
// the answer, whereas a real prompt replacement MUST abort with 0 bytes.
func TestNonAgyScreenAnswerAllowsUnrelatedOSCAndRejectsPromptChange(t *testing.T) {
	t.Run("unrelated OSC still delivers", func(t *testing.T) {
		teststate.Lock(t)
		s, p, written := screenTerminal(t, "claude-permission", "claude")
		scanScreen(s)
		d := screenRecord(t, s)

		_, files, err := s.sup.PauseHandoff()
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
		ansDone := make(chan api.Response, 1)
		go func() { ansDone <- answerScreen(s, d, "1", nil) }()
		waitPromptCondition(t, func() bool { return p.InputBacklog() > 0 })

		// Emit OSC title only -> advances OutputRevision without altering the prompt.
		p.ReplayHistory("\x1b]0;spinner tick\x07")
		s.sup.ResumeHandoff()

		select {
		case resp := <-ansDone:
			if resp.Err != nil {
				t.Fatalf("unrelated OSC broke non-agy answer: %+v", resp.Err)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("timed out waiting for non-agy answer after OSC")
		}
		waitPromptCondition(t, func() bool { return readTestInput(t, written) == "1" })
	})

	t.Run("prompt replacement aborts with 0 bytes", func(t *testing.T) {
		teststate.Lock(t)
		s, p, written := screenTerminal(t, "claude-permission", "claude")
		scanScreen(s)
		d := screenRecord(t, s)

		_, files, err := s.sup.PauseHandoff()
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
		ansDone := make(chan api.Response, 1)
		go func() { ansDone <- answerScreen(s, d, "1", nil) }()
		waitPromptCondition(t, func() bool { return p.InputBacklog() > 0 })

		// Clear screen to replace/remove the prompt before resuming writer.
		paintScreen(p, "Ready for next task.\n>\n")
		p.ReplayHistory("")
		s.sup.ResumeHandoff()

		select {
		case <-ansDone:
		case <-time.After(4 * time.Second):
			t.Fatal("timed out waiting for aborted non-agy answer")
		}
		waitPromptCondition(t, func() bool {
			var finished bool
			var derr error
			s.app.Do(func() {
				if w := s.screenPrompts.watches[1]; w != nil {
					finished, derr = w.deliveryFinished, w.deliveryErr
				}
			})
			return finished && derr != nil
		})
		if got := readTestInput(t, written); got != "" {
			t.Fatalf("replaced non-agy prompt leaked key %q", got)
		}
	})
}

// Verifies 重大7: after verifyAgyTranscriptLiveForPane / verifyAgyTranscriptEditLiveForPane
// resolves conversation A and blocks on st.mu (synchronized deterministically via
// agyVerifyBeforeLockHook), switching ONLY the live presence lock A -> B with
// ZERO screen output and unchanged external input sequence MUST reject both
// selection and write-in edit/paste/submit (0 bytes written).
func TestAgyVerifyRejectsPresenceSwitchAtoBWithZeroScreenOutputDuringMutexWait(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionA := "e1111111-2222-4333-8444-555555555555"
	sessionB := "e2222222-3333-4444-8555-666666666666"
	writeServerAgyTranscript(t, home, sessionA, []string{
		agyTranscriptAskJSON(t, 400, []map[string]any{
			{"question": "会話Aの質問です。", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})
	writeServerAgyTranscript(t, home, sessionB, []string{
		agyTranscriptAskJSON(t, 400, []map[string]any{
			{"question": "会話Bの別質問です。", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})
	s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sessionA)
	paintScreen(p, strings.Join([]string{
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n"))
	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	var decision api.Decision
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		scanScreen(s)
		all, err := store.Decisions("pending")
		if err != nil {
			t.Fatal(err)
		}
		if len(all) == 1 {
			decision = all[0]
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if decision.DecisionID == "" {
		t.Fatal("timed out waiting for decision on sessionA")
	}

	presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
	lockA := filepath.Join(presDir, sessionA+".lock")
	lockB := filepath.Join(presDir, sessionB+".lock")

	// (1) Selection Enter path: pause writer, enqueue Enter, hold st.mu, sync on
	// hook, then rename lockA -> lockB with ZERO screen output -> must drop Enter (0 bytes).
	_, files, err := s.sup.PauseHandoff()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	ansDone := make(chan api.Response, 1)
	go func() { ansDone <- answerScreen(s, decision, "1", nil) }()
	waitPromptCondition(t, func() bool { return p.InputBacklog() > 0 })

	reached := make(chan struct{}, 1)
	s.agyVerifyBeforeLockHook = func() {
		select {
		case reached <- struct{}{}:
		default:
		}
	}
	st := s.mailAgyState(1)
	st.mu.Lock()
	s.sup.ResumeHandoff()
	select {
	case <-reached:
	case <-time.After(3 * time.Second):
		st.mu.Unlock()
		t.Fatal("timed out waiting for selection extraValid to reach st.mu")
	}
	// Switch ONLY presence lock A -> B (0 bytes of terminal output, same externalInputSeq).
	if err := os.Rename(lockA, lockB); err != nil {
		st.mu.Unlock()
		t.Fatal(err)
	}
	st.mu.Unlock()

	select {
	case <-ansDone:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for aborted selection answer")
	}
	waitPromptCondition(t, func() bool {
		var finished bool
		var derr error
		s.app.Do(func() {
			if w := s.screenPrompts.watches[1]; w != nil {
				finished, derr = w.deliveryFinished, w.deliveryErr
			}
		})
		return finished && derr != nil
	})
	if got := readTestInput(t, written); got != "" {
		t.Fatalf("selection Enter leaked across A->B presence switch during st.mu wait: %q", got)
	}

	// (2) Write-in edit/paste/submit verification path: switch back to lockA,
	// synchronize on agyVerifyBeforeLockHook while holding st.mu, rename lockA -> lockB
	// with ZERO screen output -> verifyAgyTranscriptEditLiveForPane MUST return false.
	if err := os.Rename(lockB, lockA); err != nil {
		t.Fatal(err)
	}
	idA, err := json.Marshal([]any{"agy", sessionA, 400, 1})
	if err != nil {
		t.Fatal(err)
	}
	editPrompt := screenprompt.Parse("agy", []string{
		"────────────────────────────────────────",
		"Question 1/1: 会話Aの質問です。",
		"",
		"  1. はい",
		"  2. いいえ",
		"> 3. Write-in...",
		"",
		"Your answer:",
		"自由記述",
		"enter Submit · esc Back",
		"esc to cancel                         auto · Gemini Neon · high",
	})
	if editPrompt == nil || !editPrompt.TextOpen {
		t.Fatalf("expected editPrompt, got %+v", editPrompt)
	}
	reached2 := make(chan struct{}, 1)
	s.agyVerifyBeforeLockHook = func() {
		select {
		case reached2 <- struct{}{}:
		default:
		}
	}
	st.mu.Lock()
	editRes := make(chan bool, 1)
	go func() {
		editRes <- s.verifyAgyTranscriptEditLiveForPane(1, p, editPrompt, string(idA))
	}()
	select {
	case <-reached2:
	case <-time.After(3 * time.Second):
		st.mu.Unlock()
		t.Fatal("timed out waiting for edit verify to reach st.mu")
	}
	if err := os.Rename(lockA, lockB); err != nil {
		st.mu.Unlock()
		t.Fatal(err)
	}
	st.mu.Unlock()
	if ok := <-editRes; ok {
		t.Fatal("verifyAgyTranscriptEditLiveForPane returned true after A->B presence switch during st.mu wait")
	}
}

// Verifies P1-6 (answer real input path + edit verify): if the terminal
// foreground PGID switches to a different process group AFTER the final Stat
// check while the original agy process stays alive in the background holding
// the presence lock, both real selection answerScreen and write-in edit
// verification reject with 0 bytes written.
func TestAgyVerifyRejectsForegroundSwitchAfterSecondFDWithOriginalAlive(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "e3333333-4444-4555-8666-777777777777"
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSON(t, 500, []map[string]any{
			{"question": "前面交代検証の質問です。", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})
	presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
	if err := os.MkdirAll(presDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(presDir, sessionID+".lock")
	if err := os.WriteFile(lockPath, []byte("lock"), 0o600); err != nil {
		t.Fatal(err)
	}
	idBytes, err := json.Marshal([]any{"agy", sessionID, 500, 1})
	if err != nil {
		t.Fatal(err)
	}

	for _, mode := range []string{"select_real_answer", "edit"} {
		t.Run(mode, func(t *testing.T) {
			s := newTestServer(t, "agy-p1-6-answer-"+mode)
			p, capture, agyPID, initPGID, switchFG := spawnForegroundSwitchAgyPane(t, s, 120, 14, home, lockPath)
			defer s.sup.KillAll()

			var hookCalled atomic.Bool
			if mode == "select_real_answer" {
				appDone := make(chan struct{})
				go func() { s.app.Run(); close(appDone) }()
				defer func() { s.app.Stop(); <-appDone }()

				s.app.Do(func() {
					s.app.SetReported(1, "agy", "blocked")
					s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessionID, Source: "observed:file"})
				})
				paintScreen(p, strings.Join([]string{
					"> 1. はい",
					"  2. いいえ",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"))
				store, err := s.db()
				if err != nil {
					t.Fatal(err)
				}
				var decision api.Decision
				deadline := time.Now().Add(2 * time.Second)
				for time.Now().Before(deadline) {
					scanScreen(s)
					all, err := store.Decisions("pending")
					if err != nil {
						t.Fatal(err)
					}
					if len(all) == 1 {
						decision = all[0]
						break
					}
					time.Sleep(15 * time.Millisecond)
				}
				if decision.DecisionID == "" {
					t.Fatal("timed out waiting for decision")
				}

				_, files, err := s.sup.PauseHandoff()
				if err != nil {
					t.Fatal(err)
				}
				for _, f := range files {
					if err := f.Close(); err != nil {
						t.Fatal(err)
					}
				}
				ansDone := make(chan api.Response, 1)
				go func() { ansDone <- answerScreen(s, decision, "1", nil) }()
				waitPromptCondition(t, func() bool { return p.InputBacklog() > 0 })

				s.agyAfterFinalStatHook = func() {
					if hookCalled.CompareAndSwap(false, true) {
						switchFG()
					}
				}
				s.sup.ResumeHandoff()
				select {
				case <-ansDone:
				case <-time.After(5 * time.Second):
					t.Fatal("timed out waiting for aborted answerScreen")
				}
				waitPromptCondition(t, func() bool {
					var finished bool
					var derr error
					s.app.Do(func() {
						if w := s.screenPrompts.watches[1]; w != nil {
							finished, derr = w.deliveryFinished, w.deliveryErr
						}
					})
					return finished && derr != nil
				})
			} else {
				s.agyAfterFinalStatHook = func() {
					if hookCalled.CompareAndSwap(false, true) {
						switchFG()
					}
				}
				editPrompt := screenprompt.Parse("agy", []string{
					"────────────────────────────────────────",
					"Question 1/1: 前面交代検証の質問です。",
					"",
					"  1. はい",
					"  2. いいえ",
					"> 3. Write-in...",
					"",
					"Your answer:",
					"自由記述",
					"enter Submit · esc Back",
					"esc to cancel                         auto · Gemini Neon · high",
				})
				if s.verifyAgyTranscriptEditLiveForPane(1, p, editPrompt, string(idBytes)) {
					t.Fatal("verifyAgyTranscriptEditLiveForPane accepted after foreground switch (P1-6)")
				}
			}

			if !hookCalled.Load() {
				t.Fatal("agyAfterFinalStatHook was never reached")
			}
			if err := unix.Kill(agyPID, 0); err != nil {
				t.Fatalf("original agy PID %d did not remain alive: %v", agyPID, err)
			}
			if curPGID := p.LiveForegroundJob().ProcessGroupID; curPGID == initPGID || curPGID <= 0 {
				t.Fatalf("foreground PGID did not switch away from %d (got %d)", initPGID, curPGID)
			}
			if b, err := os.ReadFile(capture); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("foreground switch leaked answer bytes: %q err=%v", b, err)
			}
		})
	}
}

// Verifies P1-1 (answer real input path): if the screen changes away from the
// prompt during/after final transcript Stat (agyAfterFinalStatHook) with the
// transcript file unchanged, answerScreen drops with 0 bytes written.
func TestAgyAnswerFinalStatHookCatchesScreenChange(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "e4444444-5555-4666-8777-888888888888"
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSON(t, 510, []map[string]any{
			{"question": "最終Stat後の画面変化テストです。", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})
	s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sessionID)
	paintScreen(p, strings.Join([]string{
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n"))
	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	var decision api.Decision
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		scanScreen(s)
		all, err := store.Decisions("pending")
		if err != nil {
			t.Fatal(err)
		}
		if len(all) == 1 {
			decision = all[0]
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if decision.DecisionID == "" {
		t.Fatal("timed out waiting for decision")
	}

	_, files, err := s.sup.PauseHandoff()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	ansDone := make(chan api.Response, 1)
	go func() { ansDone <- answerScreen(s, decision, "1", nil) }()
	waitPromptCondition(t, func() bool { return p.InputBacklog() > 0 })

	var hookCalled atomic.Bool
	s.agyAfterFinalStatHook = func() {
		if hookCalled.CompareAndSwap(false, true) {
			paintScreen(p, "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n")
			p.ReplayHistory("")
		}
	}
	s.sup.ResumeHandoff()
	select {
	case <-ansDone:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for aborted answerScreen")
	}
	waitPromptCondition(t, func() bool {
		var finished bool
		var derr error
		s.app.Do(func() {
			if w := s.screenPrompts.watches[1]; w != nil {
				finished, derr = w.deliveryFinished, w.deliveryErr
			}
		})
		return finished && derr != nil
	})
	if !hookCalled.Load() {
		t.Fatal("agyAfterFinalStatHook was never reached")
	}
	if got := readTestInput(t, written); got != "" {
		t.Fatalf("screen change after final Stat leaked answer bytes: %q", got)
	}
}

// Verifies P1-1 (decision pollAgyTranscript path): delaying pollAgyTranscript's
// async goroutine while step 33 disappears from screen (Esc -> idle) and a
// newer step 34 with identical wording (created_at > scan start) is appended to
// transcript MUST NOT mark unseen step 34 as seenActiveKey or release mail.
func TestPollAgyTranscriptDelayedScanNeverMarksUnseenNewerStep(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "e5555555-6666-4777-8888-999999999999"
	t33 := time.Now().Add(-5 * time.Second)
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
			{"question": "同文面の遅延スキャン質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})

	s, p, _ := screenAgyTerminalWithPresence(t, 120, 14, home, sessionID)
	s.app.Do(func() {
		s.app.SetReported(1, "agy", "blocked")
		s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessionID, Source: "observed:file"})
	})
	askScreen := strings.Join([]string{
		"────────────────────────────────────────",
		"Question 1/1: 同文面の遅延スキャン質問",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	idleScreen := "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n"
	paintScreen(p, askScreen)

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	s.agyPollTranscriptHook = func() {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
	}

	// Start async pollAgyTranscript while step 33 is visible on screen.
	scanScreen(s)
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for pollAgyTranscript goroutine")
	}

	// Step 33 disappears (Esc -> strict idle) and newer step 34 with identical
	// wording is appended AFTER scan started.
	paintScreen(p, idleScreen)
	p.ReplayHistory("")
	t34 := time.Now().Add(2 * time.Second)
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
			{"question": "同文面の遅延スキャン質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
		`{"step_index":33,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
		agyTranscriptAskJSONAt(t, 34, t34, []map[string]any{
			{"question": "同文面の遅延スキャン質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})
	close(release)

	// Wait until the delayed goroutine finishes sending its result.
	waitPromptCondition(t, func() bool {
		var ready bool
		s.app.Do(func() {
			if scan := s.screenPrompts.agyTranscripts[1]; scan != nil && scan.result != nil {
				ready = len(scan.result) > 0
			}
		})
		return ready
	})
	scanScreen(s)

	st := s.mailAgyState(1)
	st.mu.Lock()
	seenKey := st.seenActiveKey
	st.mu.Unlock()
	if seenKey == sessionID+":34" {
		t.Fatal("delayed pollAgyTranscript falsely recorded unseen step 34 as seenActiveKey (P1-1)")
	}
	if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); !blocked {
		t.Fatal("unseen step 34 was falsely released on strict idle after delayed pollAgyTranscript (P1-1)")
	}
}

// Verifies P1-2(c) & P2-1:
//  1. When ONLY decision scanning (screenPromptHub.scan) observed step 33 on
//     screen (mail never scanned yet) and the user immediately pressed Esc,
//     observeVisibleAgyAsk still records step 33 so the next strict idle opens.
//  2. Holding st.mu in another goroutine MUST NOT block the app loop when
//     consuming a matched decision result in screenPromptHub.scan (P2-1).
func TestScreenPromptScanObservesAgyAskForFastEscAndNeverBlocksOnStMu(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "e6666666-7777-4888-8999-aaaaaaaaaaaa"
	t33 := time.Now().Add(-5 * time.Second)
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
			{"question": "decision経路のみ観測の質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})

	s, p, _ := screenAgyTerminalWithPresence(t, 120, 14, home, sessionID)
	s.app.Do(func() {
		s.app.SetReported(1, "agy", "blocked")
		s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessionID, Source: "observed:file"})
	})
	askScreen := strings.Join([]string{
		"────────────────────────────────────────",
		"Question 1/1: decision経路のみ観測の質問",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	idleScreen := "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n"
	paintScreen(p, askScreen)

	// (1) P2-1: hold st.mu while pollAgyTranscript completes and app loop
	// consumes the matched decision result -> app loop MUST NOT block!
	st := s.mailAgyState(1)
	st.mu.Lock()
	scanScreen(s) // starts async pollAgyTranscript + queues observeVisibleAgyAsk under recMu only
	waitPromptCondition(t, func() bool {
		var ready bool
		s.app.Do(func() {
			if scan := s.screenPrompts.agyTranscripts[1]; scan != nil && scan.result != nil {
				ready = len(scan.result) > 0
			}
		})
		return ready
	})
	appLoopDone := make(chan struct{})
	go func() {
		scanScreen(s) // consumes matched decision result on app loop while st.mu is held
		close(appLoopDone)
	}()
	select {
	case <-appLoopDone:
	case <-time.After(500 * time.Millisecond):
		st.mu.Unlock()
		t.Fatal("app loop blocked on st.mu while consuming matched decision result (P2-1)")
	}

	// (2) P1-2(c): user presses Esc immediately while st.mu was still held
	// (mail path has NEVER scanned yet); releasing st.mu lets the captured
	// snapshot finish recording step 33 so strict idle opens delivery.
	paintScreen(p, idleScreen)
	p.ReplayHistory("")
	st.mu.Unlock()

	waitPromptCondition(t, func() bool {
		st.mu.Lock()
		got := st.seenActiveKey
		st.mu.Unlock()
		return got == sessionID+":33"
	})
	if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
		t.Fatal("decision-only observed step 33 stayed blocked on strict idle after fast Esc (P1-2(c))")
	}
}

// Verifies R9 P1-4: screenPromptHub.scan reads the screen ONCE via
// readScreenPromptObserved and passes that exact snapshot + pre-read timestamp
// directly to observeVisibleAgyAsk without re-reading. Even if Esc flips the
// pane to strict idle IMMEDIATELY after readScreenPromptObserved (via
// agyAfterReadPromptHook), step 33 is still recorded and strict idle opens.
func TestScreenPromptScanSingleReadSurvivesImmediateEscBeforeObserve(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "e7777777-8888-4999-8aaa-bbbbbbbbbbbb"
	t33 := time.Now().Add(-5 * time.Second)
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
			{"question": "1回読み直後Escの質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})

	s, p, _ := screenAgyTerminalWithPresence(t, 120, 14, home, sessionID)
	s.app.Do(func() {
		s.app.SetReported(1, "agy", "blocked")
		s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessionID, Source: "observed:file"})
	})
	askScreen := strings.Join([]string{
		"────────────────────────────────────────",
		"Question 1/1: 1回読み直後Escの質問",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	idleScreen := "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n"
	paintScreen(p, askScreen)

	var hookRan atomic.Bool
	s.agyAfterReadPromptHook = func() {
		if hookRan.CompareAndSwap(false, true) {
			// User hits Esc IMMEDIATELY after readScreenPromptObserved returns
			// and BEFORE observeVisibleAgyAsk is called.
			paintScreen(p, idleScreen)
			p.ReplayHistory("")
		}
	}

	scanScreen(s)
	if !hookRan.Load() {
		t.Fatal("agyAfterReadPromptHook did not run")
	}
	waitPromptCondition(t, func() bool {
		st := s.mailAgyState(1)
		st.mu.Lock()
		got := st.seenActiveKey
		st.mu.Unlock()
		return got == sessionID+":33"
	})
	if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
		t.Fatal("single-read scan failed to release strict idle after immediate Esc (P1-4)")
	}
}

// Verifies R10 P1-3: Pane.ReadScreenPromptSnapshot acquires pane.mu ONCE to
// read visible, screenLines, expandedLines, OutputRevision, and capturedAt from
// a single atomic terminal frame. Under concurrent ask <-> strict-idle redraws,
// visible and screenLines never split across two frames.
func TestReadScreenPromptSnapshotAtomicSingleLockConsistency(t *testing.T) {
	teststate.Lock(t)
	s, p, _ := screenAgyTerminalWithPresence(t, 120, 14, t.TempDir(), "")
	_ = s
	askScreen := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 単一ロック整合性テスト",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	idleScreen := "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n"
	paintScreen(p, askScreen)

	stop := make(chan struct{})
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		toggle := false
		for {
			select {
			case <-stop:
				return
			default:
				toggle = !toggle
				if toggle {
					paintScreen(p, idleScreen)
				} else {
					paintScreen(p, askScreen)
				}
			}
		}
	}()

	for range 200 {
		visible, screenLines, expandedLines, _, capturedAt := p.ReadScreenPromptSnapshot()
		if capturedAt.IsZero() {
			close(stop)
			<-writerDone
			t.Fatal("ReadScreenPromptSnapshot returned zero capturedAt")
		}
		visAsk := agyLinesHaveAsk(visible)
		scrAsk := agyLinesHaveAsk(screenLines)
		expAsk := agyLinesHaveAsk(expandedLines)
		if visAsk != scrAsk {
			close(stop)
			<-writerDone
			t.Fatalf("ReadScreenPromptSnapshot split across two frames (R10 P1-3): visAsk=%v scrAsk=%v expAsk=%v\nvis=%q\nscr=%q\nexp=%q", visAsk, scrAsk, expAsk, visible, screenLines, expandedLines)
		}
		if visAsk != expAsk {
			close(stop)
			<-writerDone
			t.Fatalf("ReadScreenPromptSnapshot expanded mismatch: visAsk=%v scrAsk=%v expAsk=%v\nscr=%q\nexp=%q", visAsk, scrAsk, expAsk, screenLines, expandedLines)
		}
	}
	close(stop)
	<-writerDone
}

// Verifies R11 P1-2 & R12 P2-B: over the REAL flushPTYBatch PTY output path
// (NOT WithEmu), p.revision.Add(1) runs inside p.mu.Lock(), so
// ReadScreenPromptSnapshot NEVER observes a newly rendered frame paired with
// the old OutputRevision. Each frame is deterministically handshaked via stdin
// after the reader observes its marker, preventing batch-coalescing flakes.
func TestReadScreenPromptSnapshotFlushPTYBatchRevMonotonicity(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "flush-pty-batch-rev-p1-2")
	script := `
stty -echo
i=0
while [ "$i" -lt 6 ]; do
	printf '\033[2J\033[HQuestion\r\n────────────────────────────────────────\r\nQuestion 1/1: 実PTY出力 #%d\r\n\r\n> 1. はい\r\n  2. いいえ\r\n  3. Write-in...\r\n\r\n  ↑/↓ Navigate · enter Select · esc Skip\r\nesc to cancel   auto · Gemini Neon · high\r\n' "$i"
	IFS= read -r _
	printf '\033]0;osc-title-%d\007' "$i"
	printf '\033[2J\033[H────────────────────────────────────────\r\n>\r\n────────────────────────────────────────\r\n? for shortcuts   idle-%d · Gemini Neon · high\r\n' "$i"
	IFS= read -r _
	i=$((i+1))
done
`
	p, err := s.sup.SpawnWith(1, t.TempDir(), 120, 14, nil, []string{"/bin/sh", "-c", script})
	if err != nil {
		t.Fatal(err)
	}
	defer s.sup.KillAll()

	waitFrame := func(marker string, wantAsk bool, prevRev uint64) uint64 {
		t.Helper()
		var gotRev uint64
		waitPromptCondition(t, func() bool {
			visible, screenLines, _, rev, _ := p.ReadScreenPromptSnapshot()
			if rev < prevRev {
				t.Fatalf("OutputRevision moved backwards: %d -> %d", prevRev, rev)
			}
			screen := strings.Join(screenLines, "\n")
			if !strings.Contains(screen, marker) {
				return false
			}
			if prevRev != 0 && rev <= prevRev {
				t.Fatalf("flushPTYBatch exposed frame %q with stale rev=%d (prevRev=%d) (R11 P1-2)", marker, rev, prevRev)
			}
			if agyLinesHaveAsk(visible) != wantAsk || agyLinesHaveAsk(screenLines) != wantAsk {
				return false
			}
			gotRev = rev
			return true
		})
		return gotRev
	}

	var prevRev uint64
	for i := range 6 {
		prevRev = waitFrame(fmt.Sprintf("実PTY出力 #%d", i), true, prevRev)
		if _, err := p.WriteToPTY([]byte("\n")); err != nil {
			t.Fatal(err)
		}
		prevRev = waitFrame(fmt.Sprintf("idle-%d", i), false, prevRev)
		if _, err := p.WriteToPTY([]byte("\n")); err != nil {
			t.Fatal(err)
		}
	}
}

// Verifies R11 P1-4 (watch cancellation -> episode clear in the same scan):
// with an actual unresolved AgyQuestion decision watch active on step 33, two
// strict-idle scans confirm watch cancellation and immediately call
// noteAgyAskCleared in that same 2nd scan, so step 34 rendering immediately
// afterward WITHOUT a 3rd idle scan starts a new episode, is recorded, and
// opens on its own Esc.
func TestScreenPromptWatchCancelClearsAgyAskEpisodeWithoutThirdIdleScan(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "e8888888-9999-4aaa-8bbb-cccccccccccc"
	t33 := time.Now().Add(-5 * time.Second)
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
			{"question": "監視解除テスト質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})

	s, p, _ := screenAgyTerminalWithPresence(t, 120, 14, home, sessionID)
	s.app.Do(func() {
		s.app.SetReported(1, "agy", "blocked")
		s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessionID, Source: "observed:file"})
	})
	askScreen := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 監視解除テスト質問",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	idleScreen := "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n"
	paintScreen(p, askScreen)
	p.ReplayHistory("")

	// Establish an actual unresolved AgyQuestion watch on step 33 and wait for
	// step 33 to be recorded.
	waitPromptCondition(t, func() bool {
		scanScreen(s)
		var hasWatch bool
		s.app.Do(func() {
			w := s.screenPrompts.watches[1]
			hasWatch = w != nil && !w.resolved && w.prompt != nil && w.prompt.AgyQuestion
		})
		st := s.mailAgyState(1)
		st.mu.Lock()
		got := st.seenActiveKey
		st.mu.Unlock()
		return hasWatch && got == sessionID+":33"
	})

	// User Esc's to strict idle. 1st scan keeps watch & episode (1 damaged read
	// cannot cancel); 2nd scan cancels/deletes watch AND clears episode immediately.
	paintScreen(p, idleScreen)
	p.ReplayHistory("")
	scanScreen(s)
	st := s.mailAgyState(1)
	st.recMu.Lock()
	activeAfter1 := st.screenAskActive
	st.recMu.Unlock()
	if !activeAfter1 {
		t.Fatal("1st non-ask scan prematurely cleared episode while watch remained unresolved")
	}

	scanScreen(s)
	var watchStillPresent bool
	s.app.Do(func() { watchStillPresent = s.screenPrompts.watches[1] != nil })
	if watchStillPresent {
		t.Fatal("expected watch to be deleted after 2nd strict-idle scan")
	}
	st.recMu.Lock()
	activeAfter2 := st.screenAskActive
	st.recMu.Unlock()
	if activeAfter2 {
		t.Fatal("2nd strict-idle scan deleted watch without calling noteAgyAskCleared (R11 P1-4)")
	}

	// Step 34 renders IMMEDIATELY without any 3rd idle scan!
	time.Sleep(15 * time.Millisecond)
	t34 := time.Now()
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
			{"question": "監視解除テスト質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
		`{"step_index":33,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
		agyTranscriptAskJSONAt(t, 34, t34, []map[string]any{
			{"question": "監視解除テスト質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})
	paintScreen(p, askScreen)
	p.ReplayHistory("")
	scanScreen(s)
	waitPromptCondition(t, func() bool {
		st.mu.Lock()
		got := st.seenActiveKey
		st.mu.Unlock()
		return got == sessionID+":34"
	})
	paintScreen(p, idleScreen)
	p.ReplayHistory("")
	if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
		t.Fatal("step 34 rendered right after 2-scan watch cancel failed to open on Esc (R11 P1-4)")
	}
}

// Verifies R12 P1-C: even during the 3-second UserActive window immediately
// after a manual Esc (p.RecordKeyInput()), two consecutive strict-idle scans
// against an existing unresolved AgyQuestion watch still cancel the watch and
// call noteAgyAskCleared in that 2nd scan, so step 34 rendering immediately
// afterward WITHOUT a 3rd idle scan starts a new episode, is recorded, and
// opens on its own Esc.
func TestScreenPromptWatchCancelUnderUserActiveClearsAgyAskEpisode(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "e9999999-aaaa-4bbb-8ccc-dddddddddddd"
	t33 := time.Now().Add(-5 * time.Second)
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
			{"question": "手動Esc直後UserActive監視解除テスト", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})

	s, p, _ := screenAgyTerminalWithPresence(t, 120, 14, home, sessionID)
	s.app.Do(func() {
		s.app.SetReported(1, "agy", "blocked")
		s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessionID, Source: "observed:file"})
	})
	askScreen := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 手動Esc直後UserActive監視解除テスト",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	idleScreen := "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n"
	paintScreen(p, askScreen)
	p.ReplayHistory("")

	// Establish unresolved AgyQuestion watch and record step 33.
	waitPromptCondition(t, func() bool {
		scanScreen(s)
		var hasWatch bool
		s.app.Do(func() {
			w := s.screenPrompts.watches[1]
			hasWatch = w != nil && !w.resolved && w.prompt != nil && w.prompt.AgyQuestion
		})
		st := s.mailAgyState(1)
		st.mu.Lock()
		got := st.seenActiveKey
		st.mu.Unlock()
		return hasWatch && got == sessionID+":33"
	})

	// Simulate manual Esc key input -> UserActive is now true for 3 seconds!
	p.RecordKeyInput()
	var userActive bool
	s.app.Do(func() { userActive = s.screenUserActive(1) })
	if !userActive {
		t.Fatal("expected screenUserActive(1)==true immediately after RecordKeyInput")
	}

	paintScreen(p, idleScreen)
	p.ReplayHistory("")
	// 1st strict-idle scan under UserActive: keeps watch & episode (1 read cannot cancel).
	scanScreen(s)
	st := s.mailAgyState(1)
	st.recMu.Lock()
	activeAfter1 := st.screenAskActive
	st.recMu.Unlock()
	if !activeAfter1 {
		t.Fatal("1st non-ask scan under UserActive prematurely cleared episode")
	}

	// 2nd strict-idle scan STILL under UserActive: MUST cancel watch AND clear episode!
	s.app.Do(func() { userActive = s.screenUserActive(1) })
	if !userActive {
		t.Fatal("expected screenUserActive(1) still true on 2nd scan")
	}
	scanScreen(s)
	var watchStillPresent bool
	s.app.Do(func() { watchStillPresent = s.screenPrompts.watches[1] != nil })
	if watchStillPresent {
		t.Fatal("unresolved AgyQuestion watch survived 2 strict-idle scans under UserActive (R12 P1-C)")
	}
	st.recMu.Lock()
	activeAfter2 := st.screenAskActive
	st.recMu.Unlock()
	if activeAfter2 {
		t.Fatal("2nd strict-idle scan under UserActive deleted watch without clearing episode (R12 P1-C)")
	}

	// Step 34 renders IMMEDIATELY without a 3rd idle scan (still under UserActive!).
	time.Sleep(15 * time.Millisecond)
	t34 := time.Now()
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
			{"question": "手動Esc直後UserActive監視解除テスト", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
		`{"step_index":33,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
		agyTranscriptAskJSONAt(t, 34, t34, []map[string]any{
			{"question": "手動Esc直後UserActive監視解除テスト", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})
	paintScreen(p, askScreen)
	p.ReplayHistory("")
	scanScreen(s)
	waitPromptCondition(t, func() bool {
		st.mu.Lock()
		got := st.seenActiveKey
		st.mu.Unlock()
		return got == sessionID+":34"
	})
	paintScreen(p, idleScreen)
	p.ReplayHistory("")
	if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
		t.Fatal("step 34 rendered right after UserActive 2-scan watch cancel failed to open on Esc (R12 P1-C)")
	}
}

// Verifies R13 P2-1: during UserActive (after RecordKeyInput), clearNonAskStreak
// is isolated from general w.mismatches and resets on any partial redraw frame:
//   - General mismatch carried from normal scanning does NOT cancel on 1st idle;
//   - "strict idle -> heading-only partial redraw -> strict idle" resets the
//     streak and keeps the watch alive;
//   - A 2nd consecutive strict idle then cancels the watch and clears episode.
func TestScreenPromptUserActiveClearStreakResetsOnPartialRedrawAndGeneralMismatch(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "eaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	t33 := time.Now().Add(-5 * time.Second)
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
			{"question": "連続非askリセットテスト", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})

	s, p, _ := screenAgyTerminalWithPresence(t, 120, 14, home, sessionID)
	s.app.Do(func() {
		s.app.SetReported(1, "agy", "blocked")
		s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessionID, Source: "observed:file"})
	})
	askScreen := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 連続非askリセットテスト",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	partialHeadingOnly := "Question 1/1: 連続非askリセットテスト\n"
	idleScreen := "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n"
	paintScreen(p, askScreen)
	p.ReplayHistory("")

	waitPromptCondition(t, func() bool {
		scanScreen(s)
		var hasWatch bool
		s.app.Do(func() {
			w := s.screenPrompts.watches[1]
			hasWatch = w != nil && !w.resolved && w.prompt != nil && w.prompt.AgyQuestion
		})
		st := s.mailAgyState(1)
		st.mu.Lock()
		got := st.seenActiveKey
		st.mu.Unlock()
		return hasWatch && got == sessionID+":33"
	})

	// Seed a general w.mismatches=1 from a normal scan BEFORE manual input.
	s.app.Do(func() {
		s.screenPrompts.watches[1].mismatches = 1
	})
	p.RecordKeyInput()

	// 1st strict idle under UserActive -> must NOT cancel (streak=1, isolated from w.mismatches=1).
	paintScreen(p, idleScreen)
	p.ReplayHistory("")
	scanScreen(s)
	var watchPresent bool
	s.app.Do(func() { watchPresent = s.screenPrompts.watches[1] != nil })
	if !watchPresent {
		t.Fatal("watch canceled on 1st strict idle under UserActive due to carried general mismatches (R13 P2-1)")
	}

	// Heading-only partial redraw (agyObsLines empty, clearlyNonAsk false) -> MUST reset streak to 0!
	paintScreen(p, partialHeadingOnly)
	p.ReplayHistory("")
	scanScreen(s)

	// Next strict idle is only 1st consecutive clear non-ask after reset -> watch MUST remain!
	paintScreen(p, idleScreen)
	p.ReplayHistory("")
	scanScreen(s)
	s.app.Do(func() { watchPresent = s.screenPrompts.watches[1] != nil })
	if !watchPresent {
		t.Fatal("non-consecutive strict idle across partial redraw canceled watch (R13 P2-1)")
	}
	st := s.mailAgyState(1)
	st.recMu.Lock()
	activeBefore := st.screenAskActive
	st.recMu.Unlock()
	if !activeBefore {
		t.Fatal("episode cleared before 2 consecutive strict-idle scans (R13 P2-1)")
	}

	// 2nd consecutive strict idle -> NOW cancels watch and clears episode!
	scanScreen(s)
	s.app.Do(func() { watchPresent = s.screenPrompts.watches[1] != nil })
	if watchPresent {
		t.Fatal("watch survived 2 consecutive strict-idle scans under UserActive (R13 P2-1)")
	}
	st.recMu.Lock()
	activeAfter := st.screenAskActive
	st.recMu.Unlock()
	if activeAfter {
		t.Fatal("episode not cleared after 2 consecutive strict-idle scans under UserActive (R13 P2-1)")
	}
}

// Verifies R13 P1-4: shared continuous-history recovery for decision scanning
// and pre-write answer verification (parseAgyPromptFromSnapshot /
// parseLiveAgyPromptForPane / MatchesTranscriptAgyEdit) across 0-option,
// option-2-only (1-option), and full-option Write-in screens, preserving live
// cursor/text from visible rows and failing closed on 0-option without history
// or contradictory continuous history.
func TestAgyDecisionAndAnswerCommonHistoryRecoveryAndZeroOptionFailClosed(t *testing.T) {
	origLines := []string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 本物のWrite-in質問",
		"",
		"> 1. 本物の案A",
		"  2. 本物の案B",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}
	origPrompt := screenprompt.Parse("agy", origLines)
	if origPrompt == nil {
		t.Fatal("failed to parse original prompt")
	}

	otherOrigLines := []string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 矛盾する別の質問",
		"",
		"> 1. 別の案1",
		"  2. 本物の案B",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}
	otherOrigPrompt := screenprompt.Parse("agy", otherOrigLines)
	if otherOrigPrompt == nil {
		t.Fatal("failed to parse conflicting prompt")
	}

	// Full continuous history ending in the Write-in editor for origPrompt.
	expandedFull := []string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 本物のWrite-in質問",
		"",
		"  1. 本物の案A",
		"  2. 本物の案B",
		"> 3. Write-in...",
		"",
		"Your answer:",
		"ライブ入力本文",
		"enter Submit · esc Back",
		"esc to cancel                         auto · Gemini Neon · high",
	}

	cases := []struct {
		name      string
		visStart  int // slice offset into expandedFull
		wantMatch bool
	}{
		{name: "zero_regular_options_with_history", visStart: 6, wantMatch: true},
		{name: "option2_only_with_history", visStart: 5, wantMatch: true},
		{name: "full_options", visStart: 0, wantMatch: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vis := expandedFull[tc.visStart:]
			got := parseAgyPromptFromSnapshot(vis, vis, expandedFull)
			if got == nil || !got.TextOpen || got.TextID != "3" {
				t.Fatalf("parseAgyPromptFromSnapshot returned invalid prompt: %+v", got)
			}
			if len(got.Params.Options) != 2 {
				t.Fatalf("expected 2 recovered options, got %d (%+v)", len(got.Params.Options), got.Params.Options)
			}
			if !strings.Contains(got.TextValue, "ライブ入力本文") {
				t.Fatalf("live editor text not preserved from visible rows: %q", got.TextValue)
			}
			// Must match the true original prompt (normal case) and reject the
			// conflicting prompt whose option 1 / heading contradict history!
			if !origPrompt.MatchesClippedAgyEdit(got) && !origPrompt.MatchesTranscriptAgyEdit(got) && got.Signature() != origPrompt.Signature() {
				// Exact same full prompt recovered (TextOpen flips from false to true, so check MatchesClippedAgyEdit / option match).
				if got.Params.Options[0].Label != "本物の案A" || got.Params.Options[1].Label != "本物の案B" {
					t.Fatalf("recovered prompt did not match original options: %+v", got.Params.Options)
				}
			}
			if otherOrigPrompt.MatchesClippedAgyEdit(got) || otherOrigPrompt.MatchesTranscriptAgyEdit(got) {
				t.Fatal("recovered prompt falsely matched conflicting question (R13 P1-4)")
			}
		})
	}

	// Zero regular options WITHOUT history (no continuous options in expandedLines):
	// MatchesTranscriptAgyEdit / MatchesTranscriptAgyView / matchAgyQuestion /
	// matchAgyEditAgainstQuestion MUST all fail closed (false)!
	zeroOptOnly := expandedFull[6:]
	gotZeroOnly := parseAgyPromptFromSnapshot(zeroOptOnly, zeroOptOnly, zeroOptOnly)
	qReal := session.AgyQuestion{StepIndex: 51, Index: 1, Total: 1, Question: "本物のWrite-in質問", Options: []string{"本物の案A", "本物の案B"}}
	qConflict := session.AgyQuestion{StepIndex: 52, Index: 1, Total: 1, Question: "矛盾する別の質問", Options: []string{"別の案1", "本物の案B"}}
	if gotZeroOnly == nil {
		t.Fatal("expected ParseAgyTranscriptCandidate to produce 0-regular-option prompt for fail-closed verification")
	}
	if origPrompt.MatchesTranscriptAgyEdit(gotZeroOnly) || otherOrigPrompt.MatchesTranscriptAgyEdit(gotZeroOnly) {
		t.Fatal("0-regular-option Write-in without history passed MatchesTranscriptAgyEdit (R13 P1-4)")
	}
	if origPrompt.MatchesTranscriptAgyView(gotZeroOnly, nil) || otherOrigPrompt.MatchesTranscriptAgyView(gotZeroOnly, nil) {
		t.Fatal("0-regular-option Write-in without history passed MatchesTranscriptAgyView (R13 P1-4)")
	}
	if matchAgyQuestion(gotZeroOnly, qReal) || matchAgyQuestion(gotZeroOnly, qConflict) {
		t.Fatal("0-regular-option Write-in without history passed matchAgyQuestion (R13 P1-4)")
	}
	if matchAgyEditAgainstQuestion(gotZeroOnly, qReal) || matchAgyEditAgainstQuestion(gotZeroOnly, qConflict) {
		t.Fatal("0-regular-option Write-in without history passed matchAgyEditAgainstQuestion (R13 P1-4)")
	}

	// Real runtime.Pane end-to-end check for readScreenPromptObserved,
	// parseLiveAgyPromptForPane, and verifyAgyTranscriptEditLiveForPane across
	// 0-option (6 rows), option-2-only (7 rows), and full-option (16 rows):
	// each height recovers continuous history from scrollback and accepts ONLY
	// the real transcript while rejecting a conflicting transcript that shares
	// option 2.
	realSess := "ebbbbbbb-1111-4222-8333-444444444401"
	conflictSess := "ebbbbbbb-1111-4222-8333-444444444402"
	for _, htc := range []struct {
		name    string
		rows    int
		maxOpts int
	}{
		{name: "pane_zero_regular_options", rows: 6, maxOpts: 0},
		{name: "pane_option2_only", rows: 7, maxOpts: 1},
		{name: "pane_full_options", rows: 16, maxOpts: 2},
	} {
		t.Run(htc.name, func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			writeServerAgyTranscript(t, home, realSess, []string{
				agyTranscriptAskJSON(t, 51, []map[string]any{
					{"question": "本物のWrite-in質問", "options": []string{"本物の案A", "本物の案B"}, "is_multi_select": false},
				}),
			})
			writeServerAgyTranscript(t, home, conflictSess, []string{
				agyTranscriptAskJSON(t, 52, []map[string]any{
					{"question": "矛盾する別の質問", "options": []string{"別の案1", "本物の案B"}, "is_multi_select": false},
				}),
			})
			s, p, _ := screenAgyTerminalWithPresence(t, 120, htc.rows, home, realSess)
			paintScreen(p, strings.Join(expandedFull, "\n"))
			p.ReplayHistory("")

			// Sanity: confirm visible screenLines alone match the intended clipping level.
			_, screenOnly, _, _, _ := p.ReadScreenPromptSnapshot()
			raw := screenprompt.Parse("agy", screenOnly)
			if raw == nil {
				raw = screenprompt.ParseAgyTranscriptCandidate(screenOnly)
			}
			if raw == nil || len(raw.Params.Options) != htc.maxOpts {
				t.Fatalf("unexpected visible option count for rows=%d: raw=%+v", htc.rows, raw)
			}

			// 1. Decision scanning path (readScreenPromptObserved).
			var obsPrompt *screenprompt.Prompt
			s.app.Do(func() {
				obsPrompt, _, _, _, _, _ = s.readScreenPromptObserved(1)
			})
			if obsPrompt == nil || len(obsPrompt.Params.Options) != 2 || !strings.Contains(obsPrompt.TextValue, "ライブ入力本文") {
				t.Fatalf("readScreenPromptObserved failed recovery for rows=%d: %+v", htc.rows, obsPrompt)
			}

			// 2. Answer pre-write path (parseLiveAgyPromptForPane).
			livePrompt := parseLiveAgyPromptForPane(p)
			if livePrompt == nil || len(livePrompt.Params.Options) != 2 || !strings.Contains(livePrompt.TextValue, "ライブ入力本文") {
				t.Fatalf("parseLiveAgyPromptForPane failed recovery for rows=%d: %+v", htc.rows, livePrompt)
			}

			// 3. Live transcript edit verification accepts realSess:51 and rejects conflictSess:52.
			realIDBytes, err := json.Marshal([]any{"agy", realSess, 51, 1})
			if err != nil {
				t.Fatal(err)
			}
			if !s.verifyAgyTranscriptEditLiveForPane(1, p, livePrompt, string(realIDBytes)) {
				t.Fatalf("verifyAgyTranscriptEditLiveForPane rejected real transcript for rows=%d", htc.rows)
			}
			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			if err := os.Rename(filepath.Join(presDir, realSess+".lock"), filepath.Join(presDir, conflictSess+".lock")); err != nil {
				t.Fatal(err)
			}
			conflictIDBytes, err := json.Marshal([]any{"agy", conflictSess, 52, 1})
			if err != nil {
				t.Fatal(err)
			}
			if s.verifyAgyTranscriptEditLiveForPane(1, p, livePrompt, string(conflictIDBytes)) {
				t.Fatalf("verifyAgyTranscriptEditLiveForPane accepted conflicting transcript for rows=%d", htc.rows)
			}
		})
	}
}

// Verifies R14 P1-D: when visible rows alone require transcript verification
// (AgyTranscriptOnly), recovering the full heading and option 1 from scrollback
// MUST preserve AgyTranscriptOnly=true so:
//   - a conflicting live transcript creates 0 decisions and writes 0 bytes;
//   - a matching live transcript creates an agyIdentity-bound decision and
//     answers option 2 with "\r".
func TestAgyHistoryRecoveryPreservesTranscriptOnlyAndBlocksConflictingDecisionAndAnswer(t *testing.T) {
	fullChoice := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 旧質問",
		"",
		"  1. 旧案",
		"> 2. 保留",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")

	t.Run("conflicting_transcript_creates_no_decision_and_zero_bytes", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sess := "eccccccc-1111-4aaa-8111-111111111101"
		writeServerAgyTranscript(t, home, sess, []string{
			agyTranscriptAskJSON(t, 70, []map[string]any{
				{"question": "新質問", "options": []string{"新案", "保留"}, "is_multi_select": false},
			}),
		})
		// 5-row viewport: history holds "Question 1/1: 旧質問" + "  1. 旧案";
		// visible rows start at "> 2. 保留", "  3. Write-in...", blank, footer, status.
		s, p, written := screenAgyTerminalWithPresence(t, 120, 5, home, sess)
		s.app.Do(func() {
			s.app.SetReported(1, "agy", "blocked")
			s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sess, Source: "observed:file"})
		})
		paintScreen(p, fullChoice)
		p.ReplayHistory("")

		// Confirm visible alone is clipped at option 2 while recovery retains AgyTranscriptOnly=true.
		var obs *screenprompt.Prompt
		s.app.Do(func() { obs, _, _, _, _, _ = s.readScreenPromptObserved(1) })
		if obs == nil || !obs.AgyTranscriptOnly || len(obs.Params.Options) != 2 {
			t.Fatalf("expected AgyTranscriptOnly=true with 2 recovered options, got %+v", obs)
		}

		// Scan past agyTranscriptWait: must NEVER create an unverified decision!
		for range 8 {
			scanScreen(s)
			time.Sleep(85 * time.Millisecond)
		}
		store, err := s.db()
		if err != nil {
			t.Fatal(err)
		}
		all, err := store.Decisions("pending")
		if err != nil {
			t.Fatal(err)
		}
		if len(all) != 0 {
			t.Fatalf("conflicting history-recovered prompt created %d decision(s) without transcript match (R14 P1-D)", len(all))
		}
		if got := readTestInput(t, written); got != "" {
			t.Fatalf("expected 0 PTY bytes on conflicting transcript, got %q", got)
		}
	})

	t.Run("matching_transcript_creates_bound_decision_and_answers", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sess := "eccccccc-2222-4bbb-8222-222222222202"
		writeServerAgyTranscript(t, home, sess, []string{
			agyTranscriptAskJSON(t, 71, []map[string]any{
				{"question": "旧質問", "options": []string{"旧案", "保留"}, "is_multi_select": false},
			}),
		})
		s, p, written := screenAgyTerminalWithPresence(t, 120, 5, home, sess)
		s.app.Do(func() {
			s.app.SetReported(1, "agy", "blocked")
			s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sess, Source: "observed:file"})
		})
		paintScreen(p, fullChoice)
		p.ReplayHistory("")

		store, err := s.db()
		if err != nil {
			t.Fatal(err)
		}
		var decision api.Decision
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			scanScreen(s)
			all, err := store.Decisions("pending")
			if err != nil {
				t.Fatal(err)
			}
			if len(all) == 1 {
				decision = all[0]
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if decision.DecisionID == "" {
			t.Fatal("matching history-recovered prompt did not create decision (R14 P1-D)")
		}
		var boundID string
		s.app.Do(func() {
			if w := s.screenPrompts.watches[1]; w != nil {
				boundID = w.agyIdentity
			}
		})
		if boundID == "" {
			t.Fatal("history-recovered decision missing agyIdentity binding (R14 P1-D)")
		}
		ans := answerScreen(s, decision, "2", nil)
		if ans.Err != nil {
			t.Fatalf("answer option 2 failed: %+v", ans.Err)
		}
		waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
	})
}

// Verifies R14 P1-E:
//   - Stale "> 1. 本物の案A" left in scrollback history while visible viewport
//     shows "  2. 本物の案B" + "> 3. Write-in..." + empty editor MUST be
//     sanitized so mail, decision scanning, and pre-write answer re-checks
//     ALL recover option 1 & heading, rejecting a conflicting prompt sharing
//     option 2 and accepting only the real prompt;
//   - Existing offscreen-cursor rejection (cursor ONLY in history, none in
//     visible rows -> Cursor == -1 -> screen_prompt_unsupported, 0 bytes) is
//     preserved;
//   - Contiguous prior option in broken unrecoverable history fails closed.
func TestAgyHistoryStaleCursorSanitizedForRecoveryWhilePreservingOffscreenCursorReject(t *testing.T) {
	staleCursorExpanded := []string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 本物のWrite-in質問",
		"",
		"> 1. 本物の案A",
		"  2. 本物の案B",
		"> 3. Write-in...",
		"",
		"Your answer:",
		"",
		"enter Submit · esc Back",
		"esc to cancel                         auto · Gemini Neon · high",
	}

	qReal := session.AgyQuestion{StepIndex: 80, Index: 1, Total: 1, Question: "本物のWrite-in質問", Options: []string{"本物の案A", "本物の案B"}}
	qConflict := session.AgyQuestion{StepIndex: 81, Index: 1, Total: 1, Question: "矛盾する別質問", Options: []string{"別案1", "本物の案B"}}
	origReal := screenprompt.Parse("agy", []string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 本物のWrite-in質問",
		"",
		"> 1. 本物の案A",
		"  2. 本物の案B",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	})
	origConflict := screenprompt.Parse("agy", []string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 矛盾する別質問",
		"",
		"> 1. 別案1",
		"  2. 本物の案B",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	})

	// 1-3. Run across ALL 5 history cursor markers (❯, ›, >, ▶, ▸) (R15 P1-4).
	for _, mcase := range []struct {
		name   string
		marker string
	}{
		{name: "gt", marker: ">"},
		{name: "heavy_angle", marker: "❯"},
		{name: "single_angle", marker: "›"},
		{name: "black_right_triangle", marker: "▶"},
		{name: "small_right_triangle", marker: "▸"},
	} {
		t.Run("marker_"+mcase.name, func(t *testing.T) {
			expanded := append([]string(nil), staleCursorExpanded...)
			expanded[4] = mcase.marker + " 1. 本物の案A"
			vis := expanded[5:]

			// 1. Mail selection recovers option 1 & heading past stale history cursor.
			sel, ok := agySelectAskLines(vis, expanded)
			if !ok || !agyVisibleScreenMatchesPendingLines(sel, []session.AgyQuestion{qReal}) {
				t.Fatalf("marker=%s mail selection failed to recover past stale history cursor (R15 P1-4): ok=%v sel=%q", mcase.marker, ok, sel)
			}
			if agyVisibleScreenMatchesPendingLines(sel, []session.AgyQuestion{qConflict}) {
				t.Fatalf("marker=%s mail selection falsely matched conflicting prompt (R15 P1-4)", mcase.marker)
			}

			// 2. Real pane readScreenPromptObserved / parseLiveAgyPromptForPane /
			//    verifyAgyTranscriptEditLiveForPane / agyPromptMatchesView.
			t.Run("real_pane_stale_history_cursor_empty_editor", func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				realSess := "eddddddd-1111-4aaa-8111-111111111101"
				conflictSess := "eddddddd-2222-4bbb-8222-222222222202"
				writeServerAgyTranscript(t, home, realSess, []string{
					agyTranscriptAskJSON(t, 80, []map[string]any{
						{"question": "本物のWrite-in質問", "options": []string{"本物の案A", "本物の案B"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, conflictSess, []string{
					agyTranscriptAskJSON(t, 81, []map[string]any{
						{"question": "矛盾する別質問", "options": []string{"別案1", "本物の案B"}, "is_multi_select": false},
					}),
				})
				s, p, _ := screenAgyTerminalWithPresence(t, 120, 7, home, realSess)
				paintScreen(p, strings.Join(expanded, "\n"))
				p.ReplayHistory("")

				var obs *screenprompt.Prompt
				s.app.Do(func() { obs, _, _, _, _, _ = s.readScreenPromptObserved(1) })
				if obs == nil || len(obs.Params.Options) != 2 || obs.Params.Options[0].Label != "本物の案A" {
					t.Fatalf("marker=%s readScreenPromptObserved failed: %+v", mcase.marker, obs)
				}
				live := parseLiveAgyPromptForPane(p)
				if live == nil || len(live.Params.Options) != 2 || live.Params.Options[0].Label != "本物の案A" {
					t.Fatalf("marker=%s parseLiveAgyPromptForPane failed: %+v", mcase.marker, live)
				}
				if !agyPromptMatchesView(origReal, nil, origReal.Signature(), live, true) {
					t.Fatalf("marker=%s agyPromptMatchesView rejected real prompt", mcase.marker)
				}
				if agyPromptMatchesView(origConflict, nil, origConflict.Signature(), live, true) {
					t.Fatalf("marker=%s agyPromptMatchesView accepted conflicting prompt", mcase.marker)
				}
				realIDBytes, err := json.Marshal([]any{"agy", realSess, 80, 1})
				if err != nil {
					t.Fatal(err)
				}
				if !s.verifyAgyTranscriptEditLiveForPane(1, p, live, string(realIDBytes)) {
					t.Fatalf("marker=%s verifyAgyTranscriptEditLiveForPane rejected real prompt", mcase.marker)
				}
				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, realSess+".lock"), filepath.Join(presDir, conflictSess+".lock")); err != nil {
					t.Fatal(err)
				}
				conflictIDBytes, err := json.Marshal([]any{"agy", conflictSess, 81, 1})
				if err != nil {
					t.Fatal(err)
				}
				if s.verifyAgyTranscriptEditLiveForPane(1, p, live, string(conflictIDBytes)) {
					t.Fatalf("marker=%s verifyAgyTranscriptEditLiveForPane accepted conflicting prompt", mcase.marker)
				}
			})

			// 3. History-only cursor (no cursor in visible rows) MUST still keep
			//    Cursor == -1 and refuse answering with screen_prompt_unsupported (0 bytes).
			t.Run("history_only_cursor_still_refuses_answer", func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sess := "eddddddd-3333-4ccc-8333-333333333303"
				writeServerAgyTranscript(t, home, sess, []string{
					agyTranscriptAskJSON(t, 82, []map[string]any{
						{"question": "履歴カーソルのみの質問", "options": []string{"案A", "案B"}, "is_multi_select": false},
					}),
				})
				s, p, written := screenAgyTerminalWithPresence(t, 120, 5, home, sess)
				s.app.Do(func() {
					s.app.SetReported(1, "agy", "blocked")
					s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sess, Source: "observed:file"})
				})
				paintScreen(p, strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 履歴カーソルのみの質問",
					"",
					mcase.marker + " 1. 案A",
					"  2. 案B",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"))
				p.ReplayHistory("")

				live := parseLiveAgyPromptForPane(p)
				if live == nil || live.Cursor != -1 {
					t.Fatalf("marker=%s history-only cursor leaked into live.Cursor: %+v", mcase.marker, live)
				}
				store, err := s.db()
				if err != nil {
					t.Fatal(err)
				}
				var decision api.Decision
				deadline := time.Now().Add(2 * time.Second)
				for time.Now().Before(deadline) {
					scanScreen(s)
					all, err := store.Decisions("pending")
					if err != nil {
						t.Fatal(err)
					}
					if len(all) == 1 {
						decision = all[0]
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				if decision.DecisionID == "" {
					t.Fatalf("marker=%s expected decision for history-only cursor question", mcase.marker)
				}
				ans := answerScreen(s, decision, "2", nil)
				if ans.Err == nil || ans.Err.Code != "screen_prompt_unsupported" {
					t.Fatalf("marker=%s expected screen_prompt_unsupported, got %+v", mcase.marker, ans.Err)
				}
				if got := readTestInput(t, written); got != "" {
					t.Fatalf("marker=%s expected 0 bytes for offscreen cursor, got %q", mcase.marker, got)
				}
			})
		})
	}

	// 4. Contiguous prior option under a broken header recovers option 1 to
	//    reject conflicting prompts; truly unparseable contiguous option 1
	//    (e.g. checkbox-like row inside single-select) MUST fail closed rather
	//    than falling back to visible option 2 alone.
	brokenHeaderContiguous := []string{
		"Question 2/1: 壊れたヘッダー",
		"",
		"  1. 本物の案A",
		"  2. 本物の案B",
		"> 3. Write-in...",
		"",
		"Your answer:",
		"",
		"enter Submit · esc Back",
		"esc to cancel                         auto · Gemini Neon · high",
	}
	brokenHeaderVisible := brokenHeaderContiguous[3:]
	if got := parseAgyPromptFromSnapshot(brokenHeaderVisible, brokenHeaderVisible, brokenHeaderContiguous); got == nil || !got.AgyTranscriptOnly || len(got.Params.Options) != 2 || got.Params.Options[0].Label != "本物の案A" {
		t.Fatalf("broken header contiguous history did not recover option 1 safely (R14 P1-E): %+v", got)
	} else if agyPromptMatchesView(origConflict, nil, origConflict.Signature(), got, true) {
		t.Fatal("broken header contiguous history falsely matched conflicting prompt (R14 P1-E)")
	}

	unparseableContiguous := []string{
		"  1. [ ] 壊れたチェック行",
		"  2. 本物の案B",
		"> 3. Write-in...",
		"",
		"Your answer:",
		"",
		"enter Submit · esc Back",
		"esc to cancel                         auto · Gemini Neon · high",
	}
	unparseableVisible := unparseableContiguous[1:]
	if got := parseAgyPromptFromSnapshot(unparseableVisible, unparseableVisible, unparseableContiguous); got != nil {
		t.Fatalf("unparseable contiguous history fell back to visible option 2 alone (R14 P1-E): %+v", got)
	}
	selBroken, okBroken := agySelectAskLines(unparseableVisible, unparseableContiguous)
	if !okBroken {
		t.Fatal("unparseable contiguous history must still block mail")
	}
	if agyVisibleScreenMatchesPendingLines(selBroken, []session.AgyQuestion{qConflict}) {
		t.Fatal("unparseable contiguous history matched conflicting prompt via visible option 2 alone (R14 P1-E)")
	}
}

// Verifies R14 P2-A: confirming the original same question during UserActive
// resets general w.mismatches (while keeping clearNonAskStreak isolated), so a
// single partial-redraw miss right after returning to normal scanning does NOT
// cancel the watch.
func TestScreenPromptUserActiveSameQuestionResetsGeneralMismatchesOnReturn(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "eeeeeeee-1111-4aaa-8111-111111111101"
	t33 := time.Now().Add(-5 * time.Second)
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
			{"question": "通常走査復帰のmismatchesリセット確認", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})

	s, p, _ := screenAgyTerminalWithPresence(t, 120, 14, home, sessionID)
	s.app.Do(func() {
		s.app.SetReported(1, "agy", "blocked")
		s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessionID, Source: "observed:file"})
	})
	askScreen := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 通常走査復帰のmismatchesリセット確認",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	partialHeadingOnly := "Question 1/1: 通常走査復帰のmismatchesリセット確認\n"
	paintScreen(p, askScreen)
	p.ReplayHistory("")

	waitPromptCondition(t, func() bool {
		scanScreen(s)
		var ok bool
		s.app.Do(func() {
			w := s.screenPrompts.watches[1]
			ok = w != nil && !w.resolved && w.prompt != nil && w.prompt.AgyQuestion
		})
		return ok
	})

	// Seed general w.mismatches=1 from a normal scan, then enter UserActive.
	s.app.Do(func() { s.screenPrompts.watches[1].mismatches = 1 })
	p.RecordKeyInput()

	// Re-observe the exact same full question while UserActive -> MUST reset w.mismatches to 0.
	scanScreen(s)
	var mismatchesAfterConfirm int
	s.app.Do(func() {
		if w := s.screenPrompts.watches[1]; w != nil {
			mismatchesAfterConfirm = w.mismatches
		}
	})
	if mismatchesAfterConfirm != 0 {
		t.Fatalf("same question re-confirmed during UserActive did not reset general w.mismatches (R14 P2-A): got %d", mismatchesAfterConfirm)
	}

	// Wait for UserActive to expire and return to normal scanning, then observe
	// ONE partial redraw frame -> watch MUST survive (mismatches goes 0 -> 1, not 2).
	waitPromptCondition(t, func() bool { return !p.UserActive() })
	paintScreen(p, partialHeadingOnly)
	p.ReplayHistory("")
	scanScreen(s)
	var watchPresent bool
	var mismatchesAfterPartial int
	s.app.Do(func() {
		if w := s.screenPrompts.watches[1]; w != nil {
			watchPresent = true
			mismatchesAfterPartial = w.mismatches
		}
	})
	if !watchPresent || mismatchesAfterPartial != 1 {
		t.Fatalf("single partial redraw right after returning from UserActive canceled watch (R14 P2-A): present=%v mismatches=%d", watchPresent, mismatchesAfterPartial)
	}
}

// Verifies R15 P1-2: complete ("Question X/Y:", !Truncated) prompts recovered
// from history with AgyTranscriptOnly=true MUST NOT match a distinct shorter
// complete question ("本番で実行しますか？" vs "実行しますか？") via suffix
// matching or Contains — neither during pending Enter verification nor when
// binding a new decision to transcript.
func TestAgyCompleteRecoveredPromptRejectsShorterCompleteQuestionOnPendingEnterAndBind(t *testing.T) {
	longPrompt := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 本番で実行しますか？",
		"",
		"  1. はい",
		"> 2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	shortPrompt := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 実行しますか？",
		"",
		"  1. はい",
		"> 2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")

	for _, swapScreen := range []bool{true, false} {
		name := "same_question_sends_CR_once"
		if swapScreen {
			name = "swapped_shorter_complete_question_aborts_0_bytes"
		}
		t.Run(name, func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "ef111111-1111-4aaa-8111-111111111101"
			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSON(t, 90, []map[string]any{
					{"question": "本番で実行しますか？", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
				}),
			})
			// 5-row viewport: heading & option 1 sit in history; AgyTranscriptOnly=true, Truncated=false.
			s, p, written := screenAgyTerminalWithPresence(t, 120, 5, home, sess)
			s.app.Do(func() {
				s.app.SetReported(1, "agy", "blocked")
				s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sess, Source: "observed:file"})
			})
			paintScreen(p, longPrompt)
			p.ReplayHistory("")

			store, err := s.db()
			if err != nil {
				t.Fatal(err)
			}
			var decision api.Decision
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				scanScreen(s)
				all, err := store.Decisions("pending")
				if err != nil {
					t.Fatal(err)
				}
				if len(all) == 1 {
					decision = all[0]
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if decision.DecisionID == "" {
				t.Fatal("timed out waiting for decision on longPrompt")
			}

			_, files, err := s.sup.PauseHandoff()
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range files {
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
			}
			ansDone := make(chan api.Response, 1)
			go func() { ansDone <- answerScreen(s, decision, "2", nil) }()
			waitPromptCondition(t, func() bool { return p.InputBacklog() > 0 })

			if swapScreen {
				// Replace screen with shorter complete prompt "実行しますか？" while
				// live transcript still holds "本番で実行しますか？".
				paintScreen(p, shortPrompt)
				p.ReplayHistory("")
			}
			s.sup.ResumeHandoff()

			select {
			case <-ansDone:
			case <-time.After(4 * time.Second):
				t.Fatal("timed out waiting for answerScreen")
			}
			if swapScreen {
				waitPromptCondition(t, func() bool {
					var finished bool
					var derr error
					s.app.Do(func() {
						if w := s.screenPrompts.watches[1]; w != nil {
							finished, derr = w.deliveryFinished, w.deliveryErr
						}
					})
					return finished && derr != nil
				})
				if got := readTestInput(t, written); got != "" {
					t.Fatalf("shorter complete question leaked Enter %q (R15 P1-2)", got)
				}
			} else {
				waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
			}
		})
	}

	// New scan binding: short complete screen "実行しますか？" MUST NOT bind to
	// longer transcript question "本番で実行しますか？".
	t.Run("short_complete_screen_does_not_bind_to_longer_transcript", func(t *testing.T) {
		pShort := screenprompt.Parse("agy", strings.Split(shortPrompt, "\n"))
		if pShort == nil || pShort.Truncated {
			t.Fatalf("expected non-truncated shortPrompt, got %+v", pShort)
		}
		qLong := session.AgyQuestion{StepIndex: 91, Index: 1, Total: 1, Question: "本番で実行しますか？", Options: []string{"はい", "いいえ"}}
		if matchAgyQuestion(pShort, qLong) {
			t.Fatal("complete short screen bound to longer transcript question (R15 P1-2)")
		}
		pShort.AgyTranscriptOnly = true
		if matchAgyQuestion(pShort, qLong) {
			t.Fatal("AgyTranscriptOnly complete short screen bound to longer transcript question (R15 P1-2)")
		}
	})
}

// Verifies R15 P1-3: if a live re-read becomes AgyTranscriptOnly=true (requiring
// transcript verification) while the expected agyIdentity is empty, both
// initial-transcript-only delivery and post-acceptance scroll into history MUST
// abort with 0 PTY bytes.
func TestAgyAnswerRefusesEmptyIdentityWhenScreenBecomesTranscriptOnly(t *testing.T) {
	fullList := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 受付時は完全一覧の質問",
		"",
		"  1. 案1",
		"> 2. 案2",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")

	t.Run("initially_transcript_only_empty_id_refused", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sess := "ef222222-1111-4aaa-8111-111111111101"
		s, p, written := screenAgyTerminalWithPresence(t, 120, 5, home, sess)
		paintScreen(p, fullList)
		p.ReplayHistory("")
		var cur *screenprompt.Prompt
		s.app.Do(func() { cur = s.readScreenPrompt(1) })
		if cur == nil || !cur.AgyTranscriptOnly {
			t.Fatalf("expected initial AgyTranscriptOnly prompt, got %+v", cur)
		}
		opt2 := "2"
		if err := s.deliverScreenAnswer(1, cur.Signature(), cur, api.DecisionAnswer{OptionID: &opt2}, false, ""); err == nil {
			t.Fatal("deliverScreenAnswer succeeded on AgyTranscriptOnly with empty agyIdentity (R15 P1-3)")
		}
		if got := readTestInput(t, written); got != "" {
			t.Fatalf("expected 0 PTY bytes, got %q", got)
		}
	})

	t.Run("becomes_transcript_only_after_enqueue_with_empty_id_aborts_0_bytes", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sess := "ef222222-2222-4bbb-8222-222222222202"
		// No transcript at acceptance time so full list creates a decision with agyIdentity=="".
		s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sess)
		s.app.Do(func() {
			s.app.SetReported(1, "agy", "blocked")
		})
		paintScreen(p, fullList)
		p.ReplayHistory("")

		store, err := s.db()
		if err != nil {
			t.Fatal(err)
		}
		var decision api.Decision
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			scanScreen(s)
			all, err := store.Decisions("pending")
			if err != nil {
				t.Fatal(err)
			}
			if len(all) == 1 {
				decision = all[0]
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if decision.DecisionID == "" {
			t.Fatal("timed out waiting for decision on full list")
		}
		var initID string
		s.app.Do(func() {
			if w := s.screenPrompts.watches[1]; w != nil {
				initID = w.agyIdentity
			}
		})
		if initID != "" {
			t.Fatalf("expected empty agyIdentity for unverified full list, got %q", initID)
		}

		// Pause writer BEFORE answering so Enter waits in PTY queue.
		_, files, err := s.sup.PauseHandoff()
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
		ansDone := make(chan api.Response, 1)
		go func() { ansDone <- answerScreen(s, decision, "2", nil) }()
		waitPromptCondition(t, func() bool { return p.InputBacklog() > 0 })

		// While Enter waits, shrink viewport to 5 rows so heading + option 1 move
		// into scrollback (live re-read becomes AgyTranscriptOnly=true!) and live
		// transcript changes to a different question/option 1.
		writeServerAgyTranscript(t, home, sess, []string{
			agyTranscriptAskJSON(t, 95, []map[string]any{
				{"question": "切り替わった別の質問", "options": []string{"別の案1", "案2"}, "is_multi_select": false},
			}),
		})
		s.sup.Resize(1, 120, 5)
		paintScreen(p, fullList)
		p.ReplayHistory("")
		liveNow := parseLiveAgyPromptForPane(p)
		if liveNow == nil || !liveNow.AgyTranscriptOnly {
			t.Fatalf("expected resized screen to become AgyTranscriptOnly=true, got %+v", liveNow)
		}

		s.sup.ResumeHandoff()
		select {
		case <-ansDone:
		case <-time.After(4 * time.Second):
			t.Fatal("timed out waiting for answerScreen")
		}
		waitPromptCondition(t, func() bool {
			var finished bool
			var derr error
			s.app.Do(func() {
				if w := s.screenPrompts.watches[1]; w != nil {
					finished, derr = w.deliveryFinished, w.deliveryErr
				}
			})
			return finished && derr != nil
		})
		if got := readTestInput(t, written); got != "" {
			t.Fatalf("empty agyIdentity leaked Enter %q after screen became AgyTranscriptOnly (R15 P1-3)", got)
		}
	})

	// R16 P1-3: full list -> screenInputOnce re-read sees AgyTranscriptOnly=true
	// with empty agyIdentity -> enqueue ITSELF MUST fail (even if the screen
	// later returns to a full list) with 0 PTY bytes.
	t.Run("becomes_transcript_only_at_enqueue_reread_refuses_enqueue", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sess := "ef222222-3333-4ccc-8333-333333333303"
		s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sess)
		s.app.Do(func() { s.app.SetReported(1, "agy", "blocked") })
		paintScreen(p, fullList)
		p.ReplayHistory("")

		store, err := s.db()
		if err != nil {
			t.Fatal(err)
		}
		var decision api.Decision
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			scanScreen(s)
			all, err := store.Decisions("pending")
			if err != nil {
				t.Fatal(err)
			}
			if len(all) == 1 {
				decision = all[0]
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if decision.DecisionID == "" {
			t.Fatal("timed out waiting for decision on full list")
		}
		var sig string
		s.app.Do(func() {
			if w := s.screenPrompts.watches[1]; w != nil {
				sig = w.signature
			}
		})

		// Shrink viewport so screenInputOnce's pre-enqueue re-read sees AgyTranscriptOnly=true
		// with empty agyIdentity -> screenInputChecked MUST fail at enqueue time.
		s.sup.Resize(1, 120, 5)
		paintScreen(p, fullList)
		p.ReplayHistory("")
		cursor1 := 1
		if err := s.screenInputChecked(1, sig, "\r", true, nil, &cursor1); err == nil {
			t.Fatal("screenInputChecked enqueued Enter while re-read was AgyTranscriptOnly with empty agyIdentity (R16 P1-3)")
		}
		if p.InputBacklog() != 0 {
			t.Fatalf("expected 0 PTY backlog after refused enqueue, got %d", p.InputBacklog())
		}
		// Even after restoring the 14-row full list, 0 bytes were ever written.
		s.sup.Resize(1, 120, 14)
		paintScreen(p, fullList)
		p.ReplayHistory("")
		if got := readTestInput(t, written); got != "" {
			t.Fatalf("expected 0 PTY bytes after refused enqueue, got %q", got)
		}
	})
}

// Verifies R16 P1-4: agyPromptMatchesView NEVER relies solely on generic
// Signature() for agy prompts, so with empty agyIdentity:
//   - swapping "→ Next" (Total=2) <-> "enter Submit All" (Total=1) aborts CR
//     with 0 bytes (same screen sends CR once);
//   - swapping "待機時間を (5s) に変更" <-> "待機時間を (30s) に変更" aborts CR
//     with 0 bytes (preserving meaningful numbers rather than stableText stripping).
func TestAgyEmptyIdentityRejectsFinalityAndNumericBodyChanges(t *testing.T) {
	nextScreen := strings.Join([]string{
		"共通の末尾文です。",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · → Next · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	submitAllScreen := strings.Join([]string{
		"共通の末尾文です。",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Submit All · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	body5sScreen := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 待機時間を (5s) に変更しますか？",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	body30sScreen := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 待機時間を (30s) に変更しますか？",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")

	for _, tc := range []struct {
		name     string
		initial  string
		swapped  string
		wantSend bool
	}{
		{name: "next_to_submit_all_aborts_0_bytes", initial: nextScreen, swapped: submitAllScreen, wantSend: false},
		{name: "next_same_screen_sends_CR_once", initial: nextScreen, swapped: nextScreen, wantSend: true},
		{name: "5s_to_30s_body_aborts_0_bytes", initial: body5sScreen, swapped: body30sScreen, wantSend: false},
		{name: "5s_same_screen_sends_CR_once", initial: body5sScreen, swapped: body5sScreen, wantSend: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "ef333333-1111-4aaa-8111-111111111101"
			// No transcript -> decision is created with empty agyIdentity.
			s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sess)
			s.app.Do(func() { s.app.SetReported(1, "agy", "blocked") })
			paintScreen(p, tc.initial)
			p.ReplayHistory("")

			store, err := s.db()
			if err != nil {
				t.Fatal(err)
			}
			var decision api.Decision
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				scanScreen(s)
				all, err := store.Decisions("pending")
				if err != nil {
					t.Fatal(err)
				}
				if len(all) == 1 {
					decision = all[0]
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if decision.DecisionID == "" {
				t.Fatal("timed out waiting for decision")
			}

			_, files, err := s.sup.PauseHandoff()
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range files {
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
			}
			ansDone := make(chan api.Response, 1)
			go func() { ansDone <- answerScreen(s, decision, "1", nil) }()
			waitPromptCondition(t, func() bool { return p.InputBacklog() > 0 })

			if tc.swapped != tc.initial {
				paintScreen(p, tc.swapped)
				p.ReplayHistory("")
			}
			s.sup.ResumeHandoff()
			select {
			case <-ansDone:
			case <-time.After(4 * time.Second):
				t.Fatal("timed out waiting for answerScreen")
			}
			if tc.wantSend {
				waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
			} else {
				waitPromptCondition(t, func() bool {
					var finished bool
					var derr error
					s.app.Do(func() {
						if w := s.screenPrompts.watches[1]; w != nil {
							finished, derr = w.deliveryFinished, w.deliveryErr
						}
					})
					return finished && derr != nil
				})
				if got := readTestInput(t, written); got != "" {
					t.Fatalf("%s leaked CR %q (R16 P1-4)", tc.name, got)
				}
			}
		})
	}
}

// Verifies R16 P1-5: after restart/handoff (no in-memory watch), when DB holds
// a pending decision D already bound to agy step 200:
//   - if live transcript is a new identical-text step 202, reuseScreenPrompt
//     MUST NOT reuse D(200) or re-point D at step 202, and answering D(200)
//     writes 0 PTY bytes to step 202;
//   - contrast when live transcript is STILL step 200 MUST reuse D(200) and
//     deliver the answer successfully.
func TestAgyRestoreNeverReusesDecisionBoundToDifferentStep(t *testing.T) {
	askScreen := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 同じ文面の引き継ぎ質問",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")

	for _, liveStep := range []int{202, 200} {
		name := fmt.Sprintf("live_step_%d", liveStep)
		t.Run(name, func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "ef444444-1111-4aaa-8111-111111111101"
			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSON(t, 200, []map[string]any{
					{"question": "同じ文面の引き継ぎ質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
				}),
			})

			s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sess)
			s.app.Do(func() {
				s.app.SetReported(1, "agy", "blocked")
				s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sess, Source: "observed:file"})
			})
			paintScreen(p, askScreen)
			p.ReplayHistory("")

			store, err := s.db()
			if err != nil {
				t.Fatal(err)
			}
			var dec200 api.Decision
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				scanScreen(s)
				all, err := store.Decisions("pending")
				if err != nil {
					t.Fatal(err)
				}
				if len(all) == 1 {
					dec200 = all[0]
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if dec200.DecisionID == "" {
				t.Fatal("timed out creating step 200 decision")
			}
			var bound200 string
			s.app.Do(func() {
				if w := s.screenPrompts.watches[1]; w != nil {
					bound200 = w.agyIdentity
				}
			})
			if bound200 == "" {
				t.Fatal("expected step 200 decision to have bound agyIdentity")
			}

			// Simulate server restart / handoff: clear all in-memory watches & transcript caches
			// while dec200 remains pending and bound to step 200 in SQLite!
			s.app.Do(func() {
				delete(s.screenPrompts.watches, 1)
				delete(s.screenPrompts.agyTranscripts, 1)
			})

			if liveStep == 202 {
				writeServerAgyTranscript(t, home, sess, []string{
					agyTranscriptAskJSON(t, 200, []map[string]any{
						{"question": "同じ文面の引き継ぎ質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
					}),
					`{"step_index":200,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
					agyTranscriptAskJSON(t, 202, []map[string]any{
						{"question": "同じ文面の引き継ぎ質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
					}),
				})
			}

			// Re-scan after restart until watch is restored with bound identity.
			var activeDecID, activeAgyID string
			deadline = time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				scanScreen(s)
				s.app.Do(func() {
					if w := s.screenPrompts.watches[1]; w != nil && w.decisionID != "" && w.agyIdentity != "" {
						activeDecID = w.decisionID
						activeAgyID = w.agyIdentity
					}
				})
				if activeDecID != "" {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if activeDecID == "" {
				t.Fatalf("timed out restoring watch for liveStep=%d", liveStep)
			}

			if liveStep == 202 {
				if activeDecID == dec200.DecisionID {
					t.Fatalf("restored watch reused step 200 decision %s for step 202 (agyID=%q, R16 P1-5)", dec200.DecisionID, activeAgyID)
				}
				ans := answerScreen(s, dec200, "1", nil)
				if ans.Err == nil {
					t.Fatalf("answering old step 200 decision unexpectedly succeeded against step 202 (R16 P1-5)")
				}
				if got := readTestInput(t, written); got != "" {
					t.Fatalf("old step 200 decision leaked PTY bytes %q into step 202 (R16 P1-5)", got)
				}
			} else {
				if activeDecID != dec200.DecisionID {
					t.Fatalf("same step 200 did not reuse decision %s (got %s, R16 P1-5)", dec200.DecisionID, activeDecID)
				}
				ans := answerScreen(s, dec200, "1", nil)
				if ans.Err != nil {
					t.Fatalf("answering reused step 200 decision failed: %+v", ans.Err)
				}
				waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
			}
		})
	}
}

// Verifies R17 P1-A: validateScreenAnswer checks agyPromptMatchesView BEFORE
// overwriting w.prompt or calling AnswerDecision, so swapping (1) body "(5s)" ->
// "(30s)", (2) option numeric diff "(5s)" -> "(30s)", or (3) clipped
// "→ Next" -> "enter Submit All" right before the answer API call rejects with
// ErrDecisionStale, never marks the decision answered, and writes 0 PTY bytes
// (contrast: unchanged screen delivers CR once).
func TestAgyValidateScreenAnswerRejectsPreAcceptNumericAndFinalitySwap(t *testing.T) {
	body5s := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 待機時間を (5s) に変更しますか？",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	body30s := strings.Replace(body5s, "(5s)", "(30s)", 1)

	opt5s := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 待機時間を選んでください",
		"",
		"> 1. 待機 (5s)",
		"  2. キャンセル",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	opt30s := strings.Replace(opt5s, "(5s)", "(30s)", 1)

	nextClipped := strings.Join([]string{
		"共通の末尾文です。",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · → Next · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	submitAllClipped := strings.Replace(nextClipped, "enter Select · → Next · esc Skip", "enter Submit All · esc Skip", 1)

	for _, tc := range []struct {
		name     string
		initial  string
		swapped  string
		wantSend bool
	}{
		{name: "body_5s_to_30s_rejected", initial: body5s, swapped: body30s, wantSend: false},
		{name: "option_5s_to_30s_rejected", initial: opt5s, swapped: opt30s, wantSend: false},
		{name: "next_to_submit_all_rejected", initial: nextClipped, swapped: submitAllClipped, wantSend: false},
		{name: "body_5s_unchanged_sends_CR", initial: body5s, swapped: body5s, wantSend: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "ef555555-1111-4aaa-8111-111111111101"
			s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sess)
			s.app.Do(func() { s.app.SetReported(1, "agy", "blocked") })
			paintScreen(p, tc.initial)
			p.ReplayHistory("")

			store, err := s.db()
			if err != nil {
				t.Fatal(err)
			}
			var decision api.Decision
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				scanScreen(s)
				all, err := store.Decisions("pending")
				if err != nil {
					t.Fatal(err)
				}
				if len(all) == 1 {
					decision = all[0]
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if decision.DecisionID == "" {
				t.Fatal("timed out waiting for decision")
			}

			// Swap screen right BEFORE calling answerScreen (no scan in between!).
			if tc.swapped != tc.initial {
				paintScreen(p, tc.swapped)
				p.ReplayHistory("")
			}
			resp := answerScreen(s, decision, "1", nil)
			if tc.wantSend {
				if resp.Err != nil {
					t.Fatalf("unchanged screen rejected: %+v", resp.Err)
				}
				waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
			} else {
				if resp.Err == nil || resp.Err.Code != api.ErrDecisionStale {
					t.Fatalf("%s expected ErrDecisionStale, got %+v (R17 P1-A)", tc.name, resp.Err)
				}
				after, err := store.Decision(decision.DecisionID)
				if err != nil {
					t.Fatal(err)
				}
				if after.Status != "pending" || after.Answer != nil {
					t.Fatalf("%s modified pending decision on one-off agyMismatch (R18 P2-1): status=%q answer=%+v", tc.name, after.Status, after.Answer)
				}
				var watchResolved bool
				s.app.Do(func() {
					if w := s.screenPrompts.watches[1]; w != nil {
						watchResolved = w.resolved
					}
				})
				if watchResolved {
					t.Fatalf("%s marked watch resolved on one-off agyMismatch (R18 P2-1)", tc.name)
				}
				if got := readTestInput(t, written); got != "" {
					t.Fatalf("%s leaked PTY bytes %q (R17 P1-A)", tc.name, got)
				}
				// Returning to the original screen MUST still allow answering the SAME decision D (R18 P2-1).
				paintScreen(p, tc.initial)
				p.ReplayHistory("")
				respBack := answerScreen(s, decision, "1", nil)
				if respBack.Err != nil {
					t.Fatalf("%s failed to answer same decision after returning to original screen (R18 P2-1): %+v", tc.name, respBack.Err)
				}
				waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
			}
		})
	}
}

// Verifies R17 P1-B: unbound (savedID=="") agy decision in DB (no in-memory
// watch) MUST NOT be reused when raw body differs ("(5s)" -> "(30s)") or when
// prompt is top-clipped, while verbatim identical "(5s)" full prompt still reuses.
func TestAgyUnboundReuseRequiresVerbatimRawBodyAndOptions(t *testing.T) {
	body5s := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 待機時間を (5s) に変更しますか？",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	body30s := strings.Replace(body5s, "(5s)", "(30s)", 1)

	for _, nextScreen := range []struct {
		name      string
		screen    string
		wantReuse bool
	}{
		{name: "different_30s_creates_new_and_blocks_old", screen: body30s, wantReuse: false},
		{name: "identical_5s_reuses_old_decision", screen: body5s, wantReuse: true},
	} {
		t.Run(nextScreen.name, func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "ef666666-1111-4aaa-8111-111111111101"
			s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sess)
			s.app.Do(func() { s.app.SetReported(1, "agy", "blocked") })
			paintScreen(p, body5s)
			p.ReplayHistory("")

			store, err := s.db()
			if err != nil {
				t.Fatal(err)
			}
			var oldDec api.Decision
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				scanScreen(s)
				all, err := store.Decisions("pending")
				if err != nil {
					t.Fatal(err)
				}
				if len(all) == 1 {
					oldDec = all[0]
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if oldDec.DecisionID == "" {
				t.Fatal("timed out creating unbound (5s) decision")
			}

			// Drop in-memory watch (simulating restart) and paint nextScreen.
			s.app.Do(func() {
				delete(s.screenPrompts.watches, 1)
				delete(s.screenPrompts.agyTranscripts, 1)
			})
			paintScreen(p, nextScreen.screen)
			p.ReplayHistory("")

			var restoredID string
			deadline = time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				scanScreen(s)
				s.app.Do(func() {
					if w := s.screenPrompts.watches[1]; w != nil && w.decisionID != "" {
						restoredID = w.decisionID
					}
				})
				if restoredID != "" {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if restoredID == "" {
				t.Fatal("timed out restoring watch")
			}
			if nextScreen.wantReuse {
				if restoredID != oldDec.DecisionID {
					t.Fatalf("identical (5s) prompt did not reuse unbound decision %s (got %s, R17 P1-B)", oldDec.DecisionID, restoredID)
				}
				ans := answerScreen(s, oldDec, "1", nil)
				if ans.Err != nil {
					t.Fatalf("reused identical (5s) answer failed: %+v", ans.Err)
				}
				waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
			} else {
				if restoredID == oldDec.DecisionID {
					t.Fatalf("unbound (5s) decision %s was reused for (30s) prompt (R17 P1-B)", oldDec.DecisionID)
				}
				ans := answerScreen(s, oldDec, "1", nil)
				if ans.Err == nil {
					t.Fatal("answering old (5s) decision succeeded against (30s) prompt (R17 P1-B)")
				}
				if got := readTestInput(t, written); got != "" {
					t.Fatalf("old (5s) decision leaked PTY bytes %q into (30s) prompt (R17 P1-B)", got)
				}
			}
		})
	}
}

// Verifies R17 P1-C: agy is excluded from screenRebuildFlood in-place rewrite
// so after 3 rebuilds in 30s, changing the heading ("検証環境" -> "本番") with
// identical options does NOT reuse/overwrite the old decision ID, rejecting old
// ID answers with 0 bytes (contrast: unchanged redraw keeps the same ID).
func TestAgyExcludedFromScreenRebuildFloodInPlaceRewrite(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sess := "ef777777-1111-4aaa-8111-111111111101"
	s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sess)
	s.app.Do(func() { s.app.SetReported(1, "agy", "blocked") })

	stagingScreen := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 検証環境に反映しますか？",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	prodScreen := strings.Replace(stagingScreen, "検証環境に反映しますか？", "本番に反映しますか？", 1)

	paintScreen(p, stagingScreen)
	p.ReplayHistory("")
	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	var stagingDec api.Decision
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		scanScreen(s)
		all, err := store.Decisions("pending")
		if err != nil {
			t.Fatal(err)
		}
		if len(all) == 1 {
			stagingDec = all[0]
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if stagingDec.DecisionID == "" {
		t.Fatal("timed out creating staging decision")
	}

	// Trigger screenRebuildFlood (3 rebuilds within 30s).
	s.app.Do(func() {
		s.noteScreenRebuild(1)
		s.noteScreenRebuild(1)
		s.noteScreenRebuild(1)
	})

	// Contrast: unchanged redraw keeps the exact same decision ID.
	paintScreen(p, stagingScreen)
	p.ReplayHistory("")
	scanScreen(s)
	var idAfterUnchanged string
	s.app.Do(func() {
		if w := s.screenPrompts.watches[1]; w != nil {
			idAfterUnchanged = w.decisionID
		}
	})
	if idAfterUnchanged != stagingDec.DecisionID {
		t.Fatalf("unchanged redraw changed decision ID %s -> %s", stagingDec.DecisionID, idAfterUnchanged)
	}

	// Switch heading to production with identical options: MUST NOT rewrite stagingDec in-place!
	paintScreen(p, prodScreen)
	p.ReplayHistory("")
	scanScreen(s)
	scanScreen(s) // 2 mismatches cancel old watch; next scan creates fresh prod decision
	scanScreen(s)
	var idAfterProd string
	s.app.Do(func() {
		if w := s.screenPrompts.watches[1]; w != nil {
			idAfterProd = w.decisionID
		}
	})
	if idAfterProd == stagingDec.DecisionID {
		t.Fatalf("screenRebuildFlood rewrote agy staging decision %s in-place for prod heading (R17 P1-C)", stagingDec.DecisionID)
	}
	ans := answerScreen(s, stagingDec, "1", nil)
	if ans.Err == nil {
		t.Fatal("old staging decision succeeded against prod heading after rebuild flood (R17 P1-C)")
	}
	if got := readTestInput(t, written); got != "" {
		t.Fatalf("old staging decision leaked PTY bytes %q into prod heading (R17 P1-C)", got)
	}
}

// Verifies R17 P1-D: when visible rows contain a stale "> 1. 過去の候補" ABOVE
// a blank line separating it from the active contiguous option block ("  2. 保留" /
// "  3. Write-in..."), extractVisibleAgyLiveState intersects ONLY the active
// contiguous option block with visible rows so:
//   - cursor on "> 1. 過去の候補" above the blank line yields Cursor==-1 and
//     answering option 1 fails with screen_prompt_unsupported (0 PTY bytes);
//   - cursor on "> 2. 保留" inside the active block yields Cursor==1 and
//     answering option 2 sends "\r".
func TestAgyVisibleBlankLineAboveActiveBlockNeverBorrowsStaleCursor(t *testing.T) {
	t.Run("stale_cursor_above_blank_line_yields_minus1_and_0_bytes", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sess := "ef888888-1111-4aaa-8111-111111111101"
		writeServerAgyTranscript(t, home, sess, []string{
			agyTranscriptAskJSON(t, 120, []map[string]any{
				{"question": "正しい質問", "options": []string{"現在の候補1", "保留"}, "is_multi_select": false},
			}),
		})
		// 9-row viewport with 1 unrelated history row pushed into scrollback + 8 visible rows.
		s, p, written := screenAgyTerminalWithPresence(t, 120, 8, home, sess)
		s.app.Do(func() {
			s.app.SetReported(1, "agy", "blocked")
			s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sess, Source: "observed:file"})
		})
		paintScreen(p, strings.Join([]string{
			"過去の無関係な出力行",
			"Question 1/1: 正しい質問",
			"> 1. 過去の候補",
			"",
			"  2. 保留",
			"  3. Write-in...",
			"",
			"  ↑/↓ Navigate · enter Select · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n"))
		p.ReplayHistory("")

		live := parseLiveAgyPromptForPane(p)
		if live != nil && live.Cursor != -1 {
			t.Fatalf("borrowed stale '> 1. 過去の候補' cursor above blank line (R17 P1-D): cursor=%d", live.Cursor)
		}
		store, err := s.db()
		if err != nil {
			t.Fatal(err)
		}
		var decision api.Decision
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			scanScreen(s)
			all, err := store.Decisions("pending")
			if err != nil {
				t.Fatal(err)
			}
			if len(all) == 1 {
				decision = all[0]
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if decision.DecisionID != "" {
			ans := answerScreen(s, decision, "1", nil)
			if ans.Err == nil || ans.Err.Code != "screen_prompt_unsupported" {
				t.Fatalf("expected screen_prompt_unsupported for stale cursor above blank line, got %+v", ans.Err)
			}
		}
		if got := readTestInput(t, written); got != "" {
			t.Fatalf("stale cursor above blank line leaked PTY bytes %q (R17 P1-D)", got)
		}
	})

	t.Run("active_block_option2_cursor_succeeds", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sess := "ef888888-2222-4bbb-8222-222222222202"
		writeServerAgyTranscript(t, home, sess, []string{
			agyTranscriptAskJSON(t, 121, []map[string]any{
				{"question": "正しい質問", "options": []string{"現在の候補1", "保留"}, "is_multi_select": false},
			}),
		})
		s, p, written := screenAgyTerminalWithPresence(t, 120, 8, home, sess)
		s.app.Do(func() {
			s.app.SetReported(1, "agy", "blocked")
			s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sess, Source: "observed:file"})
		})
		paintScreen(p, strings.Join([]string{
			"過去の無関係な出力行",
			"Question 1/1: 正しい質問",
			"  1. 過去の候補",
			"",
			"> 2. 保留",
			"  3. Write-in...",
			"",
			"  ↑/↓ Navigate · enter Select · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n"))
		p.ReplayHistory("")

		live := parseLiveAgyPromptForPane(p)
		if live == nil || live.Cursor != 1 {
			t.Fatalf("expected live.Cursor==1 for active option 2 below blank line, got %+v", live)
		}
		store, err := s.db()
		if err != nil {
			t.Fatal(err)
		}
		var decision api.Decision
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			scanScreen(s)
			all, err := store.Decisions("pending")
			if err != nil {
				t.Fatal(err)
			}
			if len(all) == 1 {
				decision = all[0]
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if decision.DecisionID == "" {
			t.Fatal("timed out creating decision for valid option 2 below blank line")
		}
		ans := answerScreen(s, decision, "2", nil)
		if ans.Err != nil {
			t.Fatalf("answering valid option 2 failed: %+v", ans.Err)
		}
		waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
	})
}

// Verifies R17 P2-F: when a transcript-bound multi-question prompt shrinks so
// its "Question X/Y:" header scrolls off (leaving Truncated=true with footer-
// derived Total=1 for final or Total=2 for non-final), MatchesTranscriptAgyView
// compares finality rather than raw placeholder Total:
//   - Question 2/2 -> clipped final ("enter Submit All") sends CR once;
//   - Question 1/3 -> clipped non-final ("→ Next") sends CR once;
//   - Question 1/3 -> clipped final ("enter Submit All") aborts with 0 bytes.
func TestAgyClippedFinalityShrinkMatchesBoundQuestionAndRejectsFinalityFlip(t *testing.T) {
	q2of2Full := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 2/2: 最終確認です",
		"",
		"  1. はい",
		"> 2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Submit All · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	q2of2ClippedFinal := strings.Join([]string{
		"> 2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Submit All · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	q1of3Full := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/3: 第1問です",
		"",
		"  1. はい",
		"> 2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · → Next · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	q1of3ClippedNext := strings.Join([]string{
		"> 2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · → Next · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")

	for _, tc := range []struct {
		name      string
		questions []map[string]any
		initial   string
		shrunk    string
		wantSend  bool
	}{
		{
			name: "2of2_to_clipped_final_sends_CR",
			questions: []map[string]any{
				{"question": "第1問です", "options": []string{"案1", "案2"}, "is_multi_select": false},
				{"question": "最終確認です", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			},
			initial:  q2of2Full,
			shrunk:   q2of2ClippedFinal,
			wantSend: true,
		},
		{
			name: "1of3_to_clipped_nonfinal_sends_CR",
			questions: []map[string]any{
				{"question": "第1問です", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
				{"question": "第2問です", "options": []string{"案X", "案Y"}, "is_multi_select": false},
				{"question": "第3問です", "options": []string{"案P", "案Q"}, "is_multi_select": false},
			},
			initial:  q1of3Full,
			shrunk:   q1of3ClippedNext,
			wantSend: true,
		},
		{
			name: "1of3_to_clipped_final_flip_aborts_0_bytes",
			questions: []map[string]any{
				{"question": "第1問です", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
				{"question": "第2問です", "options": []string{"案X", "案Y"}, "is_multi_select": false},
				{"question": "第3問です", "options": []string{"案P", "案Q"}, "is_multi_select": false},
			},
			initial:  q1of3Full,
			shrunk:   q2of2ClippedFinal,
			wantSend: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "ef999999-1111-4aaa-8111-111111111101"
			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSON(t, 130, tc.questions),
			})
			s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sess)
			s.app.Do(func() {
				s.app.SetReported(1, "agy", "blocked")
				s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sess, Source: "observed:file"})
			})
			paintScreen(p, tc.initial)
			p.ReplayHistory("")

			store, err := s.db()
			if err != nil {
				t.Fatal(err)
			}
			var decision api.Decision
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				scanScreen(s)
				all, err := store.Decisions("pending")
				if err != nil {
					t.Fatal(err)
				}
				if len(all) == 1 {
					var hasID bool
					s.app.Do(func() {
						if w := s.screenPrompts.watches[1]; w != nil && w.agyIdentity != "" {
							hasID = true
						}
					})
					if hasID {
						decision = all[0]
						break
					}
				}
				time.Sleep(20 * time.Millisecond)
			}
			if decision.DecisionID == "" {
				t.Fatal("timed out waiting for bound decision")
			}

			_, files, err := s.sup.PauseHandoff()
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range files {
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
			}
			ansDone := make(chan api.Response, 1)
			go func() { ansDone <- answerScreen(s, decision, "2", nil) }()
			waitPromptCondition(t, func() bool { return p.InputBacklog() > 0 })

			// Paint shrunk view in alt-screen so history cannot restore the header.
			p.WithEmu(func(e *vt.Emulator) {
				_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(tc.shrunk, "\n", "\r\n")))
			})
			p.ReplayHistory("")
			s.sup.ResumeHandoff()

			select {
			case <-ansDone:
			case <-time.After(4 * time.Second):
				t.Fatal("timed out waiting for answerScreen")
			}
			if tc.wantSend {
				waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
			} else {
				waitPromptCondition(t, func() bool {
					var finished bool
					var derr error
					s.app.Do(func() {
						if w := s.screenPrompts.watches[1]; w != nil {
							finished, derr = w.deliveryFinished, w.deliveryErr
						}
					})
					return finished && derr != nil
				})
				if got := readTestInput(t, written); got != "" {
					t.Fatalf("%s leaked CR %q (R17 P2-F)", tc.name, got)
				}
			}
		})
	}
}

// Verifies R18 P1-1: scanning a temporary Write-in editor view (clipped
// placeholder Total=1) between choice list views MUST NOT overwrite the watch's
// baseline choice-list prompt (finality Total=2), so:
//   - Next -> Write-in edit scan -> Submit All rejects old decision ID (0 bytes);
//   - Next -> Write-in edit scan -> same Next delivers CR once on same ID.
func TestAgyWriteInScanBetweenChoiceListsPreservesBaselineFinality(t *testing.T) {
	nextClipped := strings.Join([]string{
		"共通の末尾文です。",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · → Next · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	writeInClipped := strings.Join([]string{
		"共通の末尾文です。",
		"",
		"  1. はい",
		"  2. いいえ",
		"> 3. Write-in...",
		"",
		"Your answer:",
		"",
		"enter Submit · esc Back",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	submitAllClipped := strings.Replace(nextClipped, "enter Select · → Next · esc Skip", "enter Submit All · esc Skip", 1)

	for _, flipToSubmitAll := range []bool{true, false} {
		name := "next_writein_same_next_sends_CR"
		if flipToSubmitAll {
			name = "next_writein_submit_all_aborts_0_bytes"
		}
		t.Run(name, func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "f0111111-1111-4aaa-8111-111111111101"
			// Empty agyIdentity (no transcript).
			s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sess)
			s.app.Do(func() { s.app.SetReported(1, "agy", "blocked") })
			paintScreen(p, nextClipped)
			p.ReplayHistory("")

			store, err := s.db()
			if err != nil {
				t.Fatal(err)
			}
			var dec api.Decision
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				scanScreen(s)
				all, err := store.Decisions("pending")
				if err != nil {
					t.Fatal(err)
				}
				if len(all) == 1 {
					dec = all[0]
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if dec.DecisionID == "" {
				t.Fatal("timed out creating Next decision")
			}

			// Scan temporary Write-in editor view while UserActive is false.
			paintScreen(p, writeInClipped)
			p.ReplayHistory("")
			scanScreen(s)

			// Switch either to Submit All (finality flip) or back to the same Next.
			if flipToSubmitAll {
				paintScreen(p, submitAllClipped)
			} else {
				paintScreen(p, nextClipped)
			}
			p.ReplayHistory("")

			resp := answerScreen(s, dec, "1", nil)
			if flipToSubmitAll {
				if resp.Err == nil || resp.Err.Code != api.ErrDecisionStale {
					t.Fatalf("Next -> Write-in -> Submit All accepted old decision: %+v (R18 P1-1)", resp.Err)
				}
				if got := readTestInput(t, written); got != "" {
					t.Fatalf("Next -> Write-in -> Submit All leaked PTY bytes %q (R18 P1-1)", got)
				}
			} else {
				if resp.Err != nil {
					t.Fatalf("Next -> Write-in -> same Next failed: %+v (R18 P1-1)", resp.Err)
				}
				waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
			}
		})
	}
}

// Verifies R18 P1-3: internal consecutive ASCII spaces ("『A B』" vs "『A  B』")
// and half-width vs full-width spaces ("A B" vs "A　B") are preserved verbatim
// for BOTH unbound decision reuse and direct answer validation (0 bytes), while
// identical text with different terminal wrap positions still matches.
func TestAgyExactTextPreservesInternalAndFullWidthSpacesAcrossReuseAndAnswer(t *testing.T) {
	baseOpt1 := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 対象名「A B」を確認しますか？",
		"",
		"> 1. ファイル名を『A B』にする",
		"  2. 変更しない",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	doubleSpaceOpt := strings.Replace(baseOpt1, "『A B』", "『A  B』", 1)
	fullWidthBody := strings.Replace(baseOpt1, "「A B」", "「A\u3000B」", 1)
	wrappedSameOpt := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 対象名「A B」を",
		"確認しますか？",
		"",
		"> 1. ファイル名を『A B』に",
		"  する",
		"  2. 変更しない",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")

	for _, tc := range []struct {
		name      string
		next      string
		wantMatch bool
	}{
		{name: "option_double_ascii_space_rejected", next: doubleSpaceOpt, wantMatch: false},
		{name: "body_fullwidth_space_rejected", next: fullWidthBody, wantMatch: false},
		{name: "same_text_rewrapped_passes", next: wrappedSameOpt, wantMatch: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// (a) Direct pre-accept answer validation.
			t.Run("direct_answer", func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sess := "f0222222-1111-4aaa-8111-111111111101"
				s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sess)
				s.app.Do(func() { s.app.SetReported(1, "agy", "blocked") })
				paintScreen(p, baseOpt1)
				p.ReplayHistory("")

				store, err := s.db()
				if err != nil {
					t.Fatal(err)
				}
				var dec api.Decision
				deadline := time.Now().Add(2 * time.Second)
				for time.Now().Before(deadline) {
					scanScreen(s)
					all, err := store.Decisions("pending")
					if err != nil {
						t.Fatal(err)
					}
					if len(all) == 1 {
						dec = all[0]
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				if dec.DecisionID == "" {
					t.Fatal("timed out creating base decision")
				}

				paintScreen(p, tc.next)
				p.ReplayHistory("")
				resp := answerScreen(s, dec, "1", nil)
				if tc.wantMatch {
					if resp.Err != nil {
						t.Fatalf("%s direct answer failed: %+v", tc.name, resp.Err)
					}
					waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
				} else {
					if resp.Err == nil || resp.Err.Code != api.ErrDecisionStale {
						t.Fatalf("%s direct answer expected ErrDecisionStale, got %+v (R18 P1-3)", tc.name, resp.Err)
					}
					if got := readTestInput(t, written); got != "" {
						t.Fatalf("%s direct answer leaked PTY bytes %q (R18 P1-3)", tc.name, got)
					}
				}
			})

			// (b) Unbound decision reuse across restart (watch dropped).
			t.Run("unbound_reuse", func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sess := "f0222222-2222-4bbb-8222-222222222202"
				s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sess)
				s.app.Do(func() { s.app.SetReported(1, "agy", "blocked") })
				paintScreen(p, baseOpt1)
				p.ReplayHistory("")

				store, err := s.db()
				if err != nil {
					t.Fatal(err)
				}
				var oldDec api.Decision
				deadline := time.Now().Add(2 * time.Second)
				for time.Now().Before(deadline) {
					scanScreen(s)
					all, err := store.Decisions("pending")
					if err != nil {
						t.Fatal(err)
					}
					if len(all) == 1 {
						oldDec = all[0]
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				if oldDec.DecisionID == "" {
					t.Fatal("timed out creating base decision")
				}

				s.app.Do(func() {
					delete(s.screenPrompts.watches, 1)
					delete(s.screenPrompts.agyTranscripts, 1)
				})
				paintScreen(p, tc.next)
				p.ReplayHistory("")
				var restoredID string
				deadline = time.Now().Add(2 * time.Second)
				for time.Now().Before(deadline) {
					scanScreen(s)
					s.app.Do(func() {
						if w := s.screenPrompts.watches[1]; w != nil && w.decisionID != "" {
							restoredID = w.decisionID
						}
					})
					if restoredID != "" {
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				if restoredID == "" {
					t.Fatal("timed out restoring watch")
				}
				if tc.wantMatch {
					if restoredID != oldDec.DecisionID {
						t.Fatalf("%s did not reuse identical rewrapped decision (R18 P1-3)", tc.name)
					}
				} else {
					if restoredID == oldDec.DecisionID {
						t.Fatalf("%s reused unbound decision across distinct inner/fullwidth spaces (R18 P1-3)", tc.name)
					}
					ans := answerScreen(s, oldDec, "1", nil)
					if ans.Err == nil {
						t.Fatalf("%s old decision succeeded after non-reuse (R18 P1-3)", tc.name)
					}
					if got := readTestInput(t, written); got != "" {
						t.Fatalf("%s old decision leaked PTY bytes %q (R18 P1-3)", tc.name, got)
					}
				}
			})
		})
	}
}

// Verifies R18 P2-2: when a transcript-bound prompt (agyIdentity != "") shrinks
// so ONLY its "Question X/Y:" header scrolls off — leaving visible body suffix
// AND option 1..N (Truncated=true, AgyTranscriptOnly=false) — pending CR
// delivers once for matching finality (2/2 -> Submit All, 1/3 -> Next) and
// aborts with 0 bytes on finality flip (1/3 -> Submit All).
func TestAgyBoundHeaderOnlyClipWithOption1PreservesFinalityDelivery(t *testing.T) {
	q2of2Full := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 2/2: 最終確認です",
		"",
		"  1. はい",
		"> 2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Submit All · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	q2of2HeaderOnlyClip := strings.Join([]string{
		"最終確認です",
		"",
		"  1. はい",
		"> 2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Submit All · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	q1of3Full := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/3: 第1問です",
		"",
		"  1. はい",
		"> 2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · → Next · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	q1of3HeaderOnlyClip := strings.Join([]string{
		"第1問です",
		"",
		"  1. はい",
		"> 2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · → Next · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	q1of3HeaderOnlyFlipFinal := strings.Replace(q1of3HeaderOnlyClip, "enter Select · → Next · esc Skip", "enter Submit All · esc Skip", 1)

	for _, tc := range []struct {
		name      string
		questions []map[string]any
		initial   string
		shrunk    string
		wantSend  bool
	}{
		{
			name: "2of2_header_only_clip_sends_CR",
			questions: []map[string]any{
				{"question": "第1問です", "options": []string{"案1", "案2"}, "is_multi_select": false},
				{"question": "最終確認です", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			},
			initial:  q2of2Full,
			shrunk:   q2of2HeaderOnlyClip,
			wantSend: true,
		},
		{
			name: "1of3_header_only_clip_sends_CR",
			questions: []map[string]any{
				{"question": "第1問です", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
				{"question": "第2問です", "options": []string{"案X", "案Y"}, "is_multi_select": false},
				{"question": "第3問です", "options": []string{"案P", "案Q"}, "is_multi_select": false},
			},
			initial:  q1of3Full,
			shrunk:   q1of3HeaderOnlyClip,
			wantSend: true,
		},
		{
			name: "1of3_header_only_clip_finality_flip_aborts_0_bytes",
			questions: []map[string]any{
				{"question": "第1問です", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
				{"question": "第2問です", "options": []string{"案X", "案Y"}, "is_multi_select": false},
				{"question": "第3問です", "options": []string{"案P", "案Q"}, "is_multi_select": false},
			},
			initial:  q1of3Full,
			shrunk:   q1of3HeaderOnlyFlipFinal,
			wantSend: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "f0333333-1111-4aaa-8111-111111111101"
			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSON(t, 140, tc.questions),
			})
			s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sess)
			s.app.Do(func() {
				s.app.SetReported(1, "agy", "blocked")
				s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sess, Source: "observed:file"})
			})
			paintScreen(p, tc.initial)
			p.ReplayHistory("")

			store, err := s.db()
			if err != nil {
				t.Fatal(err)
			}
			var dec api.Decision
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				scanScreen(s)
				all, err := store.Decisions("pending")
				if err != nil {
					t.Fatal(err)
				}
				if len(all) == 1 {
					var hasID bool
					s.app.Do(func() {
						if w := s.screenPrompts.watches[1]; w != nil && w.agyIdentity != "" {
							hasID = true
						}
					})
					if hasID {
						dec = all[0]
						break
					}
				}
				time.Sleep(20 * time.Millisecond)
			}
			if dec.DecisionID == "" {
				t.Fatal("timed out waiting for bound decision")
			}

			_, files, err := s.sup.PauseHandoff()
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range files {
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
			}
			ansDone := make(chan api.Response, 1)
			go func() { ansDone <- answerScreen(s, dec, "2", nil) }()
			waitPromptCondition(t, func() bool { return p.InputBacklog() > 0 })

			p.WithEmu(func(e *vt.Emulator) {
				_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(tc.shrunk, "\n", "\r\n")))
			})
			p.ReplayHistory("")
			// Sanity check: header-only clip parses as Truncated=true, AgyTranscriptOnly=false!
			live := parseLiveAgyPromptForPane(p)
			if live == nil || !live.Truncated || live.AgyTranscriptOnly {
				t.Fatalf("unexpected live prompt for header-only clip: %+v", live)
			}
			s.sup.ResumeHandoff()

			select {
			case <-ansDone:
			case <-time.After(4 * time.Second):
				t.Fatal("timed out waiting for answerScreen")
			}
			if tc.wantSend {
				waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
			} else {
				waitPromptCondition(t, func() bool {
					var finished bool
					var derr error
					s.app.Do(func() {
						if w := s.screenPrompts.watches[1]; w != nil {
							finished, derr = w.deliveryFinished, w.deliveryErr
						}
					})
					return finished && derr != nil
				})
				if got := readTestInput(t, written); got != "" {
					t.Fatalf("%s leaked CR %q (R18 P2-2)", tc.name, got)
				}
			}
		})
	}
}

// Verifies R18 P2-3: pollAgyTranscript cache key includes raw option labels so
// changing ONLY an option's duration ("待機 (5s)" -> "待機 (30s)") while a new
// poll is in flight NEVER returns the stale cached match for "(5s)", instead
// reporting pending=true / matched=false.
func TestPollAgyTranscriptCacheKeyDistinguishesRawOptionNumbers(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sess := "f0444444-1111-4aaa-8111-111111111101"
	writeServerAgyTranscript(t, home, sess, []string{
		agyTranscriptAskJSON(t, 150, []map[string]any{
			{"question": "待機時間を選んでください", "options": []string{"待機 (5s)", "キャンセル"}, "is_multi_select": false},
		}),
	})
	s, _, _ := screenAgyTerminalWithPresence(t, 120, 14, home, sess)

	p5s := screenprompt.Parse("agy", []string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 待機時間を選んでください",
		"",
		"> 1. 待機 (5s)",
		"  2. キャンセル",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	})
	p30s := screenprompt.Parse("agy", []string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 待機時間を選んでください",
		"",
		"> 1. 待機 (30s)",
		"  2. キャンセル",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	})
	if p5s == nil || p30s == nil || p5s.Signature() != p30s.Signature() {
		t.Fatalf("expected identical generic signatures for (5s) vs (30s): p5s=%v p30s=%v", p5s, p30s)
	}

	// Populate cache for p5s.
	var id5s string
	var matched5s bool
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s.app.Do(func() {
			var pending bool
			id5s, _, matched5s, pending = s.pollAgyTranscript(1, p5s)
			_ = pending
		})
		if matched5s && id5s != "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !matched5s || id5s == "" {
		t.Fatal("failed to populate pollAgyTranscript cache for p5s")
	}

	// Drain any follow-up in-flight poll started for p5s before installing the hook.
	var inflight chan agyTranscriptResult
	s.app.Do(func() {
		if sc := s.screenPrompts.agyTranscripts[1]; sc != nil {
			inflight = sc.result
		}
	})
	if inflight != nil {
		res := <-inflight
		s.app.Do(func() {
			if sc := s.screenPrompts.agyTranscripts[1]; sc != nil && sc.result == inflight {
				sc.latest = res
				sc.result = nil
			}
		})
	}

	// Pause the next async poll for p30s so only the previous p5s result is cached.
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	s.app.Do(func() {
		s.agyPollTranscriptHook = func() {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
		}
	})
	defer func() {
		close(release)
		var pendingCh chan agyTranscriptResult
		s.app.Do(func() {
			s.agyPollTranscriptHook = nil
			if sc := s.screenPrompts.agyTranscripts[1]; sc != nil {
				pendingCh = sc.result
			}
		})
		if pendingCh != nil {
			<-pendingCh
		}
	}()

	var id30s string
	var matched30s, pending30s bool
	s.app.Do(func() {
		id30s, _, matched30s, pending30s = s.pollAgyTranscript(1, p30s)
	})
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for p30s async poll to start")
	}
	if matched30s || id30s != "" || !pending30s {
		t.Fatalf("pollAgyTranscript returned stale (5s) cache for (30s) option (R18 P2-3): id=%q matched=%v pending=%v", id30s, matched30s, pending30s)
	}
}

// Verifies R19 P1-C: transcript-bound same-step (step 200) restore preserves
// internal consecutive ASCII spaces ("ファイル名を『A B』にする" vs
// "ファイル名を『A  B』にする") and half-width vs full-width spaces ("A B" vs
// "A　B"), refusing reuse and delivering 0 PTY bytes on space mismatches while
// reusing the same decision and sending CR once when only terminal wrapping
// changes.
func TestAgyBoundRestorePreservesInternalAndFullWidthSpaces(t *testing.T) {
	for _, tc := range []struct {
		name        string
		transcriptQ string
		transcriptO string
		initScreen  string
		nextScreen  string
		wantReuse   bool
	}{
		{
			name:        "option_double_ascii_space_rejected",
			transcriptQ: "出力形式を選んでください",
			transcriptO: "ファイル名を『A B』にする",
			initScreen: strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 出力形式を選んでください",
				"",
				"> 1. ファイル名を『A B』にする",
				"  2. キャンセル",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"),
			nextScreen: strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 出力形式を選んでください",
				"",
				"> 1. ファイル名を『A  B』にする",
				"  2. キャンセル",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"),
			wantReuse: false,
		},
		{
			name:        "body_fullwidth_space_rejected",
			transcriptQ: "確認 A B を実行しますか",
			transcriptO: "はい",
			initScreen: strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 確認 A B を実行しますか",
				"",
				"> 1. はい",
				"  2. いいえ",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"),
			nextScreen: strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 確認 A\u3000B を実行しますか",
				"",
				"> 1. はい",
				"  2. いいえ",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"),
			wantReuse: false,
		},
		{
			name:        "same_text_rewrapped_reuses_and_sends_CR",
			transcriptQ: "確認 alpha beta gamma を実行しますか",
			transcriptO: "ファイル名を『A B』にする",
			initScreen: strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 確認 alpha beta gamma を実行しますか",
				"",
				"> 1. ファイル名を『A B』にする",
				"  2. キャンセル",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"),
			nextScreen: strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 確認 alpha",
				"beta gamma を実行しますか",
				"",
				"> 1. ファイル名を『A",
				"  B』にする",
				"  2. キャンセル",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"),
			wantReuse: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "f0555555-1111-4aaa-8111-111111111101"
			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSON(t, 200, []map[string]any{
					{"question": tc.transcriptQ, "options": []string{tc.transcriptO, "キャンセル"}, "is_multi_select": false},
				}),
			})
			if tc.name == "body_fullwidth_space_rejected" {
				writeServerAgyTranscript(t, home, sess, []string{
					agyTranscriptAskJSON(t, 200, []map[string]any{
						{"question": tc.transcriptQ, "options": []string{"はい", "いいえ"}, "is_multi_select": false},
					}),
				})
			}

			s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sess)
			s.app.Do(func() {
				s.app.SetReported(1, "agy", "blocked")
				s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sess, Source: "observed:file"})
			})
			paintScreen(p, tc.initScreen)
			p.ReplayHistory("")

			store, err := s.db()
			if err != nil {
				t.Fatal(err)
			}
			var dec200 api.Decision
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				scanScreen(s)
				all, err := store.Decisions("pending")
				if err != nil {
					t.Fatal(err)
				}
				var bound string
				s.app.Do(func() {
					if w := s.screenPrompts.watches[1]; w != nil {
						bound = w.agyIdentity
					}
				})
				if len(all) == 1 && bound != "" {
					dec200 = all[0]
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if dec200.DecisionID == "" {
				t.Fatalf("%s: timed out creating bound step 200 decision", tc.name)
			}

			// Simulate restart: drop watch & transcript caches and paint nextScreen.
			s.app.Do(func() {
				delete(s.screenPrompts.watches, 1)
				delete(s.screenPrompts.agyTranscripts, 1)
			})
			paintScreen(p, tc.nextScreen)
			p.ReplayHistory("")

			var activeDecID, activeAgyID string
			deadline = time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				scanScreen(s)
				s.app.Do(func() {
					if w := s.screenPrompts.watches[1]; w != nil && w.decisionID != "" {
						activeDecID = w.decisionID
						activeAgyID = w.agyIdentity
					}
				})
				if activeDecID != "" {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if activeDecID == "" {
				t.Fatalf("%s: timed out restoring watch", tc.name)
			}

			if tc.wantReuse {
				if activeDecID != dec200.DecisionID || activeAgyID == "" {
					t.Fatalf("%s: rewrapped same text did not reuse bound decision (want=%s got=%s agyID=%q, R19 P1-C)", tc.name, dec200.DecisionID, activeDecID, activeAgyID)
				}
				ans := answerScreen(s, dec200, "1", nil)
				if ans.Err != nil {
					t.Fatalf("%s: answering reused decision failed: %+v", tc.name, ans.Err)
				}
				waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
			} else {
				if activeDecID == dec200.DecisionID {
					t.Fatalf("%s: bound restore reused decision %s across internal/full-width space mismatch (agyID=%q, R19 P1-C)", tc.name, dec200.DecisionID, activeAgyID)
				}
				ans := answerScreen(s, dec200, "1", nil)
				if ans.Err == nil {
					t.Fatalf("%s: answering old decision unexpectedly succeeded against space-mismatched screen (R19 P1-C)", tc.name)
				}
				if got := readTestInput(t, written); got != "" {
					t.Fatalf("%s: old decision leaked PTY bytes %q (R19 P1-C)", tc.name, got)
				}
			}
		})
	}
}

// Verifies R19 P2-A: while the pane temporarily shows a manually opened
// Write-in editor (outside UserActive), BOTH numbered-option answers AND
// free-text API answers MUST be refused BEFORE AnswerDecision updates the DB
// (Status=="pending", Answer==nil, !watch.resolved, 0 PTY bytes), and returning
// to the choice list MUST allow answering the same decision D.
func TestAgyManualWriteInEditorRefusesOptionAndFreeTextBeforeDBUpdate(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sess := "f0666666-1111-4aaa-8111-111111111101"

	nextClipped := strings.Join([]string{
		"共通の末尾文です。",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · → Next · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	writeInClipped := strings.Join([]string{
		"共通の末尾文です。",
		"",
		"  1. はい",
		"  2. いいえ",
		"> 3. Write-in...",
		"",
		"Your answer:",
		"",
		"enter Submit · esc Back",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")

	s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sess)
	s.app.Do(func() { s.app.SetReported(1, "agy", "blocked") })
	paintScreen(p, nextClipped)
	p.ReplayHistory("")

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	var dec api.Decision
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		scanScreen(s)
		all, err := store.Decisions("pending")
		if err != nil {
			t.Fatal(err)
		}
		if len(all) == 1 {
			dec = all[0]
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if dec.DecisionID == "" {
		t.Fatal("timed out creating decision")
	}

	// Open Write-in editor manually (outside UserActive) and scan once so baseline
	// stays on the choice list while live screen has TextOpen=true.
	paintScreen(p, writeInClipped)
	p.ReplayHistory("")
	scanScreen(s)

	assertStillPending := func(label string) {
		t.Helper()
		after, err := store.Decision(dec.DecisionID)
		if err != nil {
			t.Fatalf("%s: load decision failed: %v", label, err)
		}
		if after.Status != "pending" || after.Answer != nil {
			t.Fatalf("%s: DB was mutated while Write-in editor was open (R19 P2-A): status=%q answer=%+v", label, after.Status, after.Answer)
		}
		var resolved bool
		s.app.Do(func() {
			if w := s.screenPrompts.watches[1]; w != nil {
				resolved = w.resolved
			}
		})
		if resolved {
			t.Fatalf("%s: watch became resolved while Write-in editor was open (R19 P2-A)", label)
		}
		if got := readTestInput(t, written); got != "" {
			t.Fatalf("%s: leaked PTY bytes %q while Write-in editor was open (R19 P2-A)", label, got)
		}
	}

	// 1. Numbered-option answer while Write-in editor is open -> refused before DB update.
	optResp := answerScreen(s, dec, "1", nil)
	if optResp.Err == nil || optResp.Err.Code != "screen_prompt_unsupported" {
		t.Fatalf("numbered option while Write-in open: want screen_prompt_unsupported, got %+v (R19 P2-A)", optResp.Err)
	}
	assertStillPending("numbered_option")

	// 2. Free-text answer while Write-in editor is open -> refused before DB update.
	freeText := "別の自由入力"
	txtResp := answerScreen(s, dec, "", &freeText)
	if txtResp.Err == nil || txtResp.Err.Code != "screen_prompt_unsupported" {
		t.Fatalf("free text while Write-in open: want screen_prompt_unsupported, got %+v (R19 P2-A)", txtResp.Err)
	}
	assertStillPending("free_text")

	// 3. Return to the original choice list -> answering the SAME decision succeeds!
	paintScreen(p, nextClipped)
	p.ReplayHistory("")
	okResp := answerScreen(s, dec, "1", nil)
	if okResp.Err != nil {
		t.Fatalf("re-answering same decision after returning to choice list failed: %+v (R19 P2-A)", okResp.Err)
	}
	waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
}

// Verifies R19 P2-B: header-only shrink (Truncated=true, AgyTranscriptOnly=false,
// empty history) for transcript-bound 2/2 (Submit All) and 1/3 (Next) behaves
// consistently across (1) before_accept, (2) before_two_scans, and (3) after_enqueue:
// same finality succeeds with CR once on the same decision ID, finality flip is
// rejected with 0 PTY bytes, and unbound (empty agyIdentity) continues to reject.
func TestAgyBoundHeaderOnlyClipConsistencyAcrossAcceptScanAndDelivery(t *testing.T) {
	full2of2 := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 2/2: 最終確認です",
		"",
		"  1. いいえ",
		"> 2. はい",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Submit All · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	shrunk2of2Same := strings.Join([]string{
		"最終確認です",
		"",
		"  1. いいえ",
		"> 2. はい",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Submit All · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	shrunk2of2Flip := strings.Replace(shrunk2of2Same, "enter Submit All · esc Skip", "enter Select · → Next · esc Skip", 1)

	full1of3 := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/3: 最初の確認です",
		"",
		"  1. 案A",
		"> 2. 案B",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · → Next · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	shrunk1of3Same := strings.Join([]string{
		"最初の確認です",
		"",
		"  1. 案A",
		"> 2. 案B",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · → Next · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	shrunk1of3Flip := strings.Replace(shrunk1of3Same, "enter Select · → Next · esc Skip", "enter Submit All · esc Skip", 1)

	type phaseCase struct {
		name      string
		bound     bool
		phase     string // "before_accept", "before_two_scans", "after_enqueue"
		full      string
		shrunk    string
		questions []map[string]any
		wantSend  bool
	}
	qs2of2 := []map[string]any{
		{"question": "前段の質問", "options": []string{"A", "B"}, "is_multi_select": false},
		{"question": "最終確認です", "options": []string{"いいえ", "はい"}, "is_multi_select": false},
	}
	qs1of3 := []map[string]any{
		{"question": "最初の確認です", "options": []string{"案A", "案B"}, "is_multi_select": false},
		{"question": "2番目", "options": []string{"C", "D"}, "is_multi_select": false},
		{"question": "3番目", "options": []string{"E", "F"}, "is_multi_select": false},
	}

	cases := []phaseCase{
		{name: "bound_2of2_before_accept_same", bound: true, phase: "before_accept", full: full2of2, shrunk: shrunk2of2Same, questions: qs2of2, wantSend: true},
		{name: "bound_2of2_before_accept_flip", bound: true, phase: "before_accept", full: full2of2, shrunk: shrunk2of2Flip, questions: qs2of2, wantSend: false},
		{name: "bound_2of2_before_two_scans_same", bound: true, phase: "before_two_scans", full: full2of2, shrunk: shrunk2of2Same, questions: qs2of2, wantSend: true},
		{name: "bound_2of2_before_two_scans_flip", bound: true, phase: "before_two_scans", full: full2of2, shrunk: shrunk2of2Flip, questions: qs2of2, wantSend: false},
		{name: "bound_1of3_before_accept_same", bound: true, phase: "before_accept", full: full1of3, shrunk: shrunk1of3Same, questions: qs1of3, wantSend: true},
		{name: "bound_1of3_before_accept_flip", bound: true, phase: "before_accept", full: full1of3, shrunk: shrunk1of3Flip, questions: qs1of3, wantSend: false},
		{name: "bound_1of3_before_two_scans_same", bound: true, phase: "before_two_scans", full: full1of3, shrunk: shrunk1of3Same, questions: qs1of3, wantSend: true},
		{name: "bound_1of3_before_two_scans_flip", bound: true, phase: "before_two_scans", full: full1of3, shrunk: shrunk1of3Flip, questions: qs1of3, wantSend: false},
		{name: "bound_2of2_after_enqueue_same", bound: true, phase: "after_enqueue", full: full2of2, shrunk: shrunk2of2Same, questions: qs2of2, wantSend: true},
		{name: "bound_2of2_after_enqueue_flip", bound: true, phase: "after_enqueue", full: full2of2, shrunk: shrunk2of2Flip, questions: qs2of2, wantSend: false},
		{name: "unbound_2of2_before_accept_rejected", bound: false, phase: "before_accept", full: full2of2, shrunk: shrunk2of2Same, questions: nil, wantSend: false},
		{name: "unbound_2of2_before_two_scans_rejected", bound: false, phase: "before_two_scans", full: full2of2, shrunk: shrunk2of2Same, questions: nil, wantSend: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "f0777777-1111-4aaa-8111-111111111101"
			if tc.bound {
				writeServerAgyTranscript(t, home, sess, []string{
					agyTranscriptAskJSON(t, 160, tc.questions),
				})
			}

			s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sess)
			s.app.Do(func() {
				s.app.SetReported(1, "agy", "blocked")
				if tc.bound {
					s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sess, Source: "observed:file"})
				}
			})
			paintScreen(p, tc.full)
			p.ReplayHistory("")

			store, err := s.db()
			if err != nil {
				t.Fatal(err)
			}
			var dec api.Decision
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				scanScreen(s)
				all, err := store.Decisions("pending")
				if err != nil {
					t.Fatal(err)
				}
				var agyID string
				s.app.Do(func() {
					if w := s.screenPrompts.watches[1]; w != nil {
						agyID = w.agyIdentity
					}
				})
				if len(all) == 1 && (!tc.bound || agyID != "") {
					dec = all[0]
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if dec.DecisionID == "" {
				t.Fatalf("%s: timed out creating decision", tc.name)
			}

			applyShrink := func() {
				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(tc.shrunk, "\n", "\r\n")))
				})
				p.ReplayHistory("")
				live := parseLiveAgyPromptForPane(p)
				if live == nil || !live.Truncated || live.AgyTranscriptOnly {
					t.Fatalf("%s: unexpected live prompt for header-only clip: %+v", tc.name, live)
				}
			}

			switch tc.phase {
			case "before_accept":
				applyShrink()
				resp := answerScreen(s, dec, "2", nil)
				if tc.wantSend {
					if resp.Err != nil {
						t.Fatalf("%s: before_accept answer failed: %+v (R19 P2-B)", tc.name, resp.Err)
					}
					waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
				} else {
					if resp.Err == nil || resp.Err.Code != api.ErrDecisionStale {
						t.Fatalf("%s: before_accept unexpectedly accepted: %+v (R19 P2-B)", tc.name, resp.Err)
					}
					if got := readTestInput(t, written); got != "" {
						t.Fatalf("%s: before_accept leaked PTY bytes %q (R19 P2-B)", tc.name, got)
					}
				}

			case "before_two_scans":
				applyShrink()
				scanScreen(s)
				scanScreen(s)
				// Also verify UserActive recovery resets mismatches on shrunk bound view.
				if tc.name == "bound_2of2_before_two_scans_same" {
					s.app.Do(func() {
						if w := s.screenPrompts.watches[1]; w != nil {
							w.mismatches = 1
						}
					})
					p.RecordKeyInput()
					scanScreen(s)
					var mm int
					s.app.Do(func() {
						if w := s.screenPrompts.watches[1]; w != nil {
							mm = w.mismatches
						}
					})
					if mm != 0 {
						t.Fatalf("%s: UserActive scan did not reset mismatches on shrunk bound view (got %d, R19 P2-B)", tc.name, mm)
					}
					waitPromptCondition(t, func() bool { return !p.UserActive() })
				}
				resp := answerScreen(s, dec, "2", nil)
				if tc.wantSend {
					if resp.Err != nil {
						t.Fatalf("%s: before_two_scans answer failed: %+v (R19 P2-B)", tc.name, resp.Err)
					}
					waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
				} else {
					after, err := store.Decision(dec.DecisionID)
					if err != nil {
						t.Fatalf("%s: load decision failed: %v", tc.name, err)
					}
					if after.Status != "cancelled" {
						t.Fatalf("%s: expected decision cancelled after 2 mismatched scans, got %q (R19 P2-B)", tc.name, after.Status)
					}
					if resp.Err == nil {
						t.Fatalf("%s: before_two_scans unexpectedly accepted: %+v (R19 P2-B)", tc.name, resp.Err)
					}
					if got := readTestInput(t, written); got != "" {
						t.Fatalf("%s: before_two_scans leaked PTY bytes %q (R19 P2-B)", tc.name, got)
					}
				}

			case "after_enqueue":
				_, files, err := s.sup.PauseHandoff()
				if err != nil {
					t.Fatal(err)
				}
				for _, f := range files {
					if err := f.Close(); err != nil {
						t.Fatal(err)
					}
				}
				ansDone := make(chan api.Response, 1)
				go func() { ansDone <- answerScreen(s, dec, "2", nil) }()
				waitPromptCondition(t, func() bool { return p.InputBacklog() > 0 })
				applyShrink()
				s.sup.ResumeHandoff()
				select {
				case <-ansDone:
				case <-time.After(4 * time.Second):
					t.Fatal("timed out waiting for answerScreen")
				}
				if tc.wantSend {
					waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
				} else {
					waitPromptCondition(t, func() bool {
						var finished bool
						var derr error
						s.app.Do(func() {
							if w := s.screenPrompts.watches[1]; w != nil {
								finished, derr = w.deliveryFinished, w.deliveryErr
							}
						})
						return finished && derr != nil
					})
					if got := readTestInput(t, written); got != "" {
						t.Fatalf("%s: after_enqueue leaked PTY bytes %q (R19 P2-B)", tc.name, got)
					}
				}
			}
		})
	}
}

// Verifies R20 P2-1: when 1/3 and 2/3 share identical body ("最初の確認です") and
// options ("案A", "案B") while 3/3 differs, binding 1/3 on the full view and then
// clipping ONLY the header before the next scan makes live transcript selection
// ambiguous (2 matches). Answering option 2 MUST refuse BEFORE AnswerDecision
// updates the DB (Status=="pending", Answer==nil, !watch.resolved, 0 PTY bytes),
// and restoring the 1/3 header MUST allow answering the SAME decision D (CR once).
func TestAgyBoundShrinkAmbiguousLiveIDKeepsDecisionPendingBeforeDBUpdate(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sess := "f0888888-1111-4aaa-8111-111111111101"
	writeServerAgyTranscript(t, home, sess, []string{
		agyTranscriptAskJSON(t, 170, []map[string]any{
			{"question": "最初の確認です", "options": []string{"案A", "案B"}, "is_multi_select": false},
			{"question": "最初の確認です", "options": []string{"案A", "案B"}, "is_multi_select": false},
			{"question": "最終確認", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})

	full1of3 := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/3: 最初の確認です",
		"",
		"  1. 案A",
		"> 2. 案B",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · → Next · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	shrunkNoHeader := strings.Join([]string{
		"最初の確認です",
		"",
		"  1. 案A",
		"> 2. 案B",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · → Next · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")

	s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sess)
	s.app.Do(func() {
		s.app.SetReported(1, "agy", "blocked")
		s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sess, Source: "observed:file"})
	})
	paintScreen(p, full1of3)
	p.ReplayHistory("")

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	var dec api.Decision
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		scanScreen(s)
		all, err := store.Decisions("pending")
		if err != nil {
			t.Fatal(err)
		}
		var agyID string
		s.app.Do(func() {
			if w := s.screenPrompts.watches[1]; w != nil {
				agyID = w.agyIdentity
			}
		})
		if len(all) == 1 && agyID != "" {
			dec = all[0]
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if dec.DecisionID == "" {
		t.Fatal("timed out creating bound 1/3 decision")
	}

	// Clip ONLY the header (alt-screen, no history) and answer before the next scan.
	p.WithEmu(func(e *vt.Emulator) {
		_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(shrunkNoHeader, "\n", "\r\n")))
	})
	p.ReplayHistory("")

	resp := answerScreen(s, dec, "2", nil)
	if resp.Err == nil || resp.Err.Code != api.ErrDecisionStale {
		t.Fatalf("ambiguous shrunk 1/3 vs 2/3 answer unexpectedly accepted: %+v (R20 P2-1)", resp.Err)
	}
	after, err := store.Decision(dec.DecisionID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != "pending" || after.Answer != nil {
		t.Fatalf("DB mutated on ambiguous shrunk answer (R20 P2-1): status=%q answer=%+v", after.Status, after.Answer)
	}
	var resolved bool
	s.app.Do(func() {
		if w := s.screenPrompts.watches[1]; w != nil {
			resolved = w.resolved
		}
	})
	if resolved {
		t.Fatal("watch marked resolved on ambiguous shrunk answer (R20 P2-1)")
	}
	if got := readTestInput(t, written); got != "" {
		t.Fatalf("ambiguous shrunk answer leaked PTY bytes %q (R20 P2-1)", got)
	}

	// Restore full 1/3 header -> answering the SAME decision ID succeeds with CR once.
	p.WithEmu(func(e *vt.Emulator) {
		_, _ = e.Write([]byte("\x1b[?1049l"))
	})
	paintScreen(p, full1of3)
	p.ReplayHistory("")

	okResp := answerScreen(s, dec, "2", nil)
	if okResp.Err != nil {
		t.Fatalf("re-answering same 1/3 decision after header recovery failed: %+v (R20 P2-1)", okResp.Err)
	}
	waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
}

// Verifies R20 P2-2: binding an agy decision starting from a header-clipped
// shrunk 2/2 view and then recovering the full 2/2 header MUST upgrade BOTH
// w.prompt AND w.signature once live transcript verification confirms the same
// agyIdentity, keeping the same decision alive across 3+ scans and delivering CR
// once. Contrast: recovering a different question number (1/2) cancels/separates
// the old decision with 0 PTY bytes.
func TestAgyBoundShrunkStartUpgradesSignatureOnFullHeaderRecovery(t *testing.T) {
	shrunk2of2 := strings.Join([]string{
		"最終確認です",
		"",
		"  1. いいえ",
		"> 2. はい",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Submit All · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	full2of2 := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 2/2: 最終確認です",
		"",
		"  1. いいえ",
		"> 2. はい",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Submit All · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	full1of2 := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/2: 前段の質問",
		"",
		"  1. A",
		"> 2. B",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · → Next · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")

	for _, tc := range []struct {
		name      string
		recovered string
		wantSame  bool
	}{
		{name: "same_question_2of2_recovery_keeps_id_and_sends_CR", recovered: full2of2, wantSame: true},
		{name: "different_question_1of2_rejected_and_separated", recovered: full1of2, wantSame: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "f0999999-1111-4aaa-8111-111111111101"
			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSON(t, 180, []map[string]any{
					{"question": "前段の質問", "options": []string{"A", "B"}, "is_multi_select": false},
					{"question": "最終確認です", "options": []string{"いいえ", "はい"}, "is_multi_select": false},
				}),
			})

			s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sess)
			s.app.Do(func() {
				s.app.SetReported(1, "agy", "blocked")
				s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sess, Source: "observed:file"})
			})
			// Start directly on the shrunk 2/2 screen (empty history).
			p.WithEmu(func(e *vt.Emulator) {
				_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(shrunk2of2, "\n", "\r\n")))
			})
			p.ReplayHistory("")

			store, err := s.db()
			if err != nil {
				t.Fatal(err)
			}
			var dec api.Decision
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				scanScreen(s)
				all, err := store.Decisions("pending")
				if err != nil {
					t.Fatal(err)
				}
				var agyID string
				s.app.Do(func() {
					if w := s.screenPrompts.watches[1]; w != nil {
						agyID = w.agyIdentity
					}
				})
				if len(all) == 1 && agyID != "" {
					dec = all[0]
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if dec.DecisionID == "" {
				t.Fatalf("%s: timed out creating shrunk bound 2/2 decision", tc.name)
			}

			// Recover full header screen and scan 3+ times (allowing async poll to settle).
			p.WithEmu(func(e *vt.Emulator) {
				_, _ = e.Write([]byte("\x1b[?1049l"))
			})
			paintScreen(p, tc.recovered)
			p.ReplayHistory("")

			if tc.wantSame {
				fullParsed := screenprompt.Parse("agy", strings.Split(full2of2, "\n"))
				if fullParsed == nil {
					t.Fatal("failed to parse full2of2")
				}
				waitPromptCondition(t, func() bool {
					scanScreen(s)
					var upgraded bool
					s.app.Do(func() {
						if w := s.screenPrompts.watches[1]; w != nil && w.decisionID == dec.DecisionID &&
							w.prompt != nil && !w.prompt.Truncated && w.signature == fullParsed.Signature() {
							upgraded = true
						}
					})
					return upgraded
				})
				// Scan 3 more times after upgrade -> MUST remain the exact same decision.
				for i := 0; i < 3; i++ {
					scanScreen(s)
				}
				var curID string
				s.app.Do(func() {
					if w := s.screenPrompts.watches[1]; w != nil {
						curID = w.decisionID
					}
				})
				if curID != dec.DecisionID {
					t.Fatalf("%s: decision changed/cancelled after full header recovery (want=%s got=%s, R20 P2-2)", tc.name, dec.DecisionID, curID)
				}
				resp := answerScreen(s, dec, "2", nil)
				if resp.Err != nil {
					t.Fatalf("%s: answering same decision after full header recovery failed: %+v (R20 P2-2)", tc.name, resp.Err)
				}
				waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
			} else {
				waitPromptCondition(t, func() bool {
					scanScreen(s)
					d, err := store.Decision(dec.DecisionID)
					return err == nil && d.Status == "cancelled"
				})
				resp := answerScreen(s, dec, "2", nil)
				if resp.Err == nil {
					t.Fatalf("%s: old 2/2 decision unexpectedly accepted against 1/2 screen (R20 P2-2)", tc.name)
				}
				if got := readTestInput(t, written); got != "" {
					t.Fatalf("%s: old 2/2 decision leaked PTY bytes %q into 1/2 screen (R20 P2-2)", tc.name, got)
				}
			}
		})
	}
}

// Verifies R21 P2: an off-loop live transcript verification result is strictly
// request-local and NEVER stored on the shared watch. When an initial answer
// request is interrupted by pane_user_active (RecordKeyInput during
// agyVerifyBeforeLockHook, leaving OutputRevision unchanged), a subsequent
// answer request after UserActive expires MUST run a fresh live verification:
//   - if the transcript advanced to a new same-wording step, the 2nd request
//     returns ErrDecisionStale with DB pending, Answer==nil, !watch.resolved,
//     and 0 PTY bytes;
//   - if the step did not change, the 2nd request re-verifies and sends CR once.
func TestAgyAcceptLiveVerifyNeverLeaksAcrossInterruptedRequest(t *testing.T) {
	full1of3 := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/3: 最初の確認です",
		"",
		"  1. 案A",
		"> 2. 案B",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · → Next · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	shrunk1of3 := strings.Join([]string{
		"最初の確認です",
		"",
		"  1. 案A",
		"> 2. 案B",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · → Next · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")

	for _, tc := range []struct {
		name        string
		advanceStep bool
	}{
		{name: "step_changed_after_user_active_rejected", advanceStep: true},
		{name: "same_step_after_user_active_reverified_and_sends_CR", advanceStep: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "f0aaaaaa-1111-4aaa-8111-111111111101"
			qs := []map[string]any{
				{"question": "最初の確認です", "options": []string{"案A", "案B"}, "is_multi_select": false},
				{"question": "2番目", "options": []string{"C", "D"}, "is_multi_select": false},
				{"question": "3番目", "options": []string{"E", "F"}, "is_multi_select": false},
			}
			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSON(t, 190, qs),
			})

			s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sess)
			s.app.Do(func() {
				s.app.SetReported(1, "agy", "blocked")
				s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sess, Source: "observed:file"})
			})
			paintScreen(p, full1of3)
			p.ReplayHistory("")

			store, err := s.db()
			if err != nil {
				t.Fatal(err)
			}
			var dec api.Decision
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				scanScreen(s)
				all, err := store.Decisions("pending")
				if err != nil {
					t.Fatal(err)
				}
				var agyID string
				s.app.Do(func() {
					if w := s.screenPrompts.watches[1]; w != nil {
						agyID = w.agyIdentity
					}
				})
				if len(all) == 1 && agyID != "" {
					dec = all[0]
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if dec.DecisionID == "" {
				t.Fatalf("%s: timed out creating bound 1/3 decision", tc.name)
			}

			// Clip ONLY the header (alt-screen, no history).
			p.WithEmu(func(e *vt.Emulator) {
				_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(shrunk1of3, "\n", "\r\n")))
			})
			p.ReplayHistory("")

			// Inject external input (no PTY output -> OutputRevision unchanged)
			// during the 1st request's live verification, and count live verify calls.
			var verifyCalls atomic.Int32
			var injectOnce sync.Once
			s.agyVerifyBeforeLockHook = func() {
				verifyCalls.Add(1)
				injectOnce.Do(func() {
					p.RecordKeyInput()
				})
			}

			resp1 := answerScreen(s, dec, "2", nil)
			if resp1.Err == nil || resp1.Err.Code != "pane_user_active" {
				t.Fatalf("%s: expected 1st answer to abort with pane_user_active, got %+v (R21 P2)", tc.name, resp1.Err)
			}
			if verifyCalls.Load() < 1 {
				t.Fatalf("%s: expected 1st answer to run live verify at least once", tc.name)
			}

			if tc.advanceStep {
				// Advance transcript to a new same-wording step 191 without touching the screen.
				writeServerAgyTranscript(t, home, sess, []string{
					agyTranscriptAskJSON(t, 190, qs),
					`{"step_index":190,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
					agyTranscriptAskJSON(t, 191, qs),
				})
			}

			// Wait for UserActive to expire WITHOUT running a normal scanScreen.
			waitPromptCondition(t, func() bool { return !p.UserActive() })
			callsBeforeSecond := verifyCalls.Load()

			resp2 := answerScreen(s, dec, "2", nil)
			if verifyCalls.Load() <= callsBeforeSecond {
				t.Fatalf("%s: 2nd answer reused stale verification without running fresh live verify (R21 P2)", tc.name)
			}

			if tc.advanceStep {
				if resp2.Err == nil || resp2.Err.Code != api.ErrDecisionStale {
					t.Fatalf("%s: 2nd answer unexpectedly succeeded against new step 191: %+v (R21 P2)", tc.name, resp2.Err)
				}
				after, err := store.Decision(dec.DecisionID)
				if err != nil {
					t.Fatal(err)
				}
				if after.Status != "pending" || after.Answer != nil {
					t.Fatalf("%s: DB mutated on stale 2nd answer (R21 P2): status=%q answer=%+v", tc.name, after.Status, after.Answer)
				}
				var resolved bool
				s.app.Do(func() {
					if w := s.screenPrompts.watches[1]; w != nil {
						resolved = w.resolved
					}
				})
				if resolved {
					t.Fatalf("%s: watch marked resolved on stale 2nd answer (R21 P2)", tc.name)
				}
				if got := readTestInput(t, written); got != "" {
					t.Fatalf("%s: stale 2nd answer leaked PTY bytes %q (R21 P2)", tc.name, got)
				}
			} else {
				if resp2.Err != nil {
					t.Fatalf("%s: 2nd answer failed when step was unchanged: %+v (R21 P2)", tc.name, resp2.Err)
				}
				waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
			}
		})
	}
}

// Verifies R23 P2-B:
//  1. Even when current.Signature() == w.signature on a normal bound agy screen,
//     advancing the transcript to a new same-wording step (200 -> 202) before the
//     next scan MUST be refused BEFORE AnswerDecision updates the DB (ErrDecisionStale,
//     DB Status=="pending", Answer==nil, watch still present & !resolved, 0 PTY bytes).
//     Contrast: unchanged step 200 succeeds with CR once.
//  2. On header recovery, submitting an invalid option ID MUST NOT mutate
//     w.signature / w.prompt before returning the validation error.
func TestAgyBoundSameSignatureStepAdvanceRefusedBeforeDBUpdateAndInvalidOptionPreservesWatch(t *testing.T) {
	normalScreen := strings.Join([]string{
		"Question",
		"────────────────────────────────────────",
		"Question 1/1: 同一署名の確認",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")

	for _, tc := range []struct {
		name        string
		advanceStep bool
	}{
		{name: "same_signature_step_200_to_202_refused_before_db_update", advanceStep: true},
		{name: "same_signature_step_200_unchanged_sends_CR", advanceStep: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "e1555555-1111-4aaa-8111-111111111101"
			qs := []map[string]any{
				{"question": "同一署名の確認", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}
			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSON(t, 200, qs),
			})

			s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sess)
			s.app.Do(func() {
				s.app.SetReported(1, "agy", "blocked")
				s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sess, Source: "observed:file"})
			})
			paintScreen(p, normalScreen)
			p.ReplayHistory("")

			store, err := s.db()
			if err != nil {
				t.Fatal(err)
			}
			var dec api.Decision
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				scanScreen(s)
				all, err := store.Decisions("pending")
				if err != nil {
					t.Fatal(err)
				}
				var agyID string
				s.app.Do(func() {
					if w := s.screenPrompts.watches[1]; w != nil {
						agyID = w.agyIdentity
					}
				})
				if len(all) == 1 && agyID != "" {
					dec = all[0]
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if dec.DecisionID == "" {
				t.Fatalf("%s: timed out creating bound step 200 decision", tc.name)
			}

			if tc.advanceStep {
				// Advance ONLY the transcript to same-wording step 202 without scanning.
				writeServerAgyTranscript(t, home, sess, []string{
					agyTranscriptAskJSON(t, 200, qs),
					`{"step_index":200,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
					agyTranscriptAskJSON(t, 202, qs),
				})
			}

			resp := answerScreen(s, dec, "1", nil)
			if tc.advanceStep {
				if resp.Err == nil || resp.Err.Code != api.ErrDecisionStale {
					t.Fatalf("%s: same-signature step 202 unexpectedly accepted: %+v (R23 P2-B)", tc.name, resp.Err)
				}
				after, err := store.Decision(dec.DecisionID)
				if err != nil {
					t.Fatal(err)
				}
				if after.Status != "pending" || after.Answer != nil {
					t.Fatalf("%s: DB mutated on same-signature step advance (R23 P2-B): status=%q answer=%+v", tc.name, after.Status, after.Answer)
				}
				var watchPresent, watchResolved bool
				s.app.Do(func() {
					if w := s.screenPrompts.watches[1]; w != nil && w.decisionID == dec.DecisionID {
						watchPresent = true
						watchResolved = w.resolved
					}
				})
				if !watchPresent || watchResolved {
					t.Fatalf("%s: expected original watch present & unresolved, got present=%v resolved=%v (R23 P2-B)", tc.name, watchPresent, watchResolved)
				}
				if got := readTestInput(t, written); got != "" {
					t.Fatalf("%s: leaked PTY bytes %q (R23 P2-B)", tc.name, got)
				}
			} else {
				if resp.Err != nil {
					t.Fatalf("%s: unchanged step 200 answer failed: %+v (R23 P2-B)", tc.name, resp.Err)
				}
				waitPromptCondition(t, func() bool { return readTestInput(t, written) == "\r" })
			}
		})
	}

	t.Run("header_recovery_with_invalid_option_preserves_watch_signature", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sess := "e1555556-1111-4aaa-8111-111111111101"
		qs := []map[string]any{
			{"question": "前段の質問", "options": []string{"A", "B"}, "is_multi_select": false},
			{"question": "最終確認です", "options": []string{"いいえ", "はい"}, "is_multi_select": false},
		}
		writeServerAgyTranscript(t, home, sess, []string{
			agyTranscriptAskJSON(t, 210, qs),
		})

		shrunk2of2 := strings.Join([]string{
			"最終確認です",
			"",
			"  1. いいえ",
			"> 2. はい",
			"  3. Write-in...",
			"",
			"  ↑/↓ Navigate · enter Submit All · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")
		full2of2 := strings.Join([]string{
			"Question",
			"────────────────────────────────────────",
			"Question 2/2: 最終確認です",
			"",
			"  1. いいえ",
			"> 2. はい",
			"  3. Write-in...",
			"",
			"  ↑/↓ Navigate · enter Submit All · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")

		s, p, written := screenAgyTerminalWithPresence(t, 120, 14, home, sess)
		s.app.Do(func() {
			s.app.SetReported(1, "agy", "blocked")
			s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sess, Source: "observed:file"})
		})
		p.WithEmu(func(e *vt.Emulator) {
			_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(shrunk2of2, "\n", "\r\n")))
		})
		p.ReplayHistory("")

		store, err := s.db()
		if err != nil {
			t.Fatal(err)
		}
		var dec api.Decision
		var origSig string
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			scanScreen(s)
			all, err := store.Decisions("pending")
			if err != nil {
				t.Fatal(err)
			}
			var agyID string
			s.app.Do(func() {
				if w := s.screenPrompts.watches[1]; w != nil {
					agyID = w.agyIdentity
					origSig = w.signature
				}
			})
			if len(all) == 1 && agyID != "" {
				dec = all[0]
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if dec.DecisionID == "" || origSig == "" {
			t.Fatal("timed out creating shrunk bound 2/2 decision")
		}

		// Recover full header without scanning, then send an invalid option ID ("99").
		p.WithEmu(func(e *vt.Emulator) {
			_, _ = e.Write([]byte("\x1b[?1049l"))
		})
		paintScreen(p, full2of2)
		p.ReplayHistory("")

		invalidResp := answerScreen(s, dec, "99", nil)
		if invalidResp.Err == nil || invalidResp.Err.Code != api.ErrInvalidRequest || !strings.Contains(invalidResp.Err.Message, "unknown decision option") {
			t.Fatalf("expected api.ErrInvalidRequest(unknown decision option), got %+v (R23 P2-B / R25)", invalidResp.Err)
		}
		var afterSig string
		var afterTruncated bool
		s.app.Do(func() {
			if w := s.screenPrompts.watches[1]; w != nil {
				afterSig = w.signature
				afterTruncated = w.prompt != nil && w.prompt.Truncated
			}
		})
		if afterSig != origSig || !afterTruncated {
			t.Fatalf("invalid option error mutated watch signature/prompt (R23 P2-B): origSig=%q afterSig=%q afterTruncated=%v", origSig, afterSig, afterTruncated)
		}
		if got := readTestInput(t, written); got != "" {
			t.Fatalf("invalid option leaked PTY bytes %q (R23 P2-B)", got)
		}
	})
}
