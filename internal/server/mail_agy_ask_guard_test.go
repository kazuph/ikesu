package server

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/runtime"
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

// Verifies P1-D: when an agy pane switches from conversation A to conversation B
// (even though B is a normal non-ask screen on the same agy agent kind), the
// bound session check rejects delivery so body/CR never crosses conversations.
func TestAgyMailBoundSessionRejectsConversationSwitchToNormalAgyScreen(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionA := "c1111111-2222-4333-8444-555555555555"
	sessionB := "c2222222-3333-4444-8555-666666666666"
	writeServerAgyTranscript(t, home, sessionA, []string{
		`{"step_index":1,"source":"MODEL","type":"GENERIC","status":"DONE","content":"A ok"}`,
	})
	writeServerAgyTranscript(t, home, sessionB, []string{
		`{"step_index":1,"source":"MODEL","type":"GENERIC","status":"DONE","content":"B ok"}`,
	})

	s := newTestServer(t, "mail-agy-bound-session")
	s.mailCh = make(chan mailWrite, 4)
	s.mailInFlight = map[int64]bool{}
	s.jobInFlight = map[string]bool{}
	p, _ := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessionB)
	defer s.sup.KillAll()

	// Screen is a completely normal non-ask idle agy screen on session B.
	paintScreen(p, "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n")

	// Without bound enforcement (or bound to sessionB), delivery is permitted.
	if gotSess, blocked := s.agyAskBlockingDeliveryBound(1, p, sessionB, true); blocked || gotSess != sessionB {
		t.Fatalf("bound to live sessionB unexpectedly blocked: sess=%q blocked=%v", gotSess, blocked)
	}
	// Bound to sessionA (e.g. body was written to A, then conversation switched to B
	// before trailing CR): MUST block immediately even though B has no ask!
	if gotSess, blocked := s.agyAskBlockingDeliveryBound(1, p, sessionA, true); !blocked || gotSess != sessionB {
		t.Fatalf("bound to sessionA must block when live switched to sessionB: sess=%q blocked=%v", gotSess, blocked)
	}
}
