package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeAgyTranscript(t *testing.T, home, sessionID, name string, lines []string) string {
	t.Helper()
	dir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", sessionID, ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func appendFile(t *testing.T, path, extra string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(extra); err != nil {
		t.Fatal(err)
	}
}

func agyAskLine(t *testing.T, step int, thinking string, questions []map[string]any) string {
	t.Helper()
	rec := map[string]any{
		"step_index": step,
		"source":     "MODEL",
		"type":       "PLANNER_RESPONSE",
		"status":     "DONE",
		"thinking":   thinking,
		"tool_calls": []map[string]any{
			{"name": "update_steps", "args": map[string]any{"steps": []any{}}},
			{"name": "ask_question", "args": map[string]any{"questions": questions}},
		},
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAgyQuestionCacheIncrementalAndLifecycle(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	id := "00000000-0000-4000-8000-000000000003"
	// Include >80KB of thinking to verify lines larger than bufio.Scanner's 64KB default work.
	bigThinking := strings.Repeat("x", 80*1024)
	fullQ := "見本キャラショート動画の確認リンクです。\n\n【動画】\n/tmp/output.mp4\n\n・子ども向け：いいえ"
	line1 := agyAskLine(t, 711, bigThinking, []map[string]any{
		{
			"question":        fullQ,
			"options":         []string{"(Recommended) 公開する", "止める"},
			"is_multi_select": false,
		},
	})
	path := writeAgyTranscript(t, home, id, "transcript_full.jsonl", []string{line1})

	var cache AgyQuestionCache
	qs, pending, ok := cache.ReadLatest(home, id)
	if !ok || !pending || len(qs) != 1 {
		t.Fatalf("got ok=%v pending=%v len=%d, want true, true, 1", ok, pending, len(qs))
	}
	if qs[0].StepIndex != 711 || qs[0].Index != 1 || qs[0].Total != 1 || qs[0].Question != fullQ || len(qs[0].Options) != 2 {
		t.Fatalf("unexpected question: %+v", qs[0])
	}

	// Parallel tool call response ("OK") must NOT clear pending.
	appendFile(t, path, `{"step_index":712,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-09\nOK"}`+"\n")
	qs, pending, ok = cache.ReadLatest(home, id)
	if !ok || !pending || len(qs) != 1 {
		t.Fatalf("parallel tool response cleared pending: ok=%v pending=%v len=%d", ok, pending, len(qs))
	}

	// Answering ask_question writes a GENERIC line with "\nA1: ", clearing pending.
	appendFile(t, path, `{"step_index":713,"type":"GENERIC","status":"DONE","content":"Duration: 12s\nA1: (Recommended) 公開する"}`+"\n")
	_, pending, ok = cache.ReadLatest(home, id)
	if !ok || pending {
		t.Fatalf("answered question remained pending: ok=%v pending=%v", ok, pending)
	}

	// A new multi-question ask_question becomes pending again.
	line2 := agyAskLine(t, 720, "", []map[string]any{
		{"question": "質問1の全文", "options": []string{"案A", "案B"}, "is_multi_select": false},
		{"question": "質問2の全文", "options": []string{"はい", "いいえ"}, "is_multi_select": true},
	})
	appendFile(t, path, line2+"\n")
	qs, pending, ok = cache.ReadLatest(home, id)
	if !ok || !pending || len(qs) != 2 || qs[0].Total != 2 || qs[1].Index != 2 || !qs[1].Multi {
		t.Fatalf("multi-question mismatch: ok=%v pending=%v qs=%+v", ok, pending, qs)
	}

	// Subsequent USER_INPUT clears pending.
	appendFile(t, path, `{"step_index":721,"type":"USER_INPUT","status":"DONE","content":"next"}`+"\n")
	_, pending, ok = cache.ReadLatest(home, id)
	if !ok || pending {
		t.Fatalf("USER_INPUT did not clear pending: ok=%v pending=%v", ok, pending)
	}
}

func TestAgyTranscriptPathValidationAndFallback(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if _, ok := AgyTranscriptPath(home, "../escape"); ok {
		t.Fatal("accepted path traversal session id")
	}
	id := "11111111-2222-3333-4444-555555555555"
	writeAgyTranscript(t, home, id, "transcript.jsonl", []string{
		agyAskLine(t, 5, "", []map[string]any{{"question": "fallback Q", "options": []string{"A", "B"}}}),
	})
	var cache AgyQuestionCache
	qs, pending, ok := cache.ReadLatest(home, id)
	if !ok || !pending || len(qs) != 1 || qs[0].Question != "fallback Q" {
		t.Fatalf("transcript.jsonl fallback failed: ok=%v pending=%v qs=%+v", ok, pending, qs)
	}
}

type failingReader struct {
	data []byte
	pos  int
	err  error
}

func (r *failingReader) Read(p []byte) (int, error) {
	if r.pos < len(r.data) {
		n := copy(p, r.data[r.pos:])
		r.pos += n
		return n, nil
	}
	return 0, r.err
}

func TestAgyQuestionCacheReadFromReturnsNonEOFError(t *testing.T) {
	t.Parallel()
	var cache AgyQuestionCache
	line := agyAskLine(t, 1, "", []map[string]any{{"question": "Q", "options": []string{"A", "B"}}}) + "\n"
	wantErr := errors.New("simulated I/O failure")
	if err := cache.readFrom(&failingReader{data: []byte(line), err: wantErr}); !errors.Is(err, wantErr) {
		t.Fatalf("readFrom = %v, want %v", err, wantErr)
	}
	if err := cache.readFrom(strings.NewReader(line)); err != nil {
		t.Fatalf("readFrom EOF failed: %v", err)
	}
	if !cache.pending || len(cache.questions) != 1 {
		t.Fatalf("unexpected cache state after EOF: pending=%v qs=%+v", cache.pending, cache.questions)
	}
}
