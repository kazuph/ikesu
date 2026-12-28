package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/runtime"
	"github.com/kazuph/ikesu/internal/session"
	"github.com/kazuph/ikesu/internal/teststate"
	"github.com/kazuph/ikesu/internal/tui"
)

func spawnAgyMailTestPane(t *testing.T, s *Server, rows int) (*runtime.Pane, string) {
	t.Helper()
	return spawnAgyMailTestPaneWithPresence(t, s, rows, "", "")
}

func spawnAgyMailTestPaneWithPresence(t *testing.T, s *Server, rows int, home, sessionID string) (*runtime.Pane, string) {
	t.Helper()
	capture := filepath.Join(t.TempDir(), "pty-in")
	var script string
	var env []string
	if home != "" && sessionID != "" {
		presenceDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
		if err := os.MkdirAll(presenceDir, 0o755); err != nil {
			t.Fatal(err)
		}
		lockPath := filepath.Join(presenceDir, sessionID+".lock")
		if err := os.WriteFile(lockPath, []byte("lock"), 0o600); err != nil {
			t.Fatal(err)
		}
		env = []string{"HOME=" + home}
		// Keep an open FD to presence/<sessionID>.lock on the agy process itself,
		// matching real Antigravity CLI presence locking.
		script = fmt.Sprintf("stty raw -echo; printf READY; exec 9<%q; exec %q > %q", lockPath, agentLink(t, "agy", "/bin/cat"), capture)
	} else {
		script = fmt.Sprintf("stty raw -echo; printf READY; exec %q > %q", agentLink(t, "agy", "/bin/cat"), capture)
	}
	p, err := s.sup.SpawnWith(1, t.TempDir(), 90, rows, env, []string{agentLink(t, "agy", "/bin/sh"), "-c", script})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(p.ScreenText(), "READY") {
		if time.Now().After(deadline) {
			t.Fatal("PTY not ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
	waitForegroundAgent(t, p, "agy")
	return p, capture
}

// Reproduces the incident where an agy pane was still reported as "working"
// while displaying an ask_question (screen or transcript pending), and ikesu
// mail delivered a message + "\r" that auto-confirmed "(Recommended)".
// Exercises one live agy presence, one pane, and one cache continuously across
// working+pending (0 bytes) -> answered (delivered once, DB matches).
func TestAgyAskBlocksMailDeliveryEvenWhenStatusIsWorking(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "11111111-2222-4333-8444-555555555555"

	s := newTestServer(t, "mail-agy-ask-guard")
	s.mailCh = make(chan mailWrite, 8)
	s.mailInFlight = map[int64]bool{}
	s.jobInFlight = map[string]bool{}
	p, capture := spawnAgyMailTestPaneWithPresence(t, s, 14, home, sessionID)
	defer s.sup.KillAll()

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Record agy session and write a pending ask_question in transcript_full.jsonl.
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSON(t, 10, []map[string]any{
			{
				"question":        "公開してよいか確認してください。\n\n詳細な背景説明が続きます。",
				"options":         []string{"(Recommended) 公開する", "保留する"},
				"is_multi_select": false,
			},
		}),
	})

	// Case 1: screen shows only a working/redraw frame (not even the footer),
	// yet live presence + transcript has a pending ask_question, AND reported
	// status is "working". Must write 0 bytes.
	paintScreen(p, "● Ran command\n──────────\nesc to cancel   auto · Gemini Neon · high\n")
	s.app.SetReported(1, "agy", "working")
	s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessionID, Source: "observed:file"})

	gen := s.app.State().PaneGeneration(1)
	msg, err := store.InsertPaneMessage("default", "", "sender", "p1", "should wait until answered", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}

	appDone := make(chan struct{})
	go func() { s.app.Run(); close(appDone) }()
	workerDone := make(chan struct{})
	go func() { s.mailWorker(); close(workerDone) }()
	defer func() { close(s.mailCh); <-workerDone; s.app.Stop(); <-appDone }()

	s.app.Do(func() { s.flushMailForPane(1) })
	time.Sleep(2 * jobActiveRefresh)

	data, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != 0 {
		t.Fatalf("mail was written to PTY while agy transcript had pending ask_question: %q", data)
	}

	// Case 2: visible agy question screen (bodyless + queued status) must block
	// deliverMailWrite directly.
	paintScreen(p, strings.Join([]string{
		"> 1. (Recommended) 公開する",
		"  2. 保留する",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"  Press up to edit queued messages    auto · Gemini Neon · high",
		"Gemini 5h 39% (2h35m) · wk 50% (1h21m) │ Claude/GPT 5h 0% · wk 0%",
	}, "\n"))
	written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-not-write\r"), msgID: msg.ID})
	if written || !errors.Is(werr, runtime.ErrMailInputActive) {
		t.Fatalf("deliverMailWrite must defer with ErrMailInputActive on visible agy ask screen: written=%v err=%v", written, werr)
	}

	// Case 2b: top-clipped narrow 14-row screen (option 1 scrolled off above top)
	// must also block deliverMailWrite directly.
	paintScreen(p, strings.Join([]string{
		"  2. 保留する",
		"  3. やり直す",
		"  4. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n"))
	written, werr = s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-not-write-clipped\r"), msgID: msg.ID})
	if written || !errors.Is(werr, runtime.ErrMailInputActive) {
		t.Fatalf("deliverMailWrite must defer with ErrMailInputActive on top-clipped agy ask screen: written=%v err=%v", written, werr)
	}

	// Case 3: on the SAME live presence, SAME pane, SAME cache, keep screen in
	// "working" state and append the answer to transcript -> queued mail must
	// deliver exactly once and DB pending becomes empty.
	paintScreen(p, "● Ran command\n──────────\nesc to cancel   auto · Gemini Neon · high\n")
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSON(t, 10, []map[string]any{
			{
				"question":        "公開してよいか確認してください。\n\n詳細な背景説明が続きます。",
				"options":         []string{"(Recommended) 公開する", "保留する"},
				"is_multi_select": false,
			},
		}),
		`{"step_index":11,"source":"MODEL","type":"GENERIC","status":"DONE","content":"Created At: 2026-12-28T07:00:00+09:00\nA1: (Recommended) 公開する"}`,
	})
	s.app.Do(func() { s.flushMailForPane(1) })

	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err = os.ReadFile(capture)
		if err != nil {
			t.Fatal(err)
		}
		pending, err := store.PendingForAgentCreationOrder("p1")
		if err != nil {
			t.Fatal(err)
		}
		if string(data) == "should wait until answered\r" && len(pending) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("queued mail did not deliver once after agy ask completed: data=%q pending=%d", data, len(pending))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Verifies P1-4 pair:
