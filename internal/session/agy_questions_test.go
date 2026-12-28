package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	var state agyQuestionState
	line := agyAskLine(t, 1, "", []map[string]any{{"question": "Q", "options": []string{"A", "B"}}}) + "\n"
	wantErr := errors.New("simulated I/O failure")
	if err := state.readFrom(&failingReader{data: []byte(line), err: wantErr}); !errors.Is(err, wantErr) {
		t.Fatalf("readFrom = %v, want %v", err, wantErr)
	}
	state = agyQuestionState{}
	if err := state.readFrom(strings.NewReader(line)); err != nil {
		t.Fatalf("readFrom EOF failed: %v", err)
	}
	if !state.pending || len(state.questions) != 1 {
		t.Fatalf("unexpected state after EOF: pending=%v qs=%+v", state.pending, state.questions)
	}
}

func TestAgyQuestionCacheFailClosedOnSameLenReplacePartialAndCorrupt(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	id := "22222222-3333-4444-8555-666666666666"
	nonPending := `{"step_index":10,"source":"MODEL","type":"GENERIC","status":"DONE","content":"pad-content-here-12345678901234567890123456789012345678901234567890123456789012345678901234567890"}`
	pendingLine := agyAskLine(t, 10, "", []map[string]any{{"question": "Q", "options": []string{"A", "B"}}})
	// Pad nonPending or pendingLine so both files have identical byte length.
	if len(nonPending) < len(pendingLine) {
		nonPending = `{"step_index":10,"source":"MODEL","type":"GENERIC","status":"DONE","content":"` + strings.Repeat("x", len(pendingLine)-len(`{"step_index":10,"source":"MODEL","type":"GENERIC","status":"DONE","content":""}`)) + `"}`
	} else if len(pendingLine) < len(nonPending) {
		pendingLine = agyAskLine(t, 10, strings.Repeat("y", len(nonPending)-len(pendingLine)), []map[string]any{{"question": "Q", "options": []string{"A", "B"}}})
	}
	if len(nonPending) != len(pendingLine) {
		t.Fatalf("test setup lengths differ: %d vs %d", len(nonPending), len(pendingLine))
	}

	path := writeAgyTranscript(t, home, id, "transcript_full.jsonl", []string{nonPending})
	var cache AgyQuestionCache
	_, pending, ok := cache.ReadLatest(home, id)
	if !ok || pending {
		t.Fatalf("initial nonPending: ok=%v pending=%v", ok, pending)
	}

	// 1. Atomic rename replacement with identical byte size and identical mtime
	// must be detected via os.SameFile and reload from offset 0.
	info1, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(pendingLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tmp, info1.ModTime(), info1.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	qs, pending, ok := cache.ReadLatest(home, id)
	if !ok || !pending || len(qs) != 1 {
		t.Fatalf("same-length atomic replacement not detected: ok=%v pending=%v len=%d", ok, pending, len(qs))
	}

	// 2. Partial trailing line without newline must fail closed (ok=false) without
	// advancing cache offset; once the newline arrives, read succeeds.
	part := `{"step_index":11,"source":"MODEL","type":"GENERIC","status":"DONE","content":"Duration: 1s\nA1: A"}`
	half := len(part) / 2
	appendFile(t, path, part[:half])
	if _, _, ok := cache.ReadLatest(home, id); ok {
		t.Fatal("partial trailing JSONL line must fail closed")
	}
	appendFile(t, path, part[half:]+"\n")
	_, pending, ok = cache.ReadLatest(home, id)
	if !ok || pending {
		t.Fatalf("completed line after partial write failed: ok=%v pending=%v", ok, pending)
	}

	// 3. Unparseable JSON or malformed ask_question args must fail closed without
	// corrupting cache; rewriting a clean file recovers cleanly.
	appendFile(t, path, `{"step_index":12,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question","args":"not-an-object"}]}`+"\n")
	if _, _, ok := cache.ReadLatest(home, id); ok {
		t.Fatal("malformed ask_question args must fail closed")
	}
	if err := os.WriteFile(path, []byte(pendingLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	qs, pending, ok = cache.ReadLatest(home, id)
	if !ok || !pending || len(qs) != 1 {
		t.Fatalf("recovery after rewrite failed: ok=%v pending=%v len=%d", ok, pending, len(qs))
	}

	// 4. Non-NotExist stat error on transcript_full.jsonl (e.g. a directory instead
	// of a regular file) must NOT fall back to a stale transcript.jsonl.
	id2 := "33333333-4444-4555-8666-777777777777"
	writeAgyTranscript(t, home, id2, "transcript.jsonl", []string{nonPending})
	fullAsDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", id2, ".system_generated", "logs", "transcript_full.jsonl")
	if err := os.MkdirAll(fullAsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if gotPath, ok := AgyTranscriptPath(home, id2); ok {
		t.Fatalf("non-regular transcript_full.jsonl fell back to %q", gotPath)
	}
}

// Verifies P1-H:
//  1. An append arriving between readFrom EOF and post-read Stat is never cached
//     as consumed (both non-pending -> pending and pending -> answered directions).
//  2. An in-place same-inode same-length rewrite whose trailing 256 bytes stay
//     identical (only leading record changes, mtime advances) rescans from 0.
func TestAgyQuestionCacheEOFRaceAppendAndSameInodeSameLenCommonTail(t *testing.T) {
	t.Parallel()
	home := t.TempDir()

	// 1a. EOF-to-Stat append: non-pending -> pending must not cache old false.
	id1 := "44444444-5555-4666-8777-888888888888"
	baseLine := `{"step_index":1,"source":"MODEL","type":"GENERIC","status":"DONE","content":"hello"}`
	askLine := agyAskLine(t, 2, "", []map[string]any{{"question": "EOF直後追記の質問", "options": []string{"はい", "いいえ"}}})
	path1 := writeAgyTranscript(t, home, id1, "transcript_full.jsonl", []string{baseLine})

	var cache1 AgyQuestionCache
	injected := false
	cache1.afterReadHook = func() {
		if injected {
			return
		}
		injected = true
		appendFile(t, path1, askLine+"\n")
	}
	qs, pending, ok := cache1.ReadLatest(home, id1)
	if !ok || !pending || len(qs) != 1 || qs[0].StepIndex != 2 {
		t.Fatalf("EOF-race non-pending->pending missed appended ask: ok=%v pending=%v qs=%+v", ok, pending, qs)
	}

	// 1b. EOF-to-Stat append: pending -> answered must not cache old true.
	injected = false
	answerLine := `{"step_index":3,"source":"MODEL","type":"GENERIC","status":"DONE","content":"Duration: 1s\nA1: はい"}`
	cache1.afterReadHook = func() {
		if injected {
			return
		}
		injected = true
		appendFile(t, path1, answerLine+"\n")
	}
	// Touch mtime slightly so ReadLatest enters the read path (simulating growth/read).
	appendFile(t, path1, `{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","content":"OK"}`+"\n")
	_, pending, ok = cache1.ReadLatest(home, id1)
	if !ok || pending {
		t.Fatalf("EOF-race pending->answered missed appended answer: ok=%v pending=%v", ok, pending)
	}

	// 2. Same-inode, same-length rewrite with identical >300-byte common tail
	// (both directions: non-pending -> pending and pending -> non-pending).
	id2 := "55555555-6666-4777-8888-999999999999"
	commonTail := `{"step_index":99,"source":"MODEL","type":"GENERIC","status":"DONE","content":"` + strings.Repeat("Z", 320) + `"}`
	askHead := agyAskLine(t, 10, "", []map[string]any{{"question": "同長上書きテスト", "options": []string{"A", "B"}}})
	nonAskPrefix := `{"step_index":10,"source":"MODEL","type":"GENERIC","status":"DONE","content":"`
	nonAskSuffix := `"}`
	padLen := len(askHead) - len(nonAskPrefix) - len(nonAskSuffix)
	if padLen < 0 {
		t.Fatalf("unexpected padLen %d", padLen)
	}
	nonAskHead := nonAskPrefix + strings.Repeat("x", padLen) + nonAskSuffix
	if len(nonAskHead) != len(askHead) {
		t.Fatalf("head lengths differ: %d vs %d", len(nonAskHead), len(askHead))
	}

	path2 := writeAgyTranscript(t, home, id2, "transcript_full.jsonl", []string{nonAskHead, commonTail})
	var cache2 AgyQuestionCache
	_, pending, ok = cache2.ReadLatest(home, id2)
	if !ok || pending {
		t.Fatalf("initial nonAsk+commonTail: ok=%v pending=%v", ok, pending)
	}

	// Rewrite in place (same inode, same exact byte length, identical 320-byte tail, newer mtime).
	rewriteInPlace := func(head string, bump time.Duration) {
		f, err := os.OpenFile(path2, os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(head + "\n" + commonTail + "\n"); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		mt := time.Now().Add(bump)
		if err := os.Chtimes(path2, mt, mt); err != nil {
			t.Fatal(err)
		}
	}

	rewriteInPlace(askHead, 2*time.Second)
	qs, pending, ok = cache2.ReadLatest(home, id2)
	if !ok || !pending || len(qs) != 1 {
		t.Fatalf("same-inode same-len common-tail non-pending->pending missed: ok=%v pending=%v len=%d", ok, pending, len(qs))
	}

	rewriteInPlace(nonAskHead, 4*time.Second)
	_, pending, ok = cache2.ReadLatest(home, id2)
	if !ok || pending {
		t.Fatalf("same-inode same-len common-tail pending->non-pending missed: ok=%v pending=%v", ok, pending)
	}

	// 3. 重大8: same-inode head rewrite + extra appended GENERIC line BEFORE
	// next ReadLatest (size grows AND old tail bytes stay intact) MUST rescan
	// from offset 0 in BOTH directions (false->true and true->false).
	extraLine := `{"step_index":100,"source":"MODEL","type":"GENERIC","status":"DONE","content":"extra"}`
	rewriteAndGrow := func(head string, extraCount int, bump time.Duration) {
		f, err := os.OpenFile(path2, os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		b.WriteString(head + "\n" + commonTail + "\n")
		for range extraCount {
			b.WriteString(extraLine + "\n")
		}
		if _, err := f.WriteString(b.String()); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		mt := time.Now().Add(bump)
		if err := os.Chtimes(path2, mt, mt); err != nil {
			t.Fatal(err)
		}
	}

	rewriteAndGrow(askHead, 1, 6*time.Second)
	qs, pending, ok = cache2.ReadLatest(home, id2)
	if !ok || !pending || len(qs) != 1 {
		t.Fatalf("same-inode rewrite+append false->true missed: ok=%v pending=%v len=%d", ok, pending, len(qs))
	}
	rewriteAndGrow(nonAskHead, 2, 8*time.Second)
	_, pending, ok = cache2.ReadLatest(home, id2)
	if !ok || pending {
		t.Fatalf("same-inode rewrite+append true->false missed: ok=%v pending=%v", ok, pending)
	}

	// 4. 重大8: compact transcript read while transcript_full.jsonl appears mid-read
	// must pick up the new transcript_full.jsonl on retry.
	id3 := "66666666-7777-4888-8999-aaaaaaaaaaaa"
	compactPath := writeAgyTranscript(t, home, id3, "transcript.jsonl", []string{baseLine})
	fullPath := filepath.Join(filepath.Dir(compactPath), "transcript_full.jsonl")
	var cache3 AgyQuestionCache
	createdFull := false
	cache3.afterReadHook = func() {
		if createdFull {
			return
		}
		createdFull = true
		if err := os.WriteFile(fullPath, []byte(askLine+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	qs, pending, ok = cache3.ReadLatest(home, id3)
	if !ok || !pending || len(qs) != 1 || qs[0].StepIndex != 2 {
		t.Fatalf("new transcript_full.jsonl during compact read missed: ok=%v pending=%v qs=%+v", ok, pending, qs)
	}

	// 5. 重大8: two consecutive unstable reads must fail closed (ok=false) and
	// NEVER return stale cached state as success.
	cache3.afterReadHook = func() {
		appendFile(t, fullPath, `{"step_index":9,"source":"MODEL","type":"GENERIC","status":"DONE","content":"churn"}`+"\n")
	}
	appendFile(t, fullPath, `{"step_index":8,"source":"MODEL","type":"GENERIC","status":"DONE","content":"trigger"}`+"\n")
	if _, _, ok := cache3.ReadLatest(home, id3); ok {
		t.Fatal("two consecutive unstable reads must fail closed (ok=false)")
	}
}
