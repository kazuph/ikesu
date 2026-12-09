package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/screenprompt"
	"github.com/kazuph/ikesu/internal/teststate"
	"github.com/kazuph/ikesu/internal/tui"
)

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
	b, err := json.Marshal(map[string]any{
		"step_index": step,
		"source":     "MODEL",
		"type":       "PLANNER_RESPONSE",
		"status":     "DONE",
		"tool_calls": []map[string]any{
			{"name": "ask_question", "args": map[string]any{"questions": questions}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestReadAgyTranscriptRecoversClippedTallQuestion(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	id := "c7beefdf-6ab7-470d-a8f4-c24cfec2c799"
	fullQuestion := strings.Join([]string{
		"ずんだもんショート動画の確認リンクと動画直リンク（HTTP 200 / Range 206 確認済み）です。内容をご確認のうえ、YouTube へ即時公開してよろしいでしょうか？",
		"",
		"【動画直リンク・確認ページ】",
		"・動画直リンク（MP4）：https://air-3.tail5f04b.ts.net:8891/zundamon-nb3/output.mp4",
		"・ローカル動画ファイル：/tmp/zundamon-nb3/output.mp4",
		"",
		"【公開設定】",
		"・子ども向け：いいえ",
		"",
		"【題名（全文）】",
		"Googleの資料アプリが自動で漫画に！？Gemini Notebook × Nano Banana 3を実機検証なのだ",
	}, "\n")

	writeServerAgyTranscript(t, home, id, []string{
		agyTranscriptAskJSON(t, 711, []map[string]any{
			{
				"question": fullQuestion,
				"options": []string{
					"(Recommended) この内容でずんだもん動画を今すぐ YouTube に即時公開する",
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
		"Googleの資料アプリが自動で漫画に！？Gemini Notebook × Nano Banana 3を実機検証なのだ",
		"",
		"> 1. (Recommended) この内容でずんだもん動画を今すぐ YouTube に即時公開する",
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
	if !strings.HasPrefix(params.Title, "ずんだもんショート動画の確認リンク") {
		t.Fatalf("unexpected recovered Title: %q", params.Title)
	}
	if params.Body == nil || !strings.Contains(*params.Body, "/tmp/zundamon-nb3/output.mp4") || !strings.Contains(*params.Body, "https://air-3.tail5f04b.ts.net:8891/zundamon-nb3/output.mp4") {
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
	home := t.TempDir()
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

	s, p, _ := screenTerminal(t, "agy-question", "agy")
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
	home := t.TempDir()
	t.Setenv("HOME", home)
	sessionID := "12345678-1234-1234-1234-1234567890ab"
	fullQuestion := "背景の全文です。ここは画面の高さからはみ出して先頭が消えていた確認事項の説明になります。\n\n確認URL: https://example.com/preview.html\n\n末尾だけ画面に残っています。"

	s, p, _ := screenTerminal(t, "agy-question", "agy")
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