// (A) An ask_question that was observed active and then cancelled back to agy's
//
//	strict idle prompt ("? for shortcuts") releases queued mail without deadlock.
//
// (B) A NEW pending ask_question written AFTER idle was observed (before its UI
//
//	redraws) or while output already started below "? for shortcuts" MUST hold.
func TestAgyMailIdleCancelVsNewPendingBeforeDraw(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "22222222-3333-4444-8555-666666666666"

	s := newTestServer(t, "mail-agy-idle-pair")
	s.mailCh = make(chan mailWrite, 8)
	s.mailInFlight = map[int64]bool{}
	s.jobInFlight = map[string]bool{}
	p, capture := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessionID)
	defer s.sup.KillAll()

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// (A) First deliver normally on strict idle (simulating a previously idle
	// pane), then display a VISIBLE ask prompt (step 10), queue mail while ask
	// is visible (must hold AND record seenActiveKey), then user cancels via
	// Esc back to strict idle without "\nA1: " -> MUST release without deadlock!
	writeServerAgyTranscript(t, home, sessionID, []string{
		`{"step_index":5,"source":"MODEL","type":"GENERIC","status":"DONE","content":"initial"}`,
	})
	paintScreen(p, "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n")
	s.app.SetReported(1, "agy", "idle")
	s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessionID, Source: "observed:file"})

	gen := s.app.State().PaneGeneration(1)
	if _, err := store.InsertPaneMessage("default", "", "sender", "p1", "initial-idle", nil, false, gen); err != nil {
		t.Fatal(err)
	}

	appDone := make(chan struct{})
	go func() { s.app.Run(); close(appDone) }()
	workerDone := make(chan struct{})
	go func() { s.mailWorker(); close(workerDone) }()
	defer func() { close(s.mailCh); <-workerDone; s.app.Stop(); <-appDone }()

	s.app.Do(func() { s.flushMailForPane(1) })
	waitPromptCondition(t, func() bool {
		data, _ := os.ReadFile(capture)
		return strings.Contains(string(data), "initial-idle\r")
	})

	// Now a VISIBLE ask prompt (step 10) appears and mail arrives while it is visible.
	writeServerAgyTranscript(t, home, sessionID, []string{
		`{"step_index":5,"source":"MODEL","type":"GENERIC","status":"DONE","content":"initial"}`,
		agyTranscriptAskJSON(t, 10, []map[string]any{
			{
				"question":        "キャンセルされる可視質問",
				"options":         []string{"はい", "いいえ"},
				"is_multi_select": false,
			},
		}),
	})
	paintScreen(p, strings.Join([]string{
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n"))
	if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("hold-visible-step10\r"), msgID: 100}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
		t.Fatalf("visible step 10 must hold: written=%v err=%v", written, werr)
	}
	// User presses Esc -> screen returns to strict idle without "\nA1: ".
	// Queued mail must NOT deadlock.
	paintScreen(p, "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n")
	if _, err := store.InsertPaneMessage("default", "", "sender", "p1", "hello idle agy", nil, false, gen); err != nil {
		t.Fatal(err)
	}
	s.app.Do(func() { s.flushMailForPane(1) })
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := os.ReadFile(capture)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "hello idle agy\r") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("mail deadlocked on cancelled visible ask after returning to idle: data=%q", data)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// (B1) While the screen STILL shows strict idle, a NEW pending ask_question
	// (step 15) is written to transcript and ONLY an unrelated OSC title update
	// arrives (no ask UI drawn yet) -> MUST still hold (never fooled by output time).
	time.Sleep(15 * time.Millisecond)
	writeServerAgyTranscript(t, home, sessionID, []string{
		`{"step_index":5,"source":"MODEL","type":"GENERIC","status":"DONE","content":"initial"}`,
		agyTranscriptAskJSON(t, 10, []map[string]any{
			{"question": "キャンセルされる可視質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
		agyTranscriptAskJSON(t, 15, []map[string]any{
			{"question": "新しく出た未描画の質問", "options": []string{"(Recommended) 進める", "止める"}, "is_multi_select": false},
		}),
	})
	// Emit OSC title update on a fresh pane state too to cover first-observation case.
	sFresh := newTestServer(t, "mail-agy-first-obs-osc")
	sFresh.mailCh = make(chan mailWrite, 4)
	sFresh.mailInFlight = map[int64]bool{}
	sFresh.jobInFlight = map[string]bool{}
	pFresh, _ := spawnAgyMailTestPaneWithPresence(t, sFresh, 24, home, sessionID)
	defer sFresh.sup.KillAll()
	paintScreen(pFresh, "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n")
	// Emit OSC-only output AFTER transcript write so output timestamp > modTime.
	pFresh.ReplayHistory("\x1b]0;quota refresh\x07")
	if written, werr := sFresh.deliverMailWrite(mailWrite{pane: 1, owner: pFresh, payload: []byte("must-hold-first-osc\r"), msgID: 102}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
		t.Fatalf("first observation with unseen pending + OSC must hold: written=%v err=%v", written, werr)
	}

	if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-new-pending\r"), msgID: 101}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
		t.Fatalf("new pending ask written after idle must hold: written=%v err=%v", written, werr)
	}

	// (B2) Even for a previously cancelled key, once new prompt content starts
	// appearing below "? for shortcuts", the screen is no longer strictly idle.
	paintScreen(p, "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\nQuestion 1/1: Drawing...\n")
	if agyScreenIsStrictlyIdle(p) {
		t.Fatal("agyScreenIsStrictlyIdle returned true when content appeared below '? for shortcuts'")
	}

	// (C) Ambiguous presence (two .lock files held by the agy process) MUST fail
	// closed even when the screen shows strictIdle (P1-E).
	sAmb := newTestServer(t, "mail-agy-ambiguous-strict-idle")
	sAmb.mailCh = make(chan mailWrite, 4)
	sAmb.mailInFlight = map[int64]bool{}
	sAmb.jobInFlight = map[string]bool{}
	presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
	lockA := filepath.Join(presDir, "aaaaaaaa-1111-4222-8333-444444444444.lock")
	lockB := filepath.Join(presDir, "bbbbbbbb-1111-4222-8333-444444444444.lock")
	if err := os.WriteFile(lockA, []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockB, []byte("b"), 0o600); err != nil {
		t.Fatal(err)
	}
	ambCap := filepath.Join(t.TempDir(), "amb-in")
	ambScript := fmt.Sprintf("stty raw -echo; printf READY; exec 8<%q; exec 9<%q; exec %q > %q", lockA, lockB, agentLink(t, "agy", "/bin/cat"), ambCap)
	pAmb, err := sAmb.sup.SpawnWith(1, t.TempDir(), 90, 24, []string{"HOME=" + home}, []string{agentLink(t, "agy", "/bin/sh"), "-c", ambScript})
	if err != nil {
		t.Fatal(err)
	}
	defer sAmb.sup.KillAll()
	waitPromptCondition(t, func() bool { return strings.Contains(pAmb.ScreenText(), "READY") })
	waitForegroundAgent(t, pAmb, "agy")
	paintScreen(pAmb, "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n")
	if written, werr := sAmb.deliverMailWrite(mailWrite{pane: 1, owner: pAmb, payload: []byte("ambiguous-must-hold\r"), msgID: 103}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
		t.Fatalf("ambiguous presence on strict idle must fail closed: written=%v err=%v", written, werr)
	}
}

// Verifies fail-closed behavior while non-idle (unknown session or missing
// transcript), prompt release when returning directly to working (without idle),
// and the PTY writer pre-write recheck when an ask appears after enqueue.
func TestAgyMailFailClosedNonIdleAndWorkingResumeAndPreWriteCheck(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "55555555-6666-4777-8888-999999999999"

	s := newTestServer(t, "mail-agy-failclosed-and-resume")
	s.mailCh = make(chan mailWrite, 8)
	s.mailInFlight = map[int64]bool{}
	s.jobInFlight = map[string]bool{}
	p, capture := spawnAgyMailTestPane(t, s, 14)
	defer s.sup.KillAll()

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// 1. Non-idle screen with unknown session fails closed.
	paintScreen(p, "● Ran command\n──────────\nesc to cancel   auto · Gemini Neon · high\n")
	written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("no-session\r"), msgID: 1})
	if written || !errors.Is(werr, runtime.ErrMailInputActive) {
		t.Fatalf("non-idle unknown session must fail closed: written=%v err=%v", written, werr)
	}

	// 2. Non-idle screen with recorded session whose presence is absent (e.g.
	// switched conversation) fails closed even if the old session's transcript
	// says no question is pending.
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSON(t, 20, []map[string]any{
			{
				"question":        "旧会話の回答済み質問",
				"options":         []string{"はい", "いいえ"},
				"is_multi_select": false,
			},
		}),
		`{"step_index":21,"source":"MODEL","type":"GENERIC","status":"DONE","content":"Created At: 2026-12-28T07:05:00+09:00\nA1: はい"}`,
	})
	s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessionID, Source: "observed:file"})
	written, werr = s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("absent-presence-must-hold\r"), msgID: 2})
	if written || !errors.Is(werr, runtime.ErrMailInputActive) {
		t.Fatalf("non-idle absent presence with stale recorded session must fail closed: written=%v err=%v", written, werr)
	}

	// 3. Pre-write PTY check rejects bytes with ErrPTYInputStale if valid returns false.
	done, err := p.WriteMailChecked([]byte("late-ask-must-drop\r"), func() bool { return false })
	if err != nil {
		t.Fatalf("WriteMailChecked enqueue: %v", err)
	}
	select {
	case cerr := <-done:
		if !errors.Is(cerr, runtime.ErrPTYInputStale) {
			t.Fatalf("expected ErrPTYInputStale, got %v", cerr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for WriteMailChecked cancellation")
	}
	if data, err := os.ReadFile(capture); err != nil || len(data) != 0 {
		t.Fatalf("stale WriteMailChecked wrote bytes: %q err=%v", data, err)
	}

	// 4. Returning directly from ask_question to working (without passing through idle)
	// with a live verified agy presence lock and answered transcript must release
	// queued mail without indefinite hold.
	s2 := newTestServer(t, "mail-agy-working-resume")
	s2.mailCh = make(chan mailWrite, 8)
	s2.mailInFlight = map[int64]bool{}
	s2.jobInFlight = map[string]bool{}
	p2, capture2 := spawnAgyMailTestPaneWithPresence(t, s2, 14, home, sessionID)
	defer s2.sup.KillAll()
	store2, err := s2.db()
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()

	paintScreen(p2, "● Ran command\n──────────\nesc to cancel   auto · Gemini Neon · high\n")
	s2.app.SetReported(1, "agy", "working")
	s2.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessionID, Source: "observed:file"})
	gen2 := s2.app.State().PaneGeneration(1)
	if _, err := store2.InsertPaneMessage("default", "", "sender", "p1", "resume-working-mail", nil, false, gen2); err != nil {
		t.Fatal(err)
	}
	appDone := make(chan struct{})
	go func() { s2.app.Run(); close(appDone) }()
	workerDone := make(chan struct{})
	go func() { s2.mailWorker(); close(workerDone) }()
	defer func() { close(s2.mailCh); <-workerDone; s2.app.Stop(); <-appDone }()

	s2.app.Do(func() { s2.flushMailForPane(1) })
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := os.ReadFile(capture2)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "resume-working-mail\r") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("mail stayed blocked after returning directly to working: data=%q", data)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Verifies P1-3: even for a non-agy mail (e.g. codex), the post-POLLOUT pre-write
// guard rejects delivery with 0 bytes if the foreground agent switches away
// (e.g. back to shell or into an agy ask screen) while the write is queued.
func TestMailPreWriteGuardRejectsAgentSwitchBeforeWrite(t *testing.T) {
	teststate.Lock(t)
	s, p, store := newMailGateServer(t, "mail-agent-switch-guard", agentCatArgv(t, "codex"))
	waitForegroundAgent(t, p, "codex")
	s.app.SetReported(1, "codex", "idle")
	gen := s.app.State().PaneGeneration(1)
	msg, err := store.InsertPaneMessage("room", "", "sender", "p1", "for-codex-only", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}

	// Pause writer so deliverMailWrite enqueues its guarded write, then simulate
	// switching the pane to agy displaying an ask prompt before resuming writer.
	_, files, err := s.sup.PauseHandoff()
	if err != nil {
		t.Fatalf("PauseHandoff: %v", err)
	}
	for _, f := range files {
		if err := f.Close(); err != nil {
			t.Fatalf("close handoff fd: %v", err)
		}
	}
	s.mailInFlight[msg.ID] = true
	written, werr := s.deliverMailWrite(mailWrite{
		pane:    1,
		owner:   p,
		payload: []byte("for-codex-only\r"),
		msgID:   msg.ID,
	})
	if !written || werr != nil {
		t.Fatalf("expected guarded mail enqueue to succeed: written=%v err=%v", written, werr)
	}

	// While queued before PTY write, pane switches to agy ask screen.
	p.SetAgent("agy")
	paintScreen(p, strings.Join([]string{
		"> 1. (Recommended) 公開する",
		"  2. 止める",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n"))

	s.sup.ResumeHandoff()
	s.mailAckWG.Wait()

	// Mail must NOT have been marked delivered (stays pending in DB).
	if !queuedIDs(t, store, "p1")[msg.ID] {
		t.Fatal("mail for codex was marked delivered after pane switched to agy ask")
	}
}

// Verifies P1-6 (mail side): if the foreground process switches AFTER the
// second slow FD enumeration (even while the original agy process stays alive
// in background holding the lock FD), agyAskBlockingDeliveryBound re-checks
// LiveForegroundJob and rejects delivery (0 bytes).
func TestAgyMailFinalForegroundRecheckRejectsSwitchWithOriginalProcessAlive(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "c1111111-2222-4333-8444-555555555555"
	writeServerAgyTranscript(t, home, sessionID, []string{
		`{"step_index":1,"source":"MODEL","type":"GENERIC","status":"DONE","content":"ready"}`,
	})
	presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
	if err := os.MkdirAll(presDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(presDir, sessionID+".lock")
	if err := os.WriteFile(lockPath, []byte("lock"), 0o600); err != nil {
		t.Fatal(err)
	}

	s := newTestServer(t, "mail-p1-6-fg-switch")
	s.mailCh = make(chan mailWrite, 4)
	s.mailInFlight = map[int64]bool{}
	s.jobInFlight = map[string]bool{}
	capture := filepath.Join(t.TempDir(), "pty-in")
	triggerFile := filepath.Join(t.TempDir(), "trigger")
	switchedFile := filepath.Join(t.TempDir(), "switched")
	// Start an agy process holding lockPath; when triggerFile appears, keep a
	// background agy child alive holding lockPath while replacing foreground with /bin/cat.
	agyCat := agentLink(t, "agy", "/bin/cat")
	script := fmt.Sprintf(
		"stty raw -echo; printf READY; exec 9<%q; while [ ! -f %q ]; do sleep 0.02; done; (%q </dev/null >/dev/null 2>&1 &); touch %q; exec /bin/cat > %q",
		lockPath, triggerFile, agyCat, switchedFile, capture,
	)
	p, err := s.sup.SpawnWith(1, t.TempDir(), 90, 24, []string{"HOME=" + home}, []string{agentLink(t, "agy", "/bin/sh"), "-c", script})
	if err != nil {
		t.Fatal(err)
	}
	defer s.sup.KillAll()
	waitPromptCondition(t, func() bool { return strings.Contains(p.ScreenText(), "READY") })
	waitForegroundAgent(t, p, "agy")
	paintScreen(p, "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n")

	jobInit := p.LiveForegroundJob()
	startsInit, ok := agentProcessStarts(jobInit, "agy")
	if !ok {
		t.Fatal("failed to capture initial agy process starts")
	}

	// After second FD check completes, switch foreground away while keeping an
	// agy process alive in background holding lockPath.
	s.agyAfterSecondFDHook = func() {
		if err := os.WriteFile(triggerFile, []byte("go"), 0o600); err != nil {
			t.Errorf("write trigger: %v", err)
			return
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(switchedFile); err == nil {
				// Wait briefly for exec /bin/cat to replace the shell image.
				time.Sleep(60 * time.Millisecond)
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
	}
	if _, blocked := s.agyAskBlockingDeliveryBound(1, p, jobInit.ProcessGroupID, startsInit); !blocked {
		t.Fatal("expected foreground switch after second FD check to block delivery (P1-6)")
	}
	if b, err := os.ReadFile(capture); err != nil && !os.IsNotExist(err) || len(b) != 0 {
		t.Fatalf("unexpected bytes written: %q err=%v", b, err)
	}
}

// Verifies 重大4: if an ask appears DURING the second FD check — either (a) on
// screen only, or (b) appended to transcript only — agyAskBlockingDeliveryBound
// catches it AFTER the second FD check and returns blocked=true (0 bytes).
func TestAgyMailSecondFDCheckCatchesLateAskOnScreenAndTranscript(t *testing.T) {
	for _, mode := range []string{"screen_only", "transcript_only"} {
		t.Run(mode, func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessionID := "d3333333-4444-4555-8666-777777777777"
			writeServerAgyTranscript(t, home, sessionID, []string{
				`{"step_index":1,"source":"MODEL","type":"GENERIC","status":"DONE","content":"ready"}`,
			})
			s := newTestServer(t, "mail-second-fd-"+mode)
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, _ := spawnAgyMailTestPaneWithPresence(t, s, 14, home, sessionID)
			defer s.sup.KillAll()

			paintScreen(p, "● Working\n──────────\nesc to cancel   auto · Gemini Neon · high\n")
			injected := false
			s.agySecondFDHook = func() {
				if injected {
					return
				}
				injected = true
				switch mode {
				case "screen_only":
					paintScreen(p, strings.Join([]string{
						"> 1. (Recommended) 進める",
						"  2. 止める",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n"))
					p.ReplayHistory("")
				case "transcript_only":
					writeServerAgyTranscript(t, home, sessionID, []string{
						`{"step_index":1,"source":"MODEL","type":"GENERIC","status":"DONE","content":"ready"}`,
						agyTranscriptAskJSON(t, 2, []map[string]any{
							{"question": "2回目FD中の追記質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
						}),
					})
				}
			}
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil); !blocked {
				t.Fatalf("mode=%s: ask arriving during second FD check was NOT blocked", mode)
			}
		})
	}
}

// Verifies 重大5:
// (1) Production path via applyPaneMailSnapshot with screen_prompts DISABLED
//
//	and within the 3-second quiet window: mail queued -> visible ask held on
//	app loop (async recordVisibleAgyAsk records seenActiveKey) -> user Esc to
//	strict idle -> queued mail automatically delivers.
//
// (2) An unseen pending ask written while non-idle (no visible ask screen) must
//
//	NOT mark seenActiveKey and must still hold if strict idle appears next.
func TestAgyMailAppLoopVisibleAskHoldReleasesAfterEscAndNeverMarksUnseenNonIdle(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "d4444444-5555-4666-8777-888888888888"

	s := newTestServer(t, "mail-apploop-visible-ask-esc")
	s.mailCh = make(chan mailWrite, 8)
	s.mailInFlight = map[int64]bool{}
	s.jobInFlight = map[string]bool{}
	// Explicitly disable screen_prompts so pollAgyTranscript is NOT involved.
	off := false
	s.cfg.Decisions.ScreenPrompts = &off

	p, capture := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessionID)
	defer s.sup.KillAll()
	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// (1) Unseen pending ask while non-idle ("● Working", no ask visible on screen):
	// deliverMailWrite holds AND must NOT record seenActiveKey -> subsequent strict
	// idle must still hold!
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSON(t, 10, []map[string]any{
			{"question": "未描画の非idle質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})
	paintScreen(p, "● Working\n──────────\nesc to cancel   auto · Gemini Neon · high\n")
	if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil); !blocked {
		t.Fatal("non-idle pending ask must block")
	}
	paintScreen(p, "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n")
	if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil); !blocked {
		t.Fatal("unseen non-idle pending ask must NOT be falsely released on strict idle (重大5)")
	}

	// (2) Production path: visible ask matching step 10 appears, user input just
	// occurred (<3s), screen_prompts disabled, mail queued -> applyPaneMailSnapshot
	// holds on app loop AND records seenActiveKey asynchronously -> user Esc back
	// to strict idle -> queued mail delivers automatically!
	p.RecordExternalInput()
	paintScreen(p, strings.Join([]string{
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n"))
	s.app.SetReported(1, "agy", "idle")
	gen := s.app.State().PaneGeneration(1)
	if _, err := store.InsertPaneMessage("default", "", "sender", "p1", "after-esc-deliver", nil, false, gen); err != nil {
		t.Fatal(err)
	}

	appDone := make(chan struct{})
	go func() { s.app.Run(); close(appDone) }()
	workerDone := make(chan struct{})
	go func() { s.mailWorker(); close(workerDone) }()
	defer func() { close(s.mailCh); <-workerDone; s.app.Stop(); <-appDone }()

	// Trigger production flush while visible ask is on screen.
	s.app.Do(func() { s.flushMailForPane(1) })
	// Wait until async recordVisibleAgyAsk recorded step 10 as seenActiveKey.
	waitPromptCondition(t, func() bool {
		st := s.mailAgyState(1)
		st.mu.Lock()
		got := st.seenActiveKey
		st.mu.Unlock()
		return got == sessionID+":10"
	})
	if b, err := os.ReadFile(capture); err != nil || len(b) != 0 {
		t.Fatalf("mail leaked while visible ask held on app loop: %q err=%v", b, err)
	}

	// User cancels via Esc back to strict idle; mail must release & deliver.
	paintScreen(p, "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n")
	s.app.Do(func() { s.flushMailForPane(1) })
	waitPromptCondition(t, func() bool {
		b, _ := os.ReadFile(capture)
		return strings.Contains(string(b), "after-esc-deliver\r")
	})
}

// Verifies 中2: blocking pane 1's agy transcript read on st.mu MUST NOT stall
// pane 2's mail delivery through mailWorker.
func TestMailWorkerSlowAgyPaneDoesNotBlockOtherPaneDelivery(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "d5555555-6666-4777-8888-999999999999"
	writeServerAgyTranscript(t, home, sessionID, []string{
		`{"step_index":1,"source":"MODEL","type":"GENERIC","status":"DONE","content":"ok"}`,
	})

	s := newTestServer(t, "mail-worker-per-pane-parallel")
	s.mailCh = make(chan mailWrite, 8)
	s.mailInFlight = map[int64]bool{}
	s.jobInFlight = map[string]bool{}
	p1, _ := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessionID)
	defer s.sup.KillAll()
	paintScreen(p1, "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n")

	cap2 := filepath.Join(t.TempDir(), "pane2-in")
	p2, err := s.sup.SpawnWith(2, t.TempDir(), 80, 24, nil, []string{"/bin/sh", "-c", "stty raw -echo; printf READY; exec " + agentLink(t, "codex", "/bin/cat") + " > " + cap2})
	if err != nil {
		t.Fatal(err)
	}
	waitPromptCondition(t, func() bool { return strings.Contains(p2.ScreenText(), "READY") })
	waitForegroundAgent(t, p2, "codex")

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	gen := s.app.State().PaneGeneration(1)
	m1, err := store.InsertPaneMessage("default", "", "sender", "p1", "slow-p1", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.InsertPaneMessage("default", "", "sender", "p2", "fast-p2", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}

	appDone := make(chan struct{})
	go func() { s.app.Run(); close(appDone) }()
	workerDone := make(chan struct{})
	go func() { s.mailWorker(); close(workerDone) }()

	// Hold pane 1's per-pane agy mutex to simulate slow transcript/FD I/O on p1.
	st1 := s.mailAgyState(1)
	st1.mu.Lock()
	s.mailInFlight[m1.ID] = true
	s.mailInFlight[m2.ID] = true
	s.mailCh <- mailWrite{pane: 1, owner: p1, payload: []byte("slow-p1\r"), msgID: m1.ID}
	s.mailCh <- mailWrite{pane: 2, owner: p2, payload: []byte("fast-p2\r"), msgID: m2.ID}

	// Pane 2 MUST deliver promptly while pane 1 is still blocked on st1.mu!
	waitPromptCondition(t, func() bool {
		b, _ := os.ReadFile(cap2)
		return string(b) == "fast-p2\r"
	})
	st1.mu.Unlock()
	close(s.mailCh)
	<-workerDone
	s.mailAckWG.Wait()
	s.app.Stop()
	<-appDone
}

// Verifies P1-7 & P2-2:
// (1) Capturing screen lines at hold time allows rapid Esc back to strict idle
//
//	WHILE FD enumeration is paused (via agyRecordFDHook) to still record
//	seenActiveKey and release the next mail delivery once resumed.
//
// (2) Holding st.mu in another goroutine MUST NOT block recordVisibleAgyAskAsync
//
//	on the app loop (recMu is strictly decoupled from st.mu).
func TestAgyMailRapidEscDuringSlowRecordAndNonBlockingAppLoop(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "d6666666-7777-4888-8999-aaaaaaaaaaaa"
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSON(t, 33, []map[string]any{
			{"question": "素早いEscテスト", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})

	s := newTestServer(t, "mail-rapid-esc-snapshot")
	s.mailCh = make(chan mailWrite, 4)
	s.mailInFlight = map[int64]bool{}
	s.jobInFlight = map[string]bool{}
	p, _ := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessionID)
	defer s.sup.KillAll()

	// (1) Pause inside recordVisibleAgyAskFromLines before FD lookup; clear screen
	// to strict idle (simulating fast Esc) BEFORE releasing FD lookup -> snapshot
	// captured at hold time must still match step 33 and open subsequent delivery.
	enteredHook := make(chan struct{}, 1)
	releaseHook := make(chan struct{})
	s.agyRecordFDHook = func() {
		select {
		case enteredHook <- struct{}{}:
		default:
		}
		<-releaseHook
	}
	paintScreen(p, strings.Join([]string{
		"────────────────────────────────────────",
		"Question 1/1: 素早いEscテスト",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n"))
	s.recordVisibleAgyAskAsync(1, p, p.DetectionScreenLines())
	select {
	case <-enteredHook:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for recordVisibleAgyAskAsync to enter FD hook")
	}
	// User hits Esc immediately while FD lookup is paused -> screen is now strict idle!
	paintScreen(p, "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n")
	close(releaseHook)

	waitPromptCondition(t, func() bool {
		st := s.mailAgyState(1)
		st.mu.Lock()
		got := st.seenActiveKey
		st.mu.Unlock()
		return got == sessionID+":33"
	})
	if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil); blocked {
		t.Fatal("delivery stayed blocked after rapid Esc despite snapshot seenActiveKey (P1-7)")
	}

	// (2) P2-2: holding st.mu MUST NOT block recordVisibleAgyAskAsync.
	s.agyRecordFDHook = nil
	st := s.mailAgyState(1)
	st.mu.Lock()
	done := make(chan struct{})
	go func() {
		s.recordVisibleAgyAskAsync(1, p, []string{"dummy"})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		st.mu.Unlock()
		t.Fatal("recordVisibleAgyAskAsync blocked on st.mu (P2-2)")
	}
	st.mu.Unlock()
}

// Verifies P1-8: multi-select matching inspects ONLY the active question block
// above the Toggle footer, rejecting a mismatched heading even with identical
// options ("A"/"B") while ignoring unrelated numbered lines higher on screen.
func TestAgyMultiSelectVisibleBlockHeadingAndUnrelatedNumbers(t *testing.T) {
	t.Parallel()
	qSave := session.AgyQuestion{
		StepIndex: 10,
		Index:     1,
		Total:     1,
		Question:  "保存先を選んでください",
		Options:   []string{"A", "B"},
		Multi:     true,
	}
	qDelete := session.AgyQuestion{
		StepIndex: 11,
		Index:     1,
		Total:     1,
		Question:  "削除対象を選んでください",
		Options:   []string{"A", "B"},
		Multi:     true,
	}
	screen := []string{
		"1. 無関係な過去ログの手順1",
		"2. 無関係な過去ログの手順2",
		"────────────────────────────────────────",
		"Question 1/1: 保存先を選んでください",
		"",
		"> 1. [ ] A",
		"  2. [ ] B",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}
	if !agyVisibleScreenMatchesPendingLines(screen, []session.AgyQuestion{qSave}) {
		t.Fatal("valid multi-select with unrelated numbered log lines above rule was rejected (P1-8)")
	}
	if agyVisibleScreenMatchesPendingLines(screen, []session.AgyQuestion{qDelete}) {
		t.Fatal("mismatched multi-select heading with identical options A/B was falsely matched (P1-8)")
	}
}

// Verifies P1-9: when two writes are queued for the same pane in mailWorker and
// the pane becomes blocked between finishing M1 and starting M2, M2 MUST NOT
// be delivered (0 bytes, remains pending in DB).
func TestMailWorkerRechecksBlockedBeforeSecondQueuedItem(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "mail-worker-p1-9-recheck")
	s.mailCh = make(chan mailWrite, 8)
	s.mailInFlight = map[int64]bool{}
	s.jobInFlight = map[string]bool{}
	cap1 := filepath.Join(t.TempDir(), "p1-in")
	p1, err := s.sup.SpawnWith(1, t.TempDir(), 80, 24, nil, []string{"/bin/sh", "-c", "stty raw -echo; printf READY; exec " + agentLink(t, "codex", "/bin/cat") + " > " + cap1})
	if err != nil {
		t.Fatal(err)
	}
	defer s.sup.KillAll()
	waitPromptCondition(t, func() bool { return strings.Contains(p1.ScreenText(), "READY") })
	waitForegroundAgent(t, p1, "codex")
	s.app.SetReported(1, "codex", "idle")

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	gen := s.app.State().PaneGeneration(1)
	m1, err := store.InsertPaneMessage("default", "", "sender", "p1", "first-msg", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.InsertPaneMessage("default", "", "sender", "p1", "second-blocked", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}

	appDone := make(chan struct{})
	go func() { s.app.Run(); close(appDone) }()
	workerDone := make(chan struct{})
	go func() { s.mailWorker(); close(workerDone) }()

	// Flip pane to "blocked" while M1 is executing deliverMailWriteCtx so by the
	// time M1 finishes and mailWorker considers M2, the pane is blocked.
	var calls atomic.Int32
	s.mailDeliverBeforeCheck = func(_ context.Context, w mailWrite) error {
		if calls.Add(1) == 1 {
			s.app.Do(func() { s.app.SetReported(1, "codex", "blocked") })
		}
		return nil
	}

	s.mailInFlight[m1.ID] = true
	s.mailInFlight[m2.ID] = true
	s.mailCh <- mailWrite{pane: 1, owner: p1, payload: []byte("first-msg\r"), msgID: m1.ID}
	s.mailCh <- mailWrite{pane: 1, owner: p1, payload: []byte("second-blocked\r"), msgID: m2.ID}

	waitPromptCondition(t, func() bool {
		b, _ := os.ReadFile(cap1)
		return string(b) == "first-msg\r"
	})
	time.Sleep(250 * time.Millisecond)

	b, err := os.ReadFile(cap1)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "first-msg\r" {
		t.Fatalf("second queued message leaked after pane became blocked: %q (P1-9)", b)
	}
	if !queuedIDs(t, store, "p1")[m2.ID] {
		t.Fatal("blocked second message was wrongly marked delivered")
	}

	close(s.mailCh)
	<-workerDone
	s.mailAckWG.Wait()
	s.app.Stop()
	<-appDone
}

// Verifies P2-3: closing mailCh cancels an in-flight slow pre-write check so
// mailWorker exits promptly without hanging or touching PTY/DB after shutdown.
func TestMailWorkerShutdownCancelsSlowCheckWithoutHangOrDBTouch(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "mail-worker-p2-3-shutdown")
	s.mailCh = make(chan mailWrite, 4)
	s.mailInFlight = map[int64]bool{}
	s.jobInFlight = map[string]bool{}
	cap1 := filepath.Join(t.TempDir(), "p1-shut")
	p1, err := s.sup.SpawnWith(1, t.TempDir(), 80, 24, nil, []string{"/bin/sh", "-c", "stty raw -echo; printf READY; exec " + agentLink(t, "codex", "/bin/cat") + " > " + cap1})
	if err != nil {
		t.Fatal(err)
	}
	defer s.sup.KillAll()
	waitPromptCondition(t, func() bool { return strings.Contains(p1.ScreenText(), "READY") })
	waitForegroundAgent(t, p1, "codex")

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	gen := s.app.State().PaneGeneration(1)
	m, err := store.InsertPaneMessage("default", "", "sender", "p1", "cancel-on-shutdown", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{}, 1)
	canceled := make(chan struct{}, 1)
	s.mailDeliverBeforeCheck = func(ctx context.Context, _ mailWrite) error {
		select {
		case started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		select {
		case canceled <- struct{}{}:
		default:
		}
		return ctx.Err()
	}

	workerDone := make(chan struct{})
	go func() { s.mailWorker(); close(workerDone) }()

	s.mailInFlight[m.ID] = true
	s.mailCh <- mailWrite{pane: 1, owner: p1, payload: []byte("cancel-on-shutdown\r"), msgID: m.ID}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for slow pre-write check to start")
	}

	close(s.mailCh)
	select {
	case <-workerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("mailWorker hung on shutdown with slow pre-write check (P2-3)")
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("slow pre-write check context was not canceled on shutdown")
	}
	if b, err := os.ReadFile(cap1); err != nil && !os.IsNotExist(err) || len(b) != 0 {
		t.Fatalf("canceled shutdown write leaked bytes: %q err=%v", b, err)
	}
	if !queuedIDs(t, store, "p1")[m.ID] {
		t.Fatal("canceled shutdown write wrongly modified DB state")
	}
}
