package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	vt "github.com/charmbracelet/x/vt"
	"golang.org/x/sys/unix"

	"github.com/kazuph/ikesu/internal/runtime"
	"github.com/kazuph/ikesu/internal/screenprompt"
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

// TestHelperForegroundSwitchAgy is invoked as a subprocess by
// spawnForegroundSwitchAgyPane to perform a deterministic POSIX tcsetpgrp
// foreground PGID switch while keeping the original agy process alive with its
// presence lock FD open.
func TestHelperForegroundSwitchAgy(t *testing.T) {
	if os.Getenv("FG_SWITCH_TEST_MODE") != "1" {
		return
	}
	signal.Ignore(syscall.SIGTTOU, syscall.SIGTTIN)
	stty := exec.Command("stty", "raw", "-echo")
	stty.Stdin = os.Stdin
	_ = stty.Run()

	lockPath := os.Getenv("FG_SWITCH_TEST_LOCK")
	agySleep := os.Getenv("FG_SWITCH_TEST_AGY_SLEEP")
	pidFile := os.Getenv("FG_SWITCH_TEST_PID_FILE")
	triggerFile := os.Getenv("FG_SWITCH_TEST_TRIGGER")
	switchedFile := os.Getenv("FG_SWITCH_TEST_SWITCHED")
	capturePath := os.Getenv("FG_SWITCH_TEST_CAPTURE")

	lockFile, err := os.Open(lockPath)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "ERR11:%v\n", err)
		os.Exit(11)
	}
	defer func() { _ = lockFile.Close() }()

	agyCmd := exec.Command(agySleep, "30")
	agyCmd.Stdin = os.Stdin
	agyCmd.Stdout = os.Stdout
	agyCmd.Stderr = os.Stderr
	agyCmd.ExtraFiles = []*os.File{lockFile}
	agyCmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := agyCmd.Start(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "ERR12:%v\n", err)
		os.Exit(12)
	}
	defer func() {
		if agyCmd.Process != nil {
			_ = unix.Kill(agyCmd.Process.Pid, unix.SIGKILL)
		}
	}()
	if err := unix.IoctlSetPointerInt(0, unix.TIOCSPGRP, agyCmd.Process.Pid); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "ERR13:%v\n", err)
		os.Exit(13)
	}
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(agyCmd.Process.Pid)), 0o600); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "ERR14:%v\n", err)
		os.Exit(14)
	}
	_, _ = os.Stdout.WriteString("READY\n")

	for {
		if _, err := os.Stat(triggerFile); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	capFile, err := os.Create(capturePath)
	if err != nil {
		os.Exit(15)
	}
	defer func() { _ = capFile.Close() }()
	catCmd := exec.Command("/bin/cat")
	catCmd.Stdin = os.Stdin
	catCmd.Stdout = capFile
	catCmd.Stderr = os.Stderr
	catCmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := catCmd.Start(); err != nil {
		os.Exit(16)
	}
	defer func() {
		if catCmd.Process != nil {
			_ = unix.Kill(catCmd.Process.Pid, unix.SIGKILL)
		}
	}()
	if err := unix.IoctlSetPointerInt(0, unix.TIOCSPGRP, catCmd.Process.Pid); err != nil {
		os.Exit(17)
	}
	if err := os.WriteFile(switchedFile, []byte(strconv.Itoa(catCmd.Process.Pid)), 0o600); err != nil {
		os.Exit(18)
	}
	_ = catCmd.Wait()
	os.Exit(0)
}

// spawnForegroundSwitchAgyPane starts a real agy foreground job holding lockPath
// in its own process group. Calling switchFG keeps the original agy process
// alive in the background (with lockPath FD still open) while switching the
// terminal's foreground PGID via TIOCSPGRP to a separate /bin/cat process.
func spawnForegroundSwitchAgyPane(t *testing.T, s *Server, cols, rows int, home, lockPath string) (*runtime.Pane, string, int, int, func()) {
	t.Helper()
	dir := t.TempDir()
	capture := filepath.Join(dir, "pty-in")
	pidFile := filepath.Join(dir, "agy.pid")
	triggerFile := filepath.Join(dir, "trigger")
	switchedFile := filepath.Join(dir, "switched")
	agySleep := agentLink(t, "agy", "/bin/sleep")
	env := []string{
		"HOME=" + home,
		"FG_SWITCH_TEST_MODE=1",
		"FG_SWITCH_TEST_LOCK=" + lockPath,
		"FG_SWITCH_TEST_AGY_SLEEP=" + agySleep,
		"FG_SWITCH_TEST_PID_FILE=" + pidFile,
		"FG_SWITCH_TEST_TRIGGER=" + triggerFile,
		"FG_SWITCH_TEST_SWITCHED=" + switchedFile,
		"FG_SWITCH_TEST_CAPTURE=" + capture,
	}
	p, err := s.sup.SpawnWith(1, dir, cols, rows, env, []string{os.Args[0], "-test.run=^TestHelperForegroundSwitchAgy$"})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(p.ScreenText(), "READY") {
		if time.Now().After(deadline) {
			t.Fatalf("foreground switch helper not ready; screen=%q dead=%v", p.ScreenText(), p.Snapshot().Dead)
		}
		time.Sleep(15 * time.Millisecond)
	}
	waitForegroundAgent(t, p, "agy")
	pidBytes, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read agy pid: %v", err)
	}
	agyPID, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if err != nil || agyPID <= 0 {
		t.Fatalf("invalid agy pid %q: %v", pidBytes, err)
	}
	t.Cleanup(func() {
		_ = unix.Kill(agyPID, unix.SIGKILL)
		if b, err := os.ReadFile(switchedFile); err == nil {
			if catPID, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && catPID > 0 {
				_ = unix.Kill(catPID, unix.SIGKILL)
			}
		}
	})
	initPGID := p.LiveForegroundJob().ProcessGroupID
	if initPGID != agyPID {
		t.Fatalf("expected initial foreground PGID=%d (agy PID), got %d", agyPID, initPGID)
	}
	switchFG := func() {
		if err := os.WriteFile(triggerFile, []byte("go"), 0o600); err != nil {
			t.Errorf("write trigger: %v", err)
			return
		}
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(switchedFile); err == nil {
				cur := p.LiveForegroundJob()
				if cur.ProcessGroupID > 0 && cur.ProcessGroupID != initPGID {
					return
				}
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Errorf("timed out waiting for foreground PGID switch away from %d", initPGID)
	}
	return p, capture, agyPID, initPGID, switchFG
}

// Verifies P1-6 (mail real delivery path): if the terminal foreground PGID
// switches to a different process group AFTER the final FD/Stat check while the
// original agy process stays alive in the background holding the presence lock,
// real deliverMailWrite rejects with 0 bytes and leaves the message queued.
func TestAgyMailForegroundSwitchAfterSecondFDWithOriginalAlive(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "d2222222-3333-4444-8555-666666666666"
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
	p, capture, agyPID, initPGID, switchFG := spawnForegroundSwitchAgyPane(t, s, 90, 24, home, lockPath)
	defer s.sup.KillAll()
	paintScreen(p, "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n")

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	msg, err := store.InsertPaneMessage("default", "", "sender", "p1", "must-not-leak-fg-switch", nil, false, s.app.State().PaneGeneration(1))
	if err != nil {
		t.Fatal(err)
	}

	// Pause writer so deliverMailWrite passes pre-enqueue check and queues the
	// guarded write; trigger the real foreground PGID switch inside the writer's
	// post-POLLOUT pre-start valid() after the final Stat check.
	_, files, err := s.sup.PauseHandoff()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	s.mailInFlight[msg.ID] = true
	if written, err := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-not-leak-fg-switch\r"), msgID: msg.ID}); !written || err != nil {
		t.Fatalf("deliverMailWrite enqueue failed: written=%v err=%v", written, err)
	}

	var hookCalled atomic.Bool
	s.agyAfterFinalStatHook = func() {
		if hookCalled.CompareAndSwap(false, true) {
			switchFG()
		}
	}
	s.sup.ResumeHandoff()
	s.mailAckWG.Wait()

	if !hookCalled.Load() {
		t.Fatal("agyAfterFinalStatHook was never reached in mail pre-start valid()")
	}
	if err := unix.Kill(agyPID, 0); err != nil {
		t.Fatalf("original agy PID %d did not remain alive: %v", agyPID, err)
	}
	if curPGID := p.LiveForegroundJob().ProcessGroupID; curPGID == initPGID || curPGID <= 0 {
		t.Fatalf("foreground PGID did not switch away from %d (got %d)", initPGID, curPGID)
	}
	if b, err := os.ReadFile(capture); err != nil && !os.IsNotExist(err) || len(b) != 0 {
		t.Fatalf("foreground switch leaked bytes: %q err=%v", b, err)
	}
	if !queuedIDs(t, store, "p1")[msg.ID] {
		t.Fatal("rejected mail was wrongly marked delivered")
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
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); !blocked {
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
	if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); !blocked {
		t.Fatal("non-idle pending ask must block")
	}
	paintScreen(p, "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n")
	if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); !blocked {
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
	s.app.SetReported(1, "agy", "idle")
	s.app.SetReported(2, "codex", "idle")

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
	s.observeVisibleAgyAsk(1, p, p.DetectionScreenLines(), time.Now(), p.OutputRevision(), sessionID)
	select {
	case <-enteredHook:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for observeVisibleAgyAsk to enter FD hook")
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
	if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
		t.Fatal("delivery stayed blocked after rapid Esc despite snapshot seenActiveKey (P1-7)")
	}

	// (2) P2-2: holding st.mu MUST NOT block observeVisibleAgyAsk.
	s.agyRecordFDHook = nil
	s.noteAgyAskCleared(1)
	st := s.mailAgyState(1)
	st.mu.Lock()
	done := make(chan struct{})
	go func() {
		s.observeVisibleAgyAsk(1, p, []string{
			"> 1. はい",
			"  2. いいえ",
			"  ↑/↓ Navigate · enter Select · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, time.Now(), p.OutputRevision(), sessionID)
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

// Verifies P1-5 / P1-8: multi-select matching inspects ONLY the active question
// block above the Toggle footer, requires exact heading match when Question X/Y
// is visible (prefix only with explicit …/...), enforces Write-in option count,
// supports wrapped continuation lines on the last option, and ignores real
// OptionRow-shaped log lines higher on screen.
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
		"  1. Foo",
		"  2. Bar",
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
		t.Fatal("valid multi-select with OptionRow-shaped log lines above rule was rejected")
	}
	if agyVisibleScreenMatchesPendingLines(screen, []session.AgyQuestion{qDelete}) {
		t.Fatal("mismatched multi-select heading with identical options A/B was falsely matched")
	}

	// Prefix mismatch without ellipsis ("削除する" vs "削除するな") must be rejected.
	qDoNotDelete := session.AgyQuestion{
		StepIndex: 12,
		Index:     1,
		Total:     1,
		Question:  "削除するな",
		Options:   []string{"A", "B"},
		Multi:     true,
	}
	partialHeadingScreen := []string{
		"────────────────────────────────────────",
		"Question 1/1: 削除する",
		"",
		"> 1. [ ] A",
		"  2. [ ] B",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}
	if agyVisibleScreenMatchesPendingLines(partialHeadingScreen, []session.AgyQuestion{qDoNotDelete}) {
		t.Fatal("non-ellipsized heading prefix ('削除する' vs '削除するな') falsely matched (P1-5)")
	}
	// Explicit ellipsis prefix ("削除する…") is allowed.
	ellipsizedScreen := append([]string(nil), partialHeadingScreen...)
	ellipsizedScreen[1] = "Question 1/1: 削除する…"
	if !agyVisibleScreenMatchesPendingLines(ellipsizedScreen, []session.AgyQuestion{qDoNotDelete}) {
		t.Fatal("ellipsized heading prefix ('削除する…' vs '削除するな') should match (P1-5)")
	}

	// Write-in option count mismatch: screen shows 1=A, 2=B, 3=Write-in... (2 options)
	// while transcript has 3 options [A, B, C] -> must reject.
	qThreeOpts := session.AgyQuestion{
		StepIndex: 13,
		Index:     1,
		Total:     1,
		Question:  "保存先を選んでください",
		Options:   []string{"A", "B", "C"},
		Multi:     true,
	}
	if agyVisibleScreenMatchesPendingLines(screen, []session.AgyQuestion{qThreeOpts}) {
		t.Fatal("Write-in total mismatch (A/B/3.Write-in vs A/B/C) falsely matched (P1-5)")
	}

	// Wrapped continuation line on the last option directly above footer must match.
	qWrapped := session.AgyQuestion{
		StepIndex: 14,
		Index:     1,
		Total:     1,
		Question:  "折返し候補の複数選択",
		Options:   []string{"Alpha", "Beta option with a long label wrapping onto line two"},
		Multi:     true,
	}
	wrappedScreen := []string{
		"  1. Unrelated log line",
		"────────────────────────────────────────",
		"Question 1/1: 折返し候補の複数選択",
		"",
		"> 1. [ ] Alpha",
		"  2. [ ] Beta option with a long label",
		"         wrapping onto line two",
		"",
		"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}
	if !agyVisibleScreenMatchesPendingLines(wrappedScreen, []session.AgyQuestion{qWrapped}) {
		t.Fatal("multi-select with wrapped last option above footer was rejected (P1-5)")
	}

	// P1-3: Write-in-less complete block (1..2 directly above footer) MUST reject
	// a transcript question with 3 options [Alpha, Beta, Gamma].
	qWrappedThree := session.AgyQuestion{
		StepIndex: 15,
		Index:     1,
		Total:     1,
		Question:  "折返し候補の複数選択",
		Options:   []string{"Alpha", "Beta option with a long label wrapping onto line two", "Gamma"},
		Multi:     true,
	}
	if agyVisibleScreenMatchesPendingLines(wrappedScreen, []session.AgyQuestion{qWrappedThree}) {
		t.Fatal("complete Write-in-less block (1..2) falsely matched 3-option transcript question (P1-3)")
	}

	// P1-3: existing check-first format ("> [ ] 1. Web" / "  [ ] 2. API") and
	// Unicode checkmark in number-first format ("> 1. [✓] Web" / "  2. [✔] API").
	qTargets := session.AgyQuestion{
		StepIndex: 16,
		Index:     1,
		Total:     1,
		Question:  "Select targets",
		Options:   []string{"Web", "API"},
		Multi:     true,
	}
	checkFirstScreen := []string{
		"Question",
		"─────────────────────────────────────────────────────────────",
		"",
		"Question 1/1: Select targets",
		"",
		"> [ ] 1. Web",
		"  [ ] 2. API",
		"",
		"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
		"esc to cancel                     auto · Gemini 4 Neon · high",
	}
	if !agyVisibleScreenMatchesPendingLines(checkFirstScreen, []session.AgyQuestion{qTargets}) {
		t.Fatal("check-first multi-select format ('> [ ] 1. Web') was rejected (P1-3)")
	}
	unicodeCheckScreen := []string{
		"─────────────────────────────────────────────────────────────",
		"Question 1/1: Select targets",
		"",
		"> 1. [✓] Web",
		"  2. [✔] API",
		"",
		"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
		"esc to cancel                     auto · Gemini 4 Neon · high",
	}
	if !agyVisibleScreenMatchesPendingLines(unicodeCheckScreen, []session.AgyQuestion{qTargets}) {
		t.Fatal("Unicode checkmark multi-select format ('> 1. [✓] Web') was rejected (P1-3)")
	}

	// R8 P1-3: top-clipped multi-select (options 2..3 directly above Toggle
	// footer, no Write-in, no heading) MUST match a 3-option question [A,B,C]
	// and MUST reject a 4-option question [A,B,C,D].
	topClippedScreen := []string{
		"> 2. [ ] B",
		"  3. [ ] C",
		"",
		"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
		"esc to cancel                     auto · Gemini 4 Neon · high",
	}
	qThreeClip := session.AgyQuestion{
		StepIndex: 17,
		Index:     1,
		Total:     1,
		Question:  "上端切れ3候補",
		Options:   []string{"A", "B", "C"},
		Multi:     true,
	}
	qFourClip := session.AgyQuestion{
		StepIndex: 18,
		Index:     1,
		Total:     1,
		Question:  "上端切れ4候補",
		Options:   []string{"A", "B", "C", "D"},
		Multi:     true,
	}
	if !agyVisibleScreenMatchesPendingLines(topClippedScreen, []session.AgyQuestion{qThreeClip}) {
		t.Fatal("top-clipped 2..3 multi-select rejected valid 3-option transcript [A,B,C] (P1-3)")
	}
	if agyVisibleScreenMatchesPendingLines(topClippedScreen, []session.AgyQuestion{qFourClip}) {
		t.Fatal("top-clipped 2..3 multi-select falsely matched 4-option transcript [A,B,C,D] (P1-3)")
	}

	// R10 P1-5: option rows MUST be parsed BEFORE standalone truncation rows so
	// valid options like "3. [ ] Learn more" / "3. [ ] Show more options" and
	// normal wrapped English lines are accepted, while standalone overflow rows
	// ("...", "…", "↓ 2 more", "more", "more...") both after the last option
	// and between options are rejected (Fail Closed).
	qCat := session.AgyQuestion{
		StepIndex: 19,
		Index:     1,
		Total:     1,
		Question:  "省略記号の拒否確認",
		Options:   []string{"A", "B", "Cat"},
		Multi:     true,
	}
	qCMore := session.AgyQuestion{
		StepIndex: 20,
		Index:     1,
		Total:     1,
		Question:  "単独more結合の拒否確認",
		Options:   []string{"A", "B", "Cmore"},
		Multi:     true,
	}
	qCSpaceMore := session.AgyQuestion{
		StepIndex: 21,
		Index:     1,
		Total:     1,
		Question:  "単独more空白結合の拒否確認",
		Options:   []string{"A", "B", "C more"},
		Multi:     true,
	}
	for _, truncRow := range []string{"  ...", "  …", "  ↓ 2 more", "  more", "  more..."} {
		truncScreen := []string{
			"> 2. [ ] B",
			"  3. [ ] C",
			truncRow,
			"",
			"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
			"esc to cancel                     auto · Gemini 4 Neon · high",
		}
		for _, q := range []session.AgyQuestion{qThreeClip, qCat, qCMore, qCSpaceMore} {
			if agyVisibleScreenMatchesPendingLines(truncScreen, []session.AgyQuestion{q}) {
				t.Fatalf("standalone truncation row %q falsely matched %+v (P1-5)", truncRow, q.Options)
			}
		}
		// Standalone truncation row BETWEEN options (exercising the continuation loop).
		midTruncScreen := []string{
			"> 1. [ ] A",
			"  2. [ ] B",
			truncRow,
			"  3. [ ] C",
			"",
			"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
			"esc to cancel                     auto · Gemini 4 Neon · high",
		}
		qMid := session.AgyQuestion{
			StepIndex: 22,
			Index:     1,
			Total:     1,
			Question:  "候補間省略行の拒否確認",
			Options:   []string{"A", "B more", "C"},
			Multi:     true,
		}
		for _, q := range []session.AgyQuestion{qThreeClip, qMid} {
			if agyVisibleScreenMatchesPendingLines(midTruncScreen, []session.AgyQuestion{q}) {
				t.Fatalf("mid-block truncation row %q falsely matched %+v (P1-5)", truncRow, q.Options)
			}
		}
	}

	// Accepted controls: legitimate option rows containing "more" / "more options"
	// and normal wrapped English continuation lines containing "more".
	qLearnMore := session.AgyQuestion{
		StepIndex: 23,
		Index:     1,
		Total:     1,
		Question:  "Choose docs",
		Options:   []string{"Overview", "Quickstart", "Learn more"},
		Multi:     true,
	}
	learnMoreScreen := []string{
		"─────────────────────────────────────────────────────────────",
		"Question 1/1: Choose docs",
		"",
		"> 1. [ ] Overview",
		"  2. [ ] Quickstart",
		"  3. [ ] Learn more",
		"",
		"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
		"esc to cancel                     auto · Gemini 4 Neon · high",
	}
	if !agyVisibleScreenMatchesPendingLines(learnMoreScreen, []session.AgyQuestion{qLearnMore}) {
		t.Fatal("valid option '3. [ ] Learn more' was rejected as truncation (P1-5)")
	}
	qShowMore := session.AgyQuestion{
		StepIndex: 24,
		Index:     1,
		Total:     1,
		Question:  "Choose docs",
		Options:   []string{"Overview", "Quickstart", "Show more options"},
		Multi:     true,
	}
	showMoreScreen := append([]string(nil), learnMoreScreen...)
	showMoreScreen[5] = "  3. [ ] Show more options"
	if !agyVisibleScreenMatchesPendingLines(showMoreScreen, []session.AgyQuestion{qShowMore}) {
		t.Fatal("valid option '3. [ ] Show more options' was rejected as truncation (P1-5)")
	}
	qWrappedMore := session.AgyQuestion{
		StepIndex: 25,
		Index:     1,
		Total:     1,
		Question:  "Choose docs",
		Options:   []string{"Overview", "Quickstart", "Read the guide to learn more about this option"},
		Multi:     true,
	}
	wrappedMoreScreen := []string{
		"─────────────────────────────────────────────────────────────",
		"Question 1/1: Choose docs",
		"",
		"> 1. [ ] Overview",
		"  2. [ ] Quickstart",
		"  3. [ ] Read the guide to",
		"         learn more about this option",
		"",
		"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
		"esc to cancel                     auto · Gemini 4 Neon · high",
	}
	if !agyVisibleScreenMatchesPendingLines(wrappedMoreScreen, []session.AgyQuestion{qWrappedMore}) {
		t.Fatal("normal wrapped English line 'learn more about this option' was rejected as truncation (P1-5)")
	}
}

// Verifies P1-6: when two writes are queued for the same pane and the pane
// becomes blocked after M1 starts, M2 MUST NOT be delivered (0 bytes, DB queued)
// regardless of whether (a) M1's result is consumed before M2 arrives from mailCh
// or (b) M2 enters pending[pid] before M1 finishes.
func TestMailWorkerRechecksBlockedBeforeSecondQueuedItem(t *testing.T) {
	for _, order := range []string{"m1_result_before_m2_mailCh", "m2_in_pending_before_m1_finishes"} {
		t.Run(order, func(t *testing.T) {
			teststate.Lock(t)
			s := newTestServer(t, "mail-worker-p1-6-"+order)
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

			enteredM1 := make(chan struct{}, 1)
			releaseM1 := make(chan struct{})
			var calls atomic.Int32
			s.mailDeliverBeforeCheck = func(_ context.Context, _ mailWrite) error {
				if calls.Add(1) == 1 {
					select {
					case enteredM1 <- struct{}{}:
					default:
					}
					<-releaseM1
				}
				return nil
			}

			s.mailInFlight[m1.ID] = true
			s.mailInFlight[m2.ID] = true
			s.mailCh <- mailWrite{pane: 1, owner: p1, payload: []byte("first-msg\r"), msgID: m1.ID}
			select {
			case <-enteredM1:
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for M1 to start")
			}

			if order == "m2_in_pending_before_m1_finishes" {
				// Queue M2 while M1 is paused so mailWorker receives M2 into pending[1].
				s.mailCh <- mailWrite{pane: 1, owner: p1, payload: []byte("second-blocked\r"), msgID: m2.ID}
				waitPromptCondition(t, func() bool { return len(s.mailCh) == 0 })
				s.app.Do(func() { s.app.SetReported(1, "codex", "blocked") })
				close(releaseM1)
			} else {
				// Flip to blocked and let M1 completely finish and drain pending[1]
				// BEFORE sending M2 on mailCh (hadPending==false case).
				s.app.Do(func() { s.app.SetReported(1, "codex", "blocked") })
				close(releaseM1)
				waitPromptCondition(t, func() bool {
					b, _ := os.ReadFile(cap1)
					return string(b) == "first-msg\r" && !queuedIDs(t, store, "p1")[m1.ID]
				})
				s.mailCh <- mailWrite{pane: 1, owner: p1, payload: []byte("second-blocked\r"), msgID: m2.ID}
			}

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
				t.Fatalf("order=%s: second queued message leaked after pane became blocked: %q", order, b)
			}
			if !queuedIDs(t, store, "p1")[m2.ID] {
				t.Fatalf("order=%s: blocked second message was wrongly marked delivered", order)
			}

			close(s.mailCh)
			<-workerDone
			s.mailAckWG.Wait()
			s.app.Stop()
			<-appDone
		})
	}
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
	s.app.SetReported(1, "codex", "idle")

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

	appDone := make(chan struct{})
	go func() { s.app.Run(); close(appDone) }()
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
	s.app.Stop()
	<-appDone
	if b, err := os.ReadFile(cap1); err != nil && !os.IsNotExist(err) || len(b) != 0 {
		t.Fatalf("canceled shutdown write leaked bytes: %q err=%v", b, err)
	}
	if !queuedIDs(t, store, "p1")[m.ID] {
		t.Fatal("canceled shutdown write wrongly modified DB state")
	}
}

// Verifies P1-1 (mail): if the screen changes to an ask DURING/AFTER the final
// transcript file Stat (agyAfterFinalStatHook) with the transcript unchanged,
// deliverMailWrite's pre-start valid() catches it and drops with 0 bytes.
func TestAgyMailFinalStatHookCatchesScreenOnlyAsk(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "d7777777-8888-4999-8aaa-bbbbbbbbbbbb"
	writeServerAgyTranscript(t, home, sessionID, []string{
		`{"step_index":1,"source":"MODEL","type":"GENERIC","status":"DONE","content":"ready"}`,
	})
	s := newTestServer(t, "mail-p1-1-final-stat")
	s.mailCh = make(chan mailWrite, 4)
	s.mailInFlight = map[int64]bool{}
	s.jobInFlight = map[string]bool{}
	p, capture := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessionID)
	defer s.sup.KillAll()
	paintScreen(p, "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n")

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	msg, err := store.InsertPaneMessage("default", "", "sender", "p1", "blocked-at-final-stat", nil, false, s.app.State().PaneGeneration(1))
	if err != nil {
		t.Fatal(err)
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
	s.mailInFlight[msg.ID] = true
	if written, err := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("blocked-at-final-stat\r"), msgID: msg.ID}); !written || err != nil {
		t.Fatalf("deliverMailWrite failed: written=%v err=%v", written, err)
	}

	var hookCalled atomic.Bool
	s.agyAfterFinalStatHook = func() {
		if hookCalled.CompareAndSwap(false, true) {
			paintScreen(p, strings.Join([]string{
				"> 1. (Recommended) 進める",
				"  2. 止める",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"))
			p.ReplayHistory("")
		}
	}
	s.sup.ResumeHandoff()
	s.mailAckWG.Wait()

	if !hookCalled.Load() {
		t.Fatal("agyAfterFinalStatHook was never reached")
	}
	if b, err := os.ReadFile(capture); err != nil && !os.IsNotExist(err) || len(b) != 0 {
		t.Fatalf("screen-only ask during final Stat leaked bytes: %q err=%v", b, err)
	}
	if !queuedIDs(t, store, "p1")[msg.ID] {
		t.Fatal("rejected mail was wrongly marked delivered")
	}
}

// Verifies P1-2: with the exact same agy PID and start time, switching sessions
// between enqueue and pre-start valid() — (a) A -> B (B clean/no pending),
// (b) A -> presence absent (strict idle), or (c) presence absent -> B — is
// rejected with 0 bytes and leaves the message queued.
func TestAgyMailPreStartRejectsSessionSwitchAtoBAndAbsent(t *testing.T) {
	for _, tc := range []string{"A_to_B", "A_to_absent", "absent_to_B"} {
		t.Run(tc, func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessionA := "d8888888-1111-4222-8333-444444444444"
			sessionB := "d8888888-2222-4333-8444-555555555555"
			writeServerAgyTranscript(t, home, sessionA, []string{
				`{"step_index":1,"source":"MODEL","type":"GENERIC","status":"DONE","content":"readyA"}`,
			})
			writeServerAgyTranscript(t, home, sessionB, []string{
				`{"step_index":1,"source":"MODEL","type":"GENERIC","status":"DONE","content":"readyB"}`,
			})

			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			if err := os.MkdirAll(presDir, 0o755); err != nil {
				t.Fatal(err)
			}
			lockA := filepath.Join(presDir, sessionA+".lock")
			lockB := filepath.Join(presDir, sessionB+".lock")
			stagingLock := filepath.Join(home, "staging.lock")
			var initialFDPath string
			if tc == "absent_to_B" {
				if err := os.WriteFile(stagingLock, []byte("lock"), 0o600); err != nil {
					t.Fatal(err)
				}
				initialFDPath = stagingLock
			} else {
				if err := os.WriteFile(lockA, []byte("lock"), 0o600); err != nil {
					t.Fatal(err)
				}
				initialFDPath = lockA
			}

			s := newTestServer(t, "mail-p1-2-"+tc)
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			capture := filepath.Join(t.TempDir(), "pty-in")
			script := fmt.Sprintf("stty raw -echo; printf READY; exec 9<%q; exec %q > %q", initialFDPath, agentLink(t, "agy", "/bin/cat"), capture)
			p, err := s.sup.SpawnWith(1, t.TempDir(), 90, 24, []string{"HOME=" + home}, []string{agentLink(t, "agy", "/bin/sh"), "-c", script})
			if err != nil {
				t.Fatal(err)
			}
			defer s.sup.KillAll()
			deadline := time.Now().Add(5 * time.Second)
			for !strings.Contains(p.ScreenText(), "READY") {
				if time.Now().After(deadline) {
					t.Fatalf("foreground switch helper not ready; screen=%q dead=%v", p.ScreenText(), p.Snapshot().Dead)
				}
				time.Sleep(15 * time.Millisecond)
			}
			waitForegroundAgent(t, p, "agy")
			paintScreen(p, "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n")

			store, err := s.db()
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			msg, err := store.InsertPaneMessage("default", "", "sender", "p1", "session-bound-mail", nil, false, s.app.State().PaneGeneration(1))
			if err != nil {
				t.Fatal(err)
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
			s.mailInFlight[msg.ID] = true
			if written, err := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("session-bound-mail\r"), msgID: msg.ID}); !written || err != nil {
				t.Fatalf("deliverMailWrite enqueue failed: written=%v err=%v", written, err)
			}

			switch tc {
			case "A_to_B":
				if err := os.Rename(lockA, lockB); err != nil {
					t.Fatal(err)
				}
			case "A_to_absent":
				// Move the held lock file outside the presence directory so the
				// same live agy process no longer holds a presence/*.lock FD
				// (macOS PROC_PIDFDVNODEPATHINFO retains unlinked vnode paths).
				if err := os.Rename(lockA, stagingLock); err != nil {
					t.Fatal(err)
				}
			case "absent_to_B":
				if err := os.Rename(stagingLock, lockB); err != nil {
					t.Fatal(err)
				}
			}

			s.sup.ResumeHandoff()
			s.mailAckWG.Wait()

			if b, err := os.ReadFile(capture); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("tc=%s: session switch leaked bytes: %q err=%v", tc, b, err)
			}
			if !queuedIDs(t, store, "p1")[msg.ID] {
				t.Fatalf("tc=%s: rejected session-switched mail was wrongly marked delivered", tc)
			}
		})
	}
}

// Verifies P1-3: agyMailBlockedOnLoop returns the exact askLines snapshot used
// for detection so an immediate Esc before async handoff still records the step,
// and watch-only or non-ask calls never overwrite a pending valid ask slot.
func TestAgyMailExactAskLinesSnapshotAndNoOverwriteByNonAskOrWatch(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "d9999999-1111-4222-8333-444444444444"
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSON(t, 41, []map[string]any{
			{"question": "ステップ41の質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
		}),
	})

	s := newTestServer(t, "mail-p1-3-exact-lines")
	s.mailCh = make(chan mailWrite, 4)
	s.mailInFlight = map[int64]bool{}
	s.jobInFlight = map[string]bool{}
	p, _ := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessionID)
	defer s.sup.KillAll()
	s.app.SetReported(1, "agy", "idle")

	paintScreen(p, strings.Join([]string{
		"────────────────────────────────────────",
		"Question 1/1: ステップ41の質問",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n"))
	blocked, askLines, capturedAt, capturedRev, knownSess := s.agyMailBlockedOnLoop(1, p)
	if !blocked || len(askLines) == 0 {
		t.Fatalf("expected blocked with exact askLines, got blocked=%v len=%d", blocked, len(askLines))
	}

	// Screen immediately flips to idle BEFORE observeVisibleAgyAsk is called.
	paintScreen(p, "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n")
	idleLines := p.DetectionScreenLines()

	// Pause first worker iteration so we can enqueue a valid slot and then try
	// to clobber it with non-ask idle lines and noteAgyAskCleared.
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	s.agyRecordFDHook = func() {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
	}
	s.observeVisibleAgyAsk(1, p, askLines, capturedAt, capturedRev, knownSess)
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for async record hook")
	}

	// Queue another valid askLines slot, then attempt to overwrite with non-ask idleLines.
	s.observeVisibleAgyAsk(1, p, askLines, capturedAt, capturedRev, knownSess)
	s.observeVisibleAgyAsk(1, p, idleLines, time.Now(), p.OutputRevision(), knownSess)
	s.noteAgyAskCleared(1)
	st := s.mailAgyState(1)
	st.recMu.Lock()
	hasPending := len(st.recPendingQueue) > 0
	pendingIsAsk := hasPending && agyLinesHaveAsk(st.recPendingQueue[0].lines)
	st.recMu.Unlock()
	if !hasPending || !pendingIsAsk {
		close(release)
		t.Fatalf("non-ask lines clobbered pending ask slot: hasPending=%v pendingIsAsk=%v", hasPending, pendingIsAsk)
	}

	close(release)
	waitPromptCondition(t, func() bool {
		st.mu.Lock()
		got := st.seenActiveKey
		st.mu.Unlock()
		return got == sessionID+":41"
	})
	if _, stillBlocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); stillBlocked {
		t.Fatal("exact askLines snapshot failed to release delivery after Esc (P1-3)")
	}
}

// Verifies R8 P1-1 & P1-2(a)(b):
//  1. P1-1: While step 33's screen remains up, appending identical-wording step
//     34 at current time — even across repeated re-scans AND unrelated OSC
//     output — MUST NOT attribute step 34; strict idle remains 0-byte blocked.
//     Once step 34 is actually rendered after a non-ask screen and Esc'd, it opens.
//  2. P1-2(a): With created_at OMITTED in JSONL, step 33 -> fast Esc -> parallel
//     tool GENERIC "OK" append (bumping mtime) MUST still record step 33 and
//     open strict idle; conversely, appending identical-wording step 34 (no
//     created_at) MUST stay blocked.
//  3. P1-2(b): After prior recording in conversation A, switching to
//     conversation B's first question 33 -> fast Esc MUST record B:33 and open.
func TestAgyMailRapidEscSameStepReleasesButNewerStepWithSameWordingStaysBlocked(t *testing.T) {
	askScreen := strings.Join([]string{
		"────────────────────────────────────────",
		"Question 1/1: 同文面の確認質問",
		"",
		"> 1. はい",
		"  2. いいえ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                         auto · Gemini Neon · high",
	}, "\n")
	idleScreen := "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n"

	waitRecIdle := func(t *testing.T, s *Server, pid int) {
		t.Helper()
		waitPromptCondition(t, func() bool {
			st := s.mailAgyState(pid)
			st.recMu.Lock()
			done := !st.recRunning && len(st.recPendingQueue) == 0
			st.recMu.Unlock()
			return done
		})
	}

	// (1) P1-1: Repeated re-scans + OSC with/without output on step 33 screen
	// while step 34 is appended at current time -> 0 bytes until 34 actually renders.
	for _, withOSC := range []bool{false, true} {
		name := "p1_1_rescan_no_osc"
		if withOSC {
			name = "p1_1_rescan_with_osc"
		}
		t.Run(name, func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessionID := "daaaaaaa-1111-4222-8333-444444444444"
			t33 := time.Now().Add(-5 * time.Second)
			writeServerAgyTranscript(t, home, sessionID, []string{
				agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
					{"question": "同文面の確認質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-"+name)
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, _ := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessionID)
			defer s.sup.KillAll()

			paintScreen(p, askScreen)
			// First observation records episode 1 for step 33.
			lines, capAt, capRev, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected ask lines")
			}
			s.observeVisibleAgyAsk(1, p, lines, capAt, capRev, sessionID)
			waitRecIdle(t, s, 1)

			// Wait briefly so step 34's created_at is strictly after episode 1 firstAt,
			// then append identical-wording step 34 while step 33 screen is still up.
			time.Sleep(15 * time.Millisecond)
			t34 := time.Now()
			writeServerAgyTranscript(t, home, sessionID, []string{
				agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
					{"question": "同文面の確認質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
				}),
				`{"step_index":33,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
				agyTranscriptAskJSONAt(t, 34, t34, []map[string]any{
					{"question": "同文面の確認質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
				}),
			})

			// Multiple re-scans (and optional OSC/unrelated output) on the SAME
			// continuous step 33 screen MUST NOT advance episode/firstAt or record 34.
			for range 3 {
				if withOSC {
					p.ReplayHistory("\x1b]0;unrelated-title\x07")
				}
				reLines, reAt, reRev, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected ask lines on rescan")
				}
				s.observeVisibleAgyAsk(1, p, reLines, reAt, reRev, sessionID)
				waitRecIdle(t, s, 1)
			}

			// Now screen clears to strict idle without ever rendering step 34:
			// delivery MUST remain blocked!
			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); !blocked {
				t.Fatalf("withOSC=%v: unrendered step 34 was falsely released after rescans (P1-1)", withOSC)
			}

			// Contrast: step 34 now actually renders after the non-ask screen,
			// opening a new episode -> then user Esc's -> delivery opens!
			paintScreen(p, askScreen)
			p.ReplayHistory("")
			lines34, at34, rev34, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected rendered step 34 lines")
			}
			s.observeVisibleAgyAsk(1, p, lines34, at34, rev34, sessionID)
			waitRecIdle(t, s, 1)
			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
				t.Fatalf("withOSC=%v: actually rendered step 34 failed to release after Esc", withOSC)
			}
		})
	}

	// (1b) R9 P1-1: pre-read capturedAt travels with the lines slice so if Esc
	// + step 34 append happens BETWEEN agyScreenHasAskLines and
	// observeVisibleAgyAsk, the stale pre-read timestamp still rejects step 34.
	t.Run("p1_1_stale_capturedAt_between_read_and_observe_rejects_step34", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sessionID := "daaaaaaa-1234-4222-8333-444444444444"
		t33 := time.Now().Add(-5 * time.Second)
		writeServerAgyTranscript(t, home, sessionID, []string{
			agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
				{"question": "同文面の確認質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
		})

		s := newTestServer(t, "mail-p1-1-preread-ts")
		s.mailCh = make(chan mailWrite, 4)
		s.mailInFlight = map[int64]bool{}
		s.jobInFlight = map[string]bool{}
		p, _ := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessionID)
		defer s.sup.KillAll()

		paintScreen(p, askScreen)
		lines33, capAt33, capRev33, ok := agyScreenHasAskLines(p)
		if !ok {
			t.Fatal("expected ask lines")
		}
		// Between screen read and observeVisibleAgyAsk: Esc to idle + step 34 created!
		paintScreen(p, idleScreen)
		time.Sleep(15 * time.Millisecond)
		t34 := time.Now()
		writeServerAgyTranscript(t, home, sessionID, []string{
			agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
				{"question": "同文面の確認質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
			`{"step_index":33,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
			agyTranscriptAskJSONAt(t, 34, t34, []map[string]any{
				{"question": "同文面の確認質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
		})
		time.Sleep(15 * time.Millisecond)
		// Delayed call passes the pre-read capAt33 (strictly before t34).
		s.observeVisibleAgyAsk(1, p, lines33, capAt33, capRev33, sessionID)
		waitRecIdle(t, s, 1)

		if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); !blocked {
			t.Fatal("delayed observeVisibleAgyAsk with pre-read capturedAt falsely released step 34 (P1-1)")
		}
	})

	// (2) P1-2(a) & R9 P1-3: created_at omitted -> parallel GENERIC "OK" append
	// on step 33 with no indistinguishable prior question opens after Esc, while
	// indistinguishable prior 33 ("保存しますか") -> 34 ("保存しますか？") + GENERIC
	// stays 0-byte blocked.
	t.Run("p1_2a_omitted_created_at_generic_vs_step34", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sessionID := "daaaaaaa-2222-4333-8444-555555555555"
		saveScreen := strings.Join([]string{
			"────────────────────────────────────────",
			"Question 1/1: 保存しますか",
			"",
			"> 1. はい",
			"  2. いいえ",
			"  3. Write-in...",
			"",
			"  ↑/↓ Navigate · enter Select · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")
		// Omitted created_at (agyTranscriptAskJSON produces no created_at field).
		writeServerAgyTranscript(t, home, sessionID, []string{
			agyTranscriptAskJSON(t, 33, []map[string]any{
				{"question": "保存しますか", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
		})

		s := newTestServer(t, "mail-p1-2a-omitted-ts")
		s.mailCh = make(chan mailWrite, 4)
		s.mailInFlight = map[int64]bool{}
		s.jobInFlight = map[string]bool{}
		p, _ := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessionID)
		defer s.sup.KillAll()

		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		s.agyRecordFDHook = func() {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
		}
		paintScreen(p, saveScreen)
		lines33, capAt33, capRev33, ok := agyScreenHasAskLines(p)
		if !ok {
			t.Fatal("expected ask lines")
		}
		s.observeVisibleAgyAsk(1, p, lines33, capAt33, capRev33, sessionID)
		<-entered

		// Fast Esc + parallel tool GENERIC "OK" append bumping file mtime.
		paintScreen(p, idleScreen)
		writeServerAgyTranscript(t, home, sessionID, []string{
			agyTranscriptAskJSON(t, 33, []map[string]any{
				{"question": "保存しますか", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
			`{"step_index":33,"source":"TOOL","type":"GENERIC","status":"DONE","content":"OK"}`,
		})
		tPath, ok := session.AgyTranscriptPath(home, sessionID)
		if !ok {
			t.Fatal("missing transcript path")
		}
		futureMtime := time.Now().Add(5 * time.Second)
		if err := os.Chtimes(tPath, futureMtime, futureMtime); err != nil {
			t.Fatal(err)
		}
		close(release)
		waitRecIdle(t, s, 1)

		if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
			t.Fatal("created_at-omitted step 33 with 0 prior matches + GENERIC stayed blocked after Esc (P1-1)")
		}

		// Contrast 1 (1 prior match): created_at omitted, prior step 33 ("保存しますか")
		// -> Esc -> step 34 ("保存しますか") + trailing GENERIC "OK" -> MUST
		// stay 0-byte blocked because prior step 33 matches saveScreen!
		entered2 := make(chan struct{}, 1)
		release2 := make(chan struct{})
		s.agyRecordFDHook = func() {
			select {
			case entered2 <- struct{}{}:
			default:
			}
			<-release2
		}
		paintScreen(p, saveScreen)
		lines33b, capAt33b, capRev33b, _ := agyScreenHasAskLines(p)
		s.observeVisibleAgyAsk(1, p, lines33b, capAt33b, capRev33b, sessionID)
		<-entered2
		paintScreen(p, idleScreen)
		writeServerAgyTranscript(t, home, sessionID, []string{
			agyTranscriptAskJSON(t, 33, []map[string]any{
				{"question": "保存しますか", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
			`{"step_index":33,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
			agyTranscriptAskJSON(t, 34, []map[string]any{
				{"question": "保存しますか", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
			`{"step_index":34,"source":"TOOL","type":"GENERIC","status":"DONE","content":"OK"}`,
		})
		futureMtime2 := time.Now().Add(10 * time.Second)
		if err := os.Chtimes(tPath, futureMtime2, futureMtime2); err != nil {
			t.Fatal(err)
		}
		close(release2)
		waitRecIdle(t, s, 1)

		if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); !blocked {
			t.Fatal("created_at-omitted step 34 + GENERIC was falsely released with 1 prior match (P1-1)")
		}

		// Contrast 2 (R10 P1-1 — 2+ prior matches): BOTH step 32 and step 33 match
		// "保存しますか" before step 34 ("保存しますか") + GENERIC. Must still reject!
		sessionID2 := "daaaaaaa-2222-4333-8444-555555555556"
		writeServerAgyTranscript(t, home, sessionID2, []string{
			agyTranscriptAskJSON(t, 32, []map[string]any{
				{"question": "保存しますか", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
			`{"step_index":32,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
			agyTranscriptAskJSON(t, 33, []map[string]any{
				{"question": "保存しますか", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
		})
		sMultiPrior := newTestServer(t, "mail-p1-1-two-prior-matches")
		sMultiPrior.mailCh = make(chan mailWrite, 4)
		sMultiPrior.mailInFlight = map[int64]bool{}
		sMultiPrior.jobInFlight = map[string]bool{}
		p2, cap2 := spawnAgyMailTestPaneWithPresence(t, sMultiPrior, 24, home, sessionID2)
		defer sMultiPrior.sup.KillAll()
		entered3 := make(chan struct{}, 1)
		release3 := make(chan struct{})
		sMultiPrior.agyRecordFDHook = func() {
			select {
			case entered3 <- struct{}{}:
			default:
			}
			<-release3
		}
		paintScreen(p2, saveScreen)
		lines33c, capAt33c, capRev33c, _ := agyScreenHasAskLines(p2)
		sMultiPrior.observeVisibleAgyAsk(1, p2, lines33c, capAt33c, capRev33c, sessionID2)
		<-entered3
		paintScreen(p2, idleScreen)
		writeServerAgyTranscript(t, home, sessionID2, []string{
			agyTranscriptAskJSON(t, 32, []map[string]any{
				{"question": "保存しますか", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
			`{"step_index":32,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
			agyTranscriptAskJSON(t, 33, []map[string]any{
				{"question": "保存しますか", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
			`{"step_index":33,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
			agyTranscriptAskJSON(t, 34, []map[string]any{
				{"question": "保存しますか", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
			`{"step_index":34,"source":"TOOL","type":"GENERIC","status":"DONE","content":"OK"}`,
		})
		tPath2, ok := session.AgyTranscriptPath(home, sessionID2)
		if !ok {
			t.Fatal("missing transcript path 2")
		}
		futureMtime3 := time.Now().Add(15 * time.Second)
		if err := os.Chtimes(tPath2, futureMtime3, futureMtime3); err != nil {
			t.Fatal(err)
		}
		close(release3)
		waitRecIdle(t, sMultiPrior, 1)
		if _, blocked := sMultiPrior.agyAskBlockingDeliveryBound(1, p2, 0, nil, "", false); !blocked {
			t.Fatal("created_at-omitted step 34 + GENERIC was falsely released with 2+ prior matches (R10 P1-1)")
		}
		if b, err := os.ReadFile(cap2); err != nil && !os.IsNotExist(err) || len(b) != 0 {
			t.Fatalf("expected 0 PTY bytes on 2+ prior match rejection, got %q err=%v", b, err)
		}

		// Contrast 3 (R10 P1-1 — already cached BEFORE firstAt): even with 2 prior
		// identical questions (32 & 33), if cache already observed step 34 BEFORE
		// firstAt, a later mtime bump still permits step 34 via FirstObservedAt.
		sCached := newTestServer(t, "mail-p1-1-precached")
		sCached.mailCh = make(chan mailWrite, 4)
		sCached.mailInFlight = map[int64]bool{}
		sCached.jobInFlight = map[string]bool{}
		p3, _ := spawnAgyMailTestPaneWithPresence(t, sCached, 24, home, sessionID2)
		defer sCached.sup.KillAll()
		// Prime cache BEFORE capture so FirstObservedAt <= firstAt for step 34.
		st3 := sCached.mailAgyState(1)
		st3.mu.Lock()
		_, _, _, _, okPre := st3.cache.ReadLatestSnapshot(home, sessionID2)
		st3.mu.Unlock()
		if !okPre {
			t.Fatal("failed to pre-populate cache for step 34")
		}
		time.Sleep(10 * time.Millisecond)
		paintScreen(p3, saveScreen)
		lines34Pre, capAt34Pre, capRev34Pre, _ := agyScreenHasAskLines(p3)
		sCached.observeVisibleAgyAsk(1, p3, lines34Pre, capAt34Pre, capRev34Pre, sessionID2)
		waitRecIdle(t, sCached, 1)
		paintScreen(p3, idleScreen)
		if _, blocked := sCached.agyAskBlockingDeliveryBound(1, p3, 0, nil, "", false); blocked {
			t.Fatal("pre-cached step 34 (FirstObservedAt <= firstAt) stayed blocked after Esc (R10 P1-1)")
		}
	})

	// (3) P1-2(b) & R9 P1-4: Prior recorded episode in conversation A (even
	// WITHOUT an intervening non-ask screen) -> conversation B's first question
	// 33 displayed (capturedSess=B) -> fast Esc -> MUST record B:33 and open.
	t.Run("p1_2b_new_conversation_B_first_question_fast_esc", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sessionA := "daaaaaaa-3333-4444-8555-666666666666"
		sessionB := "daaaaaaa-4444-4555-8666-777777777777"
		t33 := time.Now().Add(-5 * time.Second)
		writeServerAgyTranscript(t, home, sessionB, []string{
			agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
				{"question": "同文面の確認質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
		})

		s := newTestServer(t, "mail-p1-2b-conv-b")
		s.mailCh = make(chan mailWrite, 4)
		s.mailInFlight = map[int64]bool{}
		s.jobInFlight = map[string]bool{}
		p, _ := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessionB)
		defer s.sup.KillAll()

		// Seed prior recorded episode from conversation A STILL active on the
		// pane (with A's own question text so B's question is visually distinct).
		st := s.mailAgyState(1)
		st.mu.Lock()
		st.lastSessionID = sessionA
		st.seenActiveKey = sessionA + ":9"
		st.seenEpisode = 1
		st.recMu.Lock()
		st.screenAskActive = true
		st.screenAskEpisode = 1
		st.screenAskFirstAt = time.Now().Add(-time.Minute)
		st.screenAskRev = p.OutputRevision()
		st.screenAskVisual = agyVisualPrompt{
			kind:      "Q",
			qIndex:    1,
			qTotal:    1,
			text:      "会話Aの旧質問",
			textID:    "3",
			options:   map[int]string{1: "はい", 2: "いいえ"},
			minOptIdx: 1,
		}
		st.screenAskSess = sessionA
		st.recRecordedEpisode = 1
		st.recRecordedSess = sessionA
		st.recRecordedRev = p.OutputRevision()
		st.recRecordedVisual = st.screenAskVisual
		st.recMu.Unlock()
		st.mu.Unlock()

		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		s.agyRecordFDHook = func() {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
		}
		paintScreen(p, askScreen)
		p.ReplayHistory("")
		linesB, capAtB, capRevB, ok := agyScreenHasAskLines(p)
		if !ok {
			t.Fatal("expected ask lines for B")
		}
		// Captured while conversation B is live (capturedSess=sessionB), immediate Esc.
		s.observeVisibleAgyAsk(1, p, linesB, capAtB, capRevB, sessionB)
		<-entered
		paintScreen(p, idleScreen)
		close(release)
		waitRecIdle(t, s, 1)

		if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
			t.Fatal("conversation B's first question stayed blocked after fast Esc despite active A episode (P1-2(b)/P1-4)")
		}
	})

	// (3b) R10 P1-4:
	//   (a) Conversation A recorded -> without non-ask screen, B renders (rev
	//       advances) -> B's FIRST FD lookup fails once -> B's SECOND
	//       observation retries using B's pinned screenAskSessFirstAt, records
	//       B:33, rejects later B:34, and opens after Esc.
	//   (b) Conversation A recorded -> screen stays on A's frame (OutputRevision
	//       unchanged, including after A cursor redraw) while SessionRecord and
	//       live FD switch to B with identical unrendered pending -> B MUST NOT
	//       be recorded (0 bytes).
	t.Run("p1_4_conversation_switch_retry_and_stale_frame_guard", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sessionA := "daaaaaaa-3333-4444-8555-666666666671"
		sessionB := "daaaaaaa-4444-4555-8666-777777777772"
		t33 := time.Now().Add(-5 * time.Second)
		writeServerAgyTranscript(t, home, sessionB, []string{
			agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
				{"question": "同文面の確認質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
		})

		s := newTestServer(t, "mail-p1-4-switch-retry")
		s.mailCh = make(chan mailWrite, 4)
		s.mailInFlight = map[int64]bool{}
		s.jobInFlight = map[string]bool{}
		p, _ := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessionB)
		defer s.sup.KillAll()

		// Presence lock for sessionB starts moved outside presence/ so the first
		// live FD lookup fails once (simulating transient FD/lock miss on B).
		lockB := filepath.Join(home, ".gemini", "antigravity-cli", "presence", sessionB+".lock")
		stagingB := filepath.Join(home, ".gemini", "antigravity-cli", "staging-"+sessionB+".lock")
		if err := os.Rename(lockB, stagingB); err != nil {
			t.Fatal(err)
		}

		// Seed A recorded at current rev with A's own question text before B renders.
		askScreenA := strings.Join([]string{
			"────────────────────────────────────────",
			"Question 1/1: 会話Aの確認質問",
			"",
			"> 1. はい",
			"  2. いいえ",
			"  3. Write-in...",
			"",
			"  ↑/↓ Navigate · enter Select · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")
		paintScreen(p, askScreenA)
		revA := p.OutputRevision()
		visA := agyAskVisualSignature(p.DetectionScreenLines())
		st := s.mailAgyState(1)
		st.mu.Lock()
		st.lastSessionID = sessionA
		st.seenActiveKey = sessionA + ":9"
		st.seenEpisode = 1
		st.recMu.Lock()
		st.screenAskActive = true
		st.screenAskEpisode = 1
		st.screenAskFirstAt = time.Now().Add(-time.Minute)
		st.screenAskRev = revA
		st.screenAskVisual = visA
		st.screenAskSess = sessionA
		st.recRecordedEpisode = 1
		st.recRecordedSess = sessionA
		st.recRecordedRev = revA
		st.recRecordedVisual = visA
		st.recMu.Unlock()
		st.mu.Unlock()

		// B renders a visually distinct question (OutputRevision advances!).
		paintScreen(p, askScreen)
		p.ReplayHistory("")
		linesB1, capAtB1, revB1, ok := agyScreenHasAskLines(p)
		if !ok || revB1 == revA {
			t.Fatalf("expected B redraw with new rev: ok=%v revA=%d revB1=%d", ok, revA, revB1)
		}
		// 1st attempt fails because lockB is temporarily absent.
		s.observeVisibleAgyAsk(1, p, linesB1, capAtB1, revB1, sessionB)
		waitRecIdle(t, s, 1)
		st.recMu.Lock()
		pinnedFirstAt := st.screenAskSessFirstAt
		recSessAfterFail := st.recRecordedSess
		st.recMu.Unlock()
		if recSessAfterFail != sessionA {
			t.Fatalf("recRecordedSess mutated on failed B lookup: got %q, want %q", recSessAfterFail, sessionA)
		}
		if !pinnedFirstAt.Equal(capAtB1) {
			t.Fatalf("screenAskSessFirstAt not pinned to B first capture: got %v, want %v", pinnedFirstAt, capAtB1)
		}

		// Restore lockB and retry observation at a later timestamp: MUST succeed
		// using pinnedFirstAt and record B:33 so Esc opens delivery!
		time.Sleep(15 * time.Millisecond)
		if err := os.Rename(stagingB, lockB); err != nil {
			t.Fatal(err)
		}
		linesB2, capAtB2, revB2, ok := agyScreenHasAskLines(p)
		if !ok {
			t.Fatal("expected B lines on retry")
		}
		s.observeVisibleAgyAsk(1, p, linesB2, capAtB2, revB2, sessionB)
		waitRecIdle(t, s, 1)
		st.recMu.Lock()
		if !st.screenAskSessFirstAt.Equal(pinnedFirstAt) {
			st.recMu.Unlock()
			t.Fatalf("retry drifted screenAskSessFirstAt from %v to %v", pinnedFirstAt, st.screenAskSessFirstAt)
		}
		st.recMu.Unlock()
		paintScreen(p, idleScreen)
		if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
			t.Fatal("conversation B retry failed to record B:33 and open after Esc (R10 P1-4)")
		}

		// Sub-case (b): A recorded -> screen stays on A's visual question (even
		// after A cursor move OR OSC title bump advancing OutputRevision) while
		// SessionRecord + live FD switch to B with identical unrendered pending
		// -> MUST NOT record B (0 bytes).
		sStale := newTestServer(t, "mail-p1-4-stale-frame")
		sStale.mailCh = make(chan mailWrite, 4)
		sStale.mailInFlight = map[int64]bool{}
		sStale.jobInFlight = map[string]bool{}
		pStale, capStale := spawnAgyMailTestPaneWithPresence(t, sStale, 24, home, sessionB)
		defer sStale.sup.KillAll()
		paintScreen(pStale, askScreen)
		revStale0 := pStale.OutputRevision()
		visStale0 := agyAskVisualSignature(pStale.DetectionScreenLines())
		stS := sStale.mailAgyState(1)
		stS.mu.Lock()
		stS.lastSessionID = sessionA
		stS.seenActiveKey = sessionA + ":9"
		stS.seenEpisode = 1
		stS.recMu.Lock()
		stS.screenAskActive = true
		stS.screenAskEpisode = 1
		stS.screenAskFirstAt = time.Now().Add(-time.Minute)
		stS.screenAskRev = revStale0
		stS.screenAskVisual = visStale0
		stS.screenAskSess = sessionA
		stS.recRecordedEpisode = 1
		stS.recRecordedSess = sessionA
		stS.recRecordedRev = revStale0
		stS.recRecordedVisual = visStale0
		stS.recMu.Unlock()
		stS.mu.Unlock()
		// OSC title update bumps OutputRevision WITHOUT changing visible text!
		pStale.ReplayHistory("\x1b]0;osc-title-only\x07")
		linesOSC, atOSC, revOSC, ok := agyScreenHasAskLines(pStale)
		if !ok || revOSC == revStale0 {
			t.Fatalf("expected rev bump on OSC: ok=%v rev0=%d revOSC=%d", ok, revStale0, revOSC)
		}
		sStale.observeVisibleAgyAsk(1, pStale, linesOSC, atOSC, revOSC, sessionB)
		waitRecIdle(t, sStale, 1)
		paintScreen(pStale, idleScreen)
		if _, blocked := sStale.agyAskBlockingDeliveryBound(1, pStale, 0, nil, "", false); !blocked {
			t.Fatal("OSC-only OutputRevision bump on lingering A frame falsely recorded B's unrendered pending (R11 P1-3)")
		}
		if b, err := os.ReadFile(capStale); err != nil && !os.IsNotExist(err) || len(b) != 0 {
			t.Fatalf("expected 0 PTY bytes on OSC-only lingering A frame, got %q err=%v", b, err)
		}
	})

	// (3c) R11 P1-1: A recorded (episode 1) -> clear non-ask (noteAgyAskCleared)
	// -> B:33 first observation at t1 fails FD lookup (episode 2) -> B:34
	// appended at t2 -> B:33 re-read at t3 MUST NOT treat episode 1's A as a
	// conversation switch or advance B's firstAt from t1 to t3; B:34 stays
	// 0-byte blocked.
	t.Run("p1_1_prior_episode_A_does_not_advance_new_episode_B_firstAt", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sessionA := "daaaaaaa-3333-4444-8555-666666666681"
		sessionB := "daaaaaaa-4444-4555-8666-777777777782"
		t33 := time.Now().Add(-5 * time.Second)
		writeServerAgyTranscript(t, home, sessionB, []string{
			agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
				{"question": "同文面の確認質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
		})

		s := newTestServer(t, "mail-r11-p1-1-prior-ep")
		s.mailCh = make(chan mailWrite, 4)
		s.mailInFlight = map[int64]bool{}
		s.jobInFlight = map[string]bool{}
		p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessionB)
		defer s.sup.KillAll()

		// Seed episode 1 recorded for A, followed by clear non-ask (noteAgyAskCleared).
		st := s.mailAgyState(1)
		st.mu.Lock()
		st.lastSessionID = sessionA
		st.seenActiveKey = sessionA + ":9"
		st.seenEpisode = 1
		st.recMu.Lock()
		st.screenAskActive = true
		st.screenAskEpisode = 1
		st.screenAskFirstAt = time.Now().Add(-time.Minute)
		st.screenAskRev = p.OutputRevision()
		st.screenAskSess = sessionA
		st.recRecordedEpisode = 1
		st.recRecordedSess = sessionA
		st.recRecordedRev = p.OutputRevision()
		st.recRecordedVisual = agyVisualPrompt{
			kind:      "Q",
			qIndex:    1,
			qTotal:    1,
			text:      "会話Aの質問",
			textID:    "3",
			options:   map[int]string{1: "はい", 2: "いいえ"},
			minOptIdx: 1,
		}
		st.recMu.Unlock()
		st.mu.Unlock()
		s.noteAgyAskCleared(1)

		// Temporarily hide lockB so B:33's first observation at t1 fails FD lookup.
		lockB := filepath.Join(home, ".gemini", "antigravity-cli", "presence", sessionB+".lock")
		stagingB := filepath.Join(home, ".gemini", "antigravity-cli", "staging-r11-"+sessionB+".lock")
		if err := os.Rename(lockB, stagingB); err != nil {
			t.Fatal(err)
		}

		paintScreen(p, askScreen)
		p.ReplayHistory("")
		lines1, t1, rev1, ok := agyScreenHasAskLines(p)
		if !ok {
			t.Fatal("expected B:33 ask lines")
		}
		s.observeVisibleAgyAsk(1, p, lines1, t1, rev1, sessionB)
		waitRecIdle(t, s, 1)

		// Append B:34 at t2 > t1 while B:33 stays on screen, and restore lockB.
		time.Sleep(15 * time.Millisecond)
		t2 := time.Now()
		writeServerAgyTranscript(t, home, sessionB, []string{
			agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
				{"question": "同文面の確認質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
			`{"step_index":33,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
			agyTranscriptAskJSONAt(t, 34, t2, []map[string]any{
				{"question": "同文面の確認質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
		})
		if err := os.Rename(stagingB, lockB); err != nil {
			t.Fatal(err)
		}

		// Re-read B:33 at t3 > t2: MUST keep episode 2's firstAt == t1 (NOT t3)
		// and reject B:34!
		time.Sleep(15 * time.Millisecond)
		lines3, t3, rev3, ok := agyScreenHasAskLines(p)
		if !ok {
			t.Fatal("expected B:33 ask lines at t3")
		}
		s.observeVisibleAgyAsk(1, p, lines3, t3, rev3, sessionB)
		waitRecIdle(t, s, 1)

		st.recMu.Lock()
		gotFirstAt := st.screenAskFirstAt
		gotSessFirstAt := st.screenAskSessFirstAt
		st.recMu.Unlock()
		if !gotFirstAt.Equal(t1) || !gotSessFirstAt.IsZero() {
			t.Fatalf("episode 2 drifted B firstAt from t1=%v: firstAt=%v sessFirstAt=%v (R11 P1-1)", t1, gotFirstAt, gotSessFirstAt)
		}

		paintScreen(p, idleScreen)
		p.ReplayHistory("")
		if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); !blocked {
			t.Fatal("B:34 appended at t2 was falsely released by episode 1's recRecordedSess=A advancing firstAt to t3 (R11 P1-1)")
		}
		if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
			t.Fatalf("expected 0 PTY bytes on blocked B:34, got %q err=%v", b, err)
		}
	})

	// (3d) R11 P1-3: A recorded -> B renders a distinct question (rev+1) ->
	// scan observes B while async SessionRecord is STILL A -> SessionRecord
	// later updates to B -> B MUST be recorded and open after Esc (the earlier
	// stale-A scan must NOT have consumed B's rev/visual into A's record).
	t.Run("p1_3_delayed_session_record_does_not_consume_real_B_redraw", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sessionA := "daaaaaaa-3333-4444-8555-666666666691"
		sessionB := "daaaaaaa-4444-4555-8666-777777777792"
		t33 := time.Now().Add(-5 * time.Second)
		writeServerAgyTranscript(t, home, sessionB, []string{
			agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
				{"question": "会話Bの新しい質問", "options": []string{"採用", "却下"}, "is_multi_select": false},
			}),
		})

		s := newTestServer(t, "mail-r11-p1-3-delayed-rec")
		s.mailCh = make(chan mailWrite, 4)
		s.mailInFlight = map[int64]bool{}
		s.jobInFlight = map[string]bool{}
		p, _ := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessionB)
		defer s.sup.KillAll()

		askA := strings.Join([]string{
			"────────────────────────────────────────",
			"Question 1/1: 会話Aの旧質問",
			"",
			"> 1. はい",
			"  2. いいえ",
			"  3. Write-in...",
			"",
			"  ↑/↓ Navigate · enter Select · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")
		askB := strings.Join([]string{
			"────────────────────────────────────────",
			"Question 1/1: 会話Bの新しい質問",
			"",
			"> 1. 採用",
			"  2. 却下",
			"  3. Write-in...",
			"",
			"  ↑/↓ Navigate · enter Select · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")

		paintScreen(p, askA)
		revA := p.OutputRevision()
		visA := agyAskVisualSignature(p.DetectionScreenLines())
		st := s.mailAgyState(1)
		st.mu.Lock()
		st.lastSessionID = sessionA
		st.seenActiveKey = sessionA + ":9"
		st.seenEpisode = 1
		st.recMu.Lock()
		st.screenAskActive = true
		st.screenAskEpisode = 1
		st.screenAskFirstAt = time.Now().Add(-time.Minute)
		st.screenAskRev = revA
		st.screenAskVisual = visA
		st.screenAskSess = sessionA
		st.recRecordedEpisode = 1
		st.recRecordedSess = sessionA
		st.recRecordedRev = revA
		st.recRecordedVisual = visA
		st.recMu.Unlock()
		st.mu.Unlock()

		// B renders its distinct question, advancing OutputRevision.
		paintScreen(p, askB)
		p.ReplayHistory("")
		linesB, atB, revB, ok := agyScreenHasAskLines(p)
		if !ok || revB == revA {
			t.Fatalf("expected B redraw: ok=%v revA=%d revB=%d", ok, revA, revB)
		}
		// Scan runs BEFORE async SessionRecord updates (still reporting sessionA!).
		s.observeVisibleAgyAsk(1, p, linesB, atB, revB, sessionA)
		waitRecIdle(t, s, 1)

		// Now SessionRecord catches up to sessionB and scan observes the SAME screen!
		s.observeVisibleAgyAsk(1, p, linesB, time.Now(), revB, sessionB)
		waitRecIdle(t, s, 1)

		paintScreen(p, idleScreen)
		p.ReplayHistory("")
		if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
			t.Fatal("delayed SessionRecord=A scan consumed real B redraw and dropped B:33 (R11 P1-3)")
		}
	})

	// (3e) R11 P1-4: multi-select 33 recorded -> 34 appended -> partial redraw
	// showing spinner "⠋ Loading..." + Question 1/1 + checked options with
	// Navigate footer missing MUST NOT clear episode; returning footer keeps
	// episode/firstAt and rejects unrendered 34.
	t.Run("p1_4_spinner_partial_redraw_with_ask_fragments_keeps_episode", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sess := "daaaaaaa-6666-4777-8888-999999999914"
		t33 := time.Now().Add(-5 * time.Second)
		writeServerAgyTranscript(t, home, sess, []string{
			agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
				{"question": "対象を選択してください", "options": []string{"Web", "API"}, "is_multi_select": true},
			}),
		})
		s := newTestServer(t, "mail-r11-p1-4-spinner")
		s.mailCh = make(chan mailWrite, 4)
		s.mailInFlight = map[int64]bool{}
		s.jobInFlight = map[string]bool{}
		p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
		defer s.sup.KillAll()
		s.app.SetReported(1, "agy", "idle")

		multiFull := strings.Join([]string{
			"────────────────────────────────────────",
			"Question 1/1: 対象を選択してください",
			"",
			"> 1. [ ] Web",
			"  2. [ ] API",
			"",
			"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")
		paintScreen(p, multiFull)
		lines1, at1, rev1, ok := agyScreenHasAskLines(p)
		if !ok {
			t.Fatal("expected multi-select ask")
		}
		s.observeVisibleAgyAsk(1, p, lines1, at1, rev1, sess)
		waitRecIdle(t, s, 1)
		st := s.mailAgyState(1)
		st.recMu.Lock()
		epBefore := st.screenAskEpisode
		firstAtBefore := st.screenAskFirstAt
		st.recMu.Unlock()

		time.Sleep(15 * time.Millisecond)
		t34 := time.Now()
		writeServerAgyTranscript(t, home, sess, []string{
			agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
				{"question": "対象を選択してください", "options": []string{"Web", "API"}, "is_multi_select": true},
			}),
			`{"step_index":33,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
			agyTranscriptAskJSONAt(t, 34, t34, []map[string]any{
				{"question": "対象を選択してください", "options": []string{"Web", "API"}, "is_multi_select": true},
			}),
		})

		// Partial redraw: spinner + Question 1/1 + checked options, Navigate footer missing!
		spinnerPartial := strings.Join([]string{
			"⠋ Loading...",
			"Question 1/1: 対象を選択してください",
			"",
			"> 1. [✓] Web",
			"  2. [ ] API",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")
		paintScreen(p, spinnerPartial)
		if agyScreenLinesClearlyNonAsk(p.DetectionScreenLines()) {
			t.Fatal("spinner partial redraw with Question 1/1 + checked options classified as clearly non-ask (R11 P1-4)")
		}
		_, _, _, _, _ = s.agyMailBlockedOnLoop(1, p)

		// Footer returns -> MUST keep exact episode & firstAt and reject 34!
		paintScreen(p, multiFull)
		lines2, at2, rev2, ok := agyScreenHasAskLines(p)
		if !ok {
			t.Fatal("expected restored multi-select ask")
		}
		s.observeVisibleAgyAsk(1, p, lines2, at2, rev2, sess)
		waitRecIdle(t, s, 1)
		st.recMu.Lock()
		epAfter := st.screenAskEpisode
		firstAtAfter := st.screenAskFirstAt
		st.recMu.Unlock()
		if epAfter != epBefore || !firstAtAfter.Equal(firstAtBefore) {
			t.Fatalf("spinner partial redraw advanced episode/firstAt (R11 P1-4): ep %d->%d firstAt %v->%v", epBefore, epAfter, firstAtBefore, firstAtAfter)
		}

		paintScreen(p, idleScreen)
		p.ReplayHistory("")
		if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); !blocked {
			t.Fatal("unrendered multi-select step 34 was falsely released after spinner partial redraw (R11 P1-4)")
		}
		if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
			t.Fatalf("expected 0 PTY bytes, got %q err=%v", b, err)
		}
	})

	// (3f) R11 P1-5:
	//   (a) Normal screen opens Write-in where visible viewport holds ONLY
	//       "Your answer:" + input + "enter Submit · esc Back" + status while
	//       immediate scrollback history holds the continuous heading & options
	//       ending in "> 3. Write-in..." -> agyScreenAskSnapshot selects
	//       expandedLines so transcript matching succeeds and Esc opens delivery.
	//   (b) Contrast: an older turn's question sits in scrollback separated by
	//       another turn ("● Ran cmd" / prose) before the current options-less
	//       Write-in -> agySelectAskLines MUST NOT borrow the older question.
	t.Run("p1_5_writein_expanded_continuous_vs_unrelated_prior_turn", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sess := "daaaaaaa-7777-4888-8999-aaaaaaaaaa15"
		t33 := time.Now().Add(-5 * time.Second)
		writeServerAgyTranscript(t, home, sess, []string{
			agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
				{"question": "履歴連続Write-inの質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
		})

		s := newTestServer(t, "mail-r11-p1-5-writein")
		s.mailCh = make(chan mailWrite, 4)
		s.mailInFlight = map[int64]bool{}
		s.jobInFlight = map[string]bool{}
		// 5-row narrow viewport so options scroll directly into scrollback while
		// visible rows show ONLY "Your answer:" + 2 input lines + footer + status
		// (and 4-line idleScreen still fits cleanly after Esc).
		p, _ := spawnAgyMailTestPaneWithPresence(t, s, 5, home, sess)
		defer s.sup.KillAll()

		continuousWriteIn := strings.Join([]string{
			"Question",
			"────────────────────────────────────────",
			"Question 1/1: 履歴連続Write-inの質問",
			"",
			"  1. はい",
			"  2. いいえ",
			"> 3. Write-in...",
			"",
			"Your answer:",
			"テスト入力1行目",
			"テスト入力2行目",
			"enter Submit · esc Back",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")
		paintScreen(p, continuousWriteIn)
		askLines, screenLines, capAt, capRev, hasAsk := agyScreenAskSnapshot(p)
		if !hasAsk {
			t.Fatal("expected hasAsk=true for continuous narrow Write-in")
		}
		if agyLinesCanMatchTranscript(screenLines) {
			t.Fatalf("test setup expected options-less visible screenLines, got %q", screenLines)
		}
		if !agyLinesCanMatchTranscript(askLines) {
			t.Fatalf("agyScreenAskSnapshot failed to recover continuous expandedLines (R11 P1-5): %q", askLines)
		}
		s.observeVisibleAgyAsk(1, p, askLines, capAt, capRev, sess)
		waitRecIdle(t, s, 1)
		paintScreen(p, idleScreen)
		p.ReplayHistory("")
		if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
			t.Fatal("continuous narrow Write-in failed to record step 33 and open after Esc (R11 P1-5)")
		}

		// Contrast (b): older question separated by another turn MUST NOT be
		// borrowed — BOTH when split across scrollback AND when all lines fit
		// inside a tall visible screen (R12 P1-D).
		unrelatedExpanded := []string{
			"Question",
			"────────────────────────────────────────",
			"Question 1/1: 過去ターンの質問",
			"",
			"  1. 古い案A",
			"  2. 古い案B",
			"> 3. Write-in...",
			"",
			"Your answer:",
			"過去の回答",
			"● Ran git status",
			"別の出力行",
			"Your answer:",
			"今回の入力",
			"enter Submit · esc Back",
			"esc to cancel                         auto · Gemini Neon · high",
		}
		qOldTurn := session.AgyQuestion{
			StepIndex: 10,
			Index:     1,
			Total:     1,
			Question:  "過去ターンの質問",
			Options:   []string{"古い案A", "古い案B"},
		}
		unrelatedScreen := unrelatedExpanded[12:]
		selected, okSel := agySelectAskLines(unrelatedScreen, unrelatedExpanded)
		if !okSel {
			t.Fatal("expected mail blocking hasAsk=true on current Write-in")
		}
		if agyLinesCanMatchTranscript(selected) || agyVisibleScreenMatchesPendingLines(selected, []session.AgyQuestion{qOldTurn}) {
			t.Fatalf("agySelectAskLines borrowed unrelated prior turn's question across scrollback (R11 P1-5): %q", selected)
		}
		// Full-height tall screen containing ALL lines of unrelatedExpanded:
		selectedTall, okTall := agySelectAskLines(unrelatedExpanded, unrelatedExpanded)
		if !okTall {
			t.Fatal("expected mail blocking hasAsk=true on tall unrelated Write-in")
		}
		if agyLinesCanMatchTranscript(selectedTall) || agyVisibleScreenMatchesPendingLines(selectedTall, []session.AgyQuestion{qOldTurn}) {
			t.Fatalf("tall screen with unrelated prior Write-in borrowed older question (R12 P1-D): %q", selectedTall)
		}

		// Contrast (c) R12 P1-D: viewport clipped right at "> 3. Write-in..."
		// (0 regular options visible!) recovers options 1..2 + heading from
		// continuous expandedLines so a conflicting 2-option pending is REJECTED
		// and only the real matching pending is ACCEPTED; without history, 0
		// regular options must NEVER match an arbitrary 2-option pending.
		clippedWriteInExpanded := []string{
			"Question",
			"────────────────────────────────────────",
			"Question 1/1: 本物のWrite-in質問",
			"",
			"  1. 本物の案A",
			"  2. 本物の案B",
			"> 3. Write-in...",
			"",
			"Your answer:",
			"入力中",
			"enter Submit · esc Back",
			"esc to cancel                         auto · Gemini Neon · high",
		}
		clippedWriteInVisible := clippedWriteInExpanded[6:] // starts at "> 3. Write-in..." (0 regular options)
		qRealWI := session.AgyQuestion{
			StepIndex: 35,
			Index:     1,
			Total:     1,
			Question:  "本物のWrite-in質問",
			Options:   []string{"本物の案A", "本物の案B"},
		}
		qConflictWI := session.AgyQuestion{
			StepIndex: 36,
			Index:     1,
			Total:     1,
			Question:  "全く別の矛盾する質問",
			Options:   []string{"別の案X", "別の案Y"},
		}
		if agyLinesCanMatchTranscript(clippedWriteInVisible) {
			t.Fatal("clipped '> 3. Write-in...' with 0 regular options must NOT be standalone-matchable (R12 P1-D)")
		}
		if agyVisibleScreenMatchesPendingLines(clippedWriteInVisible, []session.AgyQuestion{qConflictWI}) {
			t.Fatal("clipped '> 3. Write-in...' with 0 regular options falsely matched conflicting 2-option pending (R12 P1-D)")
		}
		recoveredWI, okWI := agySelectAskLines(clippedWriteInVisible, clippedWriteInExpanded)
		if !okWI || !agyLinesCanMatchTranscript(recoveredWI) {
			t.Fatalf("agySelectAskLines failed to recover continuous expandedLines from clipped '> 3. Write-in...': ok=%v lines=%q", okWI, recoveredWI)
		}
		if agyVisibleScreenMatchesPendingLines(recoveredWI, []session.AgyQuestion{qConflictWI}) {
			t.Fatal("recovered clipped Write-in falsely matched conflicting 2-option pending (R12 P1-D)")
		}
		if !agyVisibleScreenMatchesPendingLines(recoveredWI, []session.AgyQuestion{qRealWI}) {
			t.Fatal("recovered clipped Write-in failed to match real pending question (R12 P1-D)")
		}

		// Contrast (d) R13 P1-4: viewport clipped at option 2 only ("  2. 本物の案B",
		// "> 3. Write-in...") MUST ALSO expand from continuous expandedLines so a
		// conflicting pending that shares option 2 ("本物の案B") but differs in
		// option 1 / heading is REJECTED and only the real pending is ACCEPTED.
		clippedOpt2Visible := clippedWriteInExpanded[5:] // starts at "  2. 本物の案B" (1 regular option!)
		qConflictShareOpt2 := session.AgyQuestion{
			StepIndex: 37,
			Index:     1,
			Total:     1,
			Question:  "全く別の質問（候補2だけ一致）",
			Options:   []string{"別の案1", "本物の案B"},
		}
		recoveredOpt2, okOpt2 := agySelectAskLines(clippedOpt2Visible, clippedWriteInExpanded)
		if !okOpt2 || !agyLinesCanMatchTranscript(recoveredOpt2) {
			t.Fatalf("agySelectAskLines failed to expand clipped option-2-only Write-in (R13 P1-4): ok=%v", okOpt2)
		}
		if agyVisibleScreenMatchesPendingLines(recoveredOpt2, []session.AgyQuestion{qConflictShareOpt2}) {
			t.Fatal("clipped option-2-only Write-in ignored continuous history and matched conflicting pending (R13 P1-4)")
		}
		if !agyVisibleScreenMatchesPendingLines(recoveredOpt2, []session.AgyQuestion{qRealWI}) {
			t.Fatal("clipped option-2-only Write-in failed to match real pending question (R13 P1-4)")
		}
	})

	// (3g) R12 P1-A: delayed SessionRecord (still A when B:33 is first read at
	// t1) MUST pin t1 in BOTH (1) same-episode A->B switch (via pendingVisual)
	// AND (2) new-episode after clear non-ask (via screenAskFirstAt), so:
	//   - B:33 alone records and opens after Esc (no drop!)
	//   - B:34 appended at t2 (t1 < t2 < t3) stays 0-byte blocked when
	//     SessionRecord catches up to B at t3!
	t.Run("p1_a_delayed_session_record_pins_firstAt_same_and_new_episode", func(t *testing.T) {
		askA := strings.Join([]string{
			"────────────────────────────────────────",
			"Question 1/1: 会話Aの設問",
			"",
			"> 1. A案",
			"  2. B案",
			"  3. Write-in...",
			"",
			"  ↑/↓ Navigate · enter Select · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")
		askB := strings.Join([]string{
			"────────────────────────────────────────",
			"Question 1/1: 会話Bの設問",
			"",
			"> 1. 採用",
			"  2. 却下",
			"  3. Write-in...",
			"",
			"  ↑/↓ Navigate · enter Select · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")

		// Sub-case (1): Same episode (A recorded, NO non-ask screen) -> B:33 at
		// t1 with lagged SessionRecord=A -> B:34 appended at t2 -> SessionRecord=B
		// at t3 -> B:34 MUST be rejected via pinned t1 (while B:33-only opens).
		for _, appendStep34 := range []bool{false, true} {
			t.Run(fmt.Sprintf("same_ep_step34_%v", appendStep34), func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "daaaaaaa-aaaa-4111-8111-111111111111"
				sessB := "daaaaaaa-bbbb-4222-8222-222222222222"
				t33 := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
						{"question": "会話Bの設問", "options": []string{"採用", "却下"}, "is_multi_select": false},
					}),
				})
				s := newTestServer(t, fmt.Sprintf("mail-r12-p1-a-same-%v", appendStep34))
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()

				paintScreen(p, askA)
				revA := p.OutputRevision()
				visA := agyAskVisualSignature(p.DetectionScreenLines())
				st := s.mailAgyState(1)
				st.mu.Lock()
				st.lastSessionID = sessA
				st.seenActiveKey = sessA + ":9"
				st.seenEpisode = 1
				st.recMu.Lock()
				st.screenAskActive = true
				st.screenAskEpisode = 1
				st.screenAskFirstAt = time.Now().Add(-time.Minute)
				st.screenAskRev = revA
				st.screenAskVisual = visA
				st.screenAskSess = sessA
				st.recRecordedEpisode = 1
				st.recRecordedSess = sessA
				st.recRecordedRev = revA
				st.recRecordedVisual = visA
				st.recMu.Unlock()
				st.mu.Unlock()

				// B:33 renders at t1 while SessionRecord is STILL sessA!
				paintScreen(p, askB)
				p.ReplayHistory("")
				linesB1, t1, revB, ok := agyScreenHasAskLines(p)
				if !ok || revB == revA {
					t.Fatal("expected B:33 redraw")
				}
				s.observeVisibleAgyAsk(1, p, linesB1, t1, revB, sessA)
				waitRecIdle(t, s, 1)

				if appendStep34 {
					time.Sleep(15 * time.Millisecond)
					t2 := time.Now()
					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
							{"question": "会話Bの設問", "options": []string{"採用", "却下"}, "is_multi_select": false},
						}),
						`{"step_index":33,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
						agyTranscriptAskJSONAt(t, 34, t2, []map[string]any{
							{"question": "会話Bの設問", "options": []string{"採用", "却下"}, "is_multi_select": false},
						}),
					})
				}

				// At t3 > t2, SessionRecord catches up to sessB on the SAME screen & rev.
				time.Sleep(15 * time.Millisecond)
				s.observeVisibleAgyAsk(1, p, linesB1, time.Now(), revB, sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				_, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false)
				if appendStep34 && !blocked {
					t.Fatal("same-episode lagged SessionRecord allowed unrendered B:34 at t3 (R12 P1-A)")
				}
				if !appendStep34 && blocked {
					t.Fatal("same-episode lagged SessionRecord failed to record B:33 alone (R12 P1-A)")
				}
				if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
					t.Fatalf("expected 0 PTY bytes, got %q err=%v", b, err)
				}
			})
		}

		// Sub-case (2): A recorded -> clear non-ask -> new episode starts at t1
		// with B:33 visible while SessionRecord is STILL sessA -> SessionRecord
		// catches up to sessB at t3 on the SAME screen & rev:
		//   - B:33 alone MUST be recorded & open after Esc (not stuck on A hint!)
		//   - B:34 appended at t2 (t1 < t2 < t3) MUST stay 0-byte blocked!
		for _, appendStep34 := range []bool{false, true} {
			t.Run(fmt.Sprintf("new_ep_step34_%v", appendStep34), func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "daaaaaaa-aaaa-4333-8333-333333333333"
				sessB := "daaaaaaa-bbbb-4444-8444-444444444444"
				t33 := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
						{"question": "会話Bの設問", "options": []string{"採用", "却下"}, "is_multi_select": false},
					}),
				})
				s := newTestServer(t, fmt.Sprintf("mail-r12-p1-a-new-%v", appendStep34))
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()

				// Episode 1 recorded for A -> clear non-ask!
				st := s.mailAgyState(1)
				st.mu.Lock()
				st.lastSessionID = sessA
				st.seenActiveKey = sessA + ":9"
				st.seenEpisode = 1
				st.recMu.Lock()
				st.screenAskActive = true
				st.screenAskEpisode = 1
				st.screenAskFirstAt = time.Now().Add(-time.Minute)
				st.screenAskSess = sessA
				st.recRecordedEpisode = 1
				st.recRecordedSess = sessA
				st.recMu.Unlock()
				st.mu.Unlock()
				s.noteAgyAskCleared(1)

				// New episode 2 starts at t1 with lagged SessionRecord=sessA.
				paintScreen(p, askB)
				p.ReplayHistory("")
				linesB1, t1, revB, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected B:33 ask lines")
				}
				s.observeVisibleAgyAsk(1, p, linesB1, t1, revB, sessA)
				waitRecIdle(t, s, 1)

				if appendStep34 {
					time.Sleep(15 * time.Millisecond)
					t2 := time.Now()
					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
							{"question": "会話Bの設問", "options": []string{"採用", "却下"}, "is_multi_select": false},
						}),
						`{"step_index":33,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
						agyTranscriptAskJSONAt(t, 34, t2, []map[string]any{
							{"question": "会話Bの設問", "options": []string{"採用", "却下"}, "is_multi_select": false},
						}),
					})
				}

				// SessionRecord catches up to sessB at t3 on the EXACT SAME screen & rev!
				time.Sleep(15 * time.Millisecond)
				s.observeVisibleAgyAsk(1, p, linesB1, time.Now(), revB, sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				_, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false)
				if appendStep34 && !blocked {
					t.Fatal("new-episode lagged SessionRecord allowed unrendered B:34 at t3 (R12 P1-A)")
				}
				if !appendStep34 && blocked {
					t.Fatal("new-episode lagged SessionRecord dropped B:33 on same screen/rev after B caught up (R12 P1-A)")
				}
				if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
					t.Fatalf("expected 0 PTY bytes, got %q err=%v", b, err)
				}
			})
		}
	})

	// (3h) R12 P1-B: opening Write-in on conversation A (typing text + changing
	// unrelated output above the question) produces the EXACT SAME visual
	// signature as A's choice list, so switching FD + SessionRecord to B with
	// identical wording without a new question redraw MUST stay 0-byte blocked.
	t.Run("p1_b_writein_open_and_upper_output_on_A_do_not_authorize_B", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sessA := "daaaaaaa-aaaa-4555-8555-555555555555"
		sessB := "daaaaaaa-bbbb-4666-8666-666666666666"
		t33 := time.Now().Add(-5 * time.Second)
		writeServerAgyTranscript(t, home, sessB, []string{
			agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
				{"question": "同文面の確認質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
		})

		s := newTestServer(t, "mail-r12-p1-b-writein-sig")
		s.mailCh = make(chan mailWrite, 4)
		s.mailInFlight = map[int64]bool{}
		s.jobInFlight = map[string]bool{}
		p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
		defer s.sup.KillAll()

		aListScreen := strings.Join([]string{
			"○ Thought for 2.1s (initial log line)",
			"Question",
			"────────────────────────────────────────",
			"Question 1/1: 同文面の確認質問",
			"",
			"> 1. はい",
			"  2. いいえ",
			"  3. Write-in...",
			"",
			"  ↑/↓ Navigate · enter Select · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")
		aWriteInScreen := strings.Join([]string{
			"○ Thought for 9.8s (changed unrelated upper output)",
			"● Ran git status",
			"Question",
			"────────────────────────────────────────",
			"Question 1/1: 同文面の確認質問",
			"",
			"  1. はい",
			"  2. いいえ",
			"> 3. Write-in...",
			"",
			"Your answer:",
			"会話Aで入力した任意テキスト",
			"enter Submit · esc Back",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")

		paintScreen(p, aListScreen)
		revA0 := p.OutputRevision()
		sigList := agyAskVisualSignature(p.DetectionScreenLines())
		if !sigList.valid() {
			t.Fatal("expected valid visual signature for A list")
		}
		st := s.mailAgyState(1)
		st.mu.Lock()
		st.lastSessionID = sessA
		st.seenActiveKey = sessA + ":9"
		st.seenEpisode = 1
		st.recMu.Lock()
		st.screenAskActive = true
		st.screenAskEpisode = 1
		st.screenAskFirstAt = time.Now().Add(-time.Minute)
		st.screenAskRev = revA0
		st.screenAskVisual = sigList
		st.screenAskSess = sessA
		st.recRecordedEpisode = 1
		st.recRecordedSess = sessA
		st.recRecordedRev = revA0
		st.recRecordedVisual = sigList
		st.recMu.Unlock()
		st.mu.Unlock()

		// A opens Write-in, types text, and upper unrelated output changes (rev advances!).
		paintScreen(p, aWriteInScreen)
		p.ReplayHistory("")
		linesAWI, atAWI, revAWI, ok := agyScreenHasAskLines(p)
		if !ok || revAWI == revA0 {
			t.Fatal("expected A Write-in redraw with new rev")
		}
		if sigWI := agyAskVisualSignature(linesAWI); agyVisualIsDistinct(sigList, sigWI) {
			t.Fatalf("A Write-in signature diverged from A choice list (R12 P1-B):\nlist=%+v\nedit=%+v", sigList, sigWI)
		}
		// Observed as A first, then FD + SessionRecord switch to B WITHOUT redraw:
		s.observeVisibleAgyAsk(1, p, linesAWI, atAWI, revAWI, sessA)
		waitRecIdle(t, s, 1)
		s.observeVisibleAgyAsk(1, p, linesAWI, time.Now(), revAWI, sessB)
		waitRecIdle(t, s, 1)

		paintScreen(p, idleScreen)
		p.ReplayHistory("")
		if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); !blocked {
			t.Fatal("A Write-in + upper output change falsely authorized B's unrendered pending (R12 P1-B)")
		}
		if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
			t.Fatalf("expected 0 PTY bytes, got %q err=%v", b, err)
		}
	})

	// (3j) R13 P1-1 & P1-3:
	//   (1) A list recorded -> A Write-in clips heading off top edge (options
	//       1..2 + "> 3. Write-in..." + input + footer only, alt-screen so no
	//       history) -> switch to B without new redraw -> 0-byte rejected!
	//   (2) A recorded, SessionRecord=A -> t1 B:33 full list -> t2 B:34 appended
	//       -> t3 B:33 heading-clipped Write-in read under A then B -> t1 MUST
	//       be preserved and B:34 rejected (0 bytes)!
	//   (3) >80-char multi-paragraph prompt with identical 1st paragraph and
	//       different 2nd paragraph (moved to Params.Body by presentQuestion):
	//       same-episode A -> B switch MUST detect distinct 2nd paragraph and
	//       record B!
	t.Run("p1_1_and_p1_3_clipped_writein_and_long_body_visual_prompt", func(t *testing.T) {
		t.Run("clipped_heading_writein_on_A_rejects_B", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "daaaaaaa-1111-4aaa-8111-111111111101"
			sessB := "daaaaaaa-2222-4bbb-8222-222222222202"
			t33 := time.Now().Add(-5 * time.Second)
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
					{"question": "同文面の確認質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
				}),
			})
			s := newTestServer(t, "mail-r13-p1-1-clip-a")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()

			paintScreen(p, askScreen)
			revA0 := p.OutputRevision()
			visA0 := agyAskVisualSignature(p.DetectionScreenLines())
			st := s.mailAgyState(1)
			st.mu.Lock()
			st.lastSessionID = sessA
			st.seenActiveKey = sessA + ":9"
			st.seenEpisode = 1
			st.recMu.Lock()
			st.screenAskActive = true
			st.screenAskEpisode = 1
			st.screenAskFirstAt = time.Now().Add(-time.Minute)
			st.screenAskRev = revA0
			st.screenAskVisual = visA0
			st.screenAskSess = sessA
			st.recRecordedEpisode = 1
			st.recRecordedSess = sessA
			st.recRecordedRev = revA0
			st.recRecordedVisual = visA0
			st.recMu.Unlock()
			st.mu.Unlock()

			// Heading scrolled completely off (alt-screen so scrollback cannot restore it),
			// leaving options 1..2 + "> 3. Write-in..." + Your answer + footer.
			clippedAWriteIn := "\x1b[?1049h" + strings.Join([]string{
				"  1. はい",
				"  2. いいえ",
				"> 3. Write-in...",
				"",
				"Your answer:",
				"入力中",
				"enter Submit · esc Back",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			paintScreen(p, clippedAWriteIn)
			p.ReplayHistory("")
			linesClip, atClip, revClip, ok := agyScreenHasAskLines(p)
			if !ok || revClip == revA0 {
				t.Fatal("expected clipped A Write-in redraw")
			}
			if agyVisualIsDistinct(visA0, agyAskVisualSignature(linesClip)) {
				t.Fatal("heading-clipped A Write-in falsely treated as distinct from A list (R13 P1-1)")
			}
			s.observeVisibleAgyAsk(1, p, linesClip, atClip, revClip, sessA)
			waitRecIdle(t, s, 1)
			s.observeVisibleAgyAsk(1, p, linesClip, time.Now(), revClip, sessB)
			waitRecIdle(t, s, 1)

			paintScreen(p, "\x1b[?1049l"+idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); !blocked {
				t.Fatal("heading-clipped A Write-in falsely authorized B's unrendered pending (R13 P1-1)")
			}
			if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("expected 0 PTY bytes, got %q err=%v", b, err)
			}

		})

		t.Run("clipped_B_writein_preserves_t1_and_rejects_step34", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "daaaaaaa-1111-4aaa-8111-111111111103"
			sessB := "daaaaaaa-2222-4bbb-8222-222222222204"
			t33 := time.Now().Add(-5 * time.Second)
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
					{"question": "会話Bの設問", "options": []string{"採用", "却下"}, "is_multi_select": false},
				}),
			})
			s := newTestServer(t, "mail-r13-p1-1-clip-b-t1")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()

			paintScreen(p, askScreen)
			revA0 := p.OutputRevision()
			visA0 := agyAskVisualSignature(p.DetectionScreenLines())
			st := s.mailAgyState(1)
			st.mu.Lock()
			st.lastSessionID = sessA
			st.seenActiveKey = sessA + ":9"
			st.seenEpisode = 1
			st.recMu.Lock()
			st.screenAskActive = true
			st.screenAskEpisode = 1
			st.screenAskFirstAt = time.Now().Add(-time.Minute)
			st.screenAskRev = revA0
			st.screenAskVisual = visA0
			st.screenAskSess = sessA
			st.recRecordedEpisode = 1
			st.recRecordedSess = sessA
			st.recRecordedRev = revA0
			st.recRecordedVisual = visA0
			st.recMu.Unlock()
			st.mu.Unlock()

			// t1: B:33 full list observed while SessionRecord is still A -> pins t1!
			bFull := strings.Join([]string{
				"────────────────────────────────────────",
				"Question 1/1: 会話Bの設問",
				"",
				"> 1. 採用",
				"  2. 却下",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			paintScreen(p, bFull)
			p.ReplayHistory("")
			linesBFull, t1, revB1, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected B:33 full list")
			}
			s.observeVisibleAgyAsk(1, p, linesBFull, t1, revB1, sessA)
			waitRecIdle(t, s, 1)

			// t2: identical-wording B:34 appended!
			time.Sleep(15 * time.Millisecond)
			t2 := time.Now()
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
					{"question": "会話Bの設問", "options": []string{"採用", "却下"}, "is_multi_select": false},
				}),
				`{"step_index":33,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
				agyTranscriptAskJSONAt(t, 34, t2, []map[string]any{
					{"question": "会話Bの設問", "options": []string{"採用", "却下"}, "is_multi_select": false},
				}),
			})

			// t3: B:33 heading-clipped Write-in read under lagged A AND then under B!
			time.Sleep(15 * time.Millisecond)
			bClippedWI := "\x1b[?1049h" + strings.Join([]string{
				"  1. 採用",
				"  2. 却下",
				"> 3. Write-in...",
				"",
				"Your answer:",
				"入力中",
				"enter Submit · esc Back",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			paintScreen(p, bClippedWI)
			p.ReplayHistory("")
			linesBClip, t3, revB2, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected B:33 clipped Write-in")
			}
			s.observeVisibleAgyAsk(1, p, linesBClip, t3, revB2, sessA)
			waitRecIdle(t, s, 1)
			s.observeVisibleAgyAsk(1, p, linesBClip, time.Now(), revB2, sessB)
			waitRecIdle(t, s, 1)

			paintScreen(p, "\x1b[?1049l"+idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); !blocked {
				t.Fatal("heading-clipped B:33 Write-in advanced t1 to t3 and falsely released B:34 (R13 P1-1)")
			}
			if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("expected 0 PTY bytes, got %q err=%v", b, err)
			}

		})

		t.Run("long_body_second_paragraph_diff_records_B", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "daaaaaaa-1111-4aaa-8111-111111111105"
			sessB := "daaaaaaa-2222-4bbb-8222-222222222206"
			t33 := time.Now().Add(-5 * time.Second)
			qBText := "変更を確認してください\n\nこの会話Bでは本番デプロイ前のデータベース移行スクリプトを最終確認しており、実行対象テーブルとバックアップ保持期間の両方を承認する必要があります。"
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
					{"question": qBText, "options": []string{"承認", "保留"}, "is_multi_select": false},
				}),
			})
			s := newTestServer(t, "mail-r13-p1-3-long-body")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, _ := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()

			longA := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 変更を確認してください",
				"",
				"この会話Aではステージング環境のキャッシュ再構築手順を確認しており、古いキャッシュの段階的な失効設定と監視アラート閾値を承認する必要があります。",
				"",
				"> 1. 承認",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			longB := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 変更を確認してください",
				"",
				"この会話Bでは本番デプロイ前のデータベース移行スクリプトを最終確認しており、実行対象テーブルとバックアップ保持期間の両方を承認する必要があります。",
				"",
				"> 1. 承認",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")

			paintScreen(p, longA)
			revA := p.OutputRevision()
			visA := agyAskVisualSignature(p.DetectionScreenLines())
			st := s.mailAgyState(1)
			st.mu.Lock()
			st.lastSessionID = sessA
			st.seenActiveKey = sessA + ":9"
			st.seenEpisode = 1
			st.recMu.Lock()
			st.screenAskActive = true
			st.screenAskEpisode = 1
			st.screenAskFirstAt = time.Now().Add(-time.Minute)
			st.screenAskRev = revA
			st.screenAskVisual = visA
			st.screenAskSess = sessA
			st.recRecordedEpisode = 1
			st.recRecordedSess = sessA
			st.recRecordedRev = revA
			st.recRecordedVisual = visA
			st.recMu.Unlock()
			st.mu.Unlock()

			paintScreen(p, longB)
			p.ReplayHistory("")
			linesB, atB, revB, ok := agyScreenHasAskLines(p)
			if !ok || revB == revA {
				t.Fatal("expected long B prompt redraw")
			}
			if !agyVisualIsDistinct(visA, agyAskVisualSignature(linesB)) {
				t.Fatal("long >80-char prompts with different 2nd paragraph treated as identical (R13 P1-3)")
			}
			s.observeVisibleAgyAsk(1, p, linesB, atB, revB, sessB)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
				t.Fatal("long multi-paragraph B prompt failed to record and open after Esc (R13 P1-3)")
			}
		})
	})

	// (3k) R13 P1-2:
	//   (1) While A's async recording in a new episode is paused inside
	//       agyRecordFDHook (uncommitted), B is queued with the EXACT SAME
	//       screen & rev (A's lingering frame) -> after A commits, B MUST be
	//       rejected at commit time, preserving A's recorded state (0 bytes).
	//   (2) Contrast: initial observation is live B with lagged hint A -> A's
	//       attempt fails (recRecordedSess stays "") -> queued B commits and
	//       opens after Esc.
	t.Run("p1_2_in_flight_A_commit_blocks_queued_stale_B_but_allows_lagged_B", func(t *testing.T) {
		t.Run("in_flight_A_commit_rejects_queued_stale_B", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "daaaaaaa-3333-4ccc-8333-333333333301"
			sessB := "daaaaaaa-4444-4ddd-8444-444444444402"
			t33 := time.Now().Add(-5 * time.Second)
			writeServerAgyTranscript(t, home, sessA, []string{
				agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
					{"question": "同文面の確認質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
				}),
			})
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
					{"question": "同文面の確認質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r13-p1-2-inflight-a")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
			defer s.sup.KillAll()

			paintScreen(p, askScreen)
			p.ReplayHistory("")
			linesA, atA, revA, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected ask lines")
			}

			// Pause A deterministically AFTER A resolves live FD = sessA (before
			// st.mu.Lock) so A is guaranteed to commit sessA:33 while B is queued
			// with identical lines & revA!
			st := s.mailAgyState(1)
			st.mu.Lock()
			afterFD := make(chan struct{}, 1)
			var callCount atomic.Int32
			s.agyRecordAfterFDHook = func() {
				if callCount.Add(1) == 1 {
					afterFD <- struct{}{}
				}
			}
			s.observeVisibleAgyAsk(1, p, linesA, atA, revA, sessA)
			<-afterFD

			// Switch live presence lock to sessB WITHOUT redrawing screen (same revA!).
			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
				st.mu.Unlock()
				t.Fatal(err)
			}
			// Queue B while A is still uncommitted (same lines, same revA).
			s.observeVisibleAgyAsk(1, p, linesA, time.Now(), revA, sessB)
			// Release st.mu: A commits sessA:33 first, then queued B runs and
			// MUST be rejected at commit time!
			st.mu.Unlock()
			waitRecIdle(t, s, 1)

			st.mu.Lock()
			gotKey := st.seenActiveKey
			st.mu.Unlock()
			if gotKey != sessA+":33" {
				t.Fatalf("queued stale B overwrote committed A (R13 P1-2): seenActiveKey=%q, want %q", gotKey, sessA+":33")
			}
			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); !blocked {
				t.Fatal("B's unrendered pending was falsely released by queued stale B after A committed (R13 P1-2)")
			}
			if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("expected 0 PTY bytes, got %q err=%v", b, err)
			}

		})

		t.Run("failed_lagged_A_allows_queued_live_B_to_commit", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "daaaaaaa-3333-4ccc-8333-333333333303"
			sessB := "daaaaaaa-4444-4ddd-8444-444444444404"
			t33 := time.Now().Add(-5 * time.Second)
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
					{"question": "同文面の確認質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r13-p1-2-lagged-b")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			// Live FD is ALREADY sessB from the start!
			p, _ := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()

			entered := make(chan struct{}, 1)
			release := make(chan struct{})
			var first atomic.Bool
			s.agyRecordFDHook = func() {
				if first.CompareAndSwap(false, true) {
					entered <- struct{}{}
					<-release
				}
			}
			paintScreen(p, askScreen)
			p.ReplayHistory("")
			linesB, atB, revB, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected ask lines")
			}
			// Initial observation carries lagged hint sessA (will fail against live sessB).
			s.observeVisibleAgyAsk(1, p, linesB, atB, revB, sessA)
			<-entered
			// Queue real sessB on the SAME screen & revB while lagged sessA is in flight.
			s.observeVisibleAgyAsk(1, p, linesB, time.Now(), revB, sessB)
			close(release)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
				t.Fatal("queued live B failed to commit after lagged A failed (R13 P1-2)")
			}
		})
	})

	// (3k) R14 P1-A: while A is paused in agyRecordAfterFDHook (uncommitted),
	// live FD switches to B and distinct B:33 renders at t1 (SessionRecord
	// still lags at A). When A commits, queued B:33 is dropped on ID mismatch
	// yet its t1 MUST be carried forward into pendingVisualFirstAt:
	//   - with B:34 appended at t2, re-reading B:33 at t3 under SessionRecord=B
	//     MUST reject B:34 (ErrMailInputActive + 0 PTY bytes);
	//   - contrast without B:34 MUST record B:33 and release after Esc.
	t.Run("r14_p1_a_inflight_A_carries_forward_queued_distinct_B_firstAt", func(t *testing.T) {
		for _, appendStep34 := range []bool{true, false} {
			name := "contrast_records_B33"
			if appendStep34 {
				name = "rejects_unrendered_B34"
			}
			t.Run(name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "dbbbbbbb-1111-4aaa-8111-111111111101"
				sessB := "dbbbbbbb-2222-4bbb-8222-222222222202"
				t0 := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, t0, []map[string]any{
						{"question": "会話Aの質問です", "options": []string{"A案1", "A案2"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
						{"question": "会話Bの別質問です", "options": []string{"B案1", "B案2"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r14-p1-a-"+name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 会話Aの質問です",
					"",
					"> 1. A案1",
					"  2. A案2",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenB := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 会話Bの別質問です",
					"",
					"> 1. B案1",
					"  2. B案2",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screenA)
				p.ReplayHistory("")
				linesA, atA, revA, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected ask lines for A")
				}

				st := s.mailAgyState(1)
				st.mu.Lock()
				afterFD := make(chan struct{}, 1)
				var calls atomic.Int32
				s.agyRecordAfterFDHook = func() {
					if calls.Add(1) == 1 {
						afterFD <- struct{}{}
					}
				}
				s.observeVisibleAgyAsk(1, p, linesA, atA, revA, sessA)
				<-afterFD

				// Switch live presence to B and paint distinct B:33 at t1 while
				// SessionRecord still lags at sessA and A has not committed yet.
				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					st.mu.Unlock()
					t.Fatal(err)
				}
				paintScreen(p, screenB)
				p.ReplayHistory("")
				linesB, t1, revB, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected ask lines for B")
				}
				s.observeVisibleAgyAsk(1, p, linesB, t1, revB, sessA)

				// Release A: A commits sessA:31, queued B:33 is dropped on ID
				// mismatch, and t1 MUST remain pinned in pendingVisualFirstAt.
				st.mu.Unlock()
				waitRecIdle(t, s, 1)

				if appendStep34 {
					time.Sleep(15 * time.Millisecond)
					t2 := time.Now()
					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
							{"question": "会話Bの別質問です", "options": []string{"B案1", "B案2"}, "is_multi_select": false},
						}),
						`{"step_index":33,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
						agyTranscriptAskJSONAt(t, 34, t2, []map[string]any{
							{"question": "会話Bの別質問です", "options": []string{"B案1", "B案2"}, "is_multi_select": false},
						}),
					})
				}

				// At t3 (> t2), SessionRecord catches up to sessB and re-reads B:33.
				time.Sleep(15 * time.Millisecond)
				t3 := time.Now()
				s.observeVisibleAgyAsk(1, p, linesB, t3, revB, sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if appendStep34 {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-b34\r"), msgID: 501}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("unrendered B:34 leaked after in-flight A commit (R14 P1-A): written=%v err=%v", written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("expected 0 PTY bytes for B:34, got %q err=%v", b, err)
					}
				} else {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatal("rendered B:33 contrast failed to record and release after Esc (R14 P1-A)")
					}
				}
			})
		}
	})

	// (3l) R14 P1-B & P1-C:
	//   (1) P1-B: ellipsis truncation on width resize ("本番データベースを更新" ->
	//       "本番データ…") MUST be treated as the same question (rejecting B
	//       without new redraw and preserving t1 for B:34);
	//   (2) P1-C(a): two full-header prompts ("実行しますか？" -> "本番で実行しますか？")
	//       MUST be distinct (never matched via HasSuffix) so B commits & opens;
	//   (3) P1-C(b): multi-select without Write-in expanding [甲, 乙] -> [甲, 乙, 丙]
	//       MUST be distinct via maxOptIdx so B commits & opens.
	t.Run("r14_p1_b_and_p1_c_ellipsis_full_header_and_multiselect_max_idx", func(t *testing.T) {
		t.Run("p1_b_ellipsis_resize_rejects_B_and_preserves_t1", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "dccccccc-1111-4aaa-8111-111111111101"
			sessB := "dccccccc-2222-4bbb-8222-222222222202"
			t0 := time.Now().Add(-5 * time.Second)
			writeServerAgyTranscript(t, home, sessA, []string{
				agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"本番データベースを更新", "保留"}, "is_multi_select": false},
				}),
			})
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"本番データベースを更新", "保留"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r14-p1-b")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			fullScreen := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. 本番データベースを更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			ellipsizedScreen := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. 本番データ…",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")

			paintScreen(p, fullScreen)
			p.ReplayHistory("")
			linesA, atA, revA, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected full ask lines")
			}
			s.observeVisibleAgyAsk(1, p, linesA, atA, revA, sessA)
			waitRecIdle(t, s, 1)

			// Resize causes option 1 to ellipsize on A, then switch FD/ID to B with no new draw.
			paintScreen(p, ellipsizedScreen)
			p.ReplayHistory("")
			linesEll, atEll, revEll, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected ellipsized ask lines")
			}
			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
				t.Fatal(err)
			}
			s.observeVisibleAgyAsk(1, p, linesEll, atEll, revEll, sessB)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-ellipsis\r"), msgID: 502}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
				t.Fatalf("ellipsized A option falsely authorized B (R14 P1-B): written=%v err=%v", written, werr)
			}
			if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("expected 0 PTY bytes, got %q err=%v", b, err)
			}

			// Also verify t1 preservation across ellipsis resize under lagged
			// SessionRecord=A: distinct B:33 observed at t1 -> B:34 appended at t2
			// -> B:33 ellipsized at t3 -> SessionRecord catches up to B -> B:34
			// MUST be rejected via pinned t1 (0 PTY bytes).
			s2 := newTestServer(t, "mail-r14-p1-b-t1")
			s2.mailCh = make(chan mailWrite, 4)
			s2.mailInFlight = map[int64]bool{}
			s2.jobInFlight = map[string]bool{}
			sessA2 := "dccccccc-1111-4aaa-8111-111111111111"
			sessB2 := "dccccccc-2222-4bbb-8222-222222222222"
			writeServerAgyTranscript(t, home, sessA2, []string{
				agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
					{"question": "会話Aの質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
				}),
			})
			writeServerAgyTranscript(t, home, sessB2, []string{
				agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"本番データベースを更新", "保留"}, "is_multi_select": false},
				}),
			})
			p2, capPath2 := spawnAgyMailTestPaneWithPresence(t, s2, 24, home, sessA2)
			defer s2.sup.KillAll()
			s2.sup.RestoreMailInputTimes(map[int]int64{1: 1})
			screenA2 := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 会話Aの質問",
				"",
				"> 1. はい",
				"  2. いいえ",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			paintScreen(p2, screenA2)
			p2.ReplayHistory("")
			lA2, atA2, revA2, ok := agyScreenHasAskLines(p2)
			if !ok {
				t.Fatal("expected screenA2")
			}
			s2.observeVisibleAgyAsk(1, p2, lA2, atA2, revA2, sessA2)
			waitRecIdle(t, s2, 1)

			// Switch live FD to B2; observe distinct B2:33 full list at t1 under lagged A2.
			if err := os.Rename(filepath.Join(presDir, sessA2+".lock"), filepath.Join(presDir, sessB2+".lock")); err != nil {
				t.Fatal(err)
			}
			paintScreen(p2, fullScreen)
			p2.ReplayHistory("")
			lB2, t1B2, revB2, ok := agyScreenHasAskLines(p2)
			if !ok {
				t.Fatal("expected fullScreen for B2")
			}
			s2.observeVisibleAgyAsk(1, p2, lB2, t1B2, revB2, sessA2)
			waitRecIdle(t, s2, 1)

			// Append B2:34 at t2 (> t1), then resize causes ellipsis at t3 under A2, then read under B2.
			time.Sleep(15 * time.Millisecond)
			t2B2 := time.Now()
			writeServerAgyTranscript(t, home, sessB2, []string{
				agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"本番データベースを更新", "保留"}, "is_multi_select": false},
				}),
				`{"step_index":33,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
				agyTranscriptAskJSONAt(t, 34, t2B2, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"本番データベースを更新", "保留"}, "is_multi_select": false},
				}),
			})
			time.Sleep(15 * time.Millisecond)
			paintScreen(p2, ellipsizedScreen)
			p2.ReplayHistory("")
			lEll2, t3B2, revEll2, ok := agyScreenHasAskLines(p2)
			if !ok {
				t.Fatal("expected ellipsizedScreen for B2")
			}
			s2.observeVisibleAgyAsk(1, p2, lEll2, t3B2, revEll2, sessA2)
			s2.observeVisibleAgyAsk(1, p2, lEll2, t3B2, revEll2, sessB2)
			waitRecIdle(t, s2, 1)

			paintScreen(p2, idleScreen)
			p2.ReplayHistory("")
			if written, werr := s2.deliverMailWrite(mailWrite{pane: 1, owner: p2, payload: []byte("must-hold-ellipsis-b34\r"), msgID: 503}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
				t.Fatalf("ellipsis resize lost pinned t1 and allowed B:34 (R14 P1-B): written=%v err=%v", written, werr)
			}
			if b, err := os.ReadFile(capPath2); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("expected 0 PTY bytes for B:34 after ellipsis resize, got %q err=%v", b, err)
			}
		})

		t.Run("p1_c_full_header_suffix_is_distinct_and_records_B", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "dccccccc-3333-4aaa-8333-333333333301"
			sessB := "dccccccc-4444-4bbb-8444-444444444402"
			t0 := time.Now().Add(-5 * time.Second)
			writeServerAgyTranscript(t, home, sessA, []string{
				agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
					{"question": "実行しますか？", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
				}),
			})
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
					{"question": "本番で実行しますか？", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r14-p1-c-header")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, _ := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
			defer s.sup.KillAll()

			screenA := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 実行しますか？",
				"",
				"> 1. はい",
				"  2. いいえ",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			screenB := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 本番で実行しますか？",
				"",
				"> 1. はい",
				"  2. いいえ",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			paintScreen(p, screenA)
			p.ReplayHistory("")
			linesA, atA, revA, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected ask lines A")
			}
			s.observeVisibleAgyAsk(1, p, linesA, atA, revA, sessA)
			waitRecIdle(t, s, 1)

			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
				t.Fatal(err)
			}
			paintScreen(p, screenB)
			p.ReplayHistory("")
			linesB, atB, revB, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected ask lines B")
			}
			s.observeVisibleAgyAsk(1, p, linesB, atB, revB, sessB)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
				t.Fatal("distinct full header '本番で実行しますか？' failed to record B and release after Esc (R14 P1-C)")
			}
		})

		t.Run("p1_c_multiselect_max_opt_idx_change_records_B", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "dccccccc-5555-4aaa-8555-555555555501"
			sessB := "dccccccc-6666-4bbb-8666-666666666602"
			t0 := time.Now().Add(-5 * time.Second)
			writeServerAgyTranscript(t, home, sessA, []string{
				agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
					{"question": "対象を選択", "options": []string{"甲", "乙"}, "is_multi_select": true},
				}),
			})
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
					{"question": "対象を選択", "options": []string{"甲", "乙", "丙"}, "is_multi_select": true},
				}),
			})

			s := newTestServer(t, "mail-r14-p1-c-multi")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, _ := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
			defer s.sup.KillAll()

			screenA := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 対象を選択",
				"",
				"> 1. [ ] 甲",
				"  2. [ ] 乙",
				"",
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			screenB := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 対象を選択",
				"",
				"> 1. [ ] 甲",
				"  2. [ ] 乙",
				"  3. [ ] 丙",
				"",
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			paintScreen(p, screenA)
			p.ReplayHistory("")
			linesA, atA, revA, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected multi-select lines A")
			}
			s.observeVisibleAgyAsk(1, p, linesA, atA, revA, sessA)
			waitRecIdle(t, s, 1)

			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
				t.Fatal(err)
			}
			paintScreen(p, screenB)
			p.ReplayHistory("")
			linesB, atB, revB, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected multi-select lines B")
			}
			s.observeVisibleAgyAsk(1, p, linesB, atB, revB, sessB)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
				t.Fatal("multi-select expanding [甲, 乙] -> [甲, 乙, 丙] failed to record B and release after Esc (R14 P1-C)")
			}
		})
	})

	// (3m) R14 P2-B: choice list without a full "Question X/Y:" header preceded
	// in history by an older turn's "Your answer:" + tool boundary + log line +
	// "  1. 案A" MUST anchor trimAgyLinesToOptionStart to the active choice
	// footer (ignoring the older "Your answer:") so mail and decision parsing
	// agree and recover options 1..2 without pulling "ログ出力" into the heading.
	t.Run("r14_p2_b_choice_list_ignores_older_your_answer_in_history", func(t *testing.T) {
		expanded := []string{
			"Your answer:",
			"過去の入力",
			"● Ran git status",
			"ログ出力",
			"  1. 案A",
			"> 2. 案B",
			"  3. Write-in...",
			"",
			"  ↑/↓ Navigate · enter Select · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}
		visible := expanded[5:]
		qReal := session.AgyQuestion{StepIndex: 60, Index: 1, Total: 1, Question: "本当の質問", Options: []string{"案A", "案B"}}
		qConflict := session.AgyQuestion{StepIndex: 61, Index: 1, Total: 1, Question: "別の質問", Options: []string{"別案1", "案B"}}

		sel, ok := agySelectAskLines(visible, expanded)
		if !ok || len(sel) == 0 || !strings.Contains(sel[0], "1. 案A") {
			t.Fatalf("agySelectAskLines failed to trim to option 1 past older Your answer: (R14 P2-B): ok=%v sel=%q", ok, sel)
		}
		if !agyVisibleScreenMatchesPendingLines(sel, []session.AgyQuestion{qReal}) {
			t.Fatalf("trimmed choice list failed to match real pending (R14 P2-B): sel=%q", sel)
		}
		if agyVisibleScreenMatchesPendingLines(sel, []session.AgyQuestion{qConflict}) {
			t.Fatalf("trimmed choice list falsely matched conflicting pending (R14 P2-B): sel=%q", sel)
		}

		// Decision parser MUST agree with mail selection on the exact same snapshot.
		gotPrompt := parseAgyPromptFromSnapshot(visible, visible, expanded)
		if gotPrompt == nil || !gotPrompt.AgyTranscriptOnly || len(gotPrompt.Params.Options) != 2 || gotPrompt.Params.Options[0].Label != "案A" {
			t.Fatalf("parseAgyPromptFromSnapshot disagreed with mail selection (R14 P2-B): %+v", gotPrompt)
		}
		if !matchAgyQuestion(gotPrompt, qReal) || matchAgyQuestion(gotPrompt, qConflict) {
			t.Fatalf("decision matching disagreed on trimmed choice list (R14 P2-B)")
		}
	})

	// (3n) R15 P1-1: while A is paused in agyRecordAfterFDHook, B:33 full list
	// (distinct heading, identical options) is observed at t1 under lagged
	// SessionRecord=A, followed BEFORE A commits by a heading-less Write-in
	// (clipped, identical options) -> strong signature & t1 MUST NOT be
	// degraded by the weaker clipped frame:
	//   - with B:34 appended at t2, re-reading B:33 full list at t3 under B
	//     MUST reject B:34 (ErrMailInputActive + 0 PTY bytes);
	//   - contrast without B:34 MUST record B:33 and release after Esc;
	//   - contrast with only lingering A frames MUST NOT record B.
	t.Run("r15_p1_1_reclip_before_A_commit_preserves_strong_B_signature_and_t1", func(t *testing.T) {
		for _, mode := range []string{"rejects_B34", "records_B33_only", "lingering_A_only_rejects_B"} {
			t.Run(mode, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "df111111-1111-4aaa-8111-111111111101"
				sessB := "df111111-2222-4bbb-8222-222222222202"
				t0 := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, t0, []map[string]any{
						{"question": "会話Aの完全設問です", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
						{"question": "会話Bの別設問です", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r15-p1-1-"+mode)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 会話Aの完全設問です",
					"",
					"> 1. はい",
					"  2. いいえ",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenB := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 会話Bの別設問です",
					"",
					"> 1. はい",
					"  2. いいえ",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				clippedWriteIn := strings.Join([]string{
					"  1. はい",
					"  2. いいえ",
					"> 3. Write-in...",
					"",
					"Your answer:",
					"入力中",
					"enter Submit · esc Back",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screenA)
				p.ReplayHistory("")
				linesA, atA, revA, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected ask lines A")
				}

				st := s.mailAgyState(1)
				st.mu.Lock()
				afterFD := make(chan struct{}, 1)
				var calls atomic.Int32
				s.agyRecordAfterFDHook = func() {
					if calls.Add(1) == 1 {
						afterFD <- struct{}{}
					}
				}
				s.observeVisibleAgyAsk(1, p, linesA, atA, revA, sessA)
				<-afterFD

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					st.mu.Unlock()
					t.Fatal(err)
				}

				if mode != "lingering_A_only_rejects_B" {
					// t1: distinct full B:33 list observed under lagged SessionRecord=A.
					paintScreen(p, screenB)
					p.ReplayHistory("")
					linesB, t1, revB, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected ask lines B")
					}
					s.observeVisibleAgyAsk(1, p, linesB, t1, revB, sessA)
				}
				// Before A commits, observe heading-less clipped Write-in (alt-screen so no history).
				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(clippedWriteIn, "\n", "\r\n")))
				})
				p.ReplayHistory("")
				linesClip, atClip, revClip, ok := agyScreenHasAskLines(p)
				if !ok {
					st.mu.Unlock()
					t.Fatal("expected clipped Write-in lines")
				}
				s.observeVisibleAgyAsk(1, p, linesClip, atClip, revClip, sessA)

				// Release A: A commits sessA:31; queued clipped frame drops on ID mismatch.
				st.mu.Unlock()
				waitRecIdle(t, s, 1)

				// Return to normal screen.
				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049l"))
				})

				if mode == "rejects_B34" {
					time.Sleep(15 * time.Millisecond)
					t2 := time.Now()
					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
							{"question": "会話Bの別設問です", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
						}),
						`{"step_index":33,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
						agyTranscriptAskJSONAt(t, 34, t2, []map[string]any{
							{"question": "会話Bの別設問です", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
						}),
					})
				}

				time.Sleep(15 * time.Millisecond)
				t3 := time.Now()
				if mode == "lingering_A_only_rejects_B" {
					// Re-read lingering heading-less clipped frame under SessionRecord=B.
					s.observeVisibleAgyAsk(1, p, linesClip, t3, revClip, sessB)
				} else {
					paintScreen(p, screenB)
					p.ReplayHistory("")
					linesB3, _, revB3, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected B full list at t3")
					}
					s.observeVisibleAgyAsk(1, p, linesB3, t3, revB3, sessB)
				}
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if mode == "records_B33_only" {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatal("rendered B:33 failed to record and release after Esc (R15 P1-1)")
					}
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r15-p1-1\r"), msgID: 601}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("mode=%s unexpectedly allowed delivery (R15 P1-1): written=%v err=%v", mode, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("mode=%s leaked PTY bytes: %q err=%v", mode, b, err)
					}
				}
			})
		}
	})

	// (3o) R15 P2-1: A starts at t0 and pauses in agyRecordAfterFDHook; B:33 is
	// created AFTER t0, live FD & SessionRecord both become B, and distinct B:33
	// is queued at t1 (> CreatedAt(B:33) > t0). When A commits, queued B:33 runs
	// WITHOUT any re-read of B:
	//   - B:33 MUST use carried-forward t1 (not A's earlier t0) and commit so
	//     Esc releases delivery;
	//   - B:34 appended AFTER t1 MUST still be rejected (0 PTY bytes).
	t.Run("r15_p2_1_queued_known_B_uses_carried_t1_without_reread", func(t *testing.T) {
		for _, appendStep34 := range []bool{false, true} {
			name := "records_B33_without_reread"
			if appendStep34 {
				name = "rejects_B34_after_t1"
			}
			t.Run(name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "df222222-1111-4aaa-8111-111111111101"
				sessB := "df222222-2222-4bbb-8222-222222222202"
				tA := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
						{"question": "先行会話Aの質問", "options": []string{"A1", "A2"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r15-p2-1-"+name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 先行会話Aの質問",
					"",
					"> 1. A1",
					"  2. A2",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenB := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 後続会話Bの新規質問",
					"",
					"> 1. B1",
					"  2. B2",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screenA)
				p.ReplayHistory("")
				linesA, t0, revA, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected ask lines A")
				}

				st := s.mailAgyState(1)
				st.mu.Lock()
				afterFD := make(chan struct{}, 1)
				var calls atomic.Int32
				s.agyRecordAfterFDHook = func() {
					if calls.Add(1) == 1 {
						afterFD <- struct{}{}
					}
				}
				s.observeVisibleAgyAsk(1, p, linesA, t0, revA, sessA)
				<-afterFD

				// Create B:33 strictly AFTER t0, switch live FD & SessionRecord to B,
				// and observe distinct B:33 at t1 (> tB33 > t0).
				time.Sleep(15 * time.Millisecond)
				tB33 := time.Now()
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, tB33, []map[string]any{
						{"question": "後続会話Bの新規質問", "options": []string{"B1", "B2"}, "is_multi_select": false},
					}),
				})
				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					st.mu.Unlock()
					t.Fatal(err)
				}
				time.Sleep(15 * time.Millisecond)
				paintScreen(p, screenB)
				p.ReplayHistory("")
				linesB, t1, revB, ok := agyScreenHasAskLines(p)
				if !ok {
					st.mu.Unlock()
					t.Fatal("expected ask lines B")
				}
				// Queue B with capturedSess=sessB directly while A is still uncommitted.
				s.observeVisibleAgyAsk(1, p, linesB, t1, revB, sessB)

				if appendStep34 {
					time.Sleep(15 * time.Millisecond)
					tB34 := time.Now()
					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, 33, tB33, []map[string]any{
							{"question": "後続会話Bの新規質問", "options": []string{"B1", "B2"}, "is_multi_select": false},
						}),
						`{"step_index":33,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
						agyTranscriptAskJSONAt(t, 34, tB34, []map[string]any{
							{"question": "後続会話Bの新規質問", "options": []string{"B1", "B2"}, "is_multi_select": false},
						}),
					})
				}

				// Release A: NO further observeVisibleAgyAsk call for B!
				st.mu.Unlock()
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if !appendStep34 {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatal("queued known-B B:33 was falsely rejected using A's earlier t0 (R15 P2-1)")
					}
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r15-p2-1-b34\r"), msgID: 602}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("B:34 created after t1 leaked delivery (R15 P2-1): written=%v err=%v", written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("expected 0 PTY bytes for B:34, got %q err=%v", b, err)
					}
				}
			})
		}
	})

	// (3p) R15 P1-5 & P2-2:
	//   (1) P1-5: option 1 with a column-0 wrapped continuation line ("補足")
	//       AND indented continuation line ("    詳細説明") MUST both keep
	//       option 1 intact in agySelectAskLines and parseAgyPromptFromSnapshot,
	//       rejecting a conflicting option 1;
	//   (2) P2-2: a prior "  1. 過去の候補" separated by a BLANK line MUST NOT
	//       be treated as contiguous (allowing decision creation and Esc release),
	//       contrasted with a directly adjacent unparseable option 1 (no blank line)
	//       which fails closed.
	t.Run("r15_p1_5_and_p2_2_continuation_lines_and_blank_line_boundary", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			contLine string
			opt1Text string
		}{
			{name: "col0_continuation", contLine: "補足", opt1Text: "案A 補足"},
			{name: "indented_continuation", contLine: "    詳細説明", opt1Text: "案A 詳細説明"},
		} {
			// R16 P2-1: test BOTH visible cut boundaries — expanded[2:] (visible
			// starts on "> 2. 保留") AND expanded[1:] (visible starts on the wrapped
			// continuation line "補足" / "    詳細説明"), with and without full header.
			for _, cut := range []struct {
				label  string
				offset int
			}{
				{label: "visible_starts_at_opt2", offset: 2},
				{label: "visible_starts_at_continuation", offset: 1},
			} {
				t.Run(tc.name+"_"+cut.label, func(t *testing.T) {
					expanded := []string{
						"  1. 案A",
						tc.contLine,
						"> 2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}
					visible := expanded[cut.offset:]
					qReal := session.AgyQuestion{StepIndex: 65, Index: 1, Total: 1, Question: "本当の質問", Options: []string{tc.opt1Text, "保留"}}
					qConflict := session.AgyQuestion{StepIndex: 66, Index: 1, Total: 1, Question: "矛盾する質問", Options: []string{"別案", "保留"}}

					sel, ok := agySelectAskLines(visible, expanded)
					if !ok || len(sel) == 0 || !strings.Contains(sel[0], "1. 案A") {
						t.Fatalf("agySelectAskLines dropped option 1 across %s/%s (R15 P1-5 / R16 P2-1): ok=%v sel=%q", tc.name, cut.label, ok, sel)
					}
					if !agyVisibleScreenMatchesPendingLines(sel, []session.AgyQuestion{qReal}) {
						t.Fatalf("mail selection failed to match real pending (%s/%s): sel=%q", tc.name, cut.label, sel)
					}
					if agyVisibleScreenMatchesPendingLines(sel, []session.AgyQuestion{qConflict}) {
						t.Fatalf("mail selection falsely matched conflicting option 1 (%s/%s): sel=%q", tc.name, cut.label, sel)
					}

					gotPrompt := parseAgyPromptFromSnapshot(visible, visible, expanded)
					if gotPrompt == nil || !gotPrompt.AgyTranscriptOnly || gotPrompt.Cursor != 1 || len(gotPrompt.Params.Options) != 2 || screenprompt.NormalizeAgyExactText(gotPrompt.Params.Options[0].Label) != screenprompt.NormalizeAgyExactText(tc.opt1Text) {
						t.Fatalf("parseAgyPromptFromSnapshot disagreed (%s/%s): %+v", tc.name, cut.label, gotPrompt)
					}
					if !matchAgyQuestion(gotPrompt, qReal) || matchAgyQuestion(gotPrompt, qConflict) {
						t.Fatalf("decision matching disagreed (%s/%s)", tc.name, cut.label)
					}

					// With full header in history above option 1 as well:
					expandedWithHeader := append([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 本当の質問",
						"",
					}, expanded...)
					gotHeader := parseAgyPromptFromSnapshot(visible, visible, expandedWithHeader)
					if gotHeader == nil || !gotHeader.AgyTranscriptOnly || gotHeader.Cursor != 1 || len(gotHeader.Params.Options) != 2 {
						t.Fatalf("parseAgyPromptFromSnapshot with header disagreed (%s/%s): %+v", tc.name, cut.label, gotHeader)
					}
					if !matchAgyQuestion(gotHeader, qReal) || matchAgyQuestion(gotHeader, qConflict) {
						t.Fatalf("header decision matching disagreed (%s/%s)", tc.name, cut.label)
					}

					// History-only cursor (no cursor in visible rows) MUST still keep Cursor == -1.
					histCursorOnly := append([]string(nil), expanded...)
					histCursorOnly[0] = "> 1. 案A"
					histCursorOnly[2] = "  2. 保留"
					visNoCursor := histCursorOnly[cut.offset:]
					gotOffscreen := parseAgyPromptFromSnapshot(visNoCursor, visNoCursor, histCursorOnly)
					if gotOffscreen != nil && gotOffscreen.Cursor != -1 {
						t.Fatalf("history-only cursor leaked into visible cursor (%s/%s): cursor=%d", tc.name, cut.label, gotOffscreen.Cursor)
					}
				})
			}
		}

		t.Run("p2_2_blank_line_separates_old_option1_from_visible_option2", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "df333333-1111-4aaa-8111-111111111101"
			t0 := time.Now().Add(-5 * time.Second)
			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSONAt(t, 67, t0, []map[string]any{
					{"question": "正しい質問", "options": []string{"現在の候補1", "保留"}, "is_multi_select": false},
				}),
			})

			expandedBlank := []string{
				"  1. 過去の候補",
				"",
				"> 2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			visible := expandedBlank[2:]
			qReal := session.AgyQuestion{StepIndex: 67, Index: 1, Total: 1, Question: "正しい質問", Options: []string{"現在の候補1", "保留"}}

			gotPrompt := parseAgyPromptFromSnapshot(visible, visible, expandedBlank)
			if gotPrompt == nil || !gotPrompt.AgyTranscriptOnly || len(gotPrompt.Params.Options) != 1 || gotPrompt.Params.Options[0].ID != "2" {
				t.Fatalf("blank-line-separated old option 1 falsely rejected valid visible option 2 (R15 P2-2): %+v", gotPrompt)
			}
			if !matchAgyQuestion(gotPrompt, qReal) {
				t.Fatal("valid visible option 2 failed transcript match after blank line (R15 P2-2)")
			}
			sel, ok := agySelectAskLines(visible, expandedBlank)
			if !ok || !agyVisibleScreenMatchesPendingLines(sel, []session.AgyQuestion{qReal}) {
				t.Fatalf("mail selection falsely rejected valid visible option 2 after blank line (R15 P2-2): ok=%v sel=%q", ok, sel)
			}

			// R16 supplement: end-to-end real pane verification that blank-line-separated
			// old option 1 in scrollback STILL creates a decision and releases after Esc.
			s, p, _ := screenAgyTerminalWithPresence(t, 120, 5, home, sess)
			s.app.Do(func() {
				s.app.SetReported(1, "agy", "blocked")
				s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sess, Source: "observed:file"})
			})
			paintScreen(p, strings.Join(expandedBlank, "\n"))
			p.ReplayHistory("")
			store, err := s.db()
			if err != nil {
				t.Fatal(err)
			}
			var decID string
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				scanScreen(s)
				all, err := store.Decisions("pending")
				if err != nil {
					t.Fatal(err)
				}
				if len(all) == 1 {
					decID = all[0].DecisionID
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if decID == "" {
				t.Fatal("blank-line-separated old option 1 prevented decision creation (R16 P2-2)")
			}
			waitRecIdle(t, s, 1)
			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
				t.Fatal("blank-line-separated old option 1 stayed blocked after Esc (R16 P2-2)")
			}

			// Contrast: directly adjacent unparseable option 1 (NO blank line) MUST fail closed.
			adjacentBroken := []string{
				"  1. [ ] 壊れた候補1",
				"> 2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			if gotBroken := parseAgyPromptFromSnapshot(adjacentBroken[1:], adjacentBroken[1:], adjacentBroken); gotBroken != nil {
				t.Fatalf("directly adjacent broken option 1 (no blank line) should fail closed: %+v", gotBroken)
			}
		})
	})

	// (3q) R16 P1-1: after A has ALREADY committed, B:33 is observed directly at
	// t1 (pinning screenAskSessFirstAt = t1). Initial read pauses while B:34 is
	// appended at t2 (> t1) and is rejected; re-scanning the SAME B:33 screen at
	// t3 (> t2) MUST NOT advance firstAt to t3 -> B:34 stays unrecorded and real
	// mail delivery writes 0 bytes (contrast: B:33 alone succeeds & releases).
	t.Run("r16_p1_1_rescan_after_A_commit_never_advances_pinned_B_firstAt", func(t *testing.T) {
		for _, appendStep34 := range []bool{true, false} {
			name := "contrast_B33_only_releases"
			if appendStep34 {
				name = "rejects_B34_on_t3_rescan"
			}
			t.Run(name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "df444444-1111-4aaa-8111-111111111101"
				sessB := "df444444-2222-4bbb-8222-222222222202"
				t0 := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, t0, []map[string]any{
						{"question": "確定済み会話Aの質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
						{"question": "後続会話Bの質問です", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r16-p1-1-"+name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 確定済み会話Aの質問",
					"",
					"> 1. はい",
					"  2. いいえ",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenB := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 後続会話Bの質問です",
					"",
					"> 1. はい",
					"  2. いいえ",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				// 1. Commit A completely (pendingVisual is empty).
				paintScreen(p, screenA)
				p.ReplayHistory("")
				linesA, atA, revA, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected ask lines A")
				}
				s.observeVisibleAgyAsk(1, p, linesA, atA, revA, sessA)
				waitRecIdle(t, s, 1)

				// 2. Switch live & stored session directly to B, draw B:33 at t1,
				//    and pause B's first record before reading transcript.
				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				paintScreen(p, screenB)
				p.ReplayHistory("")
				linesB, t1, revB, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected ask lines B")
				}
				enteredB := make(chan struct{}, 1)
				releaseB := make(chan struct{})
				var bCalls atomic.Int32
				s.agyRecordAfterFDHook = func() {
					if bCalls.Add(1) == 1 {
						enteredB <- struct{}{}
						<-releaseB
					}
				}
				s.observeVisibleAgyAsk(1, p, linesB, t1, revB, sessB)
				<-enteredB

				if appendStep34 {
					// Append B:34 at t2 (> t1) before B's first read runs -> first attempt rejects!
					time.Sleep(15 * time.Millisecond)
					t2 := time.Now()
					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
							{"question": "後続会話Bの質問です", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
						}),
						`{"step_index":33,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
						agyTranscriptAskJSONAt(t, 34, t2, []map[string]any{
							{"question": "後続会話Bの質問です", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
						}),
					})
				}
				close(releaseB)
				waitRecIdle(t, s, 1)

				// 3. Re-scan the EXACT SAME B:33 screen at t3 (> t2): pinned t1 MUST NOT advance to t3!
				time.Sleep(15 * time.Millisecond)
				t3 := time.Now()
				s.observeVisibleAgyAsk(1, p, linesB, t3, revB, sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if appendStep34 {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r16-p1-1\r"), msgID: 701}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("t3 rescan advanced pinned B firstAt and leaked B:34 (R16 P1-1): written=%v err=%v", written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("expected 0 PTY bytes for B:34, got %q err=%v", b, err)
					}
				} else {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatal("B:33 contrast failed to record and release after Esc (R16 P1-1)")
					}
				}
			})
		}
	})

	// (3r) R16 P1-2: while A is paused in agyRecordAfterFDHook and live & stored
	// session are B (latest step "本番に反映しますか？"), t1 observes a distinct
	// full list followed before A commits by a heading-less clipped Write-in:
	//   - when the strong full list is "検証環境に反映しますか？" (contradicting
	//     B's transcript "本番に反映しますか？"), recording MUST be rejected
	//     (0 PTY bytes);
	//   - contrast when the strong full list matches "本番に反映しますか？"
	//     MUST commit and release after Esc.
	t.Run("r16_p1_2_strong_visual_source_lines_must_match_recorded_step", func(t *testing.T) {
		for _, matchingHeading := range []bool{false, true} {
			name := "contradicting_strong_heading_rejected"
			if matchingHeading {
				name = "matching_strong_heading_releases"
			}
			t.Run(name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "df555555-1111-4aaa-8111-111111111101"
				sessB := "df555555-2222-4bbb-8222-222222222202"
				t0 := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, t0, []map[string]any{
						{"question": "会話Aの質問です", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
						{"question": "本番に反映しますか？", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r16-p1-2-"+name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 会話Aの質問です",
					"",
					"> 1. はい",
					"  2. いいえ",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				strongHeading := "検証環境に反映しますか？"
				if matchingHeading {
					strongHeading = "本番に反映しますか？"
				}
				screenBFull := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: " + strongHeading,
					"",
					"> 1. はい",
					"  2. いいえ",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				clippedWriteIn := strings.Join([]string{
					"  1. はい",
					"  2. いいえ",
					"> 3. Write-in...",
					"",
					"Your answer:",
					"入力中",
					"enter Submit · esc Back",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screenA)
				p.ReplayHistory("")
				linesA, atA, revA, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected ask lines A")
				}

				st := s.mailAgyState(1)
				st.mu.Lock()
				afterFD := make(chan struct{}, 1)
				var calls atomic.Int32
				s.agyRecordAfterFDHook = func() {
					if calls.Add(1) == 1 {
						afterFD <- struct{}{}
					}
				}
				s.observeVisibleAgyAsk(1, p, linesA, atA, revA, sessA)
				<-afterFD

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					st.mu.Unlock()
					t.Fatal(err)
				}
				// t1: observe strong full list under stored=B & live=B.
				paintScreen(p, screenBFull)
				p.ReplayHistory("")
				linesFull, t1, revFull, ok := agyScreenHasAskLines(p)
				if !ok {
					st.mu.Unlock()
					t.Fatal("expected screenBFull")
				}
				s.observeVisibleAgyAsk(1, p, linesFull, t1, revFull, sessB)

				// Before A commits, observe heading-less clipped Write-in (alt-screen).
				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(clippedWriteIn, "\n", "\r\n")))
				})
				p.ReplayHistory("")
				linesClip, atClip, revClip, ok := agyScreenHasAskLines(p)
				if !ok {
					st.mu.Unlock()
					t.Fatal("expected clippedWriteIn")
				}
				s.observeVisibleAgyAsk(1, p, linesClip, atClip, revClip, sessB)

				st.mu.Unlock()
				waitRecIdle(t, s, 1)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049l"))
				})
				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if matchingHeading {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatal("matching strong heading + clipped Write-in failed to release after Esc (R16 P1-2)")
					}
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r16-p1-2\r"), msgID: 702}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("contradicting strong heading '検証環境' recorded step '本番' (R16 P1-2): written=%v err=%v", written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("expected 0 PTY bytes for contradicting strong heading, got %q err=%v", b, err)
					}
				}
			})
		}
	})

	// (3s) R17 P1-E: A has distinct options ("続行"/"中止") so B's clipped
	// Write-in ("はい"/"いいえ") is still visually distinct from A on re-scan!
	// While A is paused, B ("はい"/"いいえ") observes full list ("検証環境")
	// then heading-less Write-in while live step 33 is "本番":
	//   - A releases -> 1st B attempt rejected due to contradicting strong heading;
	//   - BEFORE idle, re-scan the EXACT SAME heading-less Write-in ->
	//     pendingStrongLines MUST persist across queue drain so re-scan ALSO
	//     rejects "本番" (B:33 unrecorded + real mail delivery 0 PTY bytes)!
	//   - Contrast: when full list matches "本番", delivery releases after Esc.
	t.Run("r17_p1_e_rescan_of_clipped_writein_retains_contradicting_strong_lines", func(t *testing.T) {
		for _, matchingHeading := range []bool{false, true} {
			name := "contradicting_rescan_stays_blocked"
			if matchingHeading {
				name = "matching_rescan_releases"
			}
			t.Run(name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "df666666-1111-4aaa-8111-111111111101"
				sessB := "df666666-2222-4bbb-8222-222222222202"
				t0 := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, t0, []map[string]any{
						{"question": "会話Aの確認", "options": []string{"続行", "中止"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
						{"question": "本番に反映しますか？", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r17-p1-e-"+name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 会話Aの確認",
					"",
					"> 1. 続行",
					"  2. 中止",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				strongHeading := "検証環境に反映しますか？"
				if matchingHeading {
					strongHeading = "本番に反映しますか？"
				}
				screenBFull := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: " + strongHeading,
					"",
					"> 1. はい",
					"  2. いいえ",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				clippedWriteIn := strings.Join([]string{
					"  1. はい",
					"  2. いいえ",
					"> 3. Write-in...",
					"",
					"Your answer:",
					"入力中",
					"enter Submit · esc Back",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screenA)
				p.ReplayHistory("")
				linesA, atA, revA, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected ask lines A")
				}

				st := s.mailAgyState(1)
				st.mu.Lock()
				afterFD := make(chan struct{}, 1)
				var calls atomic.Int32
				s.agyRecordAfterFDHook = func() {
					if calls.Add(1) == 1 {
						afterFD <- struct{}{}
					}
				}
				s.observeVisibleAgyAsk(1, p, linesA, atA, revA, sessA)
				<-afterFD

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					st.mu.Unlock()
					t.Fatal(err)
				}
				paintScreen(p, screenBFull)
				p.ReplayHistory("")
				linesFull, t1, revFull, ok := agyScreenHasAskLines(p)
				if !ok {
					st.mu.Unlock()
					t.Fatal("expected screenBFull")
				}
				s.observeVisibleAgyAsk(1, p, linesFull, t1, revFull, sessB)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(clippedWriteIn, "\n", "\r\n")))
				})
				p.ReplayHistory("")
				linesClip, atClip, revClip, ok := agyScreenHasAskLines(p)
				if !ok {
					st.mu.Unlock()
					t.Fatal("expected clippedWriteIn")
				}
				s.observeVisibleAgyAsk(1, p, linesClip, atClip, revClip, sessB)

				// Release A -> first B attempt drains queue and rejects contradicting heading.
				st.mu.Unlock()
				waitRecIdle(t, s, 1)

				// Re-scan the EXACT SAME heading-less Write-in BEFORE returning to idle!
				s.observeVisibleAgyAsk(1, p, linesClip, time.Now(), revClip, sessB)
				waitRecIdle(t, s, 1)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049l"))
				})
				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if matchingHeading {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatal("matching strong heading failed to release after re-scan (R17 P1-E)")
					}
				} else {
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey == sessB+":33" {
						t.Fatalf("re-scan of clipped Write-in forgot contradicting strong lines and recorded %q (R17 P1-E)", gotKey)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r17-p1-e\r"), msgID: 703}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("re-scan of clipped Write-in leaked delivery (R17 P1-E): written=%v err=%v", written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("expected 0 PTY bytes on R17 P1-E re-scan, got %q err=%v", b, err)
					}
				}
			})
		}
	})

	// (3t) R18 P1-2: unified episode-level strong observation retention works
	// BOTH (1) with NO prior committed conversation A (first full list rejected
	// on heading mismatch -> later heading-less Write-in re-scan), AND (2) after
	// A committed when B transitions from headerless body-present ("検証環境")
	// to body-less Write-in. Both MUST keep B:33 unrecorded and 0 PTY bytes;
	// matching body contrast MUST release after Esc.
	t.Run("r18_p1_2_strong_observation_retained_without_prior_A_and_body_to_bodyless", func(t *testing.T) {
		for _, tc := range []struct {
			name            string
			withPriorA      bool
			headerlessBodyB bool
			matchingBody    bool
		}{
			{name: "no_prior_A_contradicting_stays_blocked", withPriorA: false, headerlessBodyB: false, matchingBody: false},
			{name: "no_prior_A_matching_releases", withPriorA: false, headerlessBodyB: false, matchingBody: true},
			{name: "prior_A_headerless_body_contradicting_stays_blocked", withPriorA: true, headerlessBodyB: true, matchingBody: false},
			{name: "prior_A_headerless_body_matching_releases", withPriorA: true, headerlessBodyB: true, matchingBody: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "df777777-1111-4aaa-8111-111111111101"
				sessB := "df777777-2222-4bbb-8222-222222222202"
				t0 := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, t0, []map[string]any{
						{"question": "会話Aの確認", "options": []string{"続行", "中止"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
						{"question": "本番に反映しますか？", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
					}),
				})

				initSess := sessB
				if tc.withPriorA {
					initSess = sessA
				}
				s := newTestServer(t, "mail-r18-p1-2-"+tc.name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, initSess)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				bodyText := "検証環境に反映しますか？"
				if tc.matchingBody {
					bodyText = "本番に反映しますか？"
				}
				var screenB string
				if tc.headerlessBodyB {
					// Headerless ("Question X/Y:" absent) yet body text present.
					screenB = strings.Join([]string{
						bodyText,
						"",
						"> 1. はい",
						"  2. いいえ",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")
				} else {
					screenB = strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: " + bodyText,
						"",
						"> 1. はい",
						"  2. いいえ",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")
				}
				clippedWriteIn := strings.Join([]string{
					"  1. はい",
					"  2. いいえ",
					"> 3. Write-in...",
					"",
					"Your answer:",
					"入力中",
					"enter Submit · esc Back",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				if tc.withPriorA {
					screenA := strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 会話Aの確認",
						"",
						"> 1. 続行",
						"  2. 中止",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")
					paintScreen(p, screenA)
					p.ReplayHistory("")
					lA, atA, revA, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected screenA")
					}
					s.observeVisibleAgyAsk(1, p, lA, atA, revA, sessA)
					waitRecIdle(t, s, 1)

					presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
					if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
				}

				// 1. Observe screenB (with body text) and let async recording finish.
				paintScreen(p, screenB)
				p.ReplayHistory("")
				lB, atB, revB, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenB")
				}
				s.observeVisibleAgyAsk(1, p, lB, atB, revB, sessB)
				waitRecIdle(t, s, 1)

				// 2. Switch to body-less clipped Write-in (alt-screen) and re-scan.
				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(clippedWriteIn, "\n", "\r\n")))
				})
				p.ReplayHistory("")
				lClip, atClip, revClip, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected clippedWriteIn")
				}
				s.observeVisibleAgyAsk(1, p, lClip, atClip, revClip, sessB)
				waitRecIdle(t, s, 1)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049l"))
				})
				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.matchingBody {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s matching body failed to release after Esc (R18 P1-2)", tc.name)
					}
				} else {
					st := s.mailAgyState(1)
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey == sessB+":33" {
						t.Fatalf("%s recorded B:33 despite earlier contradicting body (R18 P1-2)", tc.name)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r18-p1-2\r"), msgID: 710}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s leaked mail delivery (R18 P1-2): written=%v err=%v", tc.name, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s leaked PTY bytes: %q err=%v", tc.name, b, err)
					}
				}
			})
		}
	})

	// (3h-r19a) R19 P1-A: without prior conversation A, when initial screen shows
	// headerless "検証環境に反映しますか？" (all options, rejected against B:33
	// "本番に反映しますか？") and a later same-episode Write-in re-scan retains ONLY
	// the common suffix "反映しますか？" (still non-empty body), the longer
	// contradicting body MUST remain stronger and BOTH snapshots MUST agree on the
	// same question — keeping seenActiveKey empty and blocking mail (0 bytes).
	// Contrast: initial "本番に反映しますか？" -> "反映しますか？" records & releases.
	t.Run("r19_p1_a_common_suffix_rescan_never_overrides_longer_contradicting_body", func(t *testing.T) {
		for _, matchingInitial := range []bool{false, true} {
			name := "contradicting_stays_blocked"
			if matchingInitial {
				name = "matching_releases"
			}
			t.Run(name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessB := "df888888-2222-4bbb-8222-222222222202"
				t0 := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
						{"question": "本番に反映しますか？", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r19-p1-a-"+name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				initialBody := "検証環境に反映しますか？"
				if matchingInitial {
					initialBody = "本番に反映しますか？"
				}
				initialScreen := strings.Join([]string{
					initialBody,
					"",
					"> 1. はい",
					"  2. いいえ",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				suffixWriteIn := strings.Join([]string{
					"反映しますか？",
					"",
					"  1. はい",
					"  2. いいえ",
					"> 3. Write-in...",
					"",
					"Your answer:",
					"入力中",
					"enter Submit · esc Back",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, initialScreen)
				p.ReplayHistory("")
				l1, at1, rev1, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected initialScreen")
				}
				s.observeVisibleAgyAsk(1, p, l1, at1, rev1, sessB)
				waitRecIdle(t, s, 1)

				st := s.mailAgyState(1)
				if !matchingInitial {
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey != "" {
						t.Fatalf("contradicting initial screen unexpectedly recorded seenActiveKey=%q (R19 P1-A)", gotKey)
					}
				}

				// Same-episode re-scan with only the common suffix "反映しますか？" (no history).
				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(suffixWriteIn, "\n", "\r\n")))
				})
				p.ReplayHistory("")
				l2, at2, rev2, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected suffixWriteIn")
				}
				s.observeVisibleAgyAsk(1, p, l2, at2, rev2, sessB)
				waitRecIdle(t, s, 1)

				if !matchingInitial {
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey != "" {
						t.Fatalf("common-suffix re-scan recorded seenActiveKey=%q despite earlier contradicting body (R19 P1-A)", gotKey)
					}
				}

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049l"))
				})
				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if matchingInitial {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("matching initial -> common-suffix Write-in failed to release after Esc (R19 P1-A)")
					}
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r19-p1-a\r"), msgID: 711}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("leaked mail delivery after common-suffix re-scan (R19 P1-A): written=%v err=%v", written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("leaked PTY bytes after common-suffix re-scan: %q err=%v", b, err)
					}
				}
			})
		}
	})

	// (3h-r19b) R19 P1-B: pausing conversation A's async record in agyRecordAfterFDHook,
	// clearing to idle (noteAgyAskCleared), switching to conversation B (new episode)
	// with contradicting full list ("検証環境" vs B:33 "本番"), then resuming A MUST:
	//   - keep rapid-Esc A's seenActiveKey recorded;
	//   - NEVER clear newer episode B's retained strong pending observation;
	//   - reject B's later body-less Write-in re-scan (B:33 stays unrecorded, 0 bytes).
	t.Run("r19_p1_b_prior_episode_A_completion_never_clears_newer_episode_B_pending", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sessA := "df999999-1111-4aaa-8111-111111111101"
		sessB := "df999999-2222-4bbb-8222-222222222202"
		t0 := time.Now().Add(-5 * time.Second)
		writeServerAgyTranscript(t, home, sessA, []string{
			agyTranscriptAskJSONAt(t, 31, t0, []map[string]any{
				{"question": "会話Aの確認", "options": []string{"続行", "中止"}, "is_multi_select": false},
			}),
		})
		writeServerAgyTranscript(t, home, sessB, []string{
			agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
				{"question": "本番に反映しますか？", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
		})

		s := newTestServer(t, "mail-r19-p1-b")
		s.mailCh = make(chan mailWrite, 4)
		s.mailInFlight = map[int64]bool{}
		s.jobInFlight = map[string]bool{}
		p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
		defer s.sup.KillAll()
		s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

		screenA := strings.Join([]string{
			"Question",
			"────────────────────────────────────────",
			"Question 1/1: 会話Aの確認",
			"",
			"> 1. 続行",
			"  2. 中止",
			"  3. Write-in...",
			"",
			"  ↑/↓ Navigate · enter Select · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")
		screenB := strings.Join([]string{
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
		clippedWriteInB := strings.Join([]string{
			"  1. はい",
			"  2. いいえ",
			"> 3. Write-in...",
			"",
			"Your answer:",
			"入力中",
			"enter Submit · esc Back",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")

		// 1. Pause A's worker right after live FD resolution.
		aEntered := make(chan struct{})
		aRelease := make(chan struct{})
		var aOnce sync.Once
		s.agyRecordAfterFDHook = func() {
			aOnce.Do(func() {
				close(aEntered)
				<-aRelease
			})
		}

		paintScreen(p, screenA)
		p.ReplayHistory("")
		lA, atA, revA, ok := agyScreenHasAskLines(p)
		if !ok {
			t.Fatal("expected screenA")
		}
		s.observeVisibleAgyAsk(1, p, lA, atA, revA, sessA)
		select {
		case <-aEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for A to enter agyRecordAfterFDHook")
		}

		// 2. Clear to unambiguous idle (ending episode A) and switch to B (new episode B).
		paintScreen(p, idleScreen)
		p.ReplayHistory("")
		s.noteAgyAskCleared(1)

		presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
		if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
			t.Fatal(err)
		}
		paintScreen(p, screenB)
		p.ReplayHistory("")
		lB, atB, revB, ok := agyScreenHasAskLines(p)
		if !ok {
			t.Fatal("expected screenB")
		}
		s.observeVisibleAgyAsk(1, p, lB, atB, revB, sessB)

		// 3. Resume A and let both A (completes) and queued B (rejected on heading) finish.
		close(aRelease)
		waitRecIdle(t, s, 1)

		st := s.mailAgyState(1)
		st.mu.Lock()
		gotKeyAfterAB := st.seenActiveKey
		st.mu.Unlock()
		if gotKeyAfterAB != sessA+":31" {
			t.Fatalf("rapid-Esc A recording was not preserved (or B wrongly recorded): seenActiveKey=%q (R19 P1-B)", gotKeyAfterAB)
		}
		st.recMu.Lock()
		epB := st.screenAskEpisode
		pendEp := st.pending.episode
		pendLines := len(st.pending.lines)
		st.recMu.Unlock()
		if pendEp != epB || pendLines == 0 {
			t.Fatalf("episode A completion cleared newer episode B pending observation (R19 P1-B): epB=%d pendEp=%d pendLines=%d", epB, pendEp, pendLines)
		}

		// 4. Re-scan B as body-less Write-in (alt-screen, no history): MUST still reject B:33.
		p.WithEmu(func(e *vt.Emulator) {
			_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(clippedWriteInB, "\n", "\r\n")))
		})
		p.ReplayHistory("")
		lClip, atClip, revClip, ok := agyScreenHasAskLines(p)
		if !ok {
			t.Fatal("expected clippedWriteInB")
		}
		s.observeVisibleAgyAsk(1, p, lClip, atClip, revClip, sessB)
		waitRecIdle(t, s, 1)

		st.mu.Lock()
		gotKeyAfterRescan := st.seenActiveKey
		st.mu.Unlock()
		if gotKeyAfterRescan == sessB+":33" {
			t.Fatalf("B:33 was recorded after body-less Write-in re-scan because episode B pending lines were lost (R19 P1-B)")
		}

		p.WithEmu(func(e *vt.Emulator) {
			_, _ = e.Write([]byte("\x1b[?1049l"))
		})
		paintScreen(p, idleScreen)
		p.ReplayHistory("")

		if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r19-p1-b\r"), msgID: 712}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
			t.Fatalf("leaked mail delivery for B:33 after episode A late completion (R19 P1-B): written=%v err=%v", written, werr)
		}
		if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
			t.Fatalf("leaked PTY bytes for B:33 (R19 P1-B): %q err=%v", b, err)
		}
	})

	// (3h-r20p1) R20 P1: when an initial observation has a shorter body
	// ("対象の確認") with a specific contradicting option ("更新先を検証環境にする")
	// and a later same-episode re-scan gains a longer body ("更新対象の確認") while
	// ellipsizing option 1 ("更新先を…"), NEITHER subsumes the other — BOTH
	// constraints MUST be retained across repeated re-scans so B:33 ("更新先を本番環境にする")
	// stays unrecorded and mail is rejected with 0 PTY bytes.
	// Contrast: initial option "更新先を本番環境にする" releases after Esc.
	t.Run("r20_p1_cross_degraded_body_and_ellipsized_option_retains_both_constraints", func(t *testing.T) {
		for _, matchingInitial := range []bool{false, true} {
			name := "contradicting_stays_blocked"
			if matchingInitial {
				name = "matching_releases"
			}
			t.Run(name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessB := "dfaaaaaa-2222-4bbb-8222-222222222202"
				t0 := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"更新先を本番環境にする", "保留"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r20-p1-"+name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				initOpt1 := "更新先を検証環境にする"
				if matchingInitial {
					initOpt1 = "更新先を本番環境にする"
				}
				initialScreen := strings.Join([]string{
					"対象の確認",
					"",
					"> 1. " + initOpt1,
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				crossRescan := strings.Join([]string{
					"更新対象の確認",
					"",
					"> 1. 更新先を…",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, initialScreen)
				p.ReplayHistory("")
				l1, at1, rev1, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected initialScreen")
				}
				s.observeVisibleAgyAsk(1, p, l1, at1, rev1, sessB)
				waitRecIdle(t, s, 1)

				st := s.mailAgyState(1)
				if !matchingInitial {
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey != "" {
						t.Fatalf("contradicting initial screen recorded seenActiveKey=%q (R20 P1)", gotKey)
					}
				}

				// Re-scan twice with longer body + ellipsized option 1 (no history).
				for i := 0; i < 2; i++ {
					p.WithEmu(func(e *vt.Emulator) {
						_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(crossRescan, "\n", "\r\n")))
					})
					p.ReplayHistory("")
					l2, at2, rev2, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatalf("rescan %d: expected crossRescan", i)
					}
					s.observeVisibleAgyAsk(1, p, l2, at2, rev2, sessB)
					waitRecIdle(t, s, 1)
					if !matchingInitial {
						st.mu.Lock()
						gotKey := st.seenActiveKey
						st.mu.Unlock()
						if gotKey != "" {
							t.Fatalf("rescan %d: cross-degraded screen recorded seenActiveKey=%q despite initial contradicting option (R20 P1)", i, gotKey)
						}
					}
				}

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049l"))
				})
				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if matchingInitial {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("matching initial -> ellipsized rescan failed to release after Esc (R20 P1)")
					}
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r20-p1\r"), msgID: 713}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("leaked mail delivery after cross-degraded rescan (R20 P1): written=%v err=%v", written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("leaked PTY bytes after cross-degraded rescan: %q err=%v", b, err)
					}
				}
			})
		}
	})

	// (3h-r20p23) R20 P2-3: multi-select line wrapping joins CJK rows without
	// synthetic ASCII space, joins English word wraps with a single ASCII space,
	// and rejects same-row double ASCII space or full-width space mismatches.
	t.Run("r20_p2_3_multiselect_cjk_and_english_wrap_preserves_internal_spaces", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			question    string
			options     []string
			screen      string
			wantRelease bool
		}{
			{
				name:     "cjk_wrapped_option_and_heading_releases",
				question: "本番環境に反映しますか？",
				options:  []string{"ログを残す", "本番環境に反映する"},
				screen: strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 本番環境に",
					"反映しますか？",
					"",
					"> 1. [ ] ログを残す",
					"  2. [ ] 本番環境に",
					"    反映する",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"),
				wantRelease: true,
			},
			{
				name:     "english_wrapped_option_and_heading_releases",
				question: "Deploy to production now?",
				options:  []string{"Keep logs", "Apply changes safely"},
				screen: strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: Deploy to",
					"production now?",
					"",
					"> 1. [ ] Keep logs",
					"  2. [ ] Apply changes",
					"    safely",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"),
				wantRelease: true,
			},
			{
				name:     "same_row_double_ascii_space_rejected",
				question: "出力形式を選んでください",
				options:  []string{"ログを残す", "ファイル名を『A B』にする"},
				screen: strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 出力形式を選んでください",
					"",
					"> 1. [ ] ログを残す",
					"  2. [ ] ファイル名を『A  B』にする",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"),
				wantRelease: false,
			},
			{
				name:     "same_row_fullwidth_space_rejected",
				question: "確認 A B を実行しますか",
				options:  []string{"ログを残す", "本番環境に反映する"},
				screen: strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 確認 A\u3000B を実行しますか",
					"",
					"> 1. [ ] ログを残す",
					"  2. [ ] 本番環境に反映する",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"),
				wantRelease: false,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sess := "dfbbbbbb-2222-4bbb-8222-222222222202"
				t0 := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sess, []string{
					agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
						{"question": tc.question, "options": tc.options, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r20-p2-3-"+tc.name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				paintScreen(p, tc.screen)
				p.ReplayHistory("")
				lines, at, rev, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatalf("%s: expected multi-select ask lines", tc.name)
				}
				s.observeVisibleAgyAsk(1, p, lines, at, rev, sess)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: multi-select wrap failed to record/release after Esc (R20 P2-3)", tc.name)
					}
				} else {
					st := s.mailAgyState(1)
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey != "" {
						t.Fatalf("%s: space mismatch unexpectedly recorded seenActiveKey=%q (R20 P2-3)", tc.name, gotKey)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r20-p2-3\r"), msgID: 714}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: leaked mail delivery on space mismatch (R20 P2-3): written=%v err=%v", tc.name, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", tc.name, b, err)
					}
				}
			})
		}
	})

	// (3h-r21a) R21 P1-A: an ellipsized weaker body ("対象の確認…") enforces a
	// PREFIX constraint; a later ellipsized body ("更新対象の確認…") whose suffix
	// happens to equal weaker MUST NOT subsume weaker (B:33 "更新対象の確認ですか？"
	// stays unrecorded, 0 bytes). Contrast: "更新…" -> "更新対象の確認…" validly
	// subsumes the shorter prefix and releases after Esc.
	t.Run("r21_p1_a_ellipsized_body_never_subsumed_by_suffix", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			firstBody   string
			wantRelease bool
		}{
			{name: "contradicting_prefix_stays_blocked", firstBody: "対象の確認…", wantRelease: false},
			{name: "matching_prefix_subsumes_and_releases", firstBody: "更新…", wantRelease: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessB := "dfcccccc-2222-4bbb-8222-222222222202"
				t0 := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
						{"question": "更新対象の確認ですか？", "options": []string{"はい", "保留"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r21-p1-a-"+tc.name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screen1 := strings.Join([]string{
					tc.firstBody,
					"",
					"> 1. はい",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screen2 := strings.Join([]string{
					"更新対象の確認…",
					"",
					"> 1. はい",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screen1)
				p.ReplayHistory("")
				l1, at1, rev1, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screen1")
				}
				s.observeVisibleAgyAsk(1, p, l1, at1, rev1, sessB)
				waitRecIdle(t, s, 1)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(screen2, "\n", "\r\n")))
				})
				p.ReplayHistory("")
				l2, at2, rev2, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screen2")
				}
				s.observeVisibleAgyAsk(1, p, l2, at2, rev2, sessB)
				waitRecIdle(t, s, 1)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049l"))
				})
				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: matching prefix subsumption failed to release after Esc (R21 P1-A)", tc.name)
					}
				} else {
					st := s.mailAgyState(1)
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey != "" {
						t.Fatalf("%s: ellipsized suffix falsely subsumed contradicting prefix: seenActiveKey=%q (R21 P1-A)", tc.name, gotKey)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r21-p1-a\r"), msgID: 715}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: leaked mail delivery (R21 P1-A): written=%v err=%v", tc.name, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", tc.name, b, err)
					}
				}
			})
		}
	})

	// (3h-r21b) R21 P1-B: exceeding maxAgyPendingConstraints (4) with a 5th
	// non-subsumed contradicting observation sets overflowed=true so a 6th
	// weaker observation fails closed (unrecorded, 0 PTY bytes), while a new
	// episode after unambiguous idle clears overflowed and records normally.
	t.Run("r21_p1_b_constraint_overflow_fails_closed_until_next_episode", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sessA := "dfdddddd-1111-4aaa-8111-111111111101"
		sessB := "dfdddddd-2222-4bbb-8222-222222222202"
		t0 := time.Now().Add(-5 * time.Second)
		writeServerAgyTranscript(t, home, sessB, []string{
			agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
				{"question": "更新対象を確認してください", "options": []string{"更新先を次の本番環境にする", "保留して後で再確認"}, "is_multi_select": false},
			}),
		})

		s := newTestServer(t, "mail-r21-p1-b")
		s.mailCh = make(chan mailWrite, 4)
		s.mailInFlight = map[int64]bool{}
		s.jobInFlight = map[string]bool{}
		p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
		defer s.sup.KillAll()
		s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

		makeScreen := func(opt1, opt2 string) string {
			return strings.Join([]string{
				"更新対象を確認してください",
				"",
				"> 1. " + opt1,
				"  2. " + opt2,
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
		}

		steps := []struct {
			opt1, opt2 string
			sessHint   string
		}{
			{"更新…", "保留して後で再確認", sessA},
			{"更新先…", "保留して後で…", sessA},
			{"更新先を…", "保留して…", sessA},
			{"更新先を次の…", "保留…", sessA},
			{"更新先を次の検証環境にする", "保…", sessB},
			{"更新…", "保…", sessB},
		}
		for i, step := range steps {
			p.WithEmu(func(e *vt.Emulator) {
				_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(makeScreen(step.opt1, step.opt2), "\n", "\r\n")))
			})
			p.ReplayHistory("")
			lines, at, rev, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatalf("step %d: expected ask lines", i+1)
			}
			s.observeVisibleAgyAsk(1, p, lines, at, rev, step.sessHint)
			waitRecIdle(t, s, 1)
		}

		st := s.mailAgyState(1)
		st.mu.Lock()
		gotKey := st.seenActiveKey
		st.mu.Unlock()
		if gotKey != "" {
			t.Fatalf("overflowed episode recorded seenActiveKey=%q on 6th observation (R21 P1-B)", gotKey)
		}

		p.WithEmu(func(e *vt.Emulator) {
			_, _ = e.Write([]byte("\x1b[?1049l"))
		})
		paintScreen(p, idleScreen)
		p.ReplayHistory("")
		if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r21-p1-b\r"), msgID: 716}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
			t.Fatalf("leaked mail delivery after constraint overflow (R21 P1-B): written=%v err=%v", written, werr)
		}
		if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
			t.Fatalf("leaked PTY bytes after constraint overflow: %q err=%v", b, err)
		}

		// Contrast: after unambiguous non-ask clearing into a new episode,
		// overflowed is reset and a matching screen records & releases normally.
		s.noteAgyAskCleared(1)
		paintScreen(p, makeScreen("更新先を次の本番環境にする", "保留して後で再確認"))
		p.ReplayHistory("")
		lines, at, rev, ok := agyScreenHasAskLines(p)
		if !ok {
			t.Fatal("expected matching screen in next episode")
		}
		s.observeVisibleAgyAsk(1, p, lines, at, rev, sessB)
		waitRecIdle(t, s, 1)

		paintScreen(p, idleScreen)
		p.ReplayHistory("")
		if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
			t.Fatal("next episode after idle failed to clear overflowed and release matching screen (R21 P1-B)")
		}
	})

	// (3h-r21c) R21 P1-C: if a new compatible constraint arrives for the same
	// episode while the worker is reading the transcript off recMu
	// (agyRecordBeforeReadHook), commit MUST abort without clearing st.pending
	// so the follow-up observation re-verifies with the full constraint set.
	t.Run("r21_p1_c_in_flight_transcript_read_aborts_on_concurrent_constraint", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			secondOpt1  string
			wantRelease bool
		}{
			{name: "contradicting_concurrent_stays_blocked", secondOpt1: "更新先を検証環境にする", wantRelease: false},
			{name: "matching_concurrent_releases", secondOpt1: "更新先を本番環境にする", wantRelease: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessB := "dfeeeeee-2222-4bbb-8222-222222222202"
				t0 := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"更新先を本番環境にする", "保留"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r21-p1-c-"+tc.name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screen1 := strings.Join([]string{
					"更新対象の確認",
					"",
					"> 1. 更新先を…",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screen2 := strings.Join([]string{
					"更新対象の確認",
					"",
					"> 1. " + tc.secondOpt1,
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordBeforeReadHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}

				paintScreen(p, screen1)
				p.ReplayHistory("")
				l1, at1, rev1, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screen1")
				}
				s.observeVisibleAgyAsk(1, p, l1, at1, rev1, sessB)
				select {
				case <-entered:
				case <-time.After(3 * time.Second):
					t.Fatal("timed out waiting for agyRecordBeforeReadHook")
				}

				// While worker 1 holds st.mu off recMu, inject compatible screen2.
				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(screen2, "\n", "\r\n")))
				})
				p.ReplayHistory("")
				l2, at2, rev2, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screen2")
				}
				s.observeVisibleAgyAsk(1, p, l2, at2, rev2, sessB)

				close(release)
				waitRecIdle(t, s, 1)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049l"))
				})
				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: concurrent matching constraint failed to record & release (R21 P1-C)", tc.name)
					}
				} else {
					st := s.mailAgyState(1)
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey != "" {
						t.Fatalf("%s: in-flight read committed seenActiveKey=%q despite concurrent contradicting constraint (R21 P1-C)", tc.name, gotKey)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r21-p1-c\r"), msgID: 717}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: leaked mail delivery (R21 P1-C): written=%v err=%v", tc.name, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", tc.name, b, err)
					}
				}
			})
		}
	})

	// (3h-r22p1a) R22 P1①:
	//   1. Single-choice headerless: B:33 "本番の更新対象の確認…" -> initial "更新…" ->
	//      2nd "更新対象の確認…" MUST NOT subsume initial (unrecorded, 0 bytes).
	//   2. Multi-select headerless->full: B:33 "更新対象の確認" -> initial headerless
	//      "更新…" -> 2nd "Question 1/1: 更新対象の確認" MUST NOT subsume initial (0 bytes).
	//   3. Contrast (independent subsumption check): single-choice full-header
	//      "Question 1/1: 更新…" (with lagged session hint A so 1st does not record) ->
	//      2nd full-header "Question 1/1: 更新対象の確認…" (with live session B) records & releases.
	t.Run("r22_p1_1_strict_ellipsis_subsumption_single_and_multiselect", func(t *testing.T) {
		t.Run("single_headerless_suffix_ellipsis_stays_blocked", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessB := "e0111111-2222-4bbb-8222-222222222202"
			t0 := time.Now().Add(-5 * time.Second)
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
					{"question": "本番の更新対象の確認…", "options": []string{"はい", "保留"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r22-p1-1-single")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screen1 := strings.Join([]string{
				"更新…",
				"",
				"> 1. はい",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			screen2 := strings.Join([]string{
				"更新対象の確認…",
				"",
				"> 1. はい",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")

			paintScreen(p, screen1)
			p.ReplayHistory("")
			l1, at1, rev1, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screen1")
			}
			s.observeVisibleAgyAsk(1, p, l1, at1, rev1, sessB)
			waitRecIdle(t, s, 1)

			p.WithEmu(func(e *vt.Emulator) {
				_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(screen2, "\n", "\r\n")))
			})
			p.ReplayHistory("")
			l2, at2, rev2, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screen2")
			}
			s.observeVisibleAgyAsk(1, p, l2, at2, rev2, sessB)
			waitRecIdle(t, s, 1)

			p.WithEmu(func(e *vt.Emulator) {
				_, _ = e.Write([]byte("\x1b[?1049l"))
			})
			paintScreen(p, idleScreen)
			p.ReplayHistory("")

			st := s.mailAgyState(1)
			st.mu.Lock()
			gotKey := st.seenActiveKey
			st.mu.Unlock()
			if gotKey != "" {
				t.Fatalf("headerless ellipsis falsely subsumed contradicting initial ellipsis: seenActiveKey=%q (R22 P1①)", gotKey)
			}
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r22-p1-1a\r"), msgID: 720}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
				t.Fatalf("leaked mail delivery (R22 P1① single): written=%v err=%v", written, werr)
			}
			if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("leaked PTY bytes (R22 P1① single): %q err=%v", b, err)
			}
		})

		t.Run("multiselect_headerless_ellipsis_to_full_header_stays_blocked", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessB := "e0111112-2222-4bbb-8222-222222222202"
			t0 := time.Now().Add(-5 * time.Second)
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"はい", "保留"}, "is_multi_select": true},
				}),
			})

			s := newTestServer(t, "mail-r22-p1-1-multi")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screen1 := strings.Join([]string{
				"更新…",
				"",
				"> 1. [ ] はい",
				"  2. [ ] 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			screen2 := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. [ ] はい",
				"  2. [ ] 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")

			paintScreen(p, screen1)
			p.ReplayHistory("")
			l1, at1, rev1, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screen1")
			}
			s.observeVisibleAgyAsk(1, p, l1, at1, rev1, sessB)
			waitRecIdle(t, s, 1)

			p.WithEmu(func(e *vt.Emulator) {
				_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(screen2, "\n", "\r\n")))
			})
			p.ReplayHistory("")
			l2, at2, rev2, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screen2")
			}
			s.observeVisibleAgyAsk(1, p, l2, at2, rev2, sessB)
			waitRecIdle(t, s, 1)

			p.WithEmu(func(e *vt.Emulator) {
				_, _ = e.Write([]byte("\x1b[?1049l"))
			})
			paintScreen(p, idleScreen)
			p.ReplayHistory("")

			st := s.mailAgyState(1)
			st.mu.Lock()
			gotKey := st.seenActiveKey
			st.mu.Unlock()
			if gotKey != "" {
				t.Fatalf("multi-select full header falsely subsumed headerless ellipsis: seenActiveKey=%q (R22 P1①)", gotKey)
			}
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r22-p1-1b\r"), msgID: 721}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
				t.Fatalf("leaked mail delivery (R22 P1① multi): written=%v err=%v", written, werr)
			}
			if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("leaked PTY bytes (R22 P1① multi): %q err=%v", b, err)
			}
		})

		t.Run("single_full_header_prefix_subsumes_and_releases_with_lagged_first_session", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "e0111113-1111-4aaa-8111-111111111101"
			sessB := "e0111113-2222-4bbb-8222-222222222202"
			t0 := time.Now().Add(-5 * time.Second)
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
					{"question": "更新対象の確認ですか？", "options": []string{"はい", "保留"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r22-p1-1-contrast")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, _ := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screen1 := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 更新…",
				"",
				"> 1. はい",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			screen2 := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認…",
				"",
				"> 1. はい",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")

			// 1st observation uses lagged session hint A so it stays unrecorded while populating pending.
			paintScreen(p, screen1)
			p.ReplayHistory("")
			l1, at1, rev1, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screen1")
			}
			s.observeVisibleAgyAsk(1, p, l1, at1, rev1, sessA)
			waitRecIdle(t, s, 1)

			// 2nd full-header observation with live session B subsumes screen1 and records B:33.
			p.WithEmu(func(e *vt.Emulator) {
				_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(screen2, "\n", "\r\n")))
			})
			p.ReplayHistory("")
			l2, at2, rev2, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screen2")
			}
			s.observeVisibleAgyAsk(1, p, l2, at2, rev2, sessB)
			waitRecIdle(t, s, 1)

			p.WithEmu(func(e *vt.Emulator) {
				_, _ = e.Write([]byte("\x1b[?1049l"))
			})
			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
				t.Fatal("full-header prefix subsumption failed to record & release (R22 P1① contrast)")
			}
		})
	})

	// (3h-r22p1b) R22 P1②: adding a contradicting constraint or overflowing the
	// constraint cap while an in-flight worker is paused in agyRecordBeforeReadHook
	// OR agyRecordAfterFDHook, FOLLOWED by noteAgyAskCleared (Esc) before resume,
	// MUST still block commit (0 bytes). Contrast: rapid Esc with NO extra
	// contradicting constraint still records & releases normally.
	t.Run("r22_p1_2_esc_clear_before_commit_preserves_question_state_constraints_and_overflow", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			hookKind    string // "before_read" or "after_fd"
			mode        string // "contradicting", "overflow", "clean_rapid_esc"
			wantRelease bool
		}{
			{name: "before_read_contradicting_then_esc_stays_blocked", hookKind: "before_read", mode: "contradicting", wantRelease: false},
			{name: "after_fd_contradicting_then_esc_stays_blocked", hookKind: "after_fd", mode: "contradicting", wantRelease: false},
			{name: "before_read_overflow_then_esc_stays_blocked", hookKind: "before_read", mode: "overflow", wantRelease: false},
			{name: "before_read_clean_rapid_esc_releases", hookKind: "before_read", mode: "clean_rapid_esc", wantRelease: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "e0222222-1111-4aaa-8111-111111111101"
				sessB := "e0222222-2222-4bbb-8222-222222222202"
				t0 := time.Now().Add(-5 * time.Second)
				opt1Full := "更新先を本番環境にする"
				opt2Full := "保留"
				if tc.mode == "overflow" {
					opt1Full = "更新先を次の本番環境にする"
					opt2Full = "保留して後で再確認"
				}
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
						{"question": "更新対象の確認", "options": []string{opt1Full, opt2Full}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r22-p1-2-"+tc.name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				makeScreen := func(opt1, opt2 string) string {
					return strings.Join([]string{
						"更新対象の確認",
						"",
						"> 1. " + opt1,
						"  2. " + opt2,
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")
				}

				if tc.mode == "overflow" {
					// Pre-seed 3 incomparable constraints with lagged session hint A.
					for _, pair := range [][2]string{
						{"更新…", "保留して後で再確認"},
						{"更新先…", "保留して後で…"},
						{"更新先を…", "保留して…"},
					} {
						p.WithEmu(func(e *vt.Emulator) {
							_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(makeScreen(pair[0], pair[1]), "\n", "\r\n")))
						})
						p.ReplayHistory("")
						ls, at, rev, ok := agyScreenHasAskLines(p)
						if !ok {
							t.Fatal("expected pre-seed screen")
						}
						s.observeVisibleAgyAsk(1, p, ls, at, rev, sessA)
						waitRecIdle(t, s, 1)
					}
				}

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				hook := func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				if tc.hookKind == "before_read" {
					s.agyRecordBeforeReadHook = hook
				} else {
					s.agyRecordAfterFDHook = hook
				}

				firstOpt1, firstOpt2 := "更新先を…", "保留"
				if tc.mode == "overflow" {
					firstOpt1, firstOpt2 = "更新先を次の…", "保留…"
				}
				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(makeScreen(firstOpt1, firstOpt2), "\n", "\r\n")))
				})
				p.ReplayHistory("")
				l1, at1, rev1, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected first screen")
				}
				s.observeVisibleAgyAsk(1, p, l1, at1, rev1, sessB)
				select {
				case <-entered:
				case <-time.After(3 * time.Second):
					t.Fatalf("%s: timed out waiting for hook", tc.name)
				}

				switch tc.mode {
				case "contradicting":
					p.WithEmu(func(e *vt.Emulator) {
						_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(makeScreen("更新先を検証環境にする", "保留"), "\n", "\r\n")))
					})
					p.ReplayHistory("")
					l2, at2, rev2, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected contradicting screen2")
					}
					s.observeVisibleAgyAsk(1, p, l2, at2, rev2, sessB)
				case "overflow":
					p.WithEmu(func(e *vt.Emulator) {
						_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(makeScreen("更新先を次の検証環境にする", "保…"), "\n", "\r\n")))
					})
					p.ReplayHistory("")
					l2, at2, rev2, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected overflow screen5")
					}
					s.observeVisibleAgyAsk(1, p, l2, at2, rev2, sessB)
				}

				// Clear to unambiguous idle (Esc) BEFORE releasing the paused worker!
				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049l"))
				})
				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				s.noteAgyAskCleared(1)

				close(release)
				waitRecIdle(t, s, 1)

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: clean rapid Esc failed to record & release (R22 P1② contrast)", tc.name)
					}
				} else {
					st := s.mailAgyState(1)
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey != "" {
						t.Fatalf("%s: paused worker committed seenActiveKey=%q after Esc cleared pending (R22 P1②)", tc.name, gotKey)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r22-p1-2\r"), msgID: 722}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: leaked mail delivery (R22 P1②): written=%v err=%v", tc.name, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", tc.name, b, err)
					}
				}
			})
		}
	})

	// (3h-r22p1c) R22 P1③: A and B share identical step 33 wording. Pausing A
	// in agyRecordBeforeReadHook, expanding A's option, then switching live +
	// stored session to B WITHOUT redrawing (same screen, same rev) MUST block
	// B:33 (0 bytes). Contrast: live session is B from the start with only a
	// lagged stored hint A -> records & releases B:33.
	t.Run("r22_p1_3_live_observed_A_blocks_same_rev_B_even_when_A_rechecks", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			liveStartsA bool
		}{
			{name: "live_A_then_same_rev_switch_to_B_stays_blocked", liveStartsA: true},
			{name: "live_B_with_lagged_hint_A_records_and_releases", liveStartsA: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "e0333333-1111-4aaa-8111-111111111101"
				sessB := "e0333333-2222-4bbb-8222-222222222202"
				t0 := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"更新先を本番環境にする", "保留"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"更新先を本番環境にする", "保留"}, "is_multi_select": false},
					}),
				})

				initLive := sessB
				if tc.liveStartsA {
					initLive = sessA
				}
				s := newTestServer(t, "mail-r22-p1-3-"+tc.name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, initLive)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenShort := strings.Join([]string{
					"更新対象の確認",
					"",
					"> 1. 更新先を…",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenExpanded := strings.Join([]string{
					"更新対象の確認",
					"",
					"> 1. 更新先を本番環境にする",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				if tc.liveStartsA {
					entered := make(chan struct{})
					release := make(chan struct{})
					var once sync.Once
					s.agyRecordBeforeReadHook = func() {
						once.Do(func() {
							close(entered)
							<-release
						})
					}

					paintScreen(p, screenShort)
					p.ReplayHistory("")
					l1, at1, rev1, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected screenShort")
					}
					s.observeVisibleAgyAsk(1, p, l1, at1, rev1, sessA)
					select {
					case <-entered:
					case <-time.After(3 * time.Second):
						t.Fatal("timed out waiting for A in agyRecordBeforeReadHook")
					}

					// Still live A: expand option and observe.
					paintScreen(p, screenExpanded)
					p.ReplayHistory("")
					l2, at2, rev2, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected screenExpanded")
					}
					s.observeVisibleAgyAsk(1, p, l2, at2, rev2, sessA)

					// Switch live presence + stored hint to B with NO redraw (same lines, same rev2!).
					presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
					if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
					s.observeVisibleAgyAsk(1, p, l2, time.Now(), rev2, sessB)

					close(release)
					waitRecIdle(t, s, 1)

					paintScreen(p, idleScreen)
					p.ReplayHistory("")
					st := s.mailAgyState(1)
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey == sessB+":33" {
						t.Fatalf("same-rev switch from live A to B recorded B:33 (R22 P1③)")
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r22-p1-3\r"), msgID: 723}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("leaked mail delivery for B:33 (R22 P1③): written=%v err=%v", written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("leaked PTY bytes (R22 P1③): %q err=%v", b, err)
					}
				} else {
					// Live presence is B from the very start; only the stored hint lags as A.
					paintScreen(p, screenShort)
					p.ReplayHistory("")
					l1, at1, rev1, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected screenShort")
					}
					s.observeVisibleAgyAsk(1, p, l1, at1, rev1, sessA)
					waitRecIdle(t, s, 1)

					paintScreen(p, screenExpanded)
					p.ReplayHistory("")
					l2, at2, rev2, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected screenExpanded")
					}
					s.observeVisibleAgyAsk(1, p, l2, at2, rev2, sessB)
					waitRecIdle(t, s, 1)

					paintScreen(p, idleScreen)
					p.ReplayHistory("")
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatal("live B with lagged hint A failed to record & release B:33 (R22 P1③ contrast)")
					}
				}
			})
		}
	})

	// (3h-r22p2) R22 P2①: observing A at t0 (paused in agyRecordBeforeReadHook)
	// and then switching (without non-ask) to a clearly distinct B at t1 (new
	// rev, distinct body/options) allocates a NEW questionID for B without
	// bumping A's gen, so A commits, B's t1 is refined cleanly, valid B:33
	// (t0 < CreatedAt < t1) releases after Esc, and post-t1 B:34 stays blocked (0 bytes).
	t.Run("r22_p2_1_distinct_B_during_A_read_preserves_B_t1_and_blocks_post_t1_step", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			postT1Step  bool
			wantRelease bool
		}{
			{name: "valid_B33_created_between_t0_and_t1_releases", postT1Step: false, wantRelease: true},
			{name: "late_B34_created_after_t1_stays_blocked", postT1Step: true, wantRelease: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "e0444444-1111-4aaa-8111-111111111101"
				sessB := "e0444444-2222-4bbb-8222-222222222202"
				now := time.Now()
				tA := now.Add(-6 * time.Second)
				t0 := now.Add(-4 * time.Second)
				tBCreated := now.Add(-2 * time.Second) // t0 < tBCreated < t1
				t1 := now
				if tc.postT1Step {
					tBCreated = now.Add(2 * time.Second) // CreatedAt > t1 -> MUST reject!
				}
				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
						{"question": "会話Aの確認", "options": []string{"続行", "中止"}, "is_multi_select": false},
					}),
				})
				stepNum := 33
				if tc.postT1Step {
					stepNum = 34
				}
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, stepNum, tBCreated, []map[string]any{
						{"question": "別会話Bのデプロイ確認", "options": []string{"反映", "見送り"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r22-p2-1-"+tc.name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 会話Aの確認",
					"",
					"> 1. 続行",
					"  2. 中止",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenB := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 別会話Bのデプロイ確認",
					"",
					"> 1. 反映",
					"  2. 見送り",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordBeforeReadHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}

				paintScreen(p, screenA)
				p.ReplayHistory("")
				lA, _, revA, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenA")
				}
				s.observeVisibleAgyAsk(1, p, lA, t0, revA, sessA)
				select {
				case <-entered:
				case <-time.After(3 * time.Second):
					t.Fatal("timed out waiting for A in agyRecordBeforeReadHook")
				}

				// Switch directly to distinct B (new rev, no non-ask in between) at t1.
				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				paintScreen(p, screenB)
				p.ReplayHistory("")
				lB, _, revB, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenB")
				}
				s.observeVisibleAgyAsk(1, p, lB, t1, revB, sessB)

				close(release)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: valid B:33 (t0 < CreatedAt < t1) stayed blocked after distinct switch during A read (R22 P2①)", tc.name)
					}
				} else {
					st := s.mailAgyState(1)
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey == fmt.Sprintf("%s:%d", sessB, stepNum) {
						t.Fatalf("%s: post-t1 B:%d was wrongly recorded (R22 P2①)", tc.name, stepNum)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r22-p2-1\r"), msgID: 724}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: leaked mail delivery for post-t1 B:%d (R22 P2①): written=%v err=%v", tc.name, stepNum, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", tc.name, b, err)
					}
				}
			})
		}
	})

	// (3h-r23a) R23 P1-A: multi-select headerless "更新…" (literal substring) MUST
	// NOT be subsumed by full-header "Question 1/1: 更新…" (prefix match) even
	// though both share the exact same text string "更新…" (0 bytes).
	t.Run("r23_p1_a_multiselect_identical_ellipsis_headerless_to_full_stays_blocked", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sessB := "e1111111-2222-4bbb-8222-222222222202"
		t0 := time.Now().Add(-5 * time.Second)
		writeServerAgyTranscript(t, home, sessB, []string{
			agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
				{"question": "更新対象の確認", "options": []string{"はい", "保留"}, "is_multi_select": true},
			}),
		})

		s := newTestServer(t, "mail-r23-p1-a")
		s.mailCh = make(chan mailWrite, 4)
		s.mailInFlight = map[int64]bool{}
		s.jobInFlight = map[string]bool{}
		p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
		defer s.sup.KillAll()
		s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

		screen1 := strings.Join([]string{
			"更新…",
			"",
			"> 1. [ ] はい",
			"  2. [ ] 保留",
			"  3. Write-in...",
			"",
			"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")
		screen2 := strings.Join([]string{
			"Question",
			"────────────────────────────────────────",
			"Question 1/1: 更新…",
			"",
			"> 1. [ ] はい",
			"  2. [ ] 保留",
			"  3. Write-in...",
			"",
			"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")

		paintScreen(p, screen1)
		p.ReplayHistory("")
		l1, at1, rev1, ok := agyScreenHasAskLines(p)
		if !ok {
			t.Fatal("expected screen1")
		}
		s.observeVisibleAgyAsk(1, p, l1, at1, rev1, sessB)
		waitRecIdle(t, s, 1)

		p.WithEmu(func(e *vt.Emulator) {
			_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(screen2, "\n", "\r\n")))
		})
		p.ReplayHistory("")
		l2, at2, rev2, ok := agyScreenHasAskLines(p)
		if !ok {
			t.Fatal("expected screen2")
		}
		s.observeVisibleAgyAsk(1, p, l2, at2, rev2, sessB)
		waitRecIdle(t, s, 1)

		p.WithEmu(func(e *vt.Emulator) {
			_, _ = e.Write([]byte("\x1b[?1049l"))
		})
		paintScreen(p, idleScreen)
		p.ReplayHistory("")

		st := s.mailAgyState(1)
		st.mu.Lock()
		gotKey := st.seenActiveKey
		st.mu.Unlock()
		if gotKey != "" {
			t.Fatalf("full-header identical ellipsis falsely subsumed headerless multi-select ellipsis: seenActiveKey=%q (R23 P1-A)", gotKey)
		}
		if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r23-p1-a\r"), msgID: 730}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
			t.Fatalf("leaked mail delivery (R23 P1-A): written=%v err=%v", written, werr)
		}
		if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
			t.Fatalf("leaked PTY bytes (R23 P1-A): %q err=%v", b, err)
		}
	})

	// (3h-r23b) R23 P1-B: headerless single-choice with "→ Next" footer (non-final
	// constraint) MUST NOT be subsumed when option 1 expands in a Write-in editor
	// view ("enter Submit · esc Back", unknown finality) -> single-question B:33
	// stays unrecorded and 0 PTY bytes. Contrast: removing "→ Next" releases.
	t.Run("r23_p1_b_next_footer_finality_preserved_across_writein_option_expansion", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			withNext    bool
			wantRelease bool
		}{
			{name: "next_footer_then_writein_stays_blocked", withNext: true, wantRelease: false},
			{name: "single_footer_then_writein_releases", withNext: false, wantRelease: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessB := "e1222222-2222-4bbb-8222-222222222202"
				t0 := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"更新先を本番環境にする", "保留"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r23-p1-b-"+tc.name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				footer := "  ↑/↓ Navigate · enter Select · esc Skip"
				if tc.withNext {
					footer = "  ↑/↓ Navigate · enter Select · → Next · esc Skip"
				}
				screen1 := strings.Join([]string{
					"更新対象の確認",
					"",
					"> 1. 更新先を…",
					"  2. 保留",
					"  3. Write-in...",
					"",
					footer,
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				writeInExpanded := strings.Join([]string{
					"更新対象の確認",
					"",
					"  1. 更新先を本番環境にする",
					"  2. 保留",
					"> 3. Write-in...",
					"",
					"Your answer:",
					"入力中",
					"enter Submit · esc Back",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screen1)
				p.ReplayHistory("")
				l1, at1, rev1, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screen1")
				}
				s.observeVisibleAgyAsk(1, p, l1, at1, rev1, sessB)
				waitRecIdle(t, s, 1)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(writeInExpanded, "\n", "\r\n")))
				})
				p.ReplayHistory("")
				l2, at2, rev2, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected writeInExpanded")
				}
				s.observeVisibleAgyAsk(1, p, l2, at2, rev2, sessB)
				waitRecIdle(t, s, 1)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049l"))
				})
				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: single-question screen + Write-in expansion failed to release (R23 P1-B contrast)", tc.name)
					}
				} else {
					st := s.mailAgyState(1)
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey != "" {
						t.Fatalf("%s: Write-in expansion discarded → Next non-final constraint: seenActiveKey=%q (R23 P1-B)", tc.name, gotKey)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r23-p1-b\r"), msgID: 731}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: leaked mail delivery (R23 P1-B): written=%v err=%v", tc.name, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", tc.name, b, err)
					}
				}
			})
		}
	})

	// (3h-r23c) R23 P1-C: even when initial stored session hint C disagrees with
	// live FD session A (causing early return before transcript read), live A MUST
	// be recorded in recObserved* (without recRecordedSess) so a subsequent
	// same-rev switch to B blocks B:33 solely via recObserved* (0 bytes).
	t.Run("r23_p1_c_stored_hint_mismatch_still_records_recObserved_and_blocks_same_rev_B", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		sessA := "e1333333-1111-4aaa-8111-111111111101"
		sessB := "e1333333-2222-4bbb-8222-222222222202"
		sessC := "e1333333-3333-4ccc-8333-333333333303"
		t0 := time.Now().Add(-5 * time.Second)
		for _, sid := range []string{sessA, sessB} {
			writeServerAgyTranscript(t, home, sid, []string{
				agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"更新先を本番環境にする", "保留"}, "is_multi_select": false},
				}),
			})
		}

		s := newTestServer(t, "mail-r23-p1-c")
		s.mailCh = make(chan mailWrite, 4)
		s.mailInFlight = map[int64]bool{}
		s.jobInFlight = map[string]bool{}
		p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
		defer s.sup.KillAll()
		s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

		screen := strings.Join([]string{
			"Question",
			"────────────────────────────────────────",
			"Question 1/1: 更新対象の確認",
			"",
			"> 1. 更新先を本番環境にする",
			"  2. 保留",
			"  3. Write-in...",
			"",
			"  ↑/↓ Navigate · enter Select · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")

		paintScreen(p, screen)
		p.ReplayHistory("")
		l1, at1, rev1, ok := agyScreenHasAskLines(p)
		if !ok {
			t.Fatal("expected screen")
		}
		// Live FD is A, stored hint is stale C -> early return MUST still record recObservedSess=A.
		s.observeVisibleAgyAsk(1, p, l1, at1, rev1, sessC)
		waitRecIdle(t, s, 1)

		st := s.mailAgyState(1)
		st.recMu.Lock()
		obsSess := st.recObservedSess
		recSess := st.recRecordedSess
		st.recMu.Unlock()
		if obsSess != sessA || recSess != "" {
			t.Fatalf("expected recObservedSess=%q and empty recRecordedSess after hint mismatch, got obs=%q rec=%q (R23 P1-C)", sessA, obsSess, recSess)
		}

		// Switch live + stored hint to B with NO redraw (same lines, same rev1).
		presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
		if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
			t.Fatal(err)
		}
		s.observeVisibleAgyAsk(1, p, l1, time.Now(), rev1, sessB)
		waitRecIdle(t, s, 1)

		paintScreen(p, idleScreen)
		p.ReplayHistory("")
		st.mu.Lock()
		gotKey := st.seenActiveKey
		st.mu.Unlock()
		if gotKey != "" {
			t.Fatalf("same-rev switch to B after hint-mismatched live A recorded seenActiveKey=%q (R23 P1-C)", gotKey)
		}
		if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r23-p1-c\r"), msgID: 732}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
			t.Fatalf("leaked mail delivery (R23 P1-C): written=%v err=%v", written, werr)
		}
		if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
			t.Fatalf("leaked PTY bytes (R23 P1-C): %q err=%v", b, err)
		}
	})

	// (3h-r23p2a) R23 P2-A: when A fails matching (recObservedSess=A,
	// recRecordedSess=""), B starts at t1 with a distinct screen and new rev but
	// its first transcript read fails (partial trailing line without newline),
	// retrying the same B screen at t2 MUST preserve B's pinnedFirstAt=t1 on
	// B's question group — releasing valid B:33 (t0 < CreatedAt < t1) while
	// still blocking post-t1 B:34 (0 bytes).
	t.Run("r23_p2_a_unrecorded_A_and_failed_first_B_read_retains_pinned_t1_on_retry", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			postT1Step  bool
			wantRelease bool
		}{
			{name: "valid_B33_retry_releases", postT1Step: false, wantRelease: true},
			{name: "post_t1_B34_retry_stays_blocked", postT1Step: true, wantRelease: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "e1444444-1111-4aaa-8111-111111111101"
				sessB := "e1444444-2222-4bbb-8222-222222222202"
				now := time.Now()
				tA := now.Add(-6 * time.Second)
				t0 := now.Add(-4 * time.Second)
				tBCreated := now.Add(-2 * time.Second) // t0 < tBCreated < t1
				t1 := now
				stepNum := 33
				if tc.postT1Step {
					tBCreated = now.Add(2 * time.Second)
					stepNum = 34
				}
				// A's transcript has a DIFFERENT body so A fails matching (recRecordedSess="").
				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
						{"question": "別の記録A", "options": []string{"続行", "中止"}, "is_multi_select": false},
					}),
				})
				// Write B's transcript initially WITHOUT trailing newline so first read fails.
				bLine := agyTranscriptAskJSONAt(t, stepNum, tBCreated, []map[string]any{
					{"question": "別会話Bのデプロイ確認", "options": []string{"反映", "見送り"}, "is_multi_select": false},
				})
				writeServerAgyTranscript(t, home, sessB, []string{bLine})
				bPath, ok := session.AgyTranscriptPath(home, sessB)
				if !ok {
					t.Fatal("AgyTranscriptPath failed")
				}
				if err := os.WriteFile(bPath, []byte(bLine[:len(bLine)-3]), 0600); err != nil {
					t.Fatal(err)
				}

				s := newTestServer(t, "mail-r23-p2-a-"+tc.name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 会話Aの確認",
					"",
					"> 1. 続行",
					"  2. 中止",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenB := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 別会話Bのデプロイ確認",
					"",
					"> 1. 反映",
					"  2. 見送り",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				// t0: live & stored A fails matching -> recObservedSess=A, recRecordedSess="".
				paintScreen(p, screenA)
				p.ReplayHistory("")
				lA, _, revA, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenA")
				}
				s.observeVisibleAgyAsk(1, p, lA, t0, revA, sessA)
				waitRecIdle(t, s, 1)

				// t1: switch directly to distinct B (new rev); partial transcript causes first read to fail.
				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				paintScreen(p, screenB)
				p.ReplayHistory("")
				lB, _, revB, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenB")
				}
				s.observeVisibleAgyAsk(1, p, lB, t1, revB, sessB)
				waitRecIdle(t, s, 1)

				// t2: complete B's transcript file and retry the same B screen.
				if err := os.WriteFile(bPath, []byte(bLine+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
				s.observeVisibleAgyAsk(1, p, lB, t1.Add(100*time.Millisecond), revB, sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: B:33 retry after failed first read lost pinned t1 and stayed blocked (R23 P2-A)", tc.name)
					}
				} else {
					st := s.mailAgyState(1)
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey == fmt.Sprintf("%s:%d", sessB, stepNum) {
						t.Fatalf("%s: post-t1 B:%d was wrongly recorded on retry (R23 P2-A)", tc.name, stepNum)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r23-p2-a\r"), msgID: 733}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: leaked mail delivery for post-t1 B:%d (R23 P2-A): written=%v err=%v", tc.name, stepNum, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", tc.name, b, err)
					}
				}
			})
		}
	})

	// (3h-r24p1) R24 P1: "v1..." (mandatory prefix "v1") MUST NOT subsume
	// "v1...." (mandatory prefix "v1.") when comparing ellipsized options.
	// B:33 option 1 "v10に更新" -> initial headerless "v1...." -> 2nd full-header
	// "v1..." stays unrecorded and 0 PTY bytes. Contrast: "v1.2に更新" releases.
	t.Run("r24_p1_ellipsized_option_dots_strip_both_before_subsumption", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			opt1Record  string
			wantRelease bool
		}{
			{name: "v10_contradicting_period_stays_blocked", opt1Record: "v10に更新", wantRelease: false},
			{name: "v1dot2_matching_period_releases", opt1Record: "v1.2に更新", wantRelease: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessB := "e2111111-2222-4bbb-8222-222222222202"
				t0 := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
						{"question": "更新対象の確認", "options": []string{tc.opt1Record, "保留"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r24-p1-"+tc.name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screen1 := strings.Join([]string{
					"更新対象の確認",
					"",
					"> 1. [ ] v1....",
					"  2. [ ] 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screen2 := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] v1...",
					"  2. [ ] 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screen1)
				p.ReplayHistory("")
				l1, at1, rev1, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screen1")
				}
				s.observeVisibleAgyAsk(1, p, l1, at1, rev1, sessB)
				waitRecIdle(t, s, 1)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(screen2, "\n", "\r\n")))
				})
				p.ReplayHistory("")
				l2, at2, rev2, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screen2")
				}
				s.observeVisibleAgyAsk(1, p, l2, at2, rev2, sessB)
				waitRecIdle(t, s, 1)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049l"))
				})
				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: matching v1.2 failed to release after Esc (R24 P1 contrast)", tc.name)
					}
				} else {
					st := s.mailAgyState(1)
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey != "" {
						t.Fatalf("%s: v1... falsely subsumed v1....: seenActiveKey=%q (R24 P1)", tc.name, gotKey)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r24-p1\r"), msgID: 740}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: leaked mail delivery (R24 P1): written=%v err=%v", tc.name, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", tc.name, b, err)
					}
				}
			})
		}
	})

	// (3h-r24p2a) R24 P2-A: when unrecorded A (recObservedSess=A) transitions at
	// t1 to distinct B (new rev, live B, lagged stored hint A) and at t2 the
	// stored hint catches up to B (same rev), B MUST retain pinnedFirstAt=t1:
	//   - t0 < CreatedAt(B:33) < t1 releases after Esc;
	//   - t1 < CreatedAt(B:34) < t2 (strictly between t1 and t2!) stays blocked (0 bytes).
	t.Run("r24_p2_a_unrecorded_A_to_lagged_hint_B_preserves_t1_and_blocks_between_t1_and_t2", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			betweenT1T2 bool
			wantRelease bool
		}{
			{name: "valid_B33_between_t0_and_t1_releases", betweenT1T2: false, wantRelease: true},
			{name: "late_B34_between_t1_and_t2_stays_blocked", betweenT1T2: true, wantRelease: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "e2222222-1111-4aaa-8111-111111111101"
				sessB := "e2222222-2222-4bbb-8222-222222222202"
				now := time.Now()
				tA := now.Add(-8 * time.Second)
				t0 := now.Add(-6 * time.Second)
				t1 := now.Add(-2 * time.Second)
				t2 := now
				tBCreated := now.Add(-4 * time.Second) // t0 < tBCreated < t1
				stepNum := 33
				if tc.betweenT1T2 {
					tBCreated = now.Add(-1 * time.Second) // t1 < tBCreated < t2 -> MUST reject!
					stepNum = 34
				}
				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
						{"question": "別の記録A", "options": []string{"続行", "中止"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, stepNum, tBCreated, []map[string]any{
						{"question": "別会話Bのデプロイ確認", "options": []string{"反映", "見送り"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r24-p2-a-"+tc.name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 会話Aの確認",
					"",
					"> 1. 続行",
					"  2. 中止",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenB := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 別会話Bのデプロイ確認",
					"",
					"> 1. 反映",
					"  2. 見送り",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				// t0: live & stored A fails matching -> recObservedSess=A, recRecordedSess="".
				paintScreen(p, screenA)
				p.ReplayHistory("")
				lA, _, revA, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenA")
				}
				s.observeVisibleAgyAsk(1, p, lA, t0, revA, sessA)
				waitRecIdle(t, s, 1)

				// t1: switch directly to distinct B (new rev), live B, stored hint still lagged as A!
				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				paintScreen(p, screenB)
				p.ReplayHistory("")
				lB, _, revB, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenB")
				}
				s.observeVisibleAgyAsk(1, p, lB, t1, revB, sessA)
				waitRecIdle(t, s, 1)

				// t2: stored hint catches up to B on the same revB.
				s.observeVisibleAgyAsk(1, p, lB, t2, revB, sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: B:33 lost pinned t1 after lagged hint A and stayed blocked (R24 P2-A)", tc.name)
					}
				} else {
					st := s.mailAgyState(1)
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey == fmt.Sprintf("%s:%d", sessB, stepNum) {
						t.Fatalf("%s: B:%d created between t1 and t2 was wrongly recorded (R24 P2-A)", tc.name, stepNum)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r24-p2-a\r"), msgID: 741}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: leaked mail delivery (R24 P2-A): written=%v err=%v", tc.name, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", tc.name, b, err)
					}
				}
			})
		}
	})

	// (3h-r24p2b) R24 P2-B: in multi-select, switching from A (甲・乙・3. Write-in...,
	// regularOptCount=2) to B (甲・乙・丙, regularOptCount=3) on a new rev MUST
	// treat B as distinct and allow recording/releasing B:33, while rejecting
	// same-rev reuse and preserving compatibility when only the top clips.
	t.Run("r24_p2_b_multiselect_writein_vs_regular_option_count_distinguishes_new_B", func(t *testing.T) {
		screenA := strings.Join([]string{
			"Question",
			"────────────────────────────────────────",
			"Question 1/1: 共通の複数選択",
			"",
			"> 1. [ ] 甲",
			"  2. [ ] 乙",
			"  3. Write-in...",
			"",
			"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")
		screenAClipped := strings.Join([]string{
			"  2. [ ] 乙",
			"  3. Write-in...",
			"",
			"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")
		screenB := strings.Join([]string{
			"Question",
			"────────────────────────────────────────",
			"Question 1/1: 共通の複数選択",
			"",
			"> 1. [ ] 甲",
			"  2. [ ] 乙",
			"  3. [ ] 丙",
			"",
			"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")

		// Verify top-clipped A still remains compatible with full A while B is distinct.
		_, visA := agyAnalyzeLines(strings.Split(screenA, "\n"))
		_, visAClip := agyAnalyzeLines(strings.Split(screenAClipped, "\n"))
		_, visB := agyAnalyzeLines(strings.Split(screenB, "\n"))
		if !agyVisualCompatible(visA, visAClip) {
			t.Fatalf("top-clipped multi-select A should stay compatible with full A (R24 P2-B): visA=%+v visAClip=%+v", visA, visAClip)
		}
		if agyVisualCompatible(visA, visB) {
			t.Fatalf("multi-select A (2 regular + Write-in) falsely compatible with B (3 regular) (R24 P2-B): visA=%+v visB=%+v", visA, visB)
		}

		for _, tc := range []struct {
			name        string
			sameRev     bool
			wantRelease bool
		}{
			{name: "new_rev_B_records_and_releases", sameRev: false, wantRelease: true},
			{name: "same_rev_B_stays_blocked", sameRev: true, wantRelease: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "e2333333-1111-4aaa-8111-111111111101"
				sessB := "e2333333-2222-4bbb-8222-222222222202"
				t0 := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, t0, []map[string]any{
						{"question": "共通の複数選択", "options": []string{"甲", "乙"}, "is_multi_select": true},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
						{"question": "共通の複数選択", "options": []string{"甲", "乙", "丙"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r24-p2-b-"+tc.name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				paintScreen(p, screenA)
				p.ReplayHistory("")
				lA, atA, revA, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenA")
				}
				s.observeVisibleAgyAsk(1, p, lA, atA, revA, sessA)
				waitRecIdle(t, s, 1)

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				if tc.sameRev {
					s.observeVisibleAgyAsk(1, p, strings.Split(screenB, "\n"), time.Now(), revA, sessB)
				} else {
					paintScreen(p, screenB)
					p.ReplayHistory("")
					lB, atB, revB, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected screenB")
					}
					s.observeVisibleAgyAsk(1, p, lB, atB, revB, sessB)
				}
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: distinct multi-select B (3 regular options) failed to release after Esc (R24 P2-B)", tc.name)
					}
				} else {
					st := s.mailAgyState(1)
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey == sessB+":33" {
						t.Fatalf("%s: same-rev B wrongly recorded B:33 (R24 P2-B)", tc.name)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r24-p2-b\r"), msgID: 742}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: leaked mail delivery (R24 P2-B): written=%v err=%v", tc.name, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", tc.name, b, err)
					}
				}
			})
		}
	})

	// (3h-r25p1) R25 P1: exact language intersection for body compatibility
	// keeps headerless ("対象の確認") and full-header ellipsized
	// ("Question 1/1: 更新…") in the SAME questionID (retaining both constraints
	// and pinnedFirstAt=t1) across multi-select, single-choice (both orders),
	// and lagged-hint A->B redraws, while still separating contradicting
	// non-ellipsized full headers ("実行しますか？" vs "本番で実行しますか？").
	t.Run("r25_p1_exact_body_language_intersection_preserves_question_id_and_separates_full_headers", func(t *testing.T) {
		// 1 & 2. Multi-select minimal counterexample + matching contrast.
		for _, tc := range []struct {
			name        string
			opt1Record  string
			wantRelease bool
		}{
			{name: "multiselect_v10_keeps_initial_v1dot_constraint_blocked", opt1Record: "v10に更新", wantRelease: false},
			{name: "multiselect_v1dot2_satisfies_both_constraints_and_releases", opt1Record: "v1.2に更新", wantRelease: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessB := "e3111111-2222-4bbb-8222-222222222202"
				t0 := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
						{"question": "更新対象の確認", "options": []string{tc.opt1Record, "保留"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r25-p1-"+tc.name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screen1 := strings.Join([]string{
					"対象の確認",
					"",
					"> 1. [ ] v1....",
					"  2. [ ] 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screen2 := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新…",
					"",
					"> 1. [ ] v1...",
					"  2. [ ] 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screen1)
				p.ReplayHistory("")
				l1, at1, rev1, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screen1")
				}
				s.observeVisibleAgyAsk(1, p, l1, at1, rev1, sessB)
				waitRecIdle(t, s, 1)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(screen2, "\n", "\r\n")))
				})
				p.ReplayHistory("")
				l2, at2, rev2, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screen2")
				}
				s.observeVisibleAgyAsk(1, p, l2, at2, rev2, sessB)
				waitRecIdle(t, s, 1)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049l"))
				})
				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: matching v1.2 failed to release after Esc (R25 P1)", tc.name)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("release-r25-multi\r"), msgID: 750}); !written || werr != nil {
						t.Fatalf("%s: expected real deliverMailWrite success (R25 P1 / R26): written=%v err=%v", tc.name, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), "release-r25-multi\r")
					})
				} else {
					st := s.mailAgyState(1)
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey != "" {
						t.Fatalf("%s: headerless->prefix-ellipsis body split questionID and recorded seenActiveKey=%q (R25 P1)", tc.name, gotKey)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r25-p1\r"), msgID: 750}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: leaked mail delivery (R25 P1): written=%v err=%v", tc.name, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", tc.name, b, err)
					}
				}
			})
		}

		// 3. Single-choice both orders ("Question 1/1: 更新…" <-> "対象の確認").
		for _, tc := range []struct {
			name        string
			headerFirst bool
			opt1Record  string
			wantRelease bool
		}{
			{name: "single_headerless_then_prefix_contradicting_blocked", headerFirst: false, opt1Record: "v10に更新", wantRelease: false},
			{name: "single_prefix_then_headerless_contradicting_blocked", headerFirst: true, opt1Record: "v10に更新", wantRelease: false},
			{name: "single_prefix_then_headerless_matching_releases", headerFirst: true, opt1Record: "v1.2に更新", wantRelease: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessB := "e3222222-2222-4bbb-8222-222222222202"
				t0 := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
						{"question": "更新対象の確認", "options": []string{tc.opt1Record, "保留"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r25-p1-"+tc.name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				headerlessOpt := "v1...."
				prefixOpt := "v1..."
				if tc.headerFirst {
					headerlessOpt = "v1..."
					prefixOpt = "v1...."
				}
				headerlessScreen := strings.Join([]string{
					"対象の確認",
					"",
					"> 1. " + headerlessOpt,
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				prefixScreen := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新…",
					"",
					"> 1. " + prefixOpt,
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				firstScreen, secondScreen := headerlessScreen, prefixScreen
				if tc.headerFirst {
					firstScreen, secondScreen = prefixScreen, headerlessScreen
				}

				paintScreen(p, firstScreen)
				p.ReplayHistory("")
				l1, at1, rev1, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected firstScreen")
				}
				s.observeVisibleAgyAsk(1, p, l1, at1, rev1, sessB)
				waitRecIdle(t, s, 1)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(secondScreen, "\n", "\r\n")))
				})
				p.ReplayHistory("")
				l2, at2, rev2, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected secondScreen")
				}
				s.observeVisibleAgyAsk(1, p, l2, at2, rev2, sessB)
				waitRecIdle(t, s, 1)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049l"))
				})
				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: matching single-choice failed to release (R25 P1)", tc.name)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("release-r25-single\r"), msgID: 751}); !written || werr != nil {
						t.Fatalf("%s: expected real deliverMailWrite success (R25 P1 / R26): written=%v err=%v", tc.name, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), "release-r25-single\r")
					})
				} else {
					st := s.mailAgyState(1)
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey != "" {
						t.Fatalf("%s: single-choice split questionID and recorded seenActiveKey=%q (R25 P1)", tc.name, gotKey)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r25-p1-single\r"), msgID: 751}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: leaked mail delivery (R25 P1 single): written=%v err=%v", tc.name, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", tc.name, b, err)
					}
				}
			})
		}

		// 4. Lagged hint A->B redraw ("対象の確認" at t1 -> "Question 1/1: 更新…" at t2)
		// preserves the SAME questionID and pinnedFirstAt=t1.
		for _, tc := range []struct {
			name        string
			betweenT1T2 bool
			wantRelease bool
		}{
			{name: "lagged_hint_redraw_valid_B33_releases", betweenT1T2: false, wantRelease: true},
			{name: "lagged_hint_redraw_post_t1_B34_blocked", betweenT1T2: true, wantRelease: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "e3333333-1111-4aaa-8111-111111111101"
				sessB := "e3333333-2222-4bbb-8222-222222222202"
				now := time.Now()
				tA := now.Add(-8 * time.Second)
				t0 := now.Add(-6 * time.Second)
				t1 := now.Add(-2 * time.Second)
				t2 := now
				tBCreated := now.Add(-4 * time.Second) // t0 < CreatedAt < t1
				stepNum := 33
				if tc.betweenT1T2 {
					tBCreated = now.Add(-1 * time.Second) // t1 < CreatedAt < t2
					stepNum = 34
				}
				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
						{"question": "別の記録A", "options": []string{"続行", "中止"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, stepNum, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"反映", "見送り"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r25-p1-"+tc.name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 会話Aの確認",
					"",
					"> 1. 続行",
					"  2. 中止",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenB1 := strings.Join([]string{
					"対象の確認",
					"",
					"> 1. 反映",
					"  2. 見送り",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenB2 := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新…",
					"",
					"> 1. 反映",
					"  2. 見送り",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screenA)
				p.ReplayHistory("")
				lA, _, revA, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenA")
				}
				s.observeVisibleAgyAsk(1, p, lA, t0, revA, sessA)
				waitRecIdle(t, s, 1)

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				paintScreen(p, screenB1)
				p.ReplayHistory("")
				lB1, _, revB1, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenB1")
				}
				s.observeVisibleAgyAsk(1, p, lB1, t1, revB1, sessA)
				waitRecIdle(t, s, 1)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(screenB2, "\n", "\r\n")))
				})
				p.ReplayHistory("")
				lB2, _, revB2, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenB2")
				}
				s.observeVisibleAgyAsk(1, p, lB2, t2, revB2, sessB)
				waitRecIdle(t, s, 1)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049l"))
				})
				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: redraw across headerless->prefix lost pinnedFirstAt=t1 and blocked B:33 (R25 P1)", tc.name)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("release-r25-lag\r"), msgID: 752}); !written || werr != nil {
						t.Fatalf("%s: expected real deliverMailWrite success (R25 P1 / R26): written=%v err=%v", tc.name, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), "release-r25-lag\r")
					})
				} else {
					st := s.mailAgyState(1)
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey == fmt.Sprintf("%s:%d", sessB, stepNum) {
						t.Fatalf("%s: post-t1 B:%d was wrongly recorded (R25 P1)", tc.name, stepNum)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r25-p1-lag\r"), msgID: 752}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: leaked mail delivery (R25 P1 lag): written=%v err=%v", tc.name, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", tc.name, b, err)
					}
				}
			})
		}

		// 5. Distinct non-ellipsized full headers remain incompatible (separate questions).
		t.Run("distinct_full_headers_remain_incompatible_and_release_B", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "e3444444-1111-4aaa-8111-111111111101"
			sessB := "e3444444-2222-4bbb-8222-222222222202"
			t0 := time.Now().Add(-5 * time.Second)
			writeServerAgyTranscript(t, home, sessA, []string{
				agyTranscriptAskJSONAt(t, 31, t0, []map[string]any{
					{"question": "実行しますか？", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
				}),
			})
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, t0, []map[string]any{
					{"question": "本番で実行しますか？", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
				}),
			})

			screenA := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 実行しますか？",
				"",
				"> 1. はい",
				"  2. いいえ",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			screenB := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 本番で実行しますか？",
				"",
				"> 1. はい",
				"  2. いいえ",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			_, visA := agyAnalyzeLines(strings.Split(screenA, "\n"))
			_, visB := agyAnalyzeLines(strings.Split(screenB, "\n"))
			if agyVisualCompatible(visA, visB) {
				t.Fatalf("distinct full headers were falsely treated as compatible (R25 P1): visA=%+v visB=%+v", visA, visB)
			}

			s := newTestServer(t, "mail-r25-p1-distinct-full")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			paintScreen(p, screenA)
			p.ReplayHistory("")
			lA, atA, revA, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screenA")
			}
			s.observeVisibleAgyAsk(1, p, lA, atA, revA, sessA)
			waitRecIdle(t, s, 1)

			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
				t.Fatal(err)
			}
			paintScreen(p, screenB)
			p.ReplayHistory("")
			lB, atB, revB, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screenB")
			}
			s.observeVisibleAgyAsk(1, p, lB, atB, revB, sessB)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
				t.Fatal("distinct full-header B failed to release after Esc (R25 P1)")
			}
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("release-r25-distinct\r"), msgID: 753}); !written || werr != nil {
				t.Fatalf("expected real deliverMailWrite success (R25 P1 / R26): written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), "release-r25-distinct\r")
			})
		})
	})

	// (3h-r26p1) R26 P1: non-transitive 3-screen transition
	// (A "削除…" ~ t1 "対象の確認" ~ t2 "更新対象の確認", while A !~ t2) must carry
	// over t1's earliest timestamp and candidate constraints onto t2's new
	// questionID via st.episodeObs for BOTH unrecorded A and recorded A paths,
	// without leaking A's t0 or allowing same-rev reuse.
	t.Run("r26_p1_non_transitive_three_screen_transition_carries_t1_timestamp_and_constraints", func(t *testing.T) {
		// 1. Unrecorded A path: A("削除…") -> t1("対象の確認", live B / hint A) -> t2("更新対象の確認", live B / hint B).
		for _, tc := range []struct {
			name        string
			opt1A       string
			opt1T1      string
			opt1T2      string
			opt1BRec    string
			opt2        string
			stepNum     int
			betweenT1T2 bool
			wantRelease bool
		}{
			{
				name:        "unrecorded_A_post_t1_B34_blocked",
				opt1A:       "反映",
				opt1T1:      "反映",
				opt1T2:      "反映",
				opt1BRec:    "反映",
				opt2:        "見送り",
				stepNum:     34,
				betweenT1T2: true,
				wantRelease: false,
			},
			{
				name:        "unrecorded_A_pre_t1_B33_releases_without_reusing_t0",
				opt1A:       "反映",
				opt1T1:      "反映",
				opt1T2:      "反映",
				opt1BRec:    "反映",
				opt2:        "見送り",
				stepNum:     33,
				betweenT1T2: false,
				wantRelease: true,
			},
			{
				name:        "unrecorded_A_t1_v1dot_constraint_blocks_v10_B33",
				opt1A:       "v1.2に更新",
				opt1T1:      "v1....",
				opt1T2:      "v1...",
				opt1BRec:    "v10に更新",
				opt2:        "保留",
				stepNum:     33,
				betweenT1T2: false,
				wantRelease: false,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "e4111111-1111-4aaa-8111-111111111101"
				sessB := "e4111111-2222-4bbb-8222-222222222202"
				now := time.Now()
				tA := now.Add(-8 * time.Second)
				t0 := now.Add(-6 * time.Second)
				t1 := now.Add(-2 * time.Second)
				t2 := now
				tBCreated := now.Add(-4 * time.Second) // t0 < CreatedAt < t1
				if tc.betweenT1T2 {
					tBCreated = now.Add(-1 * time.Second) // t1 < CreatedAt < t2
				}
				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
						{"question": "別の記録A", "options": []string{tc.opt1A, tc.opt2}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{tc.opt1BRec, tc.opt2}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r26-p1-"+tc.name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 削除…",
					"",
					"> 1. " + tc.opt1A,
					"  2. " + tc.opt2,
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenB1 := strings.Join([]string{
					"対象の確認",
					"",
					"> 1. " + tc.opt1T1,
					"  2. " + tc.opt2,
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenB2 := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. " + tc.opt1T2,
					"  2. " + tc.opt2,
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screenA)
				p.ReplayHistory("")
				lA, _, revA, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenA")
				}
				s.observeVisibleAgyAsk(1, p, lA, t0, revA, sessA)
				waitRecIdle(t, s, 1)

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				paintScreen(p, screenB1)
				p.ReplayHistory("")
				lB1, _, revB1, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenB1")
				}
				s.observeVisibleAgyAsk(1, p, lB1, t1, revB1, sessA)
				waitRecIdle(t, s, 1)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(screenB2, "\n", "\r\n")))
				})
				p.ReplayHistory("")
				lB2, _, revB2, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenB2")
				}
				s.observeVisibleAgyAsk(1, p, lB2, t2, revB2, sessB)
				waitRecIdle(t, s, 1)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049l"))
				})
				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: expected B:%d to release after Esc (R26 P1)", tc.name, tc.stepNum)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("release-r26-unrec\r"), msgID: 760}); !written || werr != nil {
						t.Fatalf("%s: expected real deliverMailWrite success (R26 P1): written=%v err=%v", tc.name, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), "release-r26-unrec\r")
					})
				} else {
					st := s.mailAgyState(1)
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey == fmt.Sprintf("%s:%d", sessB, tc.stepNum) {
						t.Fatalf("%s: B:%d was wrongly recorded as seenActiveKey=%q (R26 P1)", tc.name, tc.stepNum, gotKey)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r26-unrec\r"), msgID: 761}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: leaked mail delivery (R26 P1): written=%v err=%v", tc.name, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R26 P1): %q err=%v", tc.name, b, err)
					}
				}
			})
		}

		// 2. Recorded A path: A:31 ("削除先の選択") recorded -> t1 ("対象の確認", v1....)
		//    with stored hint = A AND stored hint = B -> t2 ("更新対象の確認", v1...),
		//    plus same-rev reuse rejection.
		for _, hintAtT1IsB := range []bool{false, true} {
			hintLabel := "hintA"
			if hintAtT1IsB {
				hintLabel = "hintB"
			}
			for _, tc := range []struct {
				name        string
				opt1BRec    string
				stepNum     int
				betweenT1T2 bool
				wantRelease bool
			}{
				{name: "pre_t1_v10_B33_blocked", opt1BRec: "v10に更新", stepNum: 33, betweenT1T2: false, wantRelease: false},
				{name: "post_t1_v1dot2_B34_blocked", opt1BRec: "v1.2に更新", stepNum: 34, betweenT1T2: true, wantRelease: false},
				{name: "pre_t1_v1dot2_B33_releases", opt1BRec: "v1.2に更新", stepNum: 33, betweenT1T2: false, wantRelease: true},
			} {
				subName := "recorded_A_" + hintLabel + "_" + tc.name
				t.Run(subName, func(t *testing.T) {
					teststate.Lock(t)
					home, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					t.Setenv("HOME", home)
					sessA := "e4222222-1111-4aaa-8111-111111111101"
					sessB := "e4222222-2222-4bbb-8222-222222222202"
					now := time.Now()
					tA := now.Add(-8 * time.Second)
					t0 := now.Add(-6 * time.Second)
					t1 := now.Add(-2 * time.Second)
					t2 := now
					tBCreated := now.Add(-4 * time.Second) // t0 < CreatedAt < t1
					if tc.betweenT1T2 {
						tBCreated = now.Add(-1 * time.Second) // t1 < CreatedAt < t2
					}
					writeServerAgyTranscript(t, home, sessA, []string{
						agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
							{"question": "削除先の選択", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						}),
					})
					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
							{"question": "更新対象の確認", "options": []string{tc.opt1BRec, "保留"}, "is_multi_select": false},
						}),
					})

					s := newTestServer(t, "mail-r26-p1-"+subName)
					s.mailCh = make(chan mailWrite, 4)
					s.mailInFlight = map[int64]bool{}
					s.jobInFlight = map[string]bool{}
					p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
					defer s.sup.KillAll()
					s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

					screenA := strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 削除…",
						"",
						"> 1. v1.2に更新",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")
					screenB1 := strings.Join([]string{
						"対象の確認",
						"",
						"> 1. v1....",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")
					screenB2 := strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 更新対象の確認",
						"",
						"> 1. v1...",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")

					paintScreen(p, screenA)
					p.ReplayHistory("")
					lA, _, revA, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected screenA")
					}
					s.observeVisibleAgyAsk(1, p, lA, t0, revA, sessA)
					waitRecIdle(t, s, 1)

					st := s.mailAgyState(1)
					st.mu.Lock()
					gotA := st.seenActiveKey
					st.mu.Unlock()
					if gotA != sessA+":31" {
						t.Fatalf("%s: expected A:31 recorded first, got %q", subName, gotA)
					}

					presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
					if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
					paintScreen(p, screenB1)
					p.ReplayHistory("")
					lB1, _, revB1, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected screenB1")
					}
					hintSess := sessA
					if hintAtT1IsB {
						hintSess = sessB
					}
					s.observeVisibleAgyAsk(1, p, lB1, t1, revB1, hintSess)
					waitRecIdle(t, s, 1)

					p.WithEmu(func(e *vt.Emulator) {
						_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(screenB2, "\n", "\r\n")))
					})
					p.ReplayHistory("")
					lB2, _, revB2, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected screenB2")
					}
					s.observeVisibleAgyAsk(1, p, lB2, t2, revB2, sessB)
					waitRecIdle(t, s, 1)

					p.WithEmu(func(e *vt.Emulator) {
						_, _ = e.Write([]byte("\x1b[?1049l"))
					})
					paintScreen(p, idleScreen)
					p.ReplayHistory("")

					if tc.wantRelease {
						if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
							t.Fatalf("%s: expected B:%d to release after Esc (R26 P1)", subName, tc.stepNum)
						}
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("release-r26-rec\r"), msgID: 762}); !written || werr != nil {
							t.Fatalf("%s: expected real deliverMailWrite success (R26 P1): written=%v err=%v", subName, written, werr)
						}
						waitPromptCondition(t, func() bool {
							b, _ := os.ReadFile(capPath)
							return strings.Contains(string(b), "release-r26-rec\r")
						})
					} else {
						st.mu.Lock()
						gotKey := st.seenActiveKey
						st.mu.Unlock()
						if gotKey == fmt.Sprintf("%s:%d", sessB, tc.stepNum) {
							t.Fatalf("%s: B:%d was wrongly recorded as seenActiveKey=%q (R26 P1)", subName, tc.stepNum, gotKey)
						}
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r26-rec\r"), msgID: 763}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
							t.Fatalf("%s: leaked mail delivery (R26 P1): written=%v err=%v", subName, written, werr)
						}
						if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
							t.Fatalf("%s: leaked PTY bytes (R26 P1): %q err=%v", subName, b, err)
						}
					}
				})
			}
		}

		// 3. Same-rev reuse after recorded A remains rejected even when visual is distinct.
		t.Run("recorded_A_same_rev_reuse_remains_rejected", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "e4333333-1111-4aaa-8111-111111111101"
			sessB := "e4333333-2222-4bbb-8222-222222222202"
			now := time.Now()
			tA := now.Add(-8 * time.Second)
			t0 := now.Add(-6 * time.Second)
			tBCreated := now.Add(-4 * time.Second)
			writeServerAgyTranscript(t, home, sessA, []string{
				agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
					{"question": "削除先の選択", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
				}),
			})
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, tBCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r26-p1-same-rev")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenA := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 削除…",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			screenB := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")

			paintScreen(p, screenA)
			p.ReplayHistory("")
			lA, _, revA, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screenA")
			}
			s.observeVisibleAgyAsk(1, p, lA, t0, revA, sessA)
			waitRecIdle(t, s, 1)

			st := s.mailAgyState(1)
			st.mu.Lock()
			gotA := st.seenActiveKey
			st.mu.Unlock()
			if gotA != sessA+":31" {
				t.Fatalf("expected A:31 recorded first, got %q (R26 / R27)", gotA)
			}

			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
				t.Fatal(err)
			}
			// Supply distinct B lines with the SAME revA as recorded A: must be rejected.
			s.observeVisibleAgyAsk(1, p, strings.Split(screenB, "\n"), now, revA, sessB)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			st.mu.Lock()
			gotKey := st.seenActiveKey
			st.mu.Unlock()
			if gotKey == sessB+":33" {
				t.Fatalf("same-rev reuse wrongly recorded B:33 as seenActiveKey=%q (R26 P1)", gotKey)
			}
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r26-samerev\r"), msgID: 764}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
				t.Fatalf("same-rev reuse leaked mail delivery (R26 P1): written=%v err=%v", written, werr)
			}
			if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("same-rev reuse leaked PTY bytes (R26 P1): %q err=%v", b, err)
			}
		})
	})

	// (3h-r27) R27 P1-1, P1-2, and P2:
	//   1. P1-1: after recorded A, an A-compatible redraw ("対象の確認", v1....)
	//      still propagates its constraints into an already-pending distinct B
	//      (both when stored hint is A or B) without starting B recording early.
	//   2. P1-2: out-of-order registration of the same rev r1 (t=12 then t=10)
	//      retains the earliest non-zero timestamp (10) so post-t1 B:34 (t=11)
	//      is rejected while pre-t1 B:33 releases.
	//   3. P2: 16-entry episodeObs boundary releases, 17th entry (and same-ID
	//      retry) fails closed immediately, and the next episode releases again.
	t.Run("r27_episode_obs_pending_propagation_ordering_and_overflow", func(t *testing.T) {
		// 1. P1-1: recorded A -> B_weak (hint A, v1...) -> t1 ("対象の確認", v1...., hint A/B) -> t2 (hint B, v1...).
		for _, hintAtT1IsB := range []bool{false, true} {
			hintLabel := "hintA"
			if hintAtT1IsB {
				hintLabel = "hintB"
			}
			for _, tc := range []struct {
				name        string
				opt1BRec    string
				wantRelease bool
			}{
				{name: "v10_blocked", opt1BRec: "v10に更新", wantRelease: false},
				{name: "v1dot2_releases", opt1BRec: "v1.2に更新", wantRelease: true},
			} {
				subName := "p1_1_pending_B_receives_A_compat_t1_" + hintLabel + "_" + tc.name
				t.Run(subName, func(t *testing.T) {
					teststate.Lock(t)
					home, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					t.Setenv("HOME", home)
					sessA := "e5111111-1111-4aaa-8111-111111111101"
					sessB := "e5111111-2222-4bbb-8222-222222222202"
					now := time.Now()
					tA := now.Add(-8 * time.Second)
					t0 := now.Add(-6 * time.Second)
					tBCreated := now.Add(-4 * time.Second)
					tBWeak := now.Add(-3 * time.Second)
					t1 := now.Add(-2 * time.Second)
					t2 := now
					writeServerAgyTranscript(t, home, sessA, []string{
						agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
							{"question": "削除先の選択", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						}),
					})
					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, 33, tBCreated, []map[string]any{
							{"question": "更新対象の確認", "options": []string{tc.opt1BRec, "保留"}, "is_multi_select": false},
						}),
					})

					s := newTestServer(t, "mail-r27-"+subName)
					s.mailCh = make(chan mailWrite, 4)
					s.mailInFlight = map[int64]bool{}
					s.jobInFlight = map[string]bool{}
					p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
					defer s.sup.KillAll()
					s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

					screenA := strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 削除…",
						"",
						"> 1. v1.2に更新",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")
					screenBWeak := strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 更新対象の確認",
						"",
						"> 1. v1...",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")
					screenT1 := strings.Join([]string{
						"対象の確認",
						"",
						"> 1. v1....",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")

					// t0: record A:31.
					paintScreen(p, screenA)
					p.ReplayHistory("")
					lA, _, revA, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected screenA")
					}
					s.observeVisibleAgyAsk(1, p, lA, t0, revA, sessA)
					waitRecIdle(t, s, 1)

					st := s.mailAgyState(1)
					st.mu.Lock()
					gotA := st.seenActiveKey
					st.mu.Unlock()
					if gotA != sessA+":31" {
						t.Fatalf("%s: expected A:31 recorded first, got %q", subName, gotA)
					}

					// Switch live presence to B; observe B_weak while stored hint is still A.
					presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
					if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
					paintScreen(p, screenBWeak)
					p.ReplayHistory("")
					lBW, _, revBW, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected screenBWeak")
					}
					s.observeVisibleAgyAsk(1, p, lBW, tBWeak, revBW, sessA)
					waitRecIdle(t, s, 1)

					// t1: headerless "対象の確認" + v1.... (compatible with both A and pending B).
					p.WithEmu(func(e *vt.Emulator) {
						_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(screenT1, "\n", "\r\n")))
					})
					p.ReplayHistory("")
					lT1, _, revT1, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected screenT1")
					}
					hintSess := sessA
					if hintAtT1IsB {
						hintSess = sessB
					}
					s.observeVisibleAgyAsk(1, p, lT1, t1, revT1, hintSess)
					waitRecIdle(t, s, 1)

					// t2: B_weak returns with stored hint caught up to B.
					p.WithEmu(func(e *vt.Emulator) {
						_, _ = e.Write([]byte("\x1b[?1049l"))
					})
					paintScreen(p, screenBWeak)
					p.ReplayHistory("")
					lT2, _, revT2, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected screenBWeak at t2")
					}
					s.observeVisibleAgyAsk(1, p, lT2, t2, revT2, sessB)
					waitRecIdle(t, s, 1)

					paintScreen(p, idleScreen)
					p.ReplayHistory("")

					if tc.wantRelease {
						if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
							t.Fatalf("%s: expected B:33 (v1.2) to release after Esc (R27 P1-1)", subName)
						}
						payload := "release-r27-p1-1-" + hintLabel + "\r"
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 770}); !written || werr != nil {
							t.Fatalf("%s: expected real deliverMailWrite success (R27 P1-1): written=%v err=%v", subName, written, werr)
						}
						waitPromptCondition(t, func() bool {
							b, _ := os.ReadFile(capPath)
							return strings.Contains(string(b), payload)
						})
					} else {
						st.mu.Lock()
						gotKey := st.seenActiveKey
						st.mu.Unlock()
						if gotKey == sessB+":33" {
							t.Fatalf("%s: B:33 (v10) was wrongly recorded as seenActiveKey=%q (R27 P1-1)", subName, gotKey)
						}
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r27-p1-1\r"), msgID: 771}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
							t.Fatalf("%s: leaked mail delivery (R27 P1-1): written=%v err=%v", subName, written, werr)
						}
						if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
							t.Fatalf("%s: leaked PTY bytes (R27 P1-1): %q err=%v", subName, b, err)
						}
					}
				})
			}
		}

		// 2. P1-2: out-of-order observation of the same rev r1 (t=12 then t=10)
		//    before t2 (t=13) preserves earliest capture timestamp 10.
		for _, tc := range []struct {
			name        string
			stepNum     int
			createdAt   time.Duration // offset from base
			wantRelease bool
		}{
			{name: "post_earliest_t1_B34_at_11_blocked", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "pre_earliest_t1_B33_at_8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
		} {
			t.Run("p1_2_out_of_order_same_rev_"+tc.name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "e5222222-1111-4aaa-8111-111111111101"
				sessB := "e5222222-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-20 * time.Second)
				tA := base.Add(2 * time.Second)
				t0 := base.Add(5 * time.Second)
				tBCreated := base.Add(tc.createdAt)
				t1Early := base.Add(10 * time.Second)
				t1Late := base.Add(12 * time.Second)
				t2 := base.Add(13 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
						{"question": "削除先の選択", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r27-p1-2-"+tc.name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 削除…",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenT1 := strings.Join([]string{
					"対象の確認",
					"",
					"> 1. v1....",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenT2 := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. v1...",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screenA)
				p.ReplayHistory("")
				lA, _, revA, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenA")
				}
				s.observeVisibleAgyAsk(1, p, lA, t0, revA, sessA)
				waitRecIdle(t, s, 1)

				st := s.mailAgyState(1)
				st.mu.Lock()
				gotA := st.seenActiveKey
				st.mu.Unlock()
				if gotA != sessA+":31" {
					t.Fatalf("expected A:31 recorded first, got %q", gotA)
				}

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				paintScreen(p, screenT1)
				p.ReplayHistory("")
				lT1, _, revT1, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenT1")
				}
				if revT1 == revA {
					t.Fatalf("expected distinct revT1 != revA (%d)", revA)
				}
				// Register same revT1 out of order: t=12 first, then earlier t=10.
				s.observeVisibleAgyAsk(1, p, lT1, t1Late, revT1, sessB)
				s.observeVisibleAgyAsk(1, p, lT1, t1Early, revT1, sessA)
				waitRecIdle(t, s, 1)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H" + strings.ReplaceAll(screenT2, "\n", "\r\n")))
				})
				p.ReplayHistory("")
				lT2, _, revT2, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenT2")
				}
				s.observeVisibleAgyAsk(1, p, lT2, t2, revT2, sessB)
				waitRecIdle(t, s, 1)

				p.WithEmu(func(e *vt.Emulator) {
					_, _ = e.Write([]byte("\x1b[?1049l"))
				})
				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: expected B:33 (t=8 < t1Early=10) to release after Esc (R27 P1-2)", tc.name)
					}
					payload := "release-r27-p1-2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 772}); !written || werr != nil {
						t.Fatalf("%s: expected real deliverMailWrite success (R27 P1-2): written=%v err=%v", tc.name, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey == fmt.Sprintf("%s:%d", sessB, tc.stepNum) {
						t.Fatalf("%s: post-t1 B:%d (t=11 > t1Early=10) was wrongly recorded (R27 P1-2)", tc.name, tc.stepNum)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r27-p1-2\r"), msgID: 773}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: leaked mail delivery (R27 P1-2): written=%v err=%v", tc.name, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R27 P1-2): %q err=%v", tc.name, b, err)
					}
				}
			})
		}

		// 3. P2: episodeObs 16-entry boundary — 16 releases, 17th (and same-ID retry)
		//    fails closed immediately, and the next episode after clear releases again.
		for _, tc := range []struct {
			name           string
			compatRedraws  int // A(1) + compatRedraws + B(1) = total entries
			expectOverflow bool
		}{
			{name: "exact_16_entries_releases", compatRedraws: maxAgyEpisodeObs - 2, expectOverflow: false},
			{name: "entry_17_and_same_id_retry_fail_closed_then_next_episode_releases", compatRedraws: maxAgyEpisodeObs - 1, expectOverflow: true},
		} {
			t.Run("p2_episode_obs_boundary_"+tc.name, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "e5333333-1111-4aaa-8111-111111111101"
				sessB := "e5333333-2222-4bbb-8222-222222222202"
				now := time.Now()
				tA := now.Add(-10 * time.Second)
				t0 := now.Add(-8 * time.Second)
				tBCreated := now.Add(-6 * time.Second)
				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
						{"question": "削除先の選択", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r27-p2-"+tc.name)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				makeScreenA := func(opt1 string) string {
					return strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 削除…",
						"",
						"> 1. " + opt1,
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")
				}
				screenB := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				// Entry 1: record A:31.
				paintScreen(p, makeScreenA("v1.2に更新"))
				p.ReplayHistory("")
				lA, _, revA, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenA")
				}
				s.observeVisibleAgyAsk(1, p, lA, t0, revA, sessA)
				waitRecIdle(t, s, 1)

				st := s.mailAgyState(1)
				st.mu.Lock()
				gotA := st.seenActiveKey
				st.mu.Unlock()
				if gotA != sessA+":31" {
					t.Fatalf("expected A:31 recorded first, got %q", gotA)
				}

				// Entries 2..(1+compatRedraws): alternating non-equivalent A-compatible redraws.
				curRev := revA
				for i := 0; i < tc.compatRedraws; i++ {
					curRev++
					opt1 := "v1..."
					if i%2 == 1 {
						opt1 = "v1.2に更新"
					}
					s.observeVisibleAgyAsk(1, p, strings.Split(makeScreenA(opt1), "\n"), t0.Add(time.Duration(i+1)*10*time.Millisecond), curRev, sessA)
				}
				waitRecIdle(t, s, 1)

				// Switch presence to B and observe distinct B as entry 16 (or 17).
				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				paintScreen(p, screenB)
				p.ReplayHistory("")
				lB, _, revB, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenB")
				}
				if revB <= curRev {
					revB = curRev + 1
				}
				s.observeVisibleAgyAsk(1, p, lB, now, revB, sessB)
				waitRecIdle(t, s, 1)

				if !tc.expectOverflow {
					paintScreen(p, idleScreen)
					p.ReplayHistory("")
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatal("exact 16th episodeObs entry falsely blocked B:33 (R27 P2)")
					}
					payload := "release-r27-p2-16\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 774}); !written || werr != nil {
						t.Fatalf("exact 16th entry deliverMailWrite failed (R27 P2): written=%v err=%v", written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
					return
				}

				// 17th entry must fail closed immediately, AND a retry on the same questionID must remain blocked.
				s.observeVisibleAgyAsk(1, p, lB, now.Add(50*time.Millisecond), revB+1, sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				st.mu.Lock()
				gotKey := st.seenActiveKey
				st.mu.Unlock()
				if gotKey == sessB+":33" {
					t.Fatalf("17th episodeObs entry was wrongly recorded as seenActiveKey=%q (R27 P2)", gotKey)
				}
				if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r27-p2-17\r"), msgID: 775}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
					t.Fatalf("17th episodeObs entry leaked mail delivery (R27 P2): written=%v err=%v", written, werr)
				}
				if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
					t.Fatalf("17th episodeObs entry leaked PTY bytes (R27 P2): %q err=%v", b, err)
				}

				// Next episode after clear: episodeObsOverflow resets, so B:33 records & releases cleanly.
				paintScreen(p, screenB)
				p.ReplayHistory("")
				lBNext, _, revBNext, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenB in next episode")
				}
				if revBNext <= revB+1 {
					revBNext = revB + 2
				}
				s.observeVisibleAgyAsk(1, p, lBNext, now.Add(time.Second), revBNext, sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
					t.Fatal("next episode after episodeObsOverflow clear still blocked B:33 (R27 P2)")
				}
				payload := "release-r27-p2-nextep\r"
				if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 776}); !written || werr != nil {
					t.Fatalf("next episode deliverMailWrite failed (R27 P2): written=%v err=%v", written, werr)
				}
				waitPromptCondition(t, func() bool {
					b, _ := os.ReadFile(capPath)
					return strings.Contains(string(b), payload)
				})
			})
		}
	})

	// (3h-r28) R28 P1-1 & P1-2:
	//   1. P1-1A: recorded A -> B paused in agyRecordAfterFDHook while earlier
	//      t=10 arrives (with and without Esc clear) shortens firstAt to 10 on
	//      initial questionStates read so t=11 B:34 is rejected and t=8 B:33 releases.
	//   2. P1-1B: same-session first observation of B paused in
	//      agyRecordBeforeReadHook while earlier same-rev t=10 arrives shortens
	//      firstAt on pre-commit gen recheck so t=11 B:34 is rejected and t=8 B:33 releases.
	//   3. P1-2: distinct revs are never elided as equivalent in episodeObs, so
	//      both out-of-order registration (r0, r1, r3, r2, r4) and normal order
	//      (r0, r1, r2, r3, r4) keep r3's v1.... constraint for r4, block v10,
	//      and release v1.2 (including created between r2 and r3 without leaking r1's time).
	t.Run("r28_unified_first_at_limit_and_distinct_rev_retention", func(t *testing.T) {
		// 1. P1-1A: recorded A -> B paused in agyRecordAfterFDHook + earlier t=10 (with/without Esc clear).
		for _, escClear := range []bool{false, true} {
			escLabel := "noEsc"
			if escClear {
				escLabel = "withEsc"
			}
			for _, tc := range []struct {
				name        string
				stepNum     int
				createdAt   time.Duration
				wantRelease bool
			}{
				{name: "post_t10_B34_at_11_blocked", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
				{name: "pre_t10_B33_at_8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
			} {
				subName := "p1_1a_after_fd_" + escLabel + "_" + tc.name
				t.Run(subName, func(t *testing.T) {
					teststate.Lock(t)
					home, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					t.Setenv("HOME", home)
					sessA := "e6111111-1111-4aaa-8111-111111111101"
					sessB := "e6111111-2222-4bbb-8222-222222222202"
					base := time.Now().Add(-20 * time.Second)
					tA := base.Add(2 * time.Second)
					t0 := base.Add(5 * time.Second)
					tBCreated := base.Add(tc.createdAt)
					t10 := base.Add(10 * time.Second)
					t12 := base.Add(12 * time.Second)

					writeServerAgyTranscript(t, home, sessA, []string{
						agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
							{"question": "削除先の選択", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						}),
					})
					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
							{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						}),
					})

					s := newTestServer(t, "mail-r28-"+subName)
					s.mailCh = make(chan mailWrite, 4)
					s.mailInFlight = map[int64]bool{}
					s.jobInFlight = map[string]bool{}
					p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
					defer s.sup.KillAll()
					s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

					screenA := strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 削除…",
						"",
						"> 1. v1.2に更新",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")
					screenT10 := strings.Join([]string{
						"対象の確認",
						"",
						"> 1. v1....",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")
					screenT12 := strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 更新対象の確認",
						"",
						"> 1. v1...",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")

					// t0: record A:31.
					paintScreen(p, screenA)
					p.ReplayHistory("")
					lA, _, revA, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected screenA")
					}
					s.observeVisibleAgyAsk(1, p, lA, t0, revA, sessA)
					waitRecIdle(t, s, 1)

					st := s.mailAgyState(1)
					st.mu.Lock()
					gotA := st.seenActiveKey
					st.mu.Unlock()
					if gotA != sessA+":31" {
						t.Fatalf("%s: expected A:31 recorded first, got %q", subName, gotA)
					}

					// Switch presence to B, pause B's t12 worker in agyRecordAfterFDHook.
					presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
					if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
					entered := make(chan struct{})
					release := make(chan struct{})
					var once sync.Once
					s.agyRecordAfterFDHook = func() {
						once.Do(func() {
							close(entered)
							<-release
						})
					}

					paintScreen(p, screenT12)
					p.ReplayHistory("")
					l12, _, rev12, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected screenT12")
					}
					rev10 := revA + 1
					if rev12 <= rev10 {
						rev12 = rev10 + 1
					}
					s.observeVisibleAgyAsk(1, p, l12, t12, rev12, sessB)
					select {
					case <-entered:
					case <-time.After(5 * time.Second):
						t.Fatal("timed out waiting for agyRecordAfterFDHook (R28 P1-1A)")
					}

					// While paused after FD check, register earlier t=10 A-compatible observation.
					s.observeVisibleAgyAsk(1, p, strings.Split(screenT10, "\n"), t10, rev10, sessB)
					if escClear {
						s.noteAgyAskCleared(1)
					}
					close(release)
					waitRecIdle(t, s, 1)
					s.agyRecordAfterFDHook = nil

					paintScreen(p, idleScreen)
					p.ReplayHistory("")

					if tc.wantRelease {
						if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
							t.Fatalf("%s: expected B:33 (t=8 < t=10) to release (R28 P1-1A)", subName)
						}
						payload := "release-r28-p1-1a-" + escLabel + "\r"
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 780}); !written || werr != nil {
							t.Fatalf("%s: deliverMailWrite failed (R28 P1-1A): written=%v err=%v", subName, written, werr)
						}
						waitPromptCondition(t, func() bool {
							b, _ := os.ReadFile(capPath)
							return strings.Contains(string(b), payload)
						})
					} else {
						st.mu.Lock()
						gotKey := st.seenActiveKey
						st.mu.Unlock()
						if gotKey == fmt.Sprintf("%s:%d", sessB, tc.stepNum) {
							t.Fatalf("%s: B:%d (t=11 > t=10) was wrongly recorded (R28 P1-1A)", subName, tc.stepNum)
						}
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r28-p1-1a\r"), msgID: 781}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
							t.Fatalf("%s: leaked mail delivery (R28 P1-1A): written=%v err=%v", subName, written, werr)
						}
						if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
							t.Fatalf("%s: leaked PTY bytes (R28 P1-1A): %q err=%v", subName, b, err)
						}
					}
				})
			}
		}

		// 2. P1-1B: same-session first observation of B paused in agyRecordBeforeReadHook
		//    while earlier same-rev t=10 arrives.
		for _, tc := range []struct {
			name        string
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "post_t10_B34_at_11_blocked", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "pre_t10_B33_at_8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
		} {
			subName := "p1_1b_same_session_before_read_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessB := "e6222222-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-20 * time.Second)
				tBCreated := base.Add(tc.createdAt)
				t10 := base.Add(10 * time.Second)
				t12 := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r28-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenB := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordBeforeReadHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}

				paintScreen(p, screenB)
				p.ReplayHistory("")
				lB, _, revB, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenB")
				}
				s.observeVisibleAgyAsk(1, p, lB, t12, revB, sessB)
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Fatal("timed out waiting for agyRecordBeforeReadHook (R28 P1-1B)")
				}

				// Earlier same-rev observation arrives during transcript read wait.
				s.observeVisibleAgyAsk(1, p, lB, t10, revB, sessB)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordBeforeReadHook = nil

				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: expected B:33 (t=8 < t=10) to release (R28 P1-1B)", subName)
					}
					payload := "release-r28-p1-1b\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 782}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed (R28 P1-1B): written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					st := s.mailAgyState(1)
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey == fmt.Sprintf("%s:%d", sessB, tc.stepNum) {
						t.Fatalf("%s: B:%d (t=11 > t=10) was wrongly recorded (R28 P1-1B)", subName, tc.stepNum)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r28-p1-1b\r"), msgID: 783}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: leaked mail delivery (R28 P1-1B): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R28 P1-1B): %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 3. P1-2: r0, r1, r3, r2, r4 (out-of-order) AND r0, r1, r2, r3, r4 (normal order).
		for _, outOfOrder := range []bool{true, false} {
			orderLabel := "normalOrder"
			if outOfOrder {
				orderLabel = "outOfOrder_r3_before_r2"
			}
			for _, tc := range []struct {
				name        string
				opt1BRec    string
				createdAt   time.Duration // r0=5s, r1=8s, r2=10s, r3=14s, r4=16s
				wantRelease bool
			}{
				{name: "v10_pre_r1_blocked", opt1BRec: "v10に更新", createdAt: 6 * time.Second, wantRelease: false},
				{name: "v1dot2_pre_r1_releases", opt1BRec: "v1.2に更新", createdAt: 6 * time.Second, wantRelease: true},
				{name: "v1dot2_between_r2_and_r3_releases_without_leaking_r1_time", opt1BRec: "v1.2に更新", createdAt: 12 * time.Second, wantRelease: true},
			} {
				subName := "p1_2_" + orderLabel + "_" + tc.name
				t.Run(subName, func(t *testing.T) {
					teststate.Lock(t)
					home, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					t.Setenv("HOME", home)
					sessA := "e6333333-1111-4aaa-8111-111111111101"
					sessB := "e6333333-2222-4bbb-8222-222222222202"
					base := time.Now().Add(-25 * time.Second)
					tA := base.Add(2 * time.Second)
					tR0 := base.Add(5 * time.Second)
					tR1 := base.Add(8 * time.Second)
					tR2 := base.Add(10 * time.Second)
					tR3 := base.Add(14 * time.Second)
					tR4 := base.Add(16 * time.Second)
					tBCreated := base.Add(tc.createdAt)

					writeServerAgyTranscript(t, home, sessA, []string{
						agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
							{"question": "削除先の選択", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						}),
					})
					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, 33, tBCreated, []map[string]any{
							{"question": "更新対象の確認", "options": []string{tc.opt1BRec, "保留"}, "is_multi_select": false},
						}),
					})

					s := newTestServer(t, "mail-r28-"+subName)
					s.mailCh = make(chan mailWrite, 4)
					s.mailInFlight = map[int64]bool{}
					s.jobInFlight = map[string]bool{}
					p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
					defer s.sup.KillAll()
					s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

					screenA := strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 削除…",
						"",
						"> 1. v1.2に更新",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")
					screenCompat := strings.Join([]string{
						"対象の確認",
						"",
						"> 1. v1....",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")
					screenB := strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 更新対象の確認",
						"",
						"> 1. v1...",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")

					// r0: record A:31.
					paintScreen(p, screenA)
					p.ReplayHistory("")
					lA, _, r0, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected screenA")
					}
					s.observeVisibleAgyAsk(1, p, lA, tR0, r0, sessA)
					waitRecIdle(t, s, 1)

					st := s.mailAgyState(1)
					st.mu.Lock()
					gotA := st.seenActiveKey
					st.mu.Unlock()
					if gotA != sessA+":31" {
						t.Fatalf("%s: expected A:31 recorded first, got %q", subName, gotA)
					}

					r1 := r0 + 1
					r2 := r0 + 2
					r3 := r0 + 3
					r4 := r0 + 4
					compatLines := strings.Split(screenCompat, "\n")
					aLines := strings.Split(screenA, "\n")
					bLines := strings.Split(screenB, "\n")

					// Register r1, then either (r3, r2) or (r2, r3).
					s.observeVisibleAgyAsk(1, p, compatLines, tR1, r1, sessA)
					if outOfOrder {
						s.observeVisibleAgyAsk(1, p, compatLines, tR3, r3, sessA)
						s.observeVisibleAgyAsk(1, p, aLines, tR2, r2, sessA)
					} else {
						s.observeVisibleAgyAsk(1, p, aLines, tR2, r2, sessA)
						s.observeVisibleAgyAsk(1, p, compatLines, tR3, r3, sessA)
					}
					waitRecIdle(t, s, 1)

					// Switch live presence to B and register r4.
					presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
					if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
					s.observeVisibleAgyAsk(1, p, bLines, tR4, r4, sessB)
					waitRecIdle(t, s, 1)

					paintScreen(p, idleScreen)
					p.ReplayHistory("")

					if tc.wantRelease {
						if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
							t.Fatalf("%s: expected B:33 to release (R28 P1-2)", subName)
						}
						payload := "release-r28-p1-2-" + orderLabel + "\r"
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 784}); !written || werr != nil {
							t.Fatalf("%s: deliverMailWrite failed (R28 P1-2): written=%v err=%v", subName, written, werr)
						}
						waitPromptCondition(t, func() bool {
							b, _ := os.ReadFile(capPath)
							return strings.Contains(string(b), payload)
						})
					} else {
						st.mu.Lock()
						gotKey := st.seenActiveKey
						st.mu.Unlock()
						if gotKey == sessB+":33" {
							t.Fatalf("%s: B:33 (v10) was wrongly recorded after r3/r2 reordering (R28 P1-2)", subName)
						}
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r28-p1-2\r"), msgID: 785}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
							t.Fatalf("%s: leaked mail delivery (R28 P1-2): written=%v err=%v", subName, written, werr)
						}
						if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
							t.Fatalf("%s: leaked PTY bytes (R28 P1-2): %q err=%v", subName, b, err)
						}
					}
				})
			}
		}
	})

	// (3h-r29) R29 P1-1, P1-2, P1-3, and P2:
	//   1. P1-1: late-arriving options-less footerOnlyMulti (t=10) during
	//      fullMulti (t=12) before-read / after-FD wait (with/without Esc) AND
	//      in normal order shortens firstAt to 10 (t=11 blocked, t=8 releases).
	//   2. P1-2: pre-registered future rev r5 (r0, r1, r2, r3, r5, r4) and
	//      normal order (r0, r1, r2, r3, r4, r5) both inherit r3's v1....
	//      constraint onto r4 (v10 blocked, v1.2 releases).
	//   3. P1-3: post-commit late arrival of an earlier same-rev capture (t=10
	//      after t=12 waitRecIdle) revokes stale seenActiveKey for t=11 B:34
	//      while preserving t=8 B:33.
	//   4. P2: pre-boundary late arrival r1 (t=8) during r4 (t=16) after-FD
	//      wait (r0, r2, r3, r4, r1) is blocked by boundary r2 so t=12 B:33
	//      releases, while boundary-free late arrival at r3 (t=10) still blocks
	//      t=11 B:34.
	t.Run("r29_out_of_order_footer_future_rev_revocation_and_boundary", func(t *testing.T) {
		waitHook := func(t *testing.T, ch <-chan struct{}, label string) {
			t.Helper()
			select {
			case <-ch:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for %s", label)
			}
		}

		// 1. P1-1: options-less footerOnlyMulti (t=10) vs fullMulti (t=12).
		type p11Mode struct {
			name      string
			late      bool
			afterFD   bool
			escClear  bool
			emptySess bool
		}
		for _, mode := range []p11Mode{
			{name: "late_beforeRead_noEsc", late: true, afterFD: false, escClear: false},
			{name: "late_beforeRead_withEsc_emptySess", late: true, afterFD: false, escClear: true, emptySess: true},
			{name: "late_afterFD_withEsc", late: true, afterFD: true, escClear: true},
			{name: "normal_order_footer_first", late: false},
		} {
			for _, tc := range []struct {
				name        string
				stepNum     int
				createdAt   time.Duration
				wantRelease bool
			}{
				{name: "post_t10_B34_at_11_blocked", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
				{name: "pre_t10_B33_at_8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
			} {
				subName := "p1_1_" + mode.name + "_" + tc.name
				t.Run(subName, func(t *testing.T) {
					teststate.Lock(t)
					home, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					t.Setenv("HOME", home)
					sessB := "e7111111-2222-4bbb-8222-222222222202"
					base := time.Now().Add(-20 * time.Second)
					tBCreated := base.Add(tc.createdAt)
					t10 := base.Add(10 * time.Second)
					t12 := base.Add(12 * time.Second)

					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
							{"question": "複数選択の初回時刻", "options": []string{"Web", "API"}, "is_multi_select": true},
						}),
					})

					s := newTestServer(t, "mail-r29-"+subName)
					s.mailCh = make(chan mailWrite, 4)
					s.mailInFlight = map[int64]bool{}
					s.jobInFlight = map[string]bool{}
					p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
					defer s.sup.KillAll()
					s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

					footerOnlyMulti := []string{
						"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}
					fullMulti := []string{
						"────────────────────────────────────────",
						"Question 1/1: 複数選択の初回時刻",
						"",
						"> 1. [ ] Web",
						"  2. [ ] API",
						"",
						"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}
					if agyLinesCanMatchTranscript(footerOnlyMulti) {
						t.Fatal("footerOnlyMulti must be unmatchable")
					}
					footerSess := sessB
					if mode.emptySess {
						footerSess = ""
					}

					if !mode.late {
						s.observeVisibleAgyAsk(1, p, footerOnlyMulti, t10, 1, footerSess)
						s.observeVisibleAgyAsk(1, p, fullMulti, t12, 2, sessB)
						waitRecIdle(t, s, 1)
					} else {
						entered := make(chan struct{})
						release := make(chan struct{})
						var once sync.Once
						hook := func() {
							once.Do(func() {
								close(entered)
								<-release
							})
						}
						if mode.afterFD {
							s.agyRecordAfterFDHook = hook
						} else {
							s.agyRecordBeforeReadHook = hook
						}
						s.observeVisibleAgyAsk(1, p, fullMulti, t12, 2, sessB)
						waitHook(t, entered, subName)

						// Late arrival of options-less footerOnlyMulti (t=10).
						s.observeVisibleAgyAsk(1, p, footerOnlyMulti, t10, 1, footerSess)
						if mode.escClear {
							s.noteAgyAskCleared(1)
						}
						close(release)
						waitRecIdle(t, s, 1)
						s.agyRecordAfterFDHook = nil
						s.agyRecordBeforeReadHook = nil
					}

					paintScreen(p, idleScreen)
					p.ReplayHistory("")

					if tc.wantRelease {
						if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
							t.Fatalf("%s: expected B:33 (t=8 < t=10) to release (R29 P1-1)", subName)
						}
						payload := "release-r29-p1-1\r"
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 790}); !written || werr != nil {
							t.Fatalf("%s: deliverMailWrite failed (R29 P1-1): written=%v err=%v", subName, written, werr)
						}
						waitPromptCondition(t, func() bool {
							b, _ := os.ReadFile(capPath)
							return strings.Contains(string(b), payload)
						})
					} else {
						st := s.mailAgyState(1)
						st.mu.Lock()
						gotKey := st.seenActiveKey
						st.mu.Unlock()
						if gotKey == fmt.Sprintf("%s:%d", sessB, tc.stepNum) {
							t.Fatalf("%s: B:%d (t=11 > t=10) was wrongly recorded (R29 P1-1)", subName, tc.stepNum)
						}
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r29-p1-1\r"), msgID: 791}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
							t.Fatalf("%s: leaked mail delivery (R29 P1-1): written=%v err=%v", subName, written, werr)
						}
						if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
							t.Fatalf("%s: leaked PTY bytes (R29 P1-1): %q err=%v", subName, b, err)
						}
					}
				})
			}
		}

		// 2. P1-2: future rev r5 pre-registered (r0, r1, r2, r3, r5, r4) AND normal order (r0..r5).
		for _, futureFirst := range []bool{true, false} {
			orderLabel := "normal_r4_then_r5"
			if futureFirst {
				orderLabel = "future_r5_before_r4"
			}
			for _, tc := range []struct {
				name        string
				opt1BRec    string
				wantRelease bool
			}{
				{name: "v10_blocked", opt1BRec: "v10に更新", wantRelease: false},
				{name: "v1dot2_releases", opt1BRec: "v1.2に更新", wantRelease: true},
			} {
				subName := "p1_2_" + orderLabel + "_" + tc.name
				t.Run(subName, func(t *testing.T) {
					teststate.Lock(t)
					home, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					t.Setenv("HOME", home)
					sessA := "e7222222-1111-4aaa-8111-111111111101"
					sessB := "e7222222-2222-4bbb-8222-222222222202"
					base := time.Now().Add(-25 * time.Second)
					tA := base.Add(2 * time.Second)
					tR0 := base.Add(5 * time.Second)
					tBCreated := base.Add(6 * time.Second)
					tR1 := base.Add(8 * time.Second)
					tR2 := base.Add(10 * time.Second)
					tR3 := base.Add(12 * time.Second)
					tR4 := base.Add(14 * time.Second)
					tR5 := base.Add(16 * time.Second)

					writeServerAgyTranscript(t, home, sessA, []string{
						agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
							{"question": "削除先の選択", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						}),
					})
					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, 33, tBCreated, []map[string]any{
							{"question": "更新対象の確認", "options": []string{tc.opt1BRec, "保留"}, "is_multi_select": false},
						}),
					})

					s := newTestServer(t, "mail-r29-"+subName)
					s.mailCh = make(chan mailWrite, 4)
					s.mailInFlight = map[int64]bool{}
					s.jobInFlight = map[string]bool{}
					p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
					defer s.sup.KillAll()
					s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

					screenA := strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 削除…",
						"",
						"> 1. v1.2に更新",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")
					screenCompat := strings.Join([]string{
						"対象の確認",
						"",
						"> 1. v1....",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")
					screenB := strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 更新対象の確認",
						"",
						"> 1. v1...",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")

					// r0: record A:31.
					paintScreen(p, screenA)
					p.ReplayHistory("")
					lA, _, r0, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected screenA")
					}
					s.observeVisibleAgyAsk(1, p, lA, tR0, r0, sessA)
					waitRecIdle(t, s, 1)

					st := s.mailAgyState(1)
					st.mu.Lock()
					gotA := st.seenActiveKey
					st.mu.Unlock()
					if gotA != sessA+":31" {
						t.Fatalf("%s: expected A:31 recorded first, got %q", subName, gotA)
					}

					r1, r2, r3, r4, r5 := r0+1, r0+2, r0+3, r0+4, r0+5
					aLines := strings.Split(screenA, "\n")
					compatLines := strings.Split(screenCompat, "\n")
					bLines := strings.Split(screenB, "\n")

					s.observeVisibleAgyAsk(1, p, compatLines, tR1, r1, sessA)
					s.observeVisibleAgyAsk(1, p, aLines, tR2, r2, sessA)
					s.observeVisibleAgyAsk(1, p, compatLines, tR3, r3, sessA)

					presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
					if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}

					if futureFirst {
						// Pre-register future r5 (A-compatible) before r4 arrives.
						s.observeVisibleAgyAsk(1, p, aLines, tR5, r5, "")
						s.observeVisibleAgyAsk(1, p, bLines, tR4, r4, sessB)
					} else {
						s.observeVisibleAgyAsk(1, p, bLines, tR4, r4, sessB)
						waitRecIdle(t, s, 1)
						s.observeVisibleAgyAsk(1, p, aLines, tR5, r5, "")
					}
					waitRecIdle(t, s, 1)

					paintScreen(p, idleScreen)
					p.ReplayHistory("")

					if tc.wantRelease {
						if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
							t.Fatalf("%s: expected B:33 (v1.2) to release (R29 P1-2)", subName)
						}
						payload := "release-r29-p1-2-" + orderLabel + "\r"
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 792}); !written || werr != nil {
							t.Fatalf("%s: deliverMailWrite failed (R29 P1-2): written=%v err=%v", subName, written, werr)
						}
						waitPromptCondition(t, func() bool {
							b, _ := os.ReadFile(capPath)
							return strings.Contains(string(b), payload)
						})
					} else {
						st.mu.Lock()
						gotKey := st.seenActiveKey
						st.mu.Unlock()
						if gotKey == sessB+":33" {
							t.Fatalf("%s: B:33 (v10) was wrongly recorded when r5 preceded r4 (R29 P1-2)", subName)
						}
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r29-p1-2\r"), msgID: 793}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
							t.Fatalf("%s: leaked mail delivery (R29 P1-2): written=%v err=%v", subName, written, werr)
						}
						if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
							t.Fatalf("%s: leaked PTY bytes (R29 P1-2): %q err=%v", subName, b, err)
						}
					}
				})
			}
		}

		// 3. P1-3: post-commit late arrival of earlier same-rev capture (t=10 after t=12 waitRecIdle).
		for _, tc := range []struct {
			name        string
			stepNum     int
			createdAt   time.Duration
			lateSess    string
			wantRelease bool
		}{
			{name: "post_t10_B34_at_11_revoked_emptySess", stepNum: 34, createdAt: 11 * time.Second, lateSess: "", wantRelease: false},
			{name: "post_t10_B34_at_11_revoked_sameSess", stepNum: 34, createdAt: 11 * time.Second, lateSess: "same", wantRelease: false},
			{name: "pre_t10_B33_at_8_kept_and_releases", stepNum: 33, createdAt: 8 * time.Second, lateSess: "", wantRelease: true},
		} {
			subName := "p1_3_post_commit_late_same_rev_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessB := "e7333333-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-20 * time.Second)
				tBCreated := base.Add(tc.createdAt)
				t10 := base.Add(10 * time.Second)
				t12 := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r29-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenB := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screenB)
				p.ReplayHistory("")
				lB, _, revB, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenB")
				}
				// Commit t=12 first and wait for recording to finish completely.
				s.observeVisibleAgyAsk(1, p, lB, t12, revB, sessB)
				waitRecIdle(t, s, 1)

				st := s.mailAgyState(1)
				st.mu.Lock()
				beforeKey := st.seenActiveKey
				st.mu.Unlock()
				if beforeKey != fmt.Sprintf("%s:%d", sessB, tc.stepNum) {
					t.Fatalf("%s: expected initial commit at t=12, got %q", subName, beforeKey)
				}

				// Post-commit late arrival of earlier t=10 capture at the SAME rev.
				lateSess := tc.lateSess
				if lateSess == "same" {
					lateSess = sessB
				}
				s.observeVisibleAgyAsk(1, p, lB, t10, revB, lateSess)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: valid B:33 (t=8 < t=10) was wrongly revoked (R29 P1-3)", subName)
					}
					payload := "release-r29-p1-3\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 794}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed (R29 P1-3): written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					st.recMu.Lock()
					_, revoked := st.recRevokedKeys[fmt.Sprintf("%s:%d", sessB, tc.stepNum)]
					st.recMu.Unlock()
					if !revoked {
						t.Fatalf("%s: stale key was NOT marked revoked under recMu by post-commit t=10 (R29 P1-3 / R30)", subName)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r29-p1-3\r"), msgID: 795}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: leaked mail delivery (R29 P1-3): written=%v err=%v", subName, written, werr)
					}
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey != "" {
						t.Fatalf("%s: stale seenActiveKey=%q was NOT purged on delivery check (R29 P1-3 / R30)", subName, gotKey)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R29 P1-3): %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 4. P2: pre-boundary late arrival r1(t=8) during r4(t=16) after-FD wait
		//    (r0, r2, r3, r4, r1) does NOT leak r1's time across boundary r2,
		//    whereas boundary-free late arrival at r3(t=10) still blocks t=11 B:34.
		for _, tc := range []struct {
			name        string
			lateRevOff  uint64        // 1 => r1 (pre-boundary r2), 3 => r3 (post-boundary, no boundary to r4)
			lateTime    time.Duration // 8s for r1, 10s for r3
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "pre_boundary_r1_at_8_blocked_by_r2_so_B33_at_12_releases", lateRevOff: 1, lateTime: 8 * time.Second, stepNum: 33, createdAt: 12 * time.Second, wantRelease: true},
			{name: "post_boundary_r3_at_10_shortens_firstAt_so_B34_at_11_blocked", lateRevOff: 3, lateTime: 10 * time.Second, stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
		} {
			subName := "p2_boundary_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "e7444444-1111-4aaa-8111-111111111101"
				sessB := "e7444444-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tA := base.Add(2 * time.Second)
				tR0 := base.Add(5 * time.Second)
				tR2 := base.Add(10 * time.Second)
				tR3 := base.Add(14 * time.Second)
				tR4 := base.Add(16 * time.Second)
				tLate := base.Add(tc.lateTime)
				tBCreated := base.Add(tc.createdAt)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
						{"question": "削除先の選択", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r29-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 削除…",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenCompat := strings.Join([]string{
					"対象の確認",
					"",
					"> 1. v1....",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenB := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. v1...",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				// r0: record A:31.
				paintScreen(p, screenA)
				p.ReplayHistory("")
				lA, _, r0, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenA")
				}
				s.observeVisibleAgyAsk(1, p, lA, tR0, r0, sessA)
				waitRecIdle(t, s, 1)

				st := s.mailAgyState(1)
				st.mu.Lock()
				gotA := st.seenActiveKey
				st.mu.Unlock()
				if gotA != sessA+":31" {
					t.Fatalf("%s: expected A:31 recorded first, got %q", subName, gotA)
				}

				r2, r3, r4 := r0+2, r0+3, r0+4
				aLines := strings.Split(screenA, "\n")
				compatLines := strings.Split(screenCompat, "\n")
				bLines := strings.Split(screenB, "\n")

				// Register r2 (boundary A) and r3 (t=14).
				s.observeVisibleAgyAsk(1, p, aLines, tR2, r2, sessA)
				s.observeVisibleAgyAsk(1, p, compatLines, tR3, r3, sessA)
				waitRecIdle(t, s, 1)

				// Switch live presence to B; pause r4 (t=16) in agyRecordAfterFDHook.
				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordAfterFDHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, bLines, tR4, r4, sessB)
				waitHook(t, entered, subName)

				// Deliver late observation (either pre-boundary r1 at t=8, or boundary-free r3 at t=10).
				s.observeVisibleAgyAsk(1, p, compatLines, tLate, r0+tc.lateRevOff, sessA)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordAfterFDHook = nil

				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: pre-boundary r1 leaked across r2 and blocked B:33 (R29 P2)", subName)
					}
					payload := "release-r29-p2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 796}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed (R29 P2): written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					st.mu.Lock()
					gotKey := st.seenActiveKey
					st.mu.Unlock()
					if gotKey == fmt.Sprintf("%s:%d", sessB, tc.stepNum) {
						t.Fatalf("%s: post-boundary late r3 (t=10) failed to block B:%d (R29 P2)", subName, tc.stepNum)
					}
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r29-p2\r"), msgID: 797}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: leaked mail delivery (R29 P2): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R29 P2): %q err=%v", subName, b, err)
					}
				}
			})
		}
	})

	// (3h-r30) R30 Two-Layer Architecture (obsMu capture->register serialization
	// + recMu-only revocation basis, questionState propagation, hintSess, and
	// late-boundary recomputation): covers all 8 required contrasts (P1-1..P1-5,
	// P2-1..P2-3) with 5s hook timeouts and real deliverMailWrite/PTY assertions.
	t.Run("r30_two_layer_revocation_recompute_and_nonblocking", func(t *testing.T) {
		waitHook := func(t *testing.T, ch <-chan struct{}, label string) {
			t.Helper()
			select {
			case <-ch:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for %s", label)
			}
		}

		// 1. P1-1: late same-rev capture AFTER noteAgyAskCleared (both orders).
		for _, clearFirst := range []bool{true, false} {
			orderLabel := "late_before_clear"
			if clearFirst {
				orderLabel = "clear_before_late"
			}
			for _, tc := range []struct {
				name        string
				stepNum     int
				createdAt   time.Duration
				wantRelease bool
			}{
				{name: "post_t10_B34_at_11_blocked", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
				{name: "pre_t10_B33_at_8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
			} {
				subName := "p1_1_" + orderLabel + "_" + tc.name
				t.Run(subName, func(t *testing.T) {
					teststate.Lock(t)
					home, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					t.Setenv("HOME", home)
					sessB := "e8111111-2222-4bbb-8222-222222222202"
					base := time.Now().Add(-20 * time.Second)
					tBCreated := base.Add(tc.createdAt)
					t10 := base.Add(10 * time.Second)
					t12 := base.Add(12 * time.Second)

					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
							{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						}),
					})

					s := newTestServer(t, "mail-r30-"+subName)
					s.mailCh = make(chan mailWrite, 4)
					s.mailInFlight = map[int64]bool{}
					s.jobInFlight = map[string]bool{}
					p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
					defer s.sup.KillAll()
					s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

					screenB := strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 更新対象の確認",
						"",
						"> 1. v1.2に更新",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")

					paintScreen(p, screenB)
					p.ReplayHistory("")
					lB, _, revB, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected screenB")
					}
					s.observeVisibleAgyAsk(1, p, lB, t12, revB, sessB)
					waitRecIdle(t, s, 1)

					if clearFirst {
						s.noteAgyAskCleared(1)
						s.observeVisibleAgyAsk(1, p, lB, t10, revB, "")
					} else {
						s.observeVisibleAgyAsk(1, p, lB, t10, revB, "")
						s.noteAgyAskCleared(1)
					}
					waitRecIdle(t, s, 1)

					paintScreen(p, idleScreen)
					p.ReplayHistory("")

					if tc.wantRelease {
						if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
							t.Fatalf("%s: expected B:33 (t=8) to release (R30 P1-1)", subName)
						}
						payload := "release-r30-p1-1\r"
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 801}); !written || werr != nil {
							t.Fatalf("%s: deliverMailWrite failed (R30 P1-1): written=%v err=%v", subName, written, werr)
						}
						waitPromptCondition(t, func() bool {
							b, _ := os.ReadFile(capPath)
							return strings.Contains(string(b), payload)
						})
					} else {
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r30-p1-1\r"), msgID: 802}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
							t.Fatalf("%s: leaked mail delivery (R30 P1-1): written=%v err=%v", subName, written, werr)
						}
						if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
							t.Fatalf("%s: leaked PTY bytes (R30 P1-1): %q err=%v", subName, b, err)
						}
					}
				})
			}
		}

		// 2. P1-2: queued retry (t=13) cannot resurrect a key revoked by late t=10.
		t.Run("p1_2_queued_retry_cannot_resurrect_revoked_key", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessB := "e8222222-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-20 * time.Second)
			t10 := base.Add(10 * time.Second)
			t11 := base.Add(11 * time.Second)
			t12 := base.Add(12 * time.Second)
			t13 := base.Add(13 * time.Second)

			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 34, t11, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r30-p1-2")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenB := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")

			paintScreen(p, screenB)
			p.ReplayHistory("")
			lB, _, revB, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screenB")
			}

			beforeReadEntered := make(chan struct{})
			beforeReadRelease := make(chan struct{})
			var beforeReadOnce sync.Once
			s.agyRecordBeforeReadHook = func() {
				beforeReadOnce.Do(func() {
					close(beforeReadEntered)
					<-beforeReadRelease
				})
			}

			afterFD2Entered := make(chan struct{})
			afterFD2Release := make(chan struct{})
			var afterFDCount atomic.Int32
			s.agyRecordAfterFDHook = func() {
				if afterFDCount.Add(1) == 2 {
					close(afterFD2Entered)
					<-afterFD2Release
				}
			}

			// Start t=12 and pause before transcript read.
			s.observeVisibleAgyAsk(1, p, lB, t12, revB, sessB)
			waitHook(t, beforeReadEntered, "p1_2 beforeRead")

			// Queue t=13 on the same questionID while t=12 is paused.
			s.observeVisibleAgyAsk(1, p, lB, t13, revB, sessB)

			// Let t=12 commit; t=13 begins and pauses at 2nd afterFD hook.
			close(beforeReadRelease)
			waitHook(t, afterFD2Entered, "p1_2 second afterFD")

			// Late t=10 revokes B:34 and updates qs (firstAt=10, gen++).
			s.observeVisibleAgyAsk(1, p, lB, t10, revB, "")

			// Resume queued t=13; it MUST NOT resurrect B:34.
			close(afterFD2Release)
			waitRecIdle(t, s, 1)
			s.agyRecordBeforeReadHook = nil
			s.agyRecordAfterFDHook = nil

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r30-p1-2\r"), msgID: 803}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
				t.Fatalf("queued retry resurrected revoked B:34 (R30 P1-2): written=%v err=%v", written, werr)
			}
			if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("leaked PTY bytes (R30 P1-2): %q err=%v", b, err)
			}
		})

		// 3. P1-3: created_at-omitted post-commit late revocation + GENERIC exception contrast.
		for _, tc := range []struct {
			name        string
			withGeneric bool
			wantRelease bool
		}{
			{name: "planner_response_mtime_11_revoked_by_t10", withGeneric: false, wantRelease: false},
			{name: "generic_append_contrast_releases", withGeneric: true, wantRelease: true},
		} {
			subName := "p1_3_omitted_created_at_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessB := "e8333333-2222-4bbb-8222-222222222202"
				now := time.Now()
				// Place t10/mtime11/t12 in the future relative to nothing? No:
				// keep FirstObservedAt (time.Now() during read) >= t12 by putting
				// t10=-5s, mtime11=-3s, t12=-1s so FirstObservedAt (~now) > t10!
				t10 := now.Add(-5 * time.Second)
				mtime11 := now.Add(-3 * time.Second)
				t12 := now.Add(-1 * time.Second)

				lines := []string{
					agyTranscriptAskJSON(t, 34, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					}),
				}
				if tc.withGeneric {
					lines = append(lines, `{"step_index":34,"source":"TOOL","type":"GENERIC","status":"DONE","content":"OK"}`)
				}
				writeServerAgyTranscript(t, home, sessB, lines)
				tPath, ok := session.AgyTranscriptPath(home, sessB)
				if !ok {
					t.Fatal("missing transcript path")
				}
				if err := os.Chtimes(tPath, mtime11, mtime11); err != nil {
					t.Fatal(err)
				}

				s := newTestServer(t, "mail-r30-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenB := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screenB)
				p.ReplayHistory("")
				lB, _, revB, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenB")
				}
				s.observeVisibleAgyAsk(1, p, lB, t12, revB, sessB)
				waitRecIdle(t, s, 1)

				st := s.mailAgyState(1)
				st.mu.Lock()
				beforeKey := st.seenActiveKey
				st.mu.Unlock()
				if beforeKey != sessB+":34" {
					t.Fatalf("%s: expected initial commit at t12, got %q", subName, beforeKey)
				}

				// Post-commit late arrival at t10 (< mtime11 < t12 <= FirstObservedAt).
				s.observeVisibleAgyAsk(1, p, lB, t10, revB, "")
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: GENERIC append contrast wrongly revoked (R30 P1-3)", subName)
					}
					payload := "release-r30-p1-3-generic\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 804}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed (R30 P1-3): written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r30-p1-3\r"), msgID: 805}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: created_at-omitted B:34 was not revoked by late t10 (R30 P1-3): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R30 P1-3): %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 4. P1-4: post-commit late arrival of stronger option constraint r3 (v1....).
		for _, tc := range []struct {
			name        string
			opt1BRec    string
			wantRelease bool
		}{
			{name: "v10_revoked_by_late_r3", opt1BRec: "v10に更新", wantRelease: false},
			{name: "v1dot2_kept_and_releases", opt1BRec: "v1.2に更新", wantRelease: true},
		} {
			subName := "p1_4_post_commit_strong_option_r3_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "e8444444-1111-4aaa-8111-111111111101"
				sessB := "e8444444-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tA := base.Add(2 * time.Second)
				tR0 := base.Add(5 * time.Second)
				tBCreated := base.Add(6 * time.Second)
				tR1 := base.Add(8 * time.Second)
				tR2 := base.Add(10 * time.Second)
				tR3 := base.Add(12 * time.Second)
				tR4 := base.Add(14 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
						{"question": "削除先の選択", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{tc.opt1BRec, "保留"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r30-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 削除…",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenCompat := strings.Join([]string{
					"対象の確認",
					"",
					"> 1. v1....",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenB := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. v1...",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screenA)
				p.ReplayHistory("")
				lA, _, r0, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenA")
				}
				s.observeVisibleAgyAsk(1, p, lA, tR0, r0, sessA)
				waitRecIdle(t, s, 1)

				r1, r2, r3, r4 := r0+1, r0+2, r0+3, r0+4
				aLines := strings.Split(screenA, "\n")
				compatLines := strings.Split(screenCompat, "\n")
				bLines := strings.Split(screenB, "\n")

				s.observeVisibleAgyAsk(1, p, compatLines, tR1, r1, sessA)
				s.observeVisibleAgyAsk(1, p, aLines, tR2, r2, sessA)

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				// Commit r4 BEFORE r3 arrives.
				s.observeVisibleAgyAsk(1, p, bLines, tR4, r4, sessB)
				waitRecIdle(t, s, 1)

				// Late r3 (v1....) arrives after r4 committed.
				s.observeVisibleAgyAsk(1, p, compatLines, tR3, r3, "")
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: matching v1.2 failed to release (R30 P1-4)", subName)
					}
					payload := "release-r30-p1-4\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 806}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed (R30 P1-4): written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r30-p1-4\r"), msgID: 807}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: post-commit r3 (v1....) failed to revoke v10 B:33 (R30 P1-4): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R30 P1-4): %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 5. P1-5: post-commit late arrival of inherited r3 with stale hint=A,
		//    plus pre-boundary r1 (hint=A) contrast that must NOT revoke B:33.
		for _, tc := range []struct {
			name        string
			lateRevOff  uint64
			lateTime    time.Duration
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "inherited_r3_hintA_at_10_revokes_B34_at_11", lateRevOff: 3, lateTime: 10 * time.Second, stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "inherited_r3_hintA_at_10_keeps_B33_at_8", lateRevOff: 3, lateTime: 10 * time.Second, stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
			{name: "pre_boundary_r1_hintA_at_8_does_not_revoke_B33_at_12", lateRevOff: 1, lateTime: 8 * time.Second, stepNum: 33, createdAt: 12 * time.Second, wantRelease: true},
		} {
			subName := "p1_5_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "e8555555-1111-4aaa-8111-111111111101"
				sessB := "e8555555-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tA := base.Add(2 * time.Second)
				tR0 := base.Add(5 * time.Second)
				tR2 := base.Add(9 * time.Second)
				tR3Late := base.Add(14 * time.Second)
				tR4 := base.Add(16 * time.Second)
				tLate := base.Add(tc.lateTime)
				tBCreated := base.Add(tc.createdAt)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
						{"question": "削除先の選択", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r30-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 削除…",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenCompat := strings.Join([]string{
					"対象の確認",
					"",
					"> 1. v1....",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenB := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. v1...",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screenA)
				p.ReplayHistory("")
				lA, _, r0, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenA")
				}
				s.observeVisibleAgyAsk(1, p, lA, tR0, r0, sessA)
				waitRecIdle(t, s, 1)

				r2, r3, r4 := r0+2, r0+3, r0+4
				aLines := strings.Split(screenA, "\n")
				compatLines := strings.Split(screenCompat, "\n")
				bLines := strings.Split(screenB, "\n")

				s.observeVisibleAgyAsk(1, p, aLines, tR2, r2, sessA)
				s.observeVisibleAgyAsk(1, p, compatLines, tR3Late, r3, sessA)

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				s.observeVisibleAgyAsk(1, p, bLines, tR4, r4, sessB)
				waitRecIdle(t, s, 1)

				// Late arrival with stale hint=A.
				s.observeVisibleAgyAsk(1, p, compatLines, tLate, r0+tc.lateRevOff, sessA)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatalf("%s: expected B:%d to release (R30 P1-5)", subName, tc.stepNum)
					}
					payload := "release-r30-p1-5\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 808}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed (R30 P1-5): written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r30-p1-5\r"), msgID: 809}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: late inherited r3 (hint=A) failed to revoke B:%d (R30 P1-5): written=%v err=%v", subName, tc.stepNum, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R30 P1-5): %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 6. P2-1: unrecorded A's footer vs B's firstAt (updated for R33 P1-2):
		//    - When A's footer (t=8) is live-FD-confirmed as A before switching
		//      to B, it MUST NOT shorten B's firstAt (t=12), so B:33 (t=10) releases.
		//    - When an unconfirmed hint=A footer (liveSess=="") arrives after B
		//      already took over, it MUST fail closed (cannot relax B's upper
		//      bound on an unverified hint alone, R33 P1-2).
		for _, liveConfirmedA := range []bool{true, false} {
			caseLabel := "live_confirmed_A_footer_releases_B33"
			if !liveConfirmedA {
				caseLabel = "unconfirmed_late_hintA_footer_fails_closed"
			}
			t.Run("p2_1_unrecorded_A_footer_"+caseLabel, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "e8666666-1111-4aaa-8111-111111111101"
				sessB := "e8666666-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-20 * time.Second)
				tA := base.Add(2 * time.Second)
				t0 := base.Add(5 * time.Second)
				tAFooter := base.Add(8 * time.Second)
				tBCreated := base.Add(10 * time.Second)
				tB := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
						{"question": "別の記録A", "options": []string{"続行", "中止"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r30-p2-1-"+caseLabel)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 会話Aの確認",
					"",
					"> 1. 続行",
					"  2. 中止",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				footerA := []string{
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenB := strings.Join([]string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				// Observe unrecorded A (live A confirmed, transcript mismatches).
				paintScreen(p, screenA)
				p.ReplayHistory("")
				lA, _, revA, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenA")
				}
				s.observeVisibleAgyAsk(1, p, lA, t0, revA, sessA)
				waitRecIdle(t, s, 1)

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if liveConfirmedA {
					// Capture A's footer while live presence is A so liveSess=A is confirmed.
					paintScreen(p, strings.Join(footerA, "\n"))
					p.ReplayHistory("")
					revF := p.OutputRevision()
					s.observeVisibleAgyAsk(1, p, footerA, tAFooter, revF, sessA)
					waitRecIdle(t, s, 1)
					if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
					paintScreen(p, screenB)
					p.ReplayHistory("")
					lB, _, revB, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected screenB")
					}
					s.observeVisibleAgyAsk(1, p, lB, tB, revB, sessB)
					waitRecIdle(t, s, 1)
				} else {
					if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
					entered := make(chan struct{})
					release := make(chan struct{})
					var once sync.Once
					s.agyRecordAfterFDHook = func() {
						once.Do(func() {
							close(entered)
							<-release
						})
					}
					paintScreen(p, screenB)
					p.ReplayHistory("")
					lB, _, revB, ok := agyScreenHasAskLines(p)
					if !ok {
						t.Fatal("expected screenB")
					}
					if revB <= revA+1 {
						revB = revA + 2
					}
					s.observeVisibleAgyAsk(1, p, lB, tB, revB, sessB)
					waitHook(t, entered, "p2_1 afterFD")
					s.observeVisibleAgyAsk(1, p, footerA, tAFooter, revA+1, sessA)
					close(release)
					waitRecIdle(t, s, 1)
					s.agyRecordAfterFDHook = nil
				}

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if liveConfirmedA {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
						t.Fatal("live-confirmed A footer shortened B's firstAt and blocked valid B:33 (R30 P2-1 / R33 P1-2)")
					}
					payload := "release-r30-p2-1\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 810}); !written || werr != nil {
						t.Fatalf("deliverMailWrite failed (R30 P2-1): written=%v err=%v", written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r30-p2-1-unconfirmed\r"), msgID: 810}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("unconfirmed hint=A footer relaxed B's upper bound (R33 P1-2): written=%v err=%v", written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("leaked PTY bytes (R30 P2-1 unconfirmed): %q err=%v", b, err)
					}
				}
			})
		}

		// 7. P2-2: late arrival of boundary r2 (t=10) recomputes r4's pending/qs
		//    so pre-boundary r1 (t=8) is excised and valid B:33 (t=12) releases.
		t.Run("p2_2_late_boundary_r2_recomputes_pending_and_releases_B33", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "e8777777-1111-4aaa-8111-111111111101"
			sessB := "e8777777-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-25 * time.Second)
			tA := base.Add(2 * time.Second)
			tR0 := base.Add(5 * time.Second)
			tR1 := base.Add(8 * time.Second)
			tR2 := base.Add(10 * time.Second)
			tBCreated := base.Add(12 * time.Second)
			tR3 := base.Add(14 * time.Second)
			tR4 := base.Add(16 * time.Second)

			writeServerAgyTranscript(t, home, sessA, []string{
				agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
					{"question": "削除先の選択", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
				}),
			})
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, tBCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r30-p2-2")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenA := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 削除…",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			screenCompat := strings.Join([]string{
				"対象の確認",
				"",
				"> 1. v1....",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			screenB := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. v1...",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")

			paintScreen(p, screenA)
			p.ReplayHistory("")
			lA, _, r0, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screenA")
			}
			s.observeVisibleAgyAsk(1, p, lA, tR0, r0, sessA)
			waitRecIdle(t, s, 1)

			r1, r2, r3, r4 := r0+1, r0+2, r0+3, r0+4
			aLines := strings.Split(screenA, "\n")
			compatLines := strings.Split(screenCompat, "\n")
			bLines := strings.Split(screenB, "\n")

			// Register r1 (t=8) and r3 (t=14) WITHOUT boundary r2 yet.
			s.observeVisibleAgyAsk(1, p, compatLines, tR1, r1, sessA)
			s.observeVisibleAgyAsk(1, p, compatLines, tR3, r3, sessA)

			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
				t.Fatal(err)
			}
			entered := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			s.agyRecordAfterFDHook = func() {
				once.Do(func() {
					close(entered)
					<-release
				})
			}
			s.observeVisibleAgyAsk(1, p, bLines, tR4, r4, sessB)
			waitHook(t, entered, "p2_2 afterFD")

			// Boundary r2 (t=10) arrives LAST: must recompute r4's firstAt from 8 to 14.
			s.observeVisibleAgyAsk(1, p, aLines, tR2, r2, sessA)
			close(release)
			waitRecIdle(t, s, 1)
			s.agyRecordAfterFDHook = nil

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
				t.Fatal("late boundary r2 failed to recompute firstAt=14 and blocked valid B:33 (R30 P2-2)")
			}
			payload := "release-r30-p2-2\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 811}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed (R30 P2-2): written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})

		// 8. P2-3: post-commit revocation in observeVisibleAgyAsk MUST NOT block
		//    on st.mu while still blocking subsequent delivery once st.mu releases.
		t.Run("p2_3_post_commit_revocation_never_blocks_on_st_mu", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessB := "e8888888-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-20 * time.Second)
			t10 := base.Add(10 * time.Second)
			t11 := base.Add(11 * time.Second)
			t12 := base.Add(12 * time.Second)

			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 34, t11, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r30-p2-3")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenB := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")

			paintScreen(p, screenB)
			p.ReplayHistory("")
			lB, _, revB, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screenB")
			}
			s.observeVisibleAgyAsk(1, p, lB, t12, revB, sessB)
			waitRecIdle(t, s, 1)

			// Hold st.mu externally while active & recorded; observeVisibleAgyAsk
			// with earlier t=10 MUST return within 500ms without touching st.mu.
			st := s.mailAgyState(1)
			st.mu.Lock()
			done := make(chan struct{})
			go func() {
				s.observeVisibleAgyAsk(1, p, lB, t10, revB, "")
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(500 * time.Millisecond):
				st.mu.Unlock()
				t.Fatal("observeVisibleAgyAsk blocked on st.mu during post-commit revocation (R30 P2-3)")
			}
			st.mu.Unlock()
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r30-p2-3\r"), msgID: 812}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
				t.Fatalf("revoked B:34 leaked mail delivery after st.mu release (R30 P2-3): written=%v err=%v", written, werr)
			}
			if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("leaked PTY bytes (R30 P2-3): %q err=%v", b, err)
			}
		})
	})

	// (3h-r31) R31 final root-cause fixes (product P1-1..P1-3, P2-1..P2-2 +
	// Layer-2 unit counterexamples A/B/C/D/E).
	t.Run("r31_final_root_cause_fixes", func(t *testing.T) {
		waitHook := func(t *testing.T, ch <-chan struct{}, label string) {
			t.Helper()
			select {
			case <-ch:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for hook %s", label)
			}
		}

		// 1. P1-1: stale non-ask clear in scan (both normal watch-cancel and
		//    manual UserActive clear paths) must NOT wipe a newly registered B
		//    captured while obsMu was released around cancelScreenPrompt.
		for _, manualPath := range []bool{false, true} {
			pathLabel := "normal_watch_cancel"
			if manualPath {
				pathLabel = "manual_user_active"
			}
			for _, tc := range []struct {
				name        string
				stepNum     int
				offset      time.Duration
				wantRelease bool
			}{
				{name: "post_t10_B34_blocked", stepNum: 34, offset: 2 * time.Second, wantRelease: false},
				{name: "pre_t10_B33_releases", stepNum: 33, offset: -5 * time.Second, wantRelease: true},
			} {
				subName := "p1_1_" + pathLabel + "_" + tc.name
				t.Run(subName, func(t *testing.T) {
					teststate.Lock(t)
					home, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					t.Setenv("HOME", home)
					sessA := "e9111111-1111-4aaa-8111-111111111101"
					sessB := "e9111111-2222-4bbb-8222-222222222202"
					writeServerAgyTranscript(t, home, sessA, []string{
						agyTranscriptAskJSONAt(t, 31, time.Now().Add(-30*time.Second), []map[string]any{
							{"question": "旧会話Aの質問", "options": []string{"続行", "中止"}, "is_multi_select": false},
						}),
					})
					s, p, capPath := screenAgyTerminalWithPresence(t, 120, 24, home, sessA)
					s.mailCh = make(chan mailWrite, 4)
					s.mailInFlight = map[int64]bool{}
					s.jobInFlight = map[string]bool{}
					s.sup.RestoreMailInputTimes(map[int]int64{1: 1})
					s.app.Do(func() {
						s.app.SetReported(1, "agy", "blocked")
						s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessA, Source: "observed:file"})
					})

					screenA := strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 旧会話Aの質問",
						"",
						"> 1. 続行",
						"  2. 中止",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")
					screenB := strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 更新対象の確認",
						"",
						"> 1. v1.2に更新",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n")

					// Establish active AgyQuestion watch for A.
					paintScreen(p, screenA)
					p.ReplayHistory("")
					scanScreen(s)
					waitRecIdle(t, s, 1)
					var hasWatch bool
					s.app.Do(func() {
						w := s.screenPrompts.watches[1]
						hasWatch = w != nil && w.prompt != nil && w.prompt.AgyQuestion
					})
					if !hasWatch {
						t.Fatalf("%s: failed to establish initial AgyQuestion watch", subName)
					}

					// Switch screen to strict idle and run 1st mismatch scan.
					paintScreen(p, idleScreen)
					p.ReplayHistory("")
					if manualPath {
						s.sup.Input(1, []byte("\x1b"))
						if !p.UserActive() {
							t.Fatalf("%s: expected pane UserActive after manual input", subName)
						}
						waitPromptCondition(t, func() bool {
							b, _ := os.ReadFile(capPath)
							return len(b) > 0
						})
						if err := os.Truncate(capPath, 0); err != nil {
							t.Fatal(err)
						}
					}
					scanScreen(s)

					// On 2nd scan, right after cancelScreenPrompt (obsMu released)
					// and BEFORE scan re-acquires obsMu to call
					// noteAgyAskClearedIfUnchanged, switch to live B and register B
					// via real agyAskBlockingDeliveryBound (t10).
					var hookRan atomic.Bool
					var t10 time.Time
					var revB uint64
					var lB []string
					s.agyBeforeClearAfterCancelHook = func() {
						if !hookRan.CompareAndSwap(false, true) {
							return
						}
						presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
						if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
							t.Errorf("rename presence: %v", err)
							return
						}
						paintScreen(p, screenB)
						p.ReplayHistory("")
						var ok bool
						lB, _, revB, ok = agyScreenHasAskLines(p)
						if !ok {
							t.Errorf("expected screenB lines")
							return
						}
						t10 = time.Now()
						// Exercise both product call shapes: initial delivery check ("", false)
						// and pre-write bound check (sessB, true) (R32 §6).
						if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); !blocked {
							t.Errorf("%s: expected initial delivery check (empty wantSession) to block on visible B", subName)
						}
						if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); !blocked {
							t.Errorf("%s: expected pre-write delivery check (sessB, enforce=true) to block on visible B", subName)
						}
					}
					scanScreen(s)
					s.agyBeforeClearAfterCancelHook = nil
					if !hookRan.Load() {
						t.Fatalf("%s: agyBeforeClearAfterCancelHook did not fire", subName)
					}
					waitRecIdle(t, s, 1)

					// Verify B's active ask state survived the stale non-ask clear.
					st := s.mailAgyState(1)
					st.recMu.Lock()
					stillActive := st.screenAskActive
					st.recMu.Unlock()
					if !stillActive {
						t.Fatalf("%s: stale non-ask clear wiped newly registered B (R31 P1-1)", subName)
					}

					// Now write B's transcript (after t10 for B34, before t10 for B33)
					// and trigger a follow-up observation at t12 (> tBCreated).
					tBCreated := t10.Add(tc.offset)
					t12 := t10.Add(4 * time.Second)
					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
							{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						}),
					})
					s.observeVisibleAgyAsk(1, p, lB, t12, revB, sessB)
					waitRecIdle(t, s, 1)

					paintScreen(p, idleScreen)
					p.ReplayHistory("")
					if manualPath {
						// Clear the 3s UserActive window so deliverMailWrite exercises
						// the agy guard directly without deferring on manual Esc input.
						s.sup.RestoreMailInputTimes(map[int]int64{1: 1})
					}
					if tc.wantRelease {
						if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, false); blocked {
							t.Fatalf("%s: expected pre-t10 B:33 to release (R31 P1-1)", subName)
						}
						payload := "release-r31-p1-1\r"
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 820}); !written || werr != nil {
							t.Fatalf("%s: deliverMailWrite failed (R31 P1-1): written=%v err=%v", subName, written, werr)
						}
						waitPromptCondition(t, func() bool {
							b, _ := os.ReadFile(capPath)
							return strings.Contains(string(b), payload)
						})
						ackDone := make(chan struct{})
						go func() {
							s.mailAckWG.Wait()
							close(ackDone)
						}()
						waitHook(t, ackDone, subName+" mailAckWG")
					} else {
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r31-p1-1\r"), msgID: 821}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
							t.Fatalf("%s: stale clear let post-t10 B:34 leak (R31 P1-1): written=%v err=%v", subName, written, werr)
						}
						if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
							t.Fatalf("%s: leaked PTY bytes (R31 P1-1): %q err=%v", subName, b, err)
						}
					}
				})
			}
		}

		// 2. P1-2: foreground/reported transition from non-agy to agy inside
		//    readScreenPromptObserved must NOT drop the first visible agy ask frame.
		for _, tc := range []struct {
			name        string
			stepNum     int
			offset      time.Duration
			wantRelease bool
		}{
			{name: "post_t10_B34_blocked", stepNum: 34, offset: 2 * time.Second, wantRelease: false},
			{name: "pre_t10_B33_releases", stepNum: 33, offset: -5 * time.Second, wantRelease: true},
		} {
			subName := "p1_2_foreground_transition_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessB := "e9222222-2222-4bbb-8222-222222222202"

				s := newTestServer(t, "mail-r31-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				teststate.Setenv(t, "SHELL", "/bin/sh")
				dir := t.TempDir()
				capPath := filepath.Join(dir, "keys")
				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.MkdirAll(presDir, 0o755); err != nil {
					t.Fatal(err)
				}
				lockPath := filepath.Join(presDir, sessB+".lock")
				if err := os.WriteFile(lockPath, []byte("lock"), 0o600); err != nil {
					t.Fatal(err)
				}
				// Spawn with a non-agy foreground shell so screenPromptAgent starts
				// as "claude" (from SetReported), then exec into real agy binary
				// right before readScreenPromptObserved inside scan.
				flipFlag := filepath.Join(dir, "flip-to-agy")
				agyBin := agentLink(t, "agy", "/bin/cat")
				script := fmt.Sprintf("stty raw -echo; exec 9<%q; printf READY; while [ ! -f %q ]; do sleep 0.01; done; exec %q > %q", lockPath, flipFlag, agyBin, capPath)
				p, err := s.sup.SpawnWith(1, dir, 120, 24, []string{"HOME=" + home}, []string{"/bin/sh", "-c", script})
				if err != nil {
					t.Fatal(err)
				}
				s.app.SetReported(1, "claude", "blocked")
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
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenB := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				var hookRan atomic.Bool
				var t10 time.Time
				s.agyBeforeReadPromptHook = func() {
					if !hookRan.CompareAndSwap(false, true) {
						return
					}
					// Transition real foreground process to agy and draw B right
					// before readScreenPromptObserved runs inside scan.
					if err := os.WriteFile(flipFlag, []byte("go"), 0o600); err != nil {
						t.Errorf("write flipFlag: %v", err)
						return
					}
					waitForegroundAgent(t, p, "agy")
					s.app.SetReported(1, "agy", "blocked")
					paintScreen(p, screenB)
					p.ReplayHistory("")
					t10 = time.Now()
				}
				scanScreen(s)
				s.agyBeforeReadPromptHook = nil
				if !hookRan.Load() {
					t.Fatalf("%s: agyBeforeReadPromptHook did not run", subName)
				}
				waitRecIdle(t, s, 1)

				st := s.mailAgyState(1)
				st.recMu.Lock()
				active := st.screenAskActive
				st.recMu.Unlock()
				if !active {
					t.Fatalf("%s: initial agy frame dropped across non-agy->agy transition (R31 P1-2)", subName)
				}

				lB, _, revB, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenB")
				}
				tBCreated := t10.Add(tc.offset)
				t12 := t10.Add(4 * time.Second)
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					}),
				})
				s.observeVisibleAgyAsk(1, p, lB, t12, revB, sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, false); blocked {
						t.Fatalf("%s: expected pre-t10 B:33 to release (R31 P1-2)", subName)
					}
					payload := "release-r31-p1-2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 822}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed (R31 P1-2): written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
					ackDone := make(chan struct{})
					go func() {
						s.mailAckWG.Wait()
						close(ackDone)
					}()
					waitHook(t, ackDone, subName+" mailAckWG")
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r31-p1-2\r"), msgID: 823}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: dropped transition frame let post-t10 B:34 leak (R31 P1-2): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R31 P1-2): %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 3. P1-3: B's own footer timestamp carries over from unrecorded A in BOTH
		//    forward (B footer t=10 -> B full t=12) and reverse (B full t=12
		//    paused in afterFD -> B footer t=10) orders, while A's hint footer
		//    never pollutes B.
		for _, mode := range []struct {
			name        string
			reverse     bool
			footerSessA bool
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "forward_B_footer_10_blocks_B34_at_11", reverse: false, footerSessA: false, stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "forward_B_footer_10_releases_B33_at_8", reverse: false, footerSessA: false, stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
			{name: "reverse_afterFD_B_footer_10_blocks_B34_at_11", reverse: true, footerSessA: false, stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "reverse_afterFD_B_footer_10_releases_B33_at_8", reverse: true, footerSessA: false, stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
			{name: "contrast_A_footer_10_releases_B33_at_10", reverse: false, footerSessA: true, stepNum: 33, createdAt: 10 * time.Second, wantRelease: true},
		} {
			subName := "p1_3_" + mode.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "e9333333-1111-4aaa-8111-111111111101"
				sessB := "e9333333-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tA := base.Add(2 * time.Second)
				t0 := base.Add(5 * time.Second)
				tFooter := base.Add(10 * time.Second)
				tBCreated := base.Add(mode.createdAt)
				tBFull := base.Add(12 * time.Second)

				// A's transcript intentionally mismatches screenA so A is
				// live-confirmed (recObservedSess=A) but unrecorded.
				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
						{"question": "別の記録A", "options": []string{"続行", "中止"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, mode.stepNum, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r31-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 会話Aの確認",
					"",
					"> 1. 続行",
					"  2. 中止",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				footerOnly := []string{
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenB := strings.Join([]string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screenA)
				p.ReplayHistory("")
				lA, _, revA, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenA")
				}
				s.observeVisibleAgyAsk(1, p, lA, t0, revA, sessA)
				waitRecIdle(t, s, 1)
				stA := s.mailAgyState(1)
				stA.mu.Lock()
				seenAfterA := stA.seenActiveKey
				stA.recMu.Lock()
				obsSessAfterA := stA.recObservedSess
				stA.recMu.Unlock()
				stA.mu.Unlock()
				if obsSessAfterA != sessA || seenAfterA != "" {
					t.Fatalf("%s: expected unrecorded live A (recObservedSess=%q, seenActiveKey=%q)", subName, obsSessAfterA, seenAfterA)
				}

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				paintScreen(p, screenB)
				p.ReplayHistory("")
				lB, _, revB, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenB")
				}
				if revB <= revA+1 {
					revB = revA + 2
				}
				footerSess := sessB
				if mode.footerSessA {
					footerSess = sessA
				}

				if !mode.reverse {
					s.observeVisibleAgyAsk(1, p, footerOnly, tFooter, revA+1, footerSess)
					s.observeVisibleAgyAsk(1, p, lB, tBFull, revB, sessB)
					waitRecIdle(t, s, 1)
				} else {
					entered := make(chan struct{})
					release := make(chan struct{})
					var once sync.Once
					s.agyRecordAfterFDHook = func() {
						once.Do(func() {
							close(entered)
							<-release
						})
					}
					s.observeVisibleAgyAsk(1, p, lB, tBFull, revB, sessB)
					waitHook(t, entered, subName+" afterFD")
					s.observeVisibleAgyAsk(1, p, footerOnly, tFooter, revA+1, footerSess)
					close(release)
					waitRecIdle(t, s, 1)
					s.agyRecordAfterFDHook = nil
				}

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if mode.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, false); blocked {
						t.Fatalf("%s: expected B:%d to release (R31 P1-3)", subName, mode.stepNum)
					}
					payload := "release-r31-p1-3\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 824}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed (R31 P1-3): written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r31-p1-3\r"), msgID: 825}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: B's own footer (t=10) failed to block B:34 (t=11) (R31 P1-3): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R31 P1-3): %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 4. P2-1 & Layer-2 C: multi-question step commits the exact common-matching
		//    question subset (so Q2/2 rescan never self-revokes, and Q2/3 committed
		//    is revoked when late r3 matches only Q1).
		t.Run("p2_1_q2_of_2_rescan_keeps_release", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "e9444444-1111-4aaa-8111-111111111101"
			base := time.Now().Add(-20 * time.Second)
			tCreated := base.Add(6 * time.Second)
			tObs := base.Add(10 * time.Second)

			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
					{"question": "第1問の確認", "options": []string{"A案", "B案"}, "is_multi_select": false},
					{"question": "第2問の確認", "options": []string{"実行する", "保留する"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r31-p2-1")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenQ2 := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 2/2: 第2問の確認",
				"",
				"> 1. 実行する",
				"  2. 保留する",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Submit All · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")

			paintScreen(p, screenQ2)
			p.ReplayHistory("")
			lQ2, _, revQ2, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screenQ2")
			}
			s.observeVisibleAgyAsk(1, p, lQ2, tObs, revQ2, sess)
			waitRecIdle(t, s, 1)

			st := s.mailAgyState(1)
			st.mu.Lock()
			beforeKey := st.seenActiveKey
			st.mu.Unlock()
			if beforeKey != sess+":33" {
				t.Fatalf("expected Q2/2 initial commit, got %q", beforeKey)
			}

			// Re-scan identical Q2/2 on the same rev: must NOT self-revoke.
			s.observeVisibleAgyAsk(1, p, lQ2, tObs.Add(1*time.Second), revQ2, sess)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, false); blocked {
				t.Fatal("Q2/2 same-rev rescan falsely self-revoked (R31 P2-1)")
			}
			payload := "release-r31-p2-1\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 826}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed (R31 P2-1): written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})

		for _, tc := range []struct {
			name        string
			q1Opt1      string
			q2Opt1      string
			wantRelease bool
		}{
			{name: "q2_v10_revoked_by_late_r3_matching_only_q1", q1Opt1: "v1.2に更新", q2Opt1: "v10に更新", wantRelease: false},
			{name: "q2_v1dot2_kept_and_releases", q1Opt1: "v2.0に更新", q2Opt1: "v1.2に更新", wantRelease: true},
		} {
			subName := "layer2_c_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sess := "e9444444-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tCreated := base.Add(6 * time.Second)
				tR3 := base.Add(12 * time.Second)
				tR4 := base.Add(14 * time.Second)

				writeServerAgyTranscript(t, home, sess, []string{
					agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{tc.q1Opt1, "保留"}, "is_multi_select": false},
						{"question": "更新対象の確認", "options": []string{tc.q2Opt1, "保留"}, "is_multi_select": false},
						{"question": "最終確認", "options": []string{"送信", "取消"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r31-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenQ2 := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/3: 更新対象の確認",
					"",
					"> 1. v1...",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				lateR3 := strings.Split(strings.Join([]string{
					"対象の確認",
					"",
					"> 1. v1....",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")

				paintScreen(p, screenQ2)
				p.ReplayHistory("")
				lQ2, _, revQ2, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenQ2")
				}
				r4 := revQ2 + 4
				r3 := r4 - 1
				s.observeVisibleAgyAsk(1, p, lQ2, tR4, r4, sess)
				waitRecIdle(t, s, 1)

				st := s.mailAgyState(1)
				st.mu.Lock()
				beforeKey := st.seenActiveKey
				st.mu.Unlock()
				if beforeKey != sess+":33" {
					t.Fatalf("%s: expected Q2/3 initial commit, got %q", subName, beforeKey)
				}

				// Verify precondition: lateR3 matches ONLY Q1 in the reject case
				// and ONLY Q2 in the release contrast (R32 §6).
				q1Only := []session.AgyQuestion{{StepIndex: 33, Index: 1, Total: 3, Question: "更新対象の確認", Options: []string{tc.q1Opt1, "保留"}}}
				q2Only := []session.AgyQuestion{{StepIndex: 33, Index: 2, Total: 3, Question: "更新対象の確認", Options: []string{tc.q2Opt1, "保留"}}}
				if !tc.wantRelease {
					if !agyVisibleScreenMatchesPendingLines(lateR3, q1Only) {
						t.Fatalf("%s: precondition failed: lateR3 must match Q1", subName)
					}
					if agyVisibleScreenMatchesPendingLines(lateR3, q2Only) {
						t.Fatalf("%s: precondition failed: lateR3 must NOT match Q2 (%q)", subName, tc.q2Opt1)
					}
				} else {
					if agyVisibleScreenMatchesPendingLines(lateR3, q1Only) {
						t.Fatalf("%s: precondition failed: lateR3 must NOT match Q1 (%q)", subName, tc.q1Opt1)
					}
					if !agyVisibleScreenMatchesPendingLines(lateR3, q2Only) {
						t.Fatalf("%s: precondition failed: lateR3 must match Q2", subName)
					}
				}

				s.observeVisibleAgyAsk(1, p, lateR3, tR3, r3, sess)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, false); blocked {
						t.Fatalf("%s: matching Q2 v1.2 failed to release (R31 Layer-2 C)", subName)
					}
					payload := "release-r31-layer2-c\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 827}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed (R31 Layer-2 C): written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r31-layer2-c\r"), msgID: 828}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: late r3 matching only Q1 failed to revoke Q2 v10 (R31 Layer-2 C): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R31 Layer-2 C): %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 5. P2-2: repeated revocation scans keep qs.lines & qs.gen bounded,
		//    recRevokedKeys evicts oldest at 17th entry, and a genuine newer rev
		//    (> revokedRev) cleanly re-commits and releases.
		t.Run("p2_2_revoked_bounded_eviction_and_new_rev_recommit", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "e9555555-1111-4aaa-8111-111111111101"
			base := time.Now().Add(-20 * time.Second)
			t10 := base.Add(10 * time.Second)
			t11 := base.Add(11 * time.Second)
			t12 := base.Add(12 * time.Second)
			t14 := base.Add(14 * time.Second)

			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSONAt(t, 34, t11, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r31-p2-2")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenB := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")

			paintScreen(p, screenB)
			p.ReplayHistory("")
			lB, _, revB, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screenB")
			}
			s.observeVisibleAgyAsk(1, p, lB, t12, revB, sess)
			waitRecIdle(t, s, 1)

			st := s.mailAgyState(1)
			st.mu.Lock()
			if st.seenActiveKey != sess+":34" {
				st.mu.Unlock()
				t.Fatalf("expected initial commit %s:34, got %q", sess, st.seenActiveKey)
			}
			st.mu.Unlock()

			// First revocation by t10.
			s.observeVisibleAgyAsk(1, p, lB, t10, revB, "")
			waitRecIdle(t, s, 1)

			st.recMu.Lock()
			qid := st.recRecordedBasis.questionID
			qs := st.questionStates[qid]
			if qs == nil || !qs.revoked {
				st.recMu.Unlock()
				t.Fatal("expected qs.revoked=true after revocation")
			}
			linesAfterFirst := len(qs.lines)
			genAfterFirst := qs.gen
			st.recMu.Unlock()

			// Repeat 10 identical late revocation scans: neither qs.lines nor qs.gen may grow.
			for i := 0; i < 10; i++ {
				s.observeVisibleAgyAsk(1, p, lB, t10, revB, "")
			}
			waitRecIdle(t, s, 1)

			st.recMu.Lock()
			qs = st.questionStates[qid]
			if len(qs.lines) != linesAfterFirst || qs.gen != genAfterFirst {
				st.recMu.Unlock()
				t.Fatalf("repeated revocation grew qs state: lines %d->%d gen %d->%d (R31 P2-2)", linesAfterFirst, len(qs.lines), genAfterFirst, qs.gen)
			}
			// Verify 17th recRevokedKeys entry evicts oldest while bounding size at 16.
			for i := 1; i <= maxAgyRevokedKeys; i++ {
				st.markKeyRevokedLocked(fmt.Sprintf("evict-key:%d", i), uint64(i))
			}
			if len(st.recRevokedKeys) != maxAgyRevokedKeys {
				st.recMu.Unlock()
				t.Fatalf("recRevokedKeys exceeded cap %d: got %d", maxAgyRevokedKeys, len(st.recRevokedKeys))
			}
			if _, stillPresent := st.recRevokedKeys[sess+":34"]; stillPresent {
				st.recMu.Unlock()
				t.Fatal("oldest revoked key was not evicted on 17th insertion")
			}
			// Restore revocation of sess:34 at revB, then verify genuine newer rev (> revB) re-commits.
			st.markKeyRevokedLocked(sess+":34", revB)
			st.recMu.Unlock()

			s.noteAgyAskCleared(1)
			s.observeVisibleAgyAsk(1, p, lB, t14, revB+1, sess)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, false); blocked {
				t.Fatal("genuine newer rev (> revokedRev) failed to re-commit and release (R31 P2-2/B)")
			}
			payload := "release-r31-p2-2-newrev\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 829}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed (R31 P2-2): written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})

		// 6. Layer-2 A (part 1): post-clear late uninherited adjacent r3
		//    (r0 -> r1 -> r2(boundary) -> r4(commit) -> clear -> r3).
		for _, tc := range []struct {
			name        string
			opt1B       string
			wantRelease bool
		}{
			{name: "v10_revoked_by_post_clear_uninherited_r3", opt1B: "v10に更新", wantRelease: false},
			{name: "v1dot2_kept_and_releases", opt1B: "v1.2に更新", wantRelease: true},
		} {
			subName := "layer2_a_post_clear_uninherited_r3_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "e9666666-1111-4aaa-8111-111111111101"
				sessB := "e9666666-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tA := base.Add(2 * time.Second)
				tR0 := base.Add(5 * time.Second)
				tBCreated := base.Add(6 * time.Second)
				tR1 := base.Add(8 * time.Second)
				tR2 := base.Add(10 * time.Second)
				tR3 := base.Add(12 * time.Second)
				tR4 := base.Add(14 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
						{"question": "削除先の選択", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{tc.opt1B, "保留"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r31-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 削除…",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenCompat := strings.Join([]string{
					"対象の確認",
					"",
					"> 1. v1....",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenB := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. v1...",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screenA)
				p.ReplayHistory("")
				lA, _, r0, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenA")
				}
				s.observeVisibleAgyAsk(1, p, lA, tR0, r0, sessA)
				waitRecIdle(t, s, 1)

				r1, r2, r3, r4 := r0+1, r0+2, r0+3, r0+4
				aLines := strings.Split(screenA, "\n")
				compatLines := strings.Split(screenCompat, "\n")
				bLines := strings.Split(screenB, "\n")

				s.observeVisibleAgyAsk(1, p, compatLines, tR1, r1, sessA)
				s.observeVisibleAgyAsk(1, p, aLines, tR2, r2, sessA)

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				s.observeVisibleAgyAsk(1, p, bLines, tR4, r4, sessB)
				waitRecIdle(t, s, 1)

				st := s.mailAgyState(1)
				st.mu.Lock()
				beforeKey := st.seenActiveKey
				st.mu.Unlock()
				if beforeKey != sessB+":33" {
					t.Fatalf("%s: expected r4 initial commit %s:33, got %q", subName, sessB, beforeKey)
				}

				// Clear BEFORE uninherited adjacent r3 arrives!
				s.noteAgyAskCleared(1)
				s.observeVisibleAgyAsk(1, p, compatLines, tR3, r3, "")
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, false); blocked {
						t.Fatalf("%s: matching v1.2 failed to release (R31 Layer-2 A)", subName)
					}
					payload := "release-r31-layer2-a1\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 830}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed (R31 Layer-2 A): written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r31-layer2-a1\r"), msgID: 831}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: post-clear uninherited r3 failed to revoke v10 B:33 (R31 Layer-2 A): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R31 Layer-2 A): %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 7. Layer-2 A (part 2): in-flight t=12 paused in beforeRead -> clear ->
		//    late t=10 (same rev) -> resume t=12 must block 11 and release 8.
		for _, tc := range []struct {
			name        string
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "B34_at_11_blocked", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "B33_at_8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
		} {
			subName := "layer2_a_inflight_clear_late_t10_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessB := "e9666666-3333-4ccc-8333-333333333303"
				base := time.Now().Add(-20 * time.Second)
				t10 := base.Add(10 * time.Second)
				tBCreated := base.Add(tc.createdAt)
				t12 := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r31-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenB := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screenB)
				p.ReplayHistory("")
				lB, _, revB, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenB")
				}

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordBeforeReadHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}

				s.observeVisibleAgyAsk(1, p, lB, t12, revB, sessB)
				waitHook(t, entered, subName+" beforeRead")

				// Clear, then late t=10 arrives for the same rev while t=12 is paused.
				s.noteAgyAskCleared(1)
				s.observeVisibleAgyAsk(1, p, lB, t10, revB, "")
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordBeforeReadHook = nil

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, false); blocked {
						t.Fatalf("%s: expected B:33 (t=8) to release (R31 Layer-2 A)", subName)
					}
					payload := "release-r31-layer2-a2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 832}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed (R31 Layer-2 A): written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r31-layer2-a2\r"), msgID: 833}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: in-flight t=12 ignored post-clear late t=10 and leaked B:34 (R31 Layer-2 A): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R31 Layer-2 A): %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 8. Layer-2 B: t=12 commit -> clear -> late t=10 revokes -> late t=13
		//    (same rev) must NOT resurrect the revoked key, while genuine rev+1 does.
		t.Run("layer2_b_post_clear_revoked_same_rev_t13_blocked_new_rev_releases", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessB := "e9777777-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-20 * time.Second)
			t10 := base.Add(10 * time.Second)
			t11 := base.Add(11 * time.Second)
			t12 := base.Add(12 * time.Second)
			t13 := base.Add(13 * time.Second)
			t14 := base.Add(14 * time.Second)

			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 34, t11, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r31-layer2-b")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenB := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")

			paintScreen(p, screenB)
			p.ReplayHistory("")
			lB, _, revB, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screenB")
			}
			s.observeVisibleAgyAsk(1, p, lB, t12, revB, sessB)
			waitRecIdle(t, s, 1)

			st := s.mailAgyState(1)
			st.mu.Lock()
			beforeKey := st.seenActiveKey
			st.mu.Unlock()
			if beforeKey != sessB+":34" {
				t.Fatalf("expected initial commit %s:34, got %q", sessB, beforeKey)
			}

			// Clear -> late t=10 revokes -> late t=13 on the SAME rev must NOT resurrect.
			s.noteAgyAskCleared(1)
			s.observeVisibleAgyAsk(1, p, lB, t10, revB, "")
			s.observeVisibleAgyAsk(1, p, lB, t13, revB, sessB)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r31-layer2-b\r"), msgID: 834}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
				t.Fatalf("same-rev late t=13 resurrected revoked B:34 (R31 Layer-2 B): written=%v err=%v", written, werr)
			}
			if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("leaked PTY bytes (R31 Layer-2 B): %q err=%v", b, err)
			}

			// Contrast: genuine newer rev (> revokedRev) cleanly commits and releases.
			s.noteAgyAskCleared(1)
			s.observeVisibleAgyAsk(1, p, lB, t14, revB+1, sessB)
			waitRecIdle(t, s, 1)
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, false); blocked {
				t.Fatal("genuine newer rev failed to release after same-rev revocation (R31 Layer-2 B)")
			}
			payload := "release-r31-layer2-b-newrev\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 835}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed (R31 Layer-2 B): written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})

		// 9. Layer-2 D: boundary r2 arriving while r4 is paused in
		//    agyRecordBeforeReadHook recomputes qs (excising pre-boundary r1 t=8)
		//    so valid B:33 (created t=12) releases.
		t.Run("layer2_d_before_read_late_boundary_r2_recomputes_and_releases", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "e9888888-1111-4aaa-8111-111111111101"
			sessB := "e9888888-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-25 * time.Second)
			tA := base.Add(2 * time.Second)
			tR0 := base.Add(5 * time.Second)
			tR1 := base.Add(8 * time.Second)
			tR2 := base.Add(10 * time.Second)
			tBCreated := base.Add(12 * time.Second)
			tR3 := base.Add(14 * time.Second)
			tR4 := base.Add(16 * time.Second)

			writeServerAgyTranscript(t, home, sessA, []string{
				agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
					{"question": "削除先の選択", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
				}),
			})
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, tBCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r31-layer2-d")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenA := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 削除…",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			screenCompat := strings.Join([]string{
				"対象の確認",
				"",
				"> 1. v1....",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			screenB := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. v1...",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")

			paintScreen(p, screenA)
			p.ReplayHistory("")
			lA, _, r0, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screenA")
			}
			s.observeVisibleAgyAsk(1, p, lA, tR0, r0, sessA)
			waitRecIdle(t, s, 1)

			r1, r2, r3, r4 := r0+1, r0+2, r0+3, r0+4
			aLines := strings.Split(screenA, "\n")
			compatLines := strings.Split(screenCompat, "\n")
			bLines := strings.Split(screenB, "\n")

			s.observeVisibleAgyAsk(1, p, compatLines, tR1, r1, sessA)
			s.observeVisibleAgyAsk(1, p, compatLines, tR3, r3, sessA)

			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
				t.Fatal(err)
			}
			entered := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			s.agyRecordBeforeReadHook = func() {
				once.Do(func() {
					close(entered)
					<-release
				})
			}
			s.observeVisibleAgyAsk(1, p, bLines, tR4, r4, sessB)
			waitHook(t, entered, "layer2_d beforeRead")

			// Boundary r2 arrives while r4 is paused in beforeRead (AFTER initial firstAt=8 read).
			s.observeVisibleAgyAsk(1, p, aLines, tR2, r2, sessA)
			close(release)
			waitRecIdle(t, s, 1)
			s.agyRecordBeforeReadHook = nil

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, false); blocked {
				t.Fatal("late boundary r2 during beforeRead failed to recompute firstAt=14 and release B:33 (R31 Layer-2 D)")
			}
			payload := "release-r31-layer2-d\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 836}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed (R31 Layer-2 D): written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})

		// 10. Layer-2 E: unobserved boundary r2 arriving AFTER r4 committed with
		//     inherited {r1, r3, r4} must NOT falsely revoke B:33 (created t=6).
		t.Run("layer2_e_unobserved_boundary_r2_does_not_revoke_B", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "e9999999-1111-4aaa-8111-111111111101"
			sessB := "e9999999-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-25 * time.Second)
			tA := base.Add(2 * time.Second)
			tR0 := base.Add(5 * time.Second)
			tBCreated := base.Add(6 * time.Second)
			tR1 := base.Add(8 * time.Second)
			tR2 := base.Add(10 * time.Second)
			tR3 := base.Add(14 * time.Second)
			tR4 := base.Add(16 * time.Second)

			writeServerAgyTranscript(t, home, sessA, []string{
				agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
					{"question": "削除先の選択", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
				}),
			})
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, tBCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r31-layer2-e")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenA := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 削除…",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			screenCompat := strings.Join([]string{
				"対象の確認",
				"",
				"> 1. v1....",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			screenB := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. v1...",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")

			paintScreen(p, screenA)
			p.ReplayHistory("")
			lA, _, r0, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screenA")
			}
			s.observeVisibleAgyAsk(1, p, lA, tR0, r0, sessA)
			waitRecIdle(t, s, 1)

			r1, r2, r3, r4 := r0+1, r0+2, r0+3, r0+4
			aLines := strings.Split(screenA, "\n")
			compatLines := strings.Split(screenCompat, "\n")
			bLines := strings.Split(screenB, "\n")

			s.observeVisibleAgyAsk(1, p, compatLines, tR1, r1, sessA)
			s.observeVisibleAgyAsk(1, p, compatLines, tR3, r3, sessA)

			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
				t.Fatal(err)
			}
			s.observeVisibleAgyAsk(1, p, bLines, tR4, r4, sessB)
			waitRecIdle(t, s, 1)

			st := s.mailAgyState(1)
			st.mu.Lock()
			beforeKey := st.seenActiveKey
			st.mu.Unlock()
			if beforeKey != sessB+":33" {
				t.Fatalf("expected r4 initial commit %s:33, got %q", sessB, beforeKey)
			}

			// Unobserved boundary r2 (A screen) arrives AFTER r4 committed:
			// r2 is NOT in inheritedRevs {r1, r3, r4}, so B:33 must NOT be revoked.
			s.observeVisibleAgyAsk(1, p, aLines, tR2, r2, sessA)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, false); blocked {
				t.Fatal("unobserved boundary r2 between r1 and r3 falsely revoked B:33 (R31 Layer-2 E)")
			}
			payload := "release-r31-layer2-e\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 837}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed (R31 Layer-2 E): written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})
	})

	// (3h-r32) R32 structural unification fixes:
	//   1. Atomic pane.mu snapshot (ForegroundAgent + screen lines + rev + capturedAt)
	//   2. Unified episodeObs chronological footer log (P1-2, P1-3, P1-4, P2-1)
	//   3. Layer-2 post-clear unification, revFloors, adjacent r3, allQuestions
	//      ambiguity pool, and post-commit boundary inheritedRevs pruning.
	t.Run("r32_structural_unification", func(t *testing.T) {
		waitHook := func(t *testing.T, ch <-chan struct{}, label string) {
			t.Helper()
			select {
			case <-ch:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for hook %s", label)
			}
		}

		// 1. P1-1: ForegroundAgent and screen lines are read atomically under one
		//    pane.mu lock via ReadScreenPromptSnapshotWithState (keeping Reported
		//    at "claude" so ForegroundAgent=="agy" alone drives detection).
		for _, tc := range []struct {
			name        string
			stepNum     int
			offset      time.Duration
			wantRelease bool
		}{
			{name: "post_t10_B34_blocked", stepNum: 34, offset: 2 * time.Second, wantRelease: false},
			{name: "pre_t10_B33_releases", stepNum: 33, offset: -5 * time.Second, wantRelease: true},
		} {
			subName := "p1_1_atomic_foreground_snapshot_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessB := "ea111111-2222-4bbb-8222-222222222202"

				s := newTestServer(t, "mail-r32-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				teststate.Setenv(t, "SHELL", "/bin/sh")
				dir := t.TempDir()
				capPath := filepath.Join(dir, "keys")
				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.MkdirAll(presDir, 0o755); err != nil {
					t.Fatal(err)
				}
				lockPath := filepath.Join(presDir, sessB+".lock")
				if err := os.WriteFile(lockPath, []byte("lock"), 0o600); err != nil {
					t.Fatal(err)
				}
				flipFlag := filepath.Join(dir, "flip-to-agy")
				agyBin := agentLink(t, "agy", "/bin/cat")
				script := fmt.Sprintf("stty raw -echo; exec 9<%q; printf READY; while [ ! -f %q ]; do sleep 0.01; done; exec %q > %q", lockPath, flipFlag, agyBin, capPath)
				p, err := s.sup.SpawnWith(1, dir, 120, 24, []string{"HOME=" + home}, []string{"/bin/sh", "-c", script})
				if err != nil {
					t.Fatal(err)
				}
				// Keep Reported permanently at "claude" (never switched to "agy") so
				// ONLY the atomic Snapshot.ForegroundAgent=="agy" triggers agy detection!
				s.app.SetReported(1, "claude", "blocked")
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
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenB := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				var hookRan atomic.Bool
				var t10 time.Time
				s.agyBeforeReadPromptHook = func() {
					if !hookRan.CompareAndSwap(false, true) {
						return
					}
					if err := os.WriteFile(flipFlag, []byte("go"), 0o600); err != nil {
						t.Errorf("write flipFlag: %v", err)
						return
					}
					waitPromptCondition(t, func() bool {
						p.PollProcess()
						sn, _, _, _, _, _, _ := p.ReadScreenPromptSnapshotWithState()
						return sn.ForegroundAgent == "agy"
					})
					paintScreen(p, screenB)
					p.ReplayHistory("")
					t10 = time.Now()
				}
				scanScreen(s)
				s.agyBeforeReadPromptHook = nil
				if !hookRan.Load() {
					t.Fatalf("%s: agyBeforeReadPromptHook did not run", subName)
				}
				waitRecIdle(t, s, 1)

				// Verify atomic snapshot returned ForegroundAgent=="agy" and scan registered B.
				snCheck, _, _, scrCheck, expCheck, _, _ := p.ReadScreenPromptSnapshotWithState()
				if snCheck.ForegroundAgent != "agy" {
					t.Fatalf("%s: expected atomic ForegroundAgent==agy, got %q", subName, snCheck.ForegroundAgent)
				}
				if _, hasAsk := agySelectAskLines(scrCheck, expCheck); !hasAsk {
					t.Fatalf("%s: expected atomic screen lines to contain ask", subName)
				}
				st := s.mailAgyState(1)
				st.recMu.Lock()
				active := st.screenAskActive
				st.recMu.Unlock()
				if !active {
					t.Fatalf("%s: atomic ForegroundAgent==agy failed to register first frame (R32 P1-1)", subName)
				}

				lB, _, revB, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenB")
				}
				tBCreated := t10.Add(tc.offset)
				t12 := t10.Add(4 * time.Second)
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					}),
				})
				s.observeVisibleAgyAsk(1, p, lB, t12, revB, sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: expected pre-t10 B:33 to release (R32 P1-1)", subName)
					}
					payload := "release-r32-p1-1\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 840}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed (R32 P1-1): written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
					ackDone := make(chan struct{})
					go func() {
						s.mailAckWG.Wait()
						close(ackDone)
					}()
					waitHook(t, ackDone, subName+" mailAckWG")
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r32-p1-1\r"), msgID: 841}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: post-t10 B:34 leaked (R32 P1-1): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R32 P1-1): %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 2. P1-2: empty-hint live-B footer attribution (live-confirmed B, live-A
		//    contrast, and slot-replaced unresolved footer fail-closed).
		for _, mode := range []struct {
			name        string
			liveAFooter bool
			liveAHint   string
			slotReplace bool
			omit2nd     bool
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "empty_hint_live_B_footer_10_blocks_B34_at_11", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "empty_hint_live_B_footer_10_releases_B33_at_8", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
			// Pure other-session contrast: hint=A && live=A releases B:33 (created 11),
			// whereas empty-hint live=A fails closed (seenEmptyHint=true, R34 §1.1).
			{name: "contrast_hintA_live_A_footer_10_releases_B33_at_11", liveAFooter: true, liveAHint: "A", stepNum: 33, createdAt: 11 * time.Second, wantRelease: true},
			{name: "contrast_empty_hint_live_A_footer_10_fails_closed_on_B34_at_11", liveAFooter: true, liveAHint: "", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			// Slot-replacement isolation (R34 §4): 1st in-flight worker is an
			// incompatible boundary screenC (t=9) so omitting the 2nd footer
			// (t=10) proves B:34 (11) releases, isolating the 2nd footer's effect.
			{name: "slot_replace_contrast_without_2nd_footer_releases_B34_at_11", slotReplace: true, omit2nd: true, stepNum: 34, createdAt: 11 * time.Second, wantRelease: true},
			{name: "slot_replaced_unresolved_empty_footer_10_blocks_B34_at_11", slotReplace: true, stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "slot_replaced_unresolved_empty_footer_10_releases_B33_at_8", slotReplace: true, stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
		} {
			subName := "p1_2_" + mode.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "ea222222-1111-4aaa-8111-111111111101"
				sessB := "ea222222-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tA := base.Add(2 * time.Second)
				t0 := base.Add(5 * time.Second)
				tFooter := base.Add(10 * time.Second)
				tBCreated := base.Add(mode.createdAt)
				tBFull := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
						{"question": "別の記録A", "options": []string{"続行", "中止"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, mode.stepNum, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r32-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 会話Aの確認",
					"",
					"> 1. 続行",
					"  2. 中止",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				footerOnly := []string{
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenB := strings.Join([]string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screenA)
				p.ReplayHistory("")
				lA, _, revA, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenA")
				}
				// Empty hint on A as well: live A confirmed, unrecorded.
				s.observeVisibleAgyAsk(1, p, lA, t0, revA, "")
				waitRecIdle(t, s, 1)

				st := s.mailAgyState(1)
				st.mu.Lock()
				seenA := st.seenActiveKey
				st.recMu.Lock()
				obsA := st.recObservedSess
				st.recMu.Unlock()
				st.mu.Unlock()
				if obsA != sessA || seenA != "" {
					t.Fatalf("%s: expected unrecorded live A (obs=%q seen=%q)", subName, obsA, seenA)
				}

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				switchToB := func() {
					if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
				}
				bLines := strings.Split(screenB, "\n")

				if mode.liveAFooter {
					// Footer arrives while live presence is still A at matching OutputRevision.
					paintScreen(p, strings.Join(footerOnly, "\n"))
					p.ReplayHistory("")
					revF := p.OutputRevision()
					hint := ""
					if mode.liveAHint == "A" {
						hint = sessA
					}
					s.observeVisibleAgyAsk(1, p, footerOnly, tFooter, revF, hint)
					waitRecIdle(t, s, 1)
					st.recMu.Lock()
					gotLiveA := ""
					for _, o := range st.episodeObs {
						if o.isFooter && o.rev == revF {
							gotLiveA = o.liveSess
						}
					}
					st.recMu.Unlock()
					if gotLiveA != sessA {
						t.Fatalf("%s: expected liveSess=%q on A footer, got %q", subName, sessA, gotLiveA)
					}
					switchToB()
					paintScreen(p, screenB)
					p.ReplayHistory("")
					s.observeVisibleAgyAsk(1, p, bLines, tBFull, p.OutputRevision(), "")
					waitRecIdle(t, s, 1)
				} else if mode.slotReplace {
					// 1st in-flight worker is an incompatible single-select screenA (t=9,
					// live A, paused in agyRecordBeforeReadHook) which acts as an
					// incompatible boundary before B (multi-select). Thus ONLY the
					// slot-replaced 2nd empty-hint B footer (t=10) can block B:34 (11);
					// omit2nd=true verifies B:34 (11) releases without the 2nd footer (R34 §4).
					paintScreen(p, screenA)
					p.ReplayHistory("")
					revA9 := p.OutputRevision()
					entered := make(chan struct{})
					release := make(chan struct{})
					var once sync.Once
					s.agyRecordBeforeReadHook = func() {
						once.Do(func() {
							close(entered)
							<-release
						})
					}
					s.observeVisibleAgyAsk(1, p, strings.Split(screenA, "\n"), base.Add(9*time.Second), revA9, "")
					waitHook(t, entered, subName+" beforeRead")
					switchToB()
					if !mode.omit2nd {
						s.observeVisibleAgyAsk(1, p, footerOnly, tFooter, revA9+1, "")
					}
					s.observeVisibleAgyAsk(1, p, bLines, tBFull, revA9+2, "")
					close(release)
					waitRecIdle(t, s, 1)
					s.agyRecordBeforeReadHook = nil
				} else {
					switchToB()
					// Empty-hint B footer completes live FD attribution -> liveSess=B,
					// still granting zero release authority (seenActiveKey=="").
					paintScreen(p, strings.Join(footerOnly, "\n"))
					p.ReplayHistory("")
					revF := p.OutputRevision()
					s.observeVisibleAgyAsk(1, p, footerOnly, tFooter, revF, "")
					waitRecIdle(t, s, 1)
					st.mu.Lock()
					seenAfterFooter := st.seenActiveKey
					st.recMu.Lock()
					gotLiveB := ""
					for _, o := range st.episodeObs {
						if o.isFooter && o.rev == revF {
							gotLiveB = o.liveSess
						}
					}
					st.recMu.Unlock()
					st.mu.Unlock()
					if seenAfterFooter != "" || gotLiveB != sessB {
						t.Fatalf("%s: expected liveSess=%q with empty seenActiveKey, got live=%q seen=%q", subName, sessB, gotLiveB, seenAfterFooter)
					}
					paintScreen(p, screenB)
					p.ReplayHistory("")
					s.observeVisibleAgyAsk(1, p, bLines, tBFull, p.OutputRevision(), "")
					waitRecIdle(t, s, 1)
				}

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if mode.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: expected B:%d to release (R32 P1-2)", subName, mode.stepNum)
					}
					payload := "release-r32-p1-2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 842}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed (R32 P1-2): written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r32-p1-2\r"), msgID: 843}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: empty-hint live B footer (t=10) failed to block B:34 (t=11) (R32 P1-2): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R32 P1-2): %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 3. P1-3: pre-boundary B footer (t=3) -> unrecorded A (t=5) -> post-boundary
		//    B footer (t=10) -> B full (t=12) selects t=10 (blocks 11, releases 8).
		for _, tc := range []struct {
			name        string
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "post_t10_B34_at_11_blocked", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "pre_t10_B33_at_8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
		} {
			subName := "p1_3_boundary_separated_B_footers_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "ea333333-1111-4aaa-8111-111111111101"
				sessB := "ea333333-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tA := base.Add(1 * time.Second)
				tF3 := base.Add(3 * time.Second)
				tA5 := base.Add(5 * time.Second)
				tF10 := base.Add(10 * time.Second)
				tBCreated := base.Add(tc.createdAt)
				tB12 := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
						{"question": "別の記録A", "options": []string{"続行", "中止"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r32-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Split(strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 会話Aの確認",
					"",
					"> 1. 続行",
					"  2. 中止",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")
				footerOnly := []string{
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenB := strings.Split(strings.Join([]string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")

				// Start live presence on B so the pre-boundary B footer at t=3 is
				// genuinely live B before switching to A(5) and back to B(10,12) (R33 §5).
				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				paintScreen(p, strings.Join(footerOnly, "\n"))
				p.ReplayHistory("")
				s.observeVisibleAgyAsk(1, p, footerOnly, tF3, p.OutputRevision(), sessB)
				waitRecIdle(t, s, 1)

				if err := os.Rename(filepath.Join(presDir, sessB+".lock"), filepath.Join(presDir, sessA+".lock")); err != nil {
					t.Fatal(err)
				}
				paintScreen(p, strings.Join(screenA, "\n"))
				p.ReplayHistory("")
				s.observeVisibleAgyAsk(1, p, screenA, tA5, p.OutputRevision(), sessA)
				waitRecIdle(t, s, 1)

				st := s.mailAgyState(1)
				st.recMu.Lock()
				obsA := st.recObservedSess
				st.recMu.Unlock()
				if obsA != sessA {
					t.Fatalf("%s: expected recObservedSess=%q, got %q", subName, sessA, obsA)
				}

				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				paintScreen(p, strings.Join(footerOnly, "\n"))
				p.ReplayHistory("")
				s.observeVisibleAgyAsk(1, p, footerOnly, tF10, p.OutputRevision(), sessB)
				waitRecIdle(t, s, 1)
				paintScreen(p, strings.Join(screenB, "\n"))
				p.ReplayHistory("")
				s.observeVisibleAgyAsk(1, p, screenB, tB12, p.OutputRevision(), sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: expected pre-t10 B:33 (t=8) to release (R32 P1-3)", subName)
					}
					payload := "release-r32-p1-3\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 844}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed (R32 P1-3): written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r32-p1-3\r"), msgID: 845}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: pre-boundary B footer (t=3) masked post-boundary B footer (t=10) and leaked B:34 (R32 P1-3): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R32 P1-3): %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 4. P1-4: 9th-session footer is preserved (not silently dropped) AND
		//    17th episodeObs entry fails closed with clean recovery in a new episode.
		t.Run("p1_4_9th_session_preserved_and_17th_footer_overflow_fails_closed_then_recovers", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "ea444444-1111-4aaa-8111-111111111101"
			sessB := "ea444444-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-30 * time.Second)
			tA := base.Add(1 * time.Second)
			tA5 := base.Add(5 * time.Second)
			tF10 := base.Add(10 * time.Second)
			tBCreated := base.Add(11 * time.Second)
			tB12 := base.Add(12 * time.Second)

			writeServerAgyTranscript(t, home, sessA, []string{
				agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
					{"question": "別の記録A", "options": []string{"続行", "中止"}, "is_multi_select": false},
				}),
			})
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 34, tBCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
				}),
			})

			s := newTestServer(t, "mail-r32-p1-4")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenA := strings.Split(strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 会話Aの確認",
				"",
				"> 1. 続行",
				"  2. 中止",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"), "\n")
			footerOnly := []string{
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			screenB := strings.Split(strings.Join([]string{
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. [ ] Web",
				"  2. [ ] API",
				"",
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"), "\n")

			// Part 1: Unrecorded A + 8 other-session footers (ALL stamped AFTER
			// B:34 creation t=11 so the first 8 alone CANNOT block B:34, R34 §4)
			// + 9th-session B footer (t=10) + B full (t=12) => total 11 episodeObs
			// entries (<=16); ONLY the 9th-session B footer (t=10) blocks B:34 (11).
			s.observeVisibleAgyAsk(1, p, screenA, tA5, 1, sessA)
			waitRecIdle(t, s, 1)
			for i := 1; i <= 8; i++ {
				otherSess := fmt.Sprintf("ea444444-9999-4ddd-8999-0000000000%02d", i)
				s.observeVisibleAgyAsk(1, p, footerOnly, tBCreated.Add(time.Duration(i)*50*time.Millisecond), uint64(1+i), otherSess)
			}
			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
				t.Fatal(err)
			}
			s.observeVisibleAgyAsk(1, p, footerOnly, tF10, 10, sessB)
			s.observeVisibleAgyAsk(1, p, screenB, tB12, 11, sessB)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r32-p1-4-9th\r"), msgID: 846}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
				t.Fatalf("9th-session B footer was silently dropped and leaked B:34 (R32 P1-4): written=%v err=%v", written, werr)
			}
			if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("leaked PTY bytes (R32 P1-4 9th): %q err=%v", b, err)
			}

			// Part 2: 17th entry overflow in a fresh episode fails closed purely due
			// to episodeObsOverflow (ALL observation timestamps strictly AFTER created=8, R33 §5),
			// verified immediately after the 17th entry (BEFORE 18th screenB, R34 §4),
			// then recovers cleanly in the next episode after noteAgyAskCleared.
			tCreated8 := base.Add(8 * time.Second)
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, tCreated8, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
				}),
			})
			s.noteAgyAskCleared(1)
			stOvf := s.mailAgyState(1)
			for i := 1; i <= maxAgyEpisodeObs; i++ {
				otherSess := fmt.Sprintf("ea444444-8888-4ddd-8888-0000000000%02d", i)
				s.observeVisibleAgyAsk(1, p, footerOnly, tCreated8.Add(time.Second+time.Duration(i)*50*time.Millisecond), uint64(20+i), otherSess)
			}
			stOvf.recMu.Lock()
			ovfAt16 := stOvf.episodeObsOverflow
			stOvf.recMu.Unlock()
			if ovfAt16 {
				t.Fatal("episodeObsOverflow became true prematurely at 16th entry (R34 §4)")
			}
			// 17th entry MUST set episodeObsOverflow=true on its own (before 18th screenB).
			s.observeVisibleAgyAsk(1, p, footerOnly, tF10, 40, sessB)
			stOvf.recMu.Lock()
			ovfAt17 := stOvf.episodeObsOverflow
			stOvf.recMu.Unlock()
			if !ovfAt17 {
				t.Fatal("expected episodeObsOverflow=true immediately after 17th entry (R32 P1-4 / R34 §4)")
			}
			s.observeVisibleAgyAsk(1, p, screenB, tB12, 41, sessB)
			waitRecIdle(t, s, 1)

			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r32-p1-4-ovf\r"), msgID: 847}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
				t.Fatalf("17th-entry footer overflow failed to fail closed (R32 P1-4): written=%v err=%v", written, werr)
			}
			if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("leaked PTY bytes (R32 P1-4 overflow): %q err=%v", b, err)
			}

			// Recovery in next episode after clear:
			s.noteAgyAskCleared(1)
			s.observeVisibleAgyAsk(1, p, screenB, tB12.Add(2*time.Second), 50, sessB)
			waitRecIdle(t, s, 1)
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
				t.Fatal("new episode failed to recover after 17th-entry footer overflow (R32 P1-4)")
			}
			payload := "release-r32-p1-4-recover\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 848}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed (R32 P1-4 recover): written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})

		// 5. P2-1: lagged stored hint=A on B full frame must NOT inherit A's earlier
		//    footer (t=8) into B's firstAt (t=12), allowing valid B:33 (created t=10).
		t.Run("p2_1_lagged_hint_A_footer_does_not_pollute_B", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "ea555555-1111-4aaa-8111-111111111101"
			sessB := "ea555555-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-25 * time.Second)
			tACreated := base.Add(2 * time.Second)
			tA5 := base.Add(5 * time.Second)
			tAFooter8 := base.Add(8 * time.Second)
			tBCreated10 := base.Add(10 * time.Second)
			tB12 := base.Add(12 * time.Second)
			tB14 := base.Add(14 * time.Second)

			writeServerAgyTranscript(t, home, sessA, []string{
				agyTranscriptAskJSONAt(t, 31, tACreated, []map[string]any{
					{"question": "会話Aの確認", "options": []string{"続行", "中止"}, "is_multi_select": false},
				}),
			})
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, tBCreated10, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
				}),
			})

			s := newTestServer(t, "mail-r32-p2-1")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenA := strings.Split(strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 会話Aの確認",
				"",
				"> 1. 続行",
				"  2. 中止",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"), "\n")
			footerA := []string{
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			if !agyLinesHaveAsk(footerA) {
				t.Fatal("precondition failed: footerA must satisfy agyLinesHaveAsk (R33 §5)")
			}
			screenB := strings.Split(strings.Join([]string{
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. [ ] Web",
				"  2. [ ] API",
				"",
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"), "\n")

			// Commit A at t=5, observe valid live-A Toggle footer at t=8 with matching rev.
			paintScreen(p, strings.Join(screenA, "\n"))
			p.ReplayHistory("")
			s.observeVisibleAgyAsk(1, p, screenA, tA5, p.OutputRevision(), sessA)
			waitRecIdle(t, s, 1)
			st := s.mailAgyState(1)
			st.mu.Lock()
			keyA := st.seenActiveKey
			st.mu.Unlock()
			if keyA != sessA+":31" {
				t.Fatalf("expected initial A commit %s:31, got %q", sessA, keyA)
			}
			seqBeforeFooter := s.agyObsSeq(1)
			paintScreen(p, strings.Join(footerA, "\n"))
			p.ReplayHistory("")
			revAFooter := p.OutputRevision()
			s.observeVisibleAgyAsk(1, p, footerA, tAFooter8, revAFooter, sessA)
			waitRecIdle(t, s, 1)
			if s.agyObsSeq(1) <= seqBeforeFooter {
				t.Fatal("precondition failed: A footer did not increment obsSeq (R33 §5)")
			}
			st.recMu.Lock()
			var recordedAFooter bool
			for _, o := range st.episodeObs {
				if o.isFooter && o.rev == revAFooter && o.liveSess == sessA {
					recordedAFooter = true
				}
			}
			st.recMu.Unlock()
			if !recordedAFooter {
				t.Fatal("precondition failed: A footer was not recorded with liveSess=A in episodeObs (R33 §5)")
			}

			// Switch live to B; B full frame arrives at t=12 with lagged hint=A,
			// then at t=14 with caught-up hint=B.
			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
				t.Fatal(err)
			}
			paintScreen(p, strings.Join(screenB, "\n"))
			p.ReplayHistory("")
			revB12 := p.OutputRevision()
			s.observeVisibleAgyAsk(1, p, screenB, tB12, revB12, sessA)
			waitRecIdle(t, s, 1)
			paintScreen(p, strings.Join(screenB, "\n"))
			p.ReplayHistory("")
			s.observeVisibleAgyAsk(1, p, screenB, tB14, p.OutputRevision(), sessB)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
				t.Fatal("A's footer (t=8) polluted B's firstAt under lagged hint=A and blocked valid B:33 (t=10) (R32 P2-1)")
			}
			payload := "release-r32-p2-1\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 849}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed (R32 P2-1): written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})

		// 6. Layer-2 #1: committed 12 + queued retry 13 paused in 2nd afterFD ->
		//    clear -> late t=10 MUST BOTH revoke committed 12 in recRevokedKeys
		//    AND block retry 13 (0 bytes leaked).
		t.Run("layer2_1_post_clear_late_t10_revokes_committed_12_and_blocks_13", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessB := "ea666666-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-20 * time.Second)
			t10 := base.Add(10 * time.Second)
			t11 := base.Add(11 * time.Second)
			t12 := base.Add(12 * time.Second)
			t13 := base.Add(13 * time.Second)

			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 34, t11, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r32-layer2-1")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenB := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			paintScreen(p, screenB)
			p.ReplayHistory("")
			lB, _, revB, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screenB")
			}

			beforeReadEntered := make(chan struct{})
			beforeReadRelease := make(chan struct{})
			var beforeReadOnce sync.Once
			s.agyRecordBeforeReadHook = func() {
				beforeReadOnce.Do(func() {
					close(beforeReadEntered)
					<-beforeReadRelease
				})
			}
			afterFD2Entered := make(chan struct{})
			afterFD2Release := make(chan struct{})
			var afterFDCount atomic.Int32
			s.agyRecordAfterFDHook = func() {
				if afterFDCount.Add(1) == 2 {
					close(afterFD2Entered)
					<-afterFD2Release
				}
			}

			s.observeVisibleAgyAsk(1, p, lB, t12, revB, sessB)
			waitHook(t, beforeReadEntered, "layer2_1 beforeRead")
			s.observeVisibleAgyAsk(1, p, lB, t13, revB, sessB)
			close(beforeReadRelease)
			waitHook(t, afterFD2Entered, "layer2_1 second afterFD")

			st := s.mailAgyState(1)
			st.mu.Lock()
			committedKey := st.seenActiveKey
			st.mu.Unlock()
			if committedKey != sessB+":34" {
				t.Fatalf("expected t=12 committed key %s:34, got %q", sessB, committedKey)
			}

			// Clear BEFORE late t=10 arrives while retry t=13 is paused in afterFD!
			s.noteAgyAskCleared(1)
			s.observeVisibleAgyAsk(1, p, lB, t10, revB, "")

			st.recMu.Lock()
			_, revokedInMap := st.recRevokedKeys[sessB+":34"]
			st.recMu.Unlock()
			if !revokedInMap {
				close(afterFD2Release)
				t.Fatal("post-clear late t=10 skipped revoking committed 12 while retry 13 was in flight (R32 Layer-2 #1)")
			}

			close(afterFD2Release)
			waitRecIdle(t, s, 1)
			s.agyRecordBeforeReadHook = nil
			s.agyRecordAfterFDHook = nil

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r32-layer2-1\r"), msgID: 850}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
				t.Fatalf("committed 12 key leaked delivery after post-clear t=10 (R32 Layer-2 #1): written=%v err=%v", written, werr)
			}
			if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("leaked PTY bytes (R32 Layer-2 #1): %q err=%v", b, err)
			}
		})

		// 7. Layer-2 #2: pre-commit first rejection (12 paused -> clear -> 10 -> 12
		//    rejected) followed by same-rev 13 MUST stay blocked via revFloors,
		//    while a genuine newer rev (rev+1) releases.
		t.Run("layer2_2_pre_commit_first_rejection_blocks_same_rev_13_new_rev_releases", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessB := "ea777777-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-20 * time.Second)
			t10 := base.Add(10 * time.Second)
			t11 := base.Add(11 * time.Second)
			t12 := base.Add(12 * time.Second)
			t13 := base.Add(13 * time.Second)
			t14 := base.Add(14 * time.Second)

			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 34, t11, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r32-layer2-2")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenB := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			paintScreen(p, screenB)
			p.ReplayHistory("")
			lB, _, revB, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screenB")
			}

			entered := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			s.agyRecordBeforeReadHook = func() {
				once.Do(func() {
					close(entered)
					<-release
				})
			}

			s.observeVisibleAgyAsk(1, p, lB, t12, revB, sessB)
			waitHook(t, entered, "layer2_2 beforeRead")
			s.noteAgyAskCleared(1)
			s.observeVisibleAgyAsk(1, p, lB, t10, revB, "")
			close(release)
			waitRecIdle(t, s, 1)
			s.agyRecordBeforeReadHook = nil

			// Verify precondition: t=12 was rejected BEFORE ever committing.
			st := s.mailAgyState(1)
			st.mu.Lock()
			keyAfterReject := st.seenActiveKey
			st.mu.Unlock()
			if keyAfterReject != "" {
				t.Fatalf("expected pre-commit rejection (empty seenActiveKey), got %q", keyAfterReject)
			}

			// Late same-rev t=13 MUST NOT resurrect B:34.
			s.observeVisibleAgyAsk(1, p, lB, t13, revB, sessB)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r32-layer2-2\r"), msgID: 851}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
				t.Fatalf("same-rev t=13 bypassed pre-commit rejection and leaked B:34 (R32 Layer-2 #2): written=%v err=%v", written, werr)
			}
			if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("leaked PTY bytes (R32 Layer-2 #2): %q err=%v", b, err)
			}

			// Contrast: genuine newer rev (revB+1) cleanly commits and releases.
			s.noteAgyAskCleared(1)
			s.observeVisibleAgyAsk(1, p, lB, t14, revB+1, sessB)
			waitRecIdle(t, s, 1)
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
				t.Fatal("genuine newer rev failed to release after pre-commit revFloor (R32 Layer-2 #2)")
			}
			payload := "release-r32-layer2-2-newrev\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 852}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed (R32 Layer-2 #2): written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})

		// 8. Layer-2 #3: r4 paused in beforeRead -> clear -> empty-hint adjacent r3
		//    -> resume r4 MUST reject v10 (0 bytes) and release v1.2 (body+CR).
		for _, tc := range []struct {
			name        string
			opt1B       string
			wantRelease bool
		}{
			{name: "v10_rejected", opt1B: "v10に更新", wantRelease: false},
			{name: "v1dot2_releases", opt1B: "v1.2に更新", wantRelease: true},
		} {
			subName := "layer2_3_post_clear_adjacent_r3_before_r4_commit_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "ea888888-1111-4aaa-8111-111111111101"
				sessB := "ea888888-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tA := base.Add(2 * time.Second)
				tR0 := base.Add(5 * time.Second)
				tBCreated := base.Add(6 * time.Second)
				tR1 := base.Add(8 * time.Second)
				tR2 := base.Add(10 * time.Second)
				tR3 := base.Add(12 * time.Second)
				tR4 := base.Add(14 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
						{"question": "削除先の選択", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{tc.opt1B, "保留"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r32-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 削除…",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenCompat := strings.Join([]string{
					"対象の確認",
					"",
					"> 1. v1....",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")
				screenB := strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. v1...",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n")

				paintScreen(p, screenA)
				p.ReplayHistory("")
				lA, _, r0, ok := agyScreenHasAskLines(p)
				if !ok {
					t.Fatal("expected screenA")
				}
				s.observeVisibleAgyAsk(1, p, lA, tR0, r0, sessA)
				waitRecIdle(t, s, 1)

				r1, r2, r3, r4 := r0+1, r0+2, r0+3, r0+4
				aLines := strings.Split(screenA, "\n")
				compatLines := strings.Split(screenCompat, "\n")
				bLines := strings.Split(screenB, "\n")

				s.observeVisibleAgyAsk(1, p, compatLines, tR1, r1, sessA)
				s.observeVisibleAgyAsk(1, p, aLines, tR2, r2, sessA)

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordBeforeReadHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, bLines, tR4, r4, sessB)
				waitHook(t, entered, subName+" beforeRead")

				// Clear, then empty-hint adjacent r3 arrives BEFORE r4 commits.
				s.noteAgyAskCleared(1)
				s.observeVisibleAgyAsk(1, p, compatLines, tR3, r3, "")
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordBeforeReadHook = nil

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: matching v1.2 failed to release (R32 Layer-2 #3)", subName)
					}
					payload := "release-r32-layer2-3\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 853}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed (R32 Layer-2 #3): written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r32-layer2-3\r"), msgID: 854}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: post-clear adjacent r3 before r4 commit failed to block v10 (R32 Layer-2 #3): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R32 Layer-2 #3): %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 9. Layer-2 #4: single-select late r3 that matches BOTH Q1 and Q2 is
		//    ambiguous against allQuestions and MUST revoke committed Q2/3 (0 bytes).
		t.Run("layer2_4_post_commit_ambiguous_single_select_r3_revokes", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "ea999999-1111-4aaa-8111-111111111101"
			base := time.Now().Add(-25 * time.Second)
			tCreated := base.Add(6 * time.Second)
			tR3 := base.Add(12 * time.Second)
			tR4 := base.Add(14 * time.Second)

			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					{"question": "最終確認", "options": []string{"送信", "取消"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r32-layer2-4")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenQ2 := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 2/3: 更新対象の確認",
				"",
				"> 1. v1...",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			lateR3 := strings.Split(strings.Join([]string{
				"対象の確認",
				"",
				"> 1. v1....",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"), "\n")

			// Precondition assert: lateR3 matches Q1 individually AND Q2 individually,
			// and is rejected as ambiguous against all 3 questions combined.
			allQ := []session.AgyQuestion{
				{StepIndex: 33, Index: 1, Total: 3, Question: "更新対象の確認", Options: []string{"v1.2に更新", "保留"}},
				{StepIndex: 33, Index: 2, Total: 3, Question: "更新対象の確認", Options: []string{"v1.2に更新", "保留"}},
				{StepIndex: 33, Index: 3, Total: 3, Question: "最終確認", Options: []string{"送信", "取消"}},
			}
			if !agyVisibleScreenMatchesPendingLines(lateR3, allQ[0:1]) || !agyVisibleScreenMatchesPendingLines(lateR3, allQ[1:2]) {
				t.Fatal("precondition failed: lateR3 must match both Q1 and Q2 individually")
			}
			if agyVisibleScreenMatchesPendingLines(lateR3, allQ) {
				t.Fatal("precondition failed: lateR3 must be ambiguous against full allQ")
			}

			paintScreen(p, screenQ2)
			p.ReplayHistory("")
			lQ2, _, revQ2, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screenQ2")
			}
			r4 := revQ2 + 4
			r3 := r4 - 1
			s.observeVisibleAgyAsk(1, p, lQ2, tR4, r4, sess)
			waitRecIdle(t, s, 1)

			st := s.mailAgyState(1)
			st.mu.Lock()
			beforeKey := st.seenActiveKey
			st.mu.Unlock()
			if beforeKey != sess+":33" {
				t.Fatalf("expected Q2/3 initial commit %s:33, got %q", sess, beforeKey)
			}

			// Ambiguous late r3 MUST revoke Q2/3 using rec.allQuestions population.
			s.observeVisibleAgyAsk(1, p, lateR3, tR3, r3, sess)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r32-layer2-4\r"), msgID: 855}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
				t.Fatalf("post-commit ambiguous single-select r3 failed to revoke Q2/3 (R32 Layer-2 #4): written=%v err=%v", written, werr)
			}
			if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("leaked PTY bytes (R32 Layer-2 #4): %q err=%v", b, err)
			}
		})

		// 10. Layer-2 #5: post-commit late boundary r2 prunes pre-boundary r1 from
		//     inheritedRevs so an even earlier r1 (t=5.5, hint=A) arriving right
		//     after r2 does NOT falsely revoke valid B:33 (created t=6).
		t.Run("layer2_5_post_commit_boundary_r2_prunes_inherited_r1", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "eaaaaaaa-1111-4aaa-8111-111111111101"
			sessB := "eaaaaaaa-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-25 * time.Second)
			tA := base.Add(2 * time.Second)
			tR0 := base.Add(5 * time.Second)
			tR1Earlier := base.Add(5500 * time.Millisecond)
			tBCreated := base.Add(6 * time.Second)
			tR1 := base.Add(8 * time.Second)
			tR2 := base.Add(10 * time.Second)
			tR3 := base.Add(14 * time.Second)
			tR4 := base.Add(16 * time.Second)

			writeServerAgyTranscript(t, home, sessA, []string{
				agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
					{"question": "削除先の選択", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
				}),
			})
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, tBCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r32-layer2-5")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenA := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 削除…",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			screenCompat := strings.Join([]string{
				"対象の確認",
				"",
				"> 1. v1....",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")
			screenB := strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. v1...",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n")

			paintScreen(p, screenA)
			p.ReplayHistory("")
			lA, _, r0, ok := agyScreenHasAskLines(p)
			if !ok {
				t.Fatal("expected screenA")
			}
			s.observeVisibleAgyAsk(1, p, lA, tR0, r0, sessA)
			waitRecIdle(t, s, 1)

			r1, r2, r3, r4 := r0+1, r0+2, r0+3, r0+4
			aLines := strings.Split(screenA, "\n")
			compatLines := strings.Split(screenCompat, "\n")
			bLines := strings.Split(screenB, "\n")

			s.observeVisibleAgyAsk(1, p, compatLines, tR1, r1, sessA)
			s.observeVisibleAgyAsk(1, p, compatLines, tR3, r3, sessA)

			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
				t.Fatal(err)
			}
			s.observeVisibleAgyAsk(1, p, bLines, tR4, r4, sessB)
			waitRecIdle(t, s, 1)

			st := s.mailAgyState(1)
			st.mu.Lock()
			beforeKey := st.seenActiveKey
			st.mu.Unlock()
			if beforeKey != sessB+":33" {
				t.Fatalf("expected r4 initial commit %s:33, got %q", sessB, beforeKey)
			}

			// Late boundary r2 arrives AFTER commit, pruning r1 from inheritedRevs.
			s.observeVisibleAgyAsk(1, p, aLines, tR2, r2, sessA)
			// Even earlier r1 (t=5.5 < created t=6) arrives after r2: MUST NOT revoke B:33!
			s.observeVisibleAgyAsk(1, p, compatLines, tR1Earlier, r1, sessA)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
				t.Fatal("pre-boundary r1 (t=5.5) arriving after boundary r2 falsely revoked B:33 (R32 Layer-2 #5)")
			}
			payload := "release-r32-layer2-5\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 856}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed (R32 Layer-2 #5): written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})
	})

	// (3h-r33) R33 final invariants:
	//   - Product P1-1 (repeated clear never wipes frozenFooters)
	//   - Product P1-2 (committed A + lagged hint=A B footer + live-A contrast)
	//   - Product P1-3 (B->C->B delayed FD never erases capture-time hint=B)
	//   - Product P2-1 (delayed FD after OutputRevision advance never misattributes A footer to B)
	//   - Layer-2 A..F (new episode old-key revocation, post-commit empty-hint footer,
	//     unconditional revFloor on read/FD failure, evicted rev fail-closed,
	//     pre-commit ambiguous single-select retention, cross-rev isolation in revFloors).
	t.Run("r33_final_invariants", func(t *testing.T) {
		waitHook := func(t *testing.T, ch <-chan struct{}, label string) {
			t.Helper()
			select {
			case <-ch:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for hook %s", label)
			}
		}

		// 1. Product P1-1: repeated noteAgyAskCleared (1x, 2x, and post-clear late
		//    footer + re-clear) on BOTH in-flight (active) and queued (pending)
		//    B recording MUST preserve frozenFooters (blocks 11, releases 8).
		for _, queuedMode := range []bool{false, true} {
			modeLabel := "in_flight"
			if queuedMode {
				modeLabel = "queued"
			}
			for _, clearMode := range []string{"clear_once", "clear_twice", "clear_late_footer_reclear"} {
				for _, tc := range []struct {
					name        string
					stepNum     int
					createdAt   time.Duration
					wantRelease bool
				}{
					{name: "B34_at_11_blocked", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
					{name: "B33_at_8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
				} {
					subName := fmt.Sprintf("p1_1_%s_%s_%s", modeLabel, clearMode, tc.name)
					t.Run(subName, func(t *testing.T) {
						teststate.Lock(t)
						home, err := filepath.EvalSymlinks(t.TempDir())
						if err != nil {
							t.Fatal(err)
						}
						t.Setenv("HOME", home)
						sessA := "eb111111-1111-4aaa-8111-111111111101"
						sessB := "eb111111-2222-4bbb-8222-222222222202"
						base := time.Now().Add(-25 * time.Second)
						tACreated := base.Add(2 * time.Second)
						tA5 := base.Add(5 * time.Second)
						tF10 := base.Add(10 * time.Second)
						tBCreated := base.Add(tc.createdAt)
						tB12 := base.Add(12 * time.Second)

						writeServerAgyTranscript(t, home, sessA, []string{
							agyTranscriptAskJSONAt(t, 31, tACreated, []map[string]any{
								{"question": "会話Aの確認", "options": []string{"続行", "中止"}, "is_multi_select": false},
							}),
						})
						writeServerAgyTranscript(t, home, sessB, []string{
							agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
								{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
							}),
						})

						s := newTestServer(t, "mail-r33-"+subName)
						s.mailCh = make(chan mailWrite, 4)
						s.mailInFlight = map[int64]bool{}
						s.jobInFlight = map[string]bool{}
						p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
						defer s.sup.KillAll()
						s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

						screenA := strings.Split(strings.Join([]string{
							"Question",
							"────────────────────────────────────────",
							"Question 1/1: 会話Aの確認",
							"",
							"> 1. 続行",
							"  2. 中止",
							"  3. Write-in...",
							"",
							"  ↑/↓ Navigate · enter Select · esc Skip",
							"esc to cancel                         auto · Gemini Neon · high",
						}, "\n"), "\n")
						footerOnly := []string{
							"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
							"esc to cancel                         auto · Gemini Neon · high",
						}
						screenB := strings.Split(strings.Join([]string{
							"────────────────────────────────────────",
							"Question 1/1: 更新対象の確認",
							"",
							"> 1. [ ] Web",
							"  2. [ ] API",
							"",
							"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
							"esc to cancel                         auto · Gemini Neon · high",
						}, "\n"), "\n")

						// Commit A at t=5.
						paintScreen(p, strings.Join(screenA, "\n"))
						p.ReplayHistory("")
						revA := p.OutputRevision()
						s.observeVisibleAgyAsk(1, p, screenA, tA5, revA, sessA)
						waitRecIdle(t, s, 1)

						presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
						if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
							t.Fatal(err)
						}

						entered := make(chan struct{})
						release := make(chan struct{})
						var once sync.Once
						hook := func() {
							once.Do(func() {
								close(entered)
								<-release
							})
						}

						if !queuedMode {
							// Pre-clear B footer at t=10 (unless clear_late_footer_reclear,
							// where the footer arrives AFTER 1st clear and BEFORE 2nd clear).
							if clearMode != "clear_late_footer_reclear" {
								paintScreen(p, strings.Join(footerOnly, "\n"))
								p.ReplayHistory("")
								s.observeVisibleAgyAsk(1, p, footerOnly, tF10, p.OutputRevision(), sessB)
								waitRecIdle(t, s, 1)
							}
							s.agyRecordAfterFDHook = hook
							paintScreen(p, strings.Join(screenB, "\n"))
							p.ReplayHistory("")
							revB := p.OutputRevision()
							if revB <= revA+1 {
								revB = revA + 2
							}
							s.observeVisibleAgyAsk(1, p, screenB, tB12, revB, sessB)
							waitHook(t, entered, subName+" afterFD")

							s.noteAgyAskCleared(1)
							if clearMode == "clear_twice" {
								s.noteAgyAskCleared(1)
							} else if clearMode == "clear_late_footer_reclear" {
								s.observeVisibleAgyAsk(1, p, footerOnly, tF10, revB-1, sessB)
								s.noteAgyAskCleared(1)
							}
							stCheck := s.mailAgyState(1)
							stCheck.recMu.Lock()
							frozenCount := 0
							if qs := stCheck.questionStates[stCheck.recActiveQuestionID]; qs != nil {
								frozenCount = len(qs.frozenFooters)
							}
							stCheck.recMu.Unlock()
							if frozenCount == 0 {
								close(release)
								t.Fatalf("%s: expected non-empty frozenFooters after %s (R33 P1-1)", subName, clearMode)
							}
							close(release)
							waitRecIdle(t, s, 1)
							s.agyRecordAfterFDHook = nil
						} else {
							// Queued mode: hold a prior footer worker in agyRecordFDHook while
							// full B sits in recPending*, then clear 1x / 2x / late-footer+reclear.
							paintScreen(p, strings.Join(footerOnly, "\n"))
							p.ReplayHistory("")
							revF := p.OutputRevision()
							s.agyRecordFDHook = hook
							if clearMode != "clear_late_footer_reclear" {
								s.observeVisibleAgyAsk(1, p, footerOnly, tF10, revF, sessB)
							} else {
								// Start holder with t=12 so only the post-clear late t=10 footer decides.
								s.observeVisibleAgyAsk(1, p, footerOnly, tB12, revF, sessB)
							}
							waitHook(t, entered, subName+" fdHook")

							paintScreen(p, strings.Join(screenB, "\n"))
							p.ReplayHistory("")
							revB := p.OutputRevision()
							if revB <= revF+1 {
								revB = revF + 2
							}
							s.observeVisibleAgyAsk(1, p, screenB, tB12, revB, sessB)

							s.noteAgyAskCleared(1)
							if clearMode == "clear_twice" {
								s.noteAgyAskCleared(1)
							} else if clearMode == "clear_late_footer_reclear" {
								s.observeVisibleAgyAsk(1, p, footerOnly, tF10, revB-1, sessB)
								s.noteAgyAskCleared(1)
							}
							close(release)
							waitRecIdle(t, s, 1)
							s.agyRecordFDHook = nil
						}

						paintScreen(p, idleScreen)
						p.ReplayHistory("")
						if tc.wantRelease {
							if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
								t.Fatalf("%s: expected pre-t10 B:33 (t=8) to release (R33 P1-1)", subName)
							}
							payload := "release-r33-p1-1\r"
							if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 860}); !written || werr != nil {
								t.Fatalf("%s: deliverMailWrite failed (R33 P1-1): written=%v err=%v", subName, written, werr)
							}
							waitPromptCondition(t, func() bool {
								b, _ := os.ReadFile(capPath)
								return strings.Contains(string(b), payload)
							})
						} else {
							if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r33-p1-1\r"), msgID: 861}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
								t.Fatalf("%s: repeated clear wiped frozenFooters and leaked B:34 (R33 P1-1): written=%v err=%v", subName, written, werr)
							}
							if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
								t.Fatalf("%s: leaked PTY bytes (R33 P1-1): %q err=%v", subName, b, err)
							}
						}
					})
				}
			}
		}

		// 2. Product P1-2: after A commits, a B footer tagged with lagged hint=A
		//    MUST trigger live-FD attribution (or fail closed if slot-replaced),
		//    blocking B:34 (11) and releasing B:33 (8); contrast with a genuinely
		//    live-A footer (10) releasing B:33 (11).
		for _, mode := range []struct {
			name        string
			slotReplace bool
			omit2nd     bool
			liveAFooter bool
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "committed_A_lagged_hintA_liveB_footer_blocks_B34_at_11", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "committed_A_lagged_hintA_liveB_footer_releases_B33_at_8", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
			// Slot-replacement isolation (R34 §4): 1st in-flight worker is an
			// incompatible single-select screenC (t=9) so omitting the 2nd footer
			// (t=10) proves B:34 (11) releases, isolating the 2nd footer's effect.
			{name: "committed_A_slot_replace_contrast_without_2nd_footer_releases_B34_at_11", slotReplace: true, omit2nd: true, stepNum: 34, createdAt: 11 * time.Second, wantRelease: true},
			{name: "committed_A_slot_replaced_hintA_B_footer_blocks_B34_at_11", slotReplace: true, stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "committed_A_slot_replaced_hintA_B_footer_releases_B33_at_8", slotReplace: true, stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
			{name: "contrast_committed_A_liveA_footer_10_releases_B33_at_11", liveAFooter: true, stepNum: 33, createdAt: 11 * time.Second, wantRelease: true},
		} {
			subName := "p1_2_" + mode.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "eb222222-1111-4aaa-8111-111111111101"
				sessB := "eb222222-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tACreated := base.Add(2 * time.Second)
				tA5 := base.Add(5 * time.Second)
				tF10 := base.Add(10 * time.Second)
				tBCreated := base.Add(mode.createdAt)
				tB12 := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tACreated, []map[string]any{
						{"question": "会話Aの確認", "options": []string{"続行", "中止"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, mode.stepNum, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r33-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Split(strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 会話Aの確認",
					"",
					"> 1. 続行",
					"  2. 中止",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")
				footerOnly := []string{
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenB := strings.Split(strings.Join([]string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")

				paintScreen(p, strings.Join(screenA, "\n"))
				p.ReplayHistory("")
				s.observeVisibleAgyAsk(1, p, screenA, tA5, p.OutputRevision(), sessA)
				waitRecIdle(t, s, 1)

				st := s.mailAgyState(1)
				st.mu.Lock()
				keyA := st.seenActiveKey
				st.mu.Unlock()
				if keyA != sessA+":31" {
					t.Fatalf("%s: expected A commit %s:31, got %q", subName, sessA, keyA)
				}

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				switchToB := func() {
					if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
				}

				if mode.liveAFooter {
					paintScreen(p, strings.Join(footerOnly, "\n"))
					p.ReplayHistory("")
					revF := p.OutputRevision()
					s.observeVisibleAgyAsk(1, p, footerOnly, tF10, revF, sessA)
					waitRecIdle(t, s, 1)
					st.recMu.Lock()
					gotLive := ""
					for _, o := range st.episodeObs {
						if o.isFooter && o.rev == revF {
							gotLive = o.liveSess
						}
					}
					st.recMu.Unlock()
					if gotLive != sessA {
						t.Fatalf("%s: expected liveSess=%q on live-A footer, got %q", subName, sessA, gotLive)
					}
					switchToB()
					paintScreen(p, strings.Join(screenB, "\n"))
					p.ReplayHistory("")
					s.observeVisibleAgyAsk(1, p, screenB, tB12, p.OutputRevision(), sessB)
					waitRecIdle(t, s, 1)
				} else if mode.slotReplace {
					// 1st in-flight worker is an incompatible single-select screenC (t=9,
					// live C, paused in agyRecordBeforeReadHook) acting as an incompatible
					// boundary before B (multi-select). Omitting the 2nd footer proves
					// B:34 (11) releases on its own, isolating the 2nd footer's effect (R34 §4).
					sessC := "eb222222-3333-4ccc-8333-333333333303"
					writeServerAgyTranscript(t, home, sessC, []string{
						agyTranscriptAskJSONAt(t, 31, tACreated, []map[string]any{
							{"question": "別の記録C", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
						}),
					})
					screenC := strings.Split(strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 会話Cの確認",
						"",
						"> 1. はい",
						"  2. いいえ",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n"), "\n")
					if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessC+".lock")); err != nil {
						t.Fatal(err)
					}
					paintScreen(p, strings.Join(screenC, "\n"))
					p.ReplayHistory("")
					revC := p.OutputRevision()
					entered := make(chan struct{})
					release := make(chan struct{})
					var once sync.Once
					s.agyRecordBeforeReadHook = func() {
						once.Do(func() {
							close(entered)
							<-release
						})
					}
					s.observeVisibleAgyAsk(1, p, screenC, base.Add(9*time.Second), revC, sessC)
					waitHook(t, entered, subName+" beforeRead")
					if err := os.Rename(filepath.Join(presDir, sessC+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
					if !mode.omit2nd {
						s.observeVisibleAgyAsk(1, p, footerOnly, tF10, revC+1, sessA)
					}
					s.observeVisibleAgyAsk(1, p, screenB, tB12, revC+2, sessB)
					close(release)
					waitRecIdle(t, s, 1)
					s.agyRecordBeforeReadHook = nil
				} else {
					switchToB()
					paintScreen(p, strings.Join(footerOnly, "\n"))
					p.ReplayHistory("")
					revF := p.OutputRevision()
					// Lagged hint=A on genuinely live-B footer after A committed!
					s.observeVisibleAgyAsk(1, p, footerOnly, tF10, revF, sessA)
					waitRecIdle(t, s, 1)
					st.recMu.Lock()
					gotLive := ""
					for _, o := range st.episodeObs {
						if o.isFooter && o.rev == revF {
							gotLive = o.liveSess
						}
					}
					st.recMu.Unlock()
					if gotLive != sessB {
						t.Fatalf("%s: expected liveSess=%q on lagged-hintA B footer after A commit, got %q", subName, sessB, gotLive)
					}
					paintScreen(p, strings.Join(screenB, "\n"))
					p.ReplayHistory("")
					s.observeVisibleAgyAsk(1, p, screenB, tB12, p.OutputRevision(), sessB)
					waitRecIdle(t, s, 1)
				}

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if mode.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: expected B:%d to release (R33 P1-2)", subName, mode.stepNum)
					}
					payload := "release-r33-p1-2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 862}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed (R33 P1-2): written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r33-p1-2\r"), msgID: 863}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: lagged hint=A B footer after A commit failed to block B:34 (R33 P1-2): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R33 P1-2): %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 3. Product P1-3: B footer (hint=B, t=10) whose delayed FD check observes C
		//    (B -> C -> B) MUST NOT erase B's capture-time hint=B constraint.
		for _, tc := range []struct {
			name        string
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "B34_at_11_blocked", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "B33_at_8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
		} {
			subName := "p1_3_delayed_FD_on_C_preserves_hintB_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "eb333333-1111-4aaa-8111-111111111101"
				sessB := "eb333333-2222-4bbb-8222-222222222202"
				sessC := "eb333333-3333-4ccc-8333-333333333303"
				base := time.Now().Add(-25 * time.Second)
				tA := base.Add(2 * time.Second)
				tA5 := base.Add(5 * time.Second)
				tF10 := base.Add(10 * time.Second)
				tBCreated := base.Add(tc.createdAt)
				tB12 := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
						{"question": "別の記録A", "options": []string{"続行", "中止"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r33-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Split(strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 会話Aの確認",
					"",
					"> 1. 続行",
					"  2. 中止",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")
				footerOnly := []string{
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenB := strings.Split(strings.Join([]string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")

				paintScreen(p, strings.Join(screenA, "\n"))
				p.ReplayHistory("")
				s.observeVisibleAgyAsk(1, p, screenA, tA5, p.OutputRevision(), sessA)
				waitRecIdle(t, s, 1)

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				paintScreen(p, strings.Join(footerOnly, "\n"))
				p.ReplayHistory("")
				revF := p.OutputRevision()

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordFDHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, footerOnly, tF10, revF, sessB)
				waitHook(t, entered, subName+" fdHook")

				// Temporarily switch live presence B -> C while worker is delayed on same rev.
				if err := os.Rename(filepath.Join(presDir, sessB+".lock"), filepath.Join(presDir, sessC+".lock")); err != nil {
					t.Fatal(err)
				}
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordFDHook = nil

				// Switch live back C -> B and observe full B at t=12.
				if err := os.Rename(filepath.Join(presDir, sessC+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				paintScreen(p, strings.Join(screenB, "\n"))
				p.ReplayHistory("")
				s.observeVisibleAgyAsk(1, p, screenB, tB12, p.OutputRevision(), sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: expected pre-t10 B:33 (t=8) to release (R33 P1-3)", subName)
					}
					payload := "release-r33-p1-3\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 864}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed (R33 P1-3): written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r33-p1-3\r"), msgID: 865}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: delayed FD reading C erased hint=B t=10 and leaked B:34 (R33 P1-3): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R33 P1-3): %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 4. Product P2-1: delayed FD check after OutputRevision advances to B MUST
		//    NOT write liveSess=B onto A's footer (t=8), and a live-A confirmed
		//    contrast releases valid B:33 (created t=10).
		t.Run("p2_1_delayed_FD_after_rev_advance_never_misattributes_A_footer_to_B", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "eb444444-1111-4aaa-8111-111111111101"
			sessB := "eb444444-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-25 * time.Second)
			tA := base.Add(2 * time.Second)
			tA5 := base.Add(5 * time.Second)
			tF8 := base.Add(8 * time.Second)
			tBCreated10 := base.Add(10 * time.Second)
			tB12 := base.Add(12 * time.Second)

			writeServerAgyTranscript(t, home, sessA, []string{
				agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
					{"question": "別の記録A", "options": []string{"続行", "中止"}, "is_multi_select": false},
				}),
			})
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, tBCreated10, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
				}),
			})

			s := newTestServer(t, "mail-r33-p2-1")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenA := strings.Split(strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 会話Aの確認",
				"",
				"> 1. 続行",
				"  2. 中止",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"), "\n")
			footerOnly := []string{
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			screenB := strings.Split(strings.Join([]string{
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. [ ] Web",
				"  2. [ ] API",
				"",
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"), "\n")

			// Part 1: delayed FD after rev advance -> MUST NOT misattribute liveSess=B.
			paintScreen(p, strings.Join(screenA, "\n"))
			p.ReplayHistory("")
			s.observeVisibleAgyAsk(1, p, screenA, tA5, p.OutputRevision(), sessA)
			waitRecIdle(t, s, 1)

			paintScreen(p, strings.Join(footerOnly, "\n"))
			p.ReplayHistory("")
			revF8 := p.OutputRevision()

			entered := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			s.agyRecordFDHook = func() {
				once.Do(func() {
					close(entered)
					<-release
				})
			}
			s.observeVisibleAgyAsk(1, p, footerOnly, tF8, revF8, sessA)
			waitHook(t, entered, "p2_1 fdHook")

			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
				t.Fatal(err)
			}
			// Advance OutputRevision by painting screenB BEFORE releasing delayed FD worker.
			paintScreen(p, strings.Join(screenB, "\n"))
			p.ReplayHistory("")
			close(release)
			waitRecIdle(t, s, 1)
			s.agyRecordFDHook = nil

			st := s.mailAgyState(1)
			st.recMu.Lock()
			gotDelayedLive := "NOT_FOUND"
			for _, o := range st.episodeObs {
				if o.isFooter && o.rev == revF8 {
					gotDelayedLive = o.liveSess
				}
			}
			st.recMu.Unlock()
			if gotDelayedLive != "" {
				t.Fatalf("delayed FD after rev advance misattributed A footer as liveSess=%q (R33 P2-1)", gotDelayedLive)
			}

			// Part 2 (contrast): fresh episode where A footer FD completes BEFORE rev advance
			// -> liveSess=A confirmed -> B:33 (created t=10) releases cleanly.
			s.noteAgyAskCleared(1)
			if err := os.Rename(filepath.Join(presDir, sessB+".lock"), filepath.Join(presDir, sessA+".lock")); err != nil {
				t.Fatal(err)
			}
			paintScreen(p, strings.Join(screenA, "\n"))
			p.ReplayHistory("")
			s.observeVisibleAgyAsk(1, p, screenA, tA5, p.OutputRevision(), sessA)
			waitRecIdle(t, s, 1)
			paintScreen(p, strings.Join(footerOnly, "\n"))
			p.ReplayHistory("")
			revF8Confirm := p.OutputRevision()
			s.observeVisibleAgyAsk(1, p, footerOnly, tF8, revF8Confirm, sessA)
			waitRecIdle(t, s, 1)
			st.recMu.Lock()
			gotConfirmedA := ""
			for _, o := range st.episodeObs {
				if o.isFooter && o.rev == revF8Confirm {
					gotConfirmedA = o.liveSess
				}
			}
			st.recMu.Unlock()
			if gotConfirmedA != sessA {
				t.Fatalf("expected live-A confirmation %q, got %q", sessA, gotConfirmedA)
			}
			if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
				t.Fatal(err)
			}
			paintScreen(p, strings.Join(screenB, "\n"))
			p.ReplayHistory("")
			s.observeVisibleAgyAsk(1, p, screenB, tB12, p.OutputRevision(), sessB)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
				t.Fatal("live-A confirmed footer wrongly blocked valid B:33 (t=10) (R33 P2-1)")
			}
			payload := "release-r33-p2-1\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 866}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed (R33 P2-1): written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})

		// 5. Layer-2 A: r4(12) commit -> clear -> incompatible r3(9, hint=A) starts
		//    a new episode -> late r4(10, hint=B) MUST STILL revoke old key B:34!
		for _, withInterveningR3 := range []bool{true, false} {
			for _, tc := range []struct {
				name        string
				stepNum     int
				createdAt   time.Duration
				wantRelease bool
			}{
				{name: "B34_at_11_revoked", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
				{name: "B33_at_8_kept", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
			} {
				r3Label := "with_intervening_r3"
				if !withInterveningR3 {
					r3Label = "no_intervening_r3"
				}
				subName := "layer2_a_" + r3Label + "_" + tc.name
				t.Run(subName, func(t *testing.T) {
					teststate.Lock(t)
					home, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					t.Setenv("HOME", home)
					sessA := "eb555555-1111-4aaa-8111-111111111101"
					sessB := "eb555555-2222-4bbb-8222-222222222202"
					base := time.Now().Add(-25 * time.Second)
					tR3 := base.Add(9 * time.Second)
					t10 := base.Add(10 * time.Second)
					tBCreated := base.Add(tc.createdAt)
					t12 := base.Add(12 * time.Second)

					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
							{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						}),
					})

					s := newTestServer(t, "mail-r33-"+subName)
					s.mailCh = make(chan mailWrite, 4)
					s.mailInFlight = map[int64]bool{}
					s.jobInFlight = map[string]bool{}
					p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
					defer s.sup.KillAll()
					s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

					screenA := strings.Split(strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 会話Aの別設問",
						"",
						"> 1. 続行",
						"  2. 中止",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n"), "\n")
					screenB := strings.Split(strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 更新対象の確認",
						"",
						"> 1. v1.2に更新",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n"), "\n")

					s.observeVisibleAgyAsk(1, p, screenB, t12, 4, sessB)
					waitRecIdle(t, s, 1)

					st := s.mailAgyState(1)
					st.mu.Lock()
					beforeKey := st.seenActiveKey
					st.mu.Unlock()
					if beforeKey != fmt.Sprintf("%s:%d", sessB, tc.stepNum) {
						t.Fatalf("%s: expected initial commit %s:%d, got %q", subName, sessB, tc.stepNum, beforeKey)
					}

					s.noteAgyAskCleared(1)
					if withInterveningR3 {
						s.observeVisibleAgyAsk(1, p, screenA, tR3, 3, sessA)
						waitRecIdle(t, s, 1)
						st.recMu.Lock()
						activeNewEp := st.screenAskActive
						st.recMu.Unlock()
						if !activeNewEp {
							t.Fatalf("%s: expected intervening r3 to start new active episode", subName)
						}
					}
					// Late r4(10) arrives even while new episode is active!
					s.observeVisibleAgyAsk(1, p, screenB, t10, 4, sessB)
					waitRecIdle(t, s, 1)

					paintScreen(p, idleScreen)
					p.ReplayHistory("")
					if tc.wantRelease {
						if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
							t.Fatalf("%s: expected B:33 (t=8) to stay released (R33 Layer-2 A)", subName)
						}
						payload := "release-r33-layer2-a\r"
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 867}); !written || werr != nil {
							t.Fatalf("%s: deliverMailWrite failed (R33 Layer-2 A): written=%v err=%v", subName, written, werr)
						}
						waitPromptCondition(t, func() bool {
							b, _ := os.ReadFile(capPath)
							return strings.Contains(string(b), payload)
						})
					} else {
						st.recMu.Lock()
						_, revoked := st.recRevokedKeys[sessB+":34"]
						st.recMu.Unlock()
						if !revoked {
							t.Fatalf("%s: late r4(10) in new episode failed to revoke old key B:34 (R33 Layer-2 A)", subName)
						}
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r33-layer2-a\r"), msgID: 868}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
							t.Fatalf("%s: old key B:34 leaked after intervening r3 (R33 Layer-2 A): written=%v err=%v", subName, written, werr)
						}
						if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
							t.Fatalf("%s: leaked PTY bytes (R33 Layer-2 A): %q err=%v", subName, b, err)
						}
					}
				})
			}
		}

		// 6. Layer-2 B: after A commits -> B r4(12) commits (screenAskSessFirstAt != 0),
		//    pre-clear empty-hint adjacent footer r3(10) MUST revoke 11 and keep 8.
		for _, tc := range []struct {
			name        string
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "B34_at_11_revoked", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "B33_at_8_kept", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
		} {
			subName := "layer2_b_post_commit_empty_hint_adjacent_footer_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "eb666666-1111-4aaa-8111-111111111101"
				sessB := "eb666666-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tACreated := base.Add(2 * time.Second)
				tA5 := base.Add(5 * time.Second)
				tF10 := base.Add(10 * time.Second)
				tBCreated := base.Add(tc.createdAt)
				tB12 := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tACreated, []map[string]any{
						{"question": "会話Aの確認", "options": []string{"続行", "中止"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r33-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Split(strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 会話Aの確認",
					"",
					"> 1. 続行",
					"  2. 中止",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")
				footerOnly := []string{
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenB := strings.Split(strings.Join([]string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")

				s.observeVisibleAgyAsk(1, p, screenA, tA5, 2, sessA)
				waitRecIdle(t, s, 1)

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				s.observeVisibleAgyAsk(1, p, screenB, tB12, 4, sessB)
				waitRecIdle(t, s, 1)

				st := s.mailAgyState(1)
				st.mu.Lock()
				beforeKey := st.seenActiveKey
				st.recMu.Lock()
				sessFirstAtSet := !st.screenAskSessFirstAt.IsZero()
				st.recMu.Unlock()
				st.mu.Unlock()
				if beforeKey != fmt.Sprintf("%s:%d", sessB, tc.stepNum) || !sessFirstAtSet {
					t.Fatalf("%s: expected B commit with non-zero screenAskSessFirstAt, got key=%q sessFirstAt=%v", subName, beforeKey, sessFirstAtSet)
				}

				// Pre-clear empty-hint adjacent footer r3(10) arrives after B r4 committed!
				s.observeVisibleAgyAsk(1, p, footerOnly, tF10, 3, "")
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: expected B:33 (t=8) to release (R33 Layer-2 B)", subName)
					}
					payload := "release-r33-layer2-b\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 869}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed (R33 Layer-2 B): written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r33-layer2-b\r"), msgID: 870}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: post-commit empty-hint adjacent footer r3(10) failed to revoke B:34 (R33 Layer-2 B): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R33 Layer-2 B): %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 7. Layer-2 C: transcript read failure OR unknown FD on first t=10 capture
		//    -> clear -> same-rev t=12 MUST STILL remember t=10 floor (blocks 11, releases 8).
		for _, failMode := range []string{"missing_transcript", "missing_presence_fd"} {
			for _, tc := range []struct {
				name        string
				stepNum     int
				createdAt   time.Duration
				wantRelease bool
			}{
				{name: "B34_at_11_blocked", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
				{name: "B33_at_8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
			} {
				subName := "layer2_c_" + failMode + "_" + tc.name
				t.Run(subName, func(t *testing.T) {
					teststate.Lock(t)
					home, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					t.Setenv("HOME", home)
					sessB := "eb777777-2222-4bbb-8222-222222222202"
					base := time.Now().Add(-25 * time.Second)
					t10 := base.Add(10 * time.Second)
					tBCreated := base.Add(tc.createdAt)
					t12 := base.Add(12 * time.Second)

					s := newTestServer(t, "mail-r33-"+subName)
					s.mailCh = make(chan mailWrite, 4)
					s.mailInFlight = map[int64]bool{}
					s.jobInFlight = map[string]bool{}
					p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
					defer s.sup.KillAll()
					s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

					presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
					lockPath := filepath.Join(presDir, sessB+".lock")
					tmpLock := filepath.Join(presDir, "not-a-uuid.tmp")
					if failMode == "missing_presence_fd" {
						// Write valid transcript, but hide presence lock under non-UUID name so FD lookup fails.
						writeServerAgyTranscript(t, home, sessB, []string{
							agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
								{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
							}),
						})
						if err := os.Rename(lockPath, tmpLock); err != nil {
							t.Fatal(err)
						}
					}

					screenB := strings.Split(strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 更新対象の確認",
						"",
						"> 1. v1.2に更新",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n"), "\n")

					// First capture at t=10 fails transcript read or FD lookup -> clear.
					s.observeVisibleAgyAsk(1, p, screenB, t10, 5, sessB)
					waitRecIdle(t, s, 1)
					st := s.mailAgyState(1)
					st.mu.Lock()
					if st.seenActiveKey != "" {
						st.mu.Unlock()
						t.Fatalf("%s: expected initial capture to fail without committing, got %q", subName, st.seenActiveKey)
					}
					st.mu.Unlock()
					s.noteAgyAskCleared(1)

					// Make transcript / presence available and register same-rev t=12.
					if failMode == "missing_transcript" {
						writeServerAgyTranscript(t, home, sessB, []string{
							agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
								{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
							}),
						})
					} else {
						if err := os.Rename(tmpLock, lockPath); err != nil {
							t.Fatal(err)
						}
					}
					s.observeVisibleAgyAsk(1, p, screenB, t12, 5, sessB)
					waitRecIdle(t, s, 1)

					paintScreen(p, idleScreen)
					p.ReplayHistory("")
					if tc.wantRelease {
						if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
							t.Fatalf("%s: expected B:33 (t=8) to release (R33 Layer-2 C)", subName)
						}
						payload := "release-r33-layer2-c\r"
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 871}); !written || werr != nil {
							t.Fatalf("%s: deliverMailWrite failed (R33 Layer-2 C): written=%v err=%v", subName, written, werr)
						}
						waitPromptCondition(t, func() bool {
							b, _ := os.ReadFile(capPath)
							return strings.Contains(string(b), payload)
						})
					} else {
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r33-layer2-c\r"), msgID: 872}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
							t.Fatalf("%s: same-rev t=12 bypassed t=10 revFloor after %s (R33 Layer-2 C): written=%v err=%v", subName, failMode, written, werr)
						}
						if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
							t.Fatalf("%s: leaked PTY bytes (R33 Layer-2 C): %q err=%v", subName, b, err)
						}
					}
				})
			}
		}

		// 8. Layer-2 D: r17(10) rejected -> clear -> r1..r16 rejected (evicting r17)
		//    -> re-clear -> r17(13) MUST fail closed (0 bytes) while fresh r18(13) releases.
		t.Run("layer2_d_evicted_rev_fails_closed_and_new_r18_recovers", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessB := "eb888888-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-30 * time.Second)
			t10 := base.Add(10 * time.Second)
			t11 := base.Add(11 * time.Second)
			t13 := base.Add(13 * time.Second)

			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 34, t11, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r33-layer2-d")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenB := strings.Split(strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"), "\n")

			// Reject r17 at t=10 -> clear.
			s.observeVisibleAgyAsk(1, p, screenB, t10, 17, sessB)
			waitRecIdle(t, s, 1)
			s.noteAgyAskCleared(1)

			// Reject r1..r16 (< t11) so r17 is evicted from bounded revFloors (cap 16).
			for r := uint64(1); r <= maxAgyRevokedKeys; r++ {
				s.observeVisibleAgyAsk(1, p, screenB, base.Add(time.Duration(r)*500*time.Millisecond), r, sessB)
				waitRecIdle(t, s, 1)
			}
			st := s.mailAgyState(1)
			st.recMu.Lock()
			evictedMax := st.revFloorEvictedMaxRev
			_, r17StillInMap := st.revFloors[17]
			st.recMu.Unlock()
			if evictedMax != 17 || r17StillInMap {
				t.Fatalf("expected r17 evicted with revFloorEvictedMaxRev=17, got max=%d inMap=%v", evictedMax, r17StillInMap)
			}

			// Re-clear, then re-introduce r17 at t=13: MUST fail closed!
			s.noteAgyAskCleared(1)
			s.observeVisibleAgyAsk(1, p, screenB, t13, 17, sessB)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r33-layer2-d\r"), msgID: 873}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
				t.Fatalf("evicted r17 bypassed fail-closed guard and leaked B:34 (R33 Layer-2 D): written=%v err=%v", written, werr)
			}
			if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("leaked PTY bytes (R33 Layer-2 D): %q err=%v", b, err)
			}

			// Contrast: fresh r18 (> revFloorEvictedMaxRev=17) at t=13 cleanly recovers & releases!
			s.noteAgyAskCleared(1)
			s.observeVisibleAgyAsk(1, p, screenB, t13, 18, sessB)
			waitRecIdle(t, s, 1)
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
				t.Fatal("fresh r18 (> revFloorEvictedMaxRev) failed to recover and release (R33 Layer-2 D)")
			}
			payload := "release-r33-layer2-d-r18\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 874}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed (R33 Layer-2 D): written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})

		// 9. Layer-2 E: headerless single-select ambiguous r3 ("v1....") arriving
		//    BEFORE r4 ("Question 2/3" + "v1.2に更新") commits MUST survive visual
		//    subsumption and reject commit (0 bytes), while unique Q1 contrast releases.
		for _, tc := range []struct {
			name        string
			q1Opt1      string
			wantRelease bool
		}{
			{name: "ambiguous_q1_q2_rejected", q1Opt1: "v1.2に更新", wantRelease: false},
			{name: "unique_q2_contrast_releases", q1Opt1: "v2.0に更新", wantRelease: true},
		} {
			subName := "layer2_e_pre_commit_ambiguous_r3_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sess := "eb999999-1111-4aaa-8111-111111111101"
				base := time.Now().Add(-25 * time.Second)
				tCreated := base.Add(6 * time.Second)
				tR3 := base.Add(12 * time.Second)
				tR4 := base.Add(14 * time.Second)

				writeServerAgyTranscript(t, home, sess, []string{
					agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{tc.q1Opt1, "保留"}, "is_multi_select": false},
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						{"question": "最終確認", "options": []string{"送信", "取消"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r33-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				// Full-header r4 with FULL option "v1.2に更新" visually subsumes r3!
				screenR4 := strings.Split(strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/3: 更新対象の確認",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")
				screenR3 := strings.Split(strings.Join([]string{
					"対象の確認",
					"",
					"> 1. v1....",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")

				_, visR4 := agyAnalyzeLines(screenR4)
				_, visR3 := agyAnalyzeLines(screenR3)
				if !agyVisualSubsumes(visR4, visR3) {
					t.Fatalf("%s: precondition failed: visR4 must visually subsume visR3", subName)
				}

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordBeforeReadHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, screenR4, tR4, 4, sess)
				waitHook(t, entered, subName+" beforeRead")

				// Register subsumed headerless single-select r3 BEFORE r4 commits.
				s.observeVisibleAgyAsk(1, p, screenR3, tR3, 3, sess)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordBeforeReadHook = nil

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, true); blocked {
						t.Fatalf("%s: unique Q2 contrast failed to release (R33 Layer-2 E)", subName)
					}
					payload := "release-r33-layer2-e\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 875}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed (R33 Layer-2 E): written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r33-layer2-e\r"), msgID: 876}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: pre-commit ambiguous r3 was dropped by visual subsumption and leaked commit (R33 Layer-2 E): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes (R33 Layer-2 E): %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 10. Layer-2 F: r1(8) -> r3(14) -> r4(16) rejected BEFORE boundary r2 arrives
		//     -> r2(10) arrives -> retry r4(16) MUST release B:33 (created t=12) because
		//     revFloors[r4] only stores r4's own direct 16 (never inherited r1's 8).
		t.Run("layer2_f_post_rejection_boundary_r2_allows_r4_retry", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "ebaaaaaa-1111-4aaa-8111-111111111101"
			sessB := "ebaaaaaa-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-25 * time.Second)
			tA := base.Add(2 * time.Second)
			tR0 := base.Add(5 * time.Second)
			tR1 := base.Add(8 * time.Second)
			tR2 := base.Add(10 * time.Second)
			tBCreated := base.Add(12 * time.Second)
			tR3 := base.Add(14 * time.Second)
			tR4 := base.Add(16 * time.Second)

			writeServerAgyTranscript(t, home, sessA, []string{
				agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
					{"question": "削除先の選択", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
				}),
			})
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, tBCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r33-layer2-f")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenA := strings.Split(strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 削除…",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"), "\n")
			screenCompat := strings.Split(strings.Join([]string{
				"対象の確認",
				"",
				"> 1. v1....",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"), "\n")
			screenB := strings.Split(strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. v1...",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"), "\n")

			s.observeVisibleAgyAsk(1, p, screenA, tR0, 10, sessA)
			waitRecIdle(t, s, 1)

			r1, r2, r3, r4 := uint64(11), uint64(12), uint64(13), uint64(14)
			s.observeVisibleAgyAsk(1, p, screenCompat, tR1, r1, sessA)
			s.observeVisibleAgyAsk(1, p, screenCompat, tR3, r3, sessA)

			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
				t.Fatal(err)
			}
			// First r4(16) attempt finishes and is rejected under pre-boundary r1=8.
			s.observeVisibleAgyAsk(1, p, screenB, tR4, r4, sessB)
			waitRecIdle(t, s, 1)

			st := s.mailAgyState(1)
			st.mu.Lock()
			if st.seenActiveKey == sessB+":33" {
				st.mu.Unlock()
				t.Fatal("precondition failed: first r4 before boundary r2 must be rejected")
			}
			st.mu.Unlock()

			// Boundary r2(10) arrives AFTER r4's first rejection -> recomputes pending/qs to 14.
			s.observeVisibleAgyAsk(1, p, screenA, tR2, r2, sessA)
			waitRecIdle(t, s, 1)

			// Retry same-rev r4(16): revFloors[r4] only has r4's own 16, so recomputed 14 allows B:33 (12)!
			s.observeVisibleAgyAsk(1, p, screenB, tR4, r4, sessB)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
				t.Fatal("revFloors[r4] kept stale cross-rev r1=8 after boundary r2 correction and blocked valid B:33 (R33 Layer-2 F)")
			}
			payload := "release-r33-layer2-f\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 877}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed (R33 Layer-2 F): written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})
	})

	// (3h-5) R34 unified footer monotonic attribution, P2-2 pending full-screen
	// protection, P2-3 parsed-screen equivalence, Layer-2 P1-1..3 & P2-1, and
	// §4 direct evidence assertions (liveConflict, same-rev rescan suppression,
	// non-agy ReadScreenPromptSnapshotWithStateIf line-skip).
	t.Run("r34_unified_footer_and_layer2", func(t *testing.T) {
		waitHook := func(t *testing.T, ch <-chan struct{}, label string) {
			t.Helper()
			select {
			case <-ch:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for hook: %s", label)
			}
		}
		// 1. Product P1-1: A committed (5) -> B footer (10, hint=A or hint="") ->
		//    delayed FD reads C (B -> C -> B) without PTY output -> B full (12, hint=B)
		//    MUST keep t=10 (blocking B:34 at 11, releasing B:33 at 8); also compare
		//    against always-live-B contrast.
		for _, hintMode := range []string{"hintA", "hintEmpty"} {
			for _, delayedC := range []bool{true, false} {
				for _, tc := range []struct {
					name        string
					stepNum     int
					createdAt   time.Duration
					wantRelease bool
				}{
					{name: "B34_at_11_blocked", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
					{name: "B33_at_8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
				} {
					fdLabel := "alwaysB"
					if delayedC {
						fdLabel = "delayedC"
					}
					subName := fmt.Sprintf("p1_1_%s_%s_%s", hintMode, fdLabel, tc.name)
					t.Run(subName, func(t *testing.T) {
						teststate.Lock(t)
						home, err := filepath.EvalSymlinks(t.TempDir())
						if err != nil {
							t.Fatal(err)
						}
						t.Setenv("HOME", home)
						sessA := "ec111111-1111-4aaa-8111-111111111101"
						sessB := "ec111111-2222-4bbb-8222-222222222202"
						sessC := "ec111111-3333-4ccc-8333-333333333303"
						base := time.Now().Add(-25 * time.Second)
						tACreated := base.Add(2 * time.Second)
						tA5 := base.Add(5 * time.Second)
						tF10 := base.Add(10 * time.Second)
						tBCreated := base.Add(tc.createdAt)
						tB12 := base.Add(12 * time.Second)

						writeServerAgyTranscript(t, home, sessA, []string{
							agyTranscriptAskJSONAt(t, 31, tACreated, []map[string]any{
								{"question": "会話Aの確認", "options": []string{"続行", "中止"}, "is_multi_select": false},
							}),
						})
						writeServerAgyTranscript(t, home, sessB, []string{
							agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
								{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
							}),
						})

						s := newTestServer(t, "mail-r34-"+subName)
						s.mailCh = make(chan mailWrite, 4)
						s.mailInFlight = map[int64]bool{}
						s.jobInFlight = map[string]bool{}
						p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
						defer s.sup.KillAll()
						s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

						screenA := strings.Split(strings.Join([]string{
							"Question",
							"────────────────────────────────────────",
							"Question 1/1: 会話Aの確認",
							"",
							"> 1. 続行",
							"  2. 中止",
							"  3. Write-in...",
							"",
							"  ↑/↓ Navigate · enter Select · esc Skip",
							"esc to cancel                         auto · Gemini Neon · high",
						}, "\n"), "\n")
						footerOnly := []string{
							"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
							"esc to cancel                         auto · Gemini Neon · high",
						}
						screenB := strings.Split(strings.Join([]string{
							"────────────────────────────────────────",
							"Question 1/1: 更新対象の確認",
							"",
							"> 1. [ ] Web",
							"  2. [ ] API",
							"",
							"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
							"esc to cancel                         auto · Gemini Neon · high",
						}, "\n"), "\n")

						paintScreen(p, strings.Join(screenA, "\n"))
						p.ReplayHistory("")
						s.observeVisibleAgyAsk(1, p, screenA, tA5, p.OutputRevision(), sessA)
						waitRecIdle(t, s, 1)
						st := s.mailAgyState(1)
						st.mu.Lock()
						if st.seenActiveKey != sessA+":31" {
							st.mu.Unlock()
							t.Fatalf("%s: precondition failed: expected A commit", subName)
						}
						st.mu.Unlock()

						presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
						if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
							t.Fatal(err)
						}
						paintScreen(p, strings.Join(footerOnly, "\n"))
						p.ReplayHistory("")
						revF := p.OutputRevision()

						hint := sessA
						if hintMode == "hintEmpty" {
							hint = ""
						}
						if delayedC {
							entered := make(chan struct{})
							release := make(chan struct{})
							var once sync.Once
							s.agyRecordFDHook = func() {
								once.Do(func() {
									close(entered)
									<-release
								})
							}
							s.observeVisibleAgyAsk(1, p, footerOnly, tF10, revF, hint)
							waitHook(t, entered, subName+" fdHook")
							if err := os.Rename(filepath.Join(presDir, sessB+".lock"), filepath.Join(presDir, sessC+".lock")); err != nil {
								t.Fatal(err)
							}
							close(release)
							waitRecIdle(t, s, 1)
							s.agyRecordFDHook = nil
							if err := os.Rename(filepath.Join(presDir, sessC+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
								t.Fatal(err)
							}
						} else {
							s.observeVisibleAgyAsk(1, p, footerOnly, tF10, revF, hint)
							waitRecIdle(t, s, 1)
						}

						paintScreen(p, strings.Join(screenB, "\n"))
						p.ReplayHistory("")
						s.observeVisibleAgyAsk(1, p, screenB, tB12, p.OutputRevision(), sessB)
						waitRecIdle(t, s, 1)

						paintScreen(p, idleScreen)
						p.ReplayHistory("")
						if tc.wantRelease {
							if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
								t.Fatalf("%s: expected B:33 (8) to release (R34 P1-1)", subName)
							}
							payload := "release-r34-p1-1\r"
							if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 880}); !written || werr != nil {
								t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
							}
							waitPromptCondition(t, func() bool {
								b, _ := os.ReadFile(capPath)
								return strings.Contains(string(b), payload)
							})
						} else {
							if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r34-p1-1\r"), msgID: 881}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
								t.Fatalf("%s: mismatched hint/delayed-C footer dropped B t=10 and leaked B:34 (R34 P1-1): written=%v err=%v", subName, written, werr)
							}
							if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
								t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
							}
						}
					})
				}
			}
		}

		// 2. Product P1-2 + §4 liveConflict + §5 rescan suppression:
		//    Same-rev footer rescan in BOTH orders (hintB -> empty AND empty -> hintB)
		//    while FD reads C preserves hintSess=B AND seenEmptyHint=true (blocking B:34
		//    at 11, releasing B:33 at 8); also tests frozenFooters merge, liveConflict
		//    transition false->true, and unchanged live-confirmed rescan suppression.
		for _, order := range []string{"B_then_empty", "empty_then_B"} {
			for _, tc := range []struct {
				name        string
				stepNum     int
				createdAt   time.Duration
				wantRelease bool
			}{
				{name: "B34_at_11_blocked", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
				{name: "B33_at_8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
			} {
				subName := fmt.Sprintf("p1_2_%s_%s", order, tc.name)
				t.Run(subName, func(t *testing.T) {
					teststate.Lock(t)
					home, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					t.Setenv("HOME", home)
					sessA := "ec222222-1111-4aaa-8111-111111111101"
					sessB := "ec222222-2222-4bbb-8222-222222222202"
					sessC := "ec222222-3333-4ccc-8333-333333333303"
					base := time.Now().Add(-25 * time.Second)
					tACreated := base.Add(2 * time.Second)
					tA5 := base.Add(5 * time.Second)
					tF10 := base.Add(10 * time.Second)
					tBCreated := base.Add(tc.createdAt)
					tB12 := base.Add(12 * time.Second)

					writeServerAgyTranscript(t, home, sessA, []string{
						agyTranscriptAskJSONAt(t, 31, tACreated, []map[string]any{
							{"question": "会話Aの確認", "options": []string{"続行", "中止"}, "is_multi_select": false},
						}),
					})
					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
							{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
						}),
					})

					s := newTestServer(t, "mail-r34-"+subName)
					s.mailCh = make(chan mailWrite, 4)
					s.mailInFlight = map[int64]bool{}
					s.jobInFlight = map[string]bool{}
					p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
					defer s.sup.KillAll()
					s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

					screenA := strings.Split(strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 会話Aの確認",
						"",
						"> 1. 続行",
						"  2. 中止",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n"), "\n")
					footerOnly := []string{
						"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}
					screenB := strings.Split(strings.Join([]string{
						"────────────────────────────────────────",
						"Question 1/1: 更新対象の確認",
						"",
						"> 1. [ ] Web",
						"  2. [ ] API",
						"",
						"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n"), "\n")

					paintScreen(p, strings.Join(screenA, "\n"))
					p.ReplayHistory("")
					s.observeVisibleAgyAsk(1, p, screenA, tA5, p.OutputRevision(), sessA)
					waitRecIdle(t, s, 1)

					presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
					if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessC+".lock")); err != nil {
						t.Fatal(err)
					}
					paintScreen(p, strings.Join(footerOnly, "\n"))
					p.ReplayHistory("")
					revF := p.OutputRevision()

					firstHint, secondHint := sessB, ""
					if order == "empty_then_B" {
						firstHint, secondHint = "", sessB
					}
					s.observeVisibleAgyAsk(1, p, footerOnly, tF10, revF, firstHint)
					waitRecIdle(t, s, 1)
					s.observeVisibleAgyAsk(1, p, footerOnly, tF10, revF, secondHint)
					waitRecIdle(t, s, 1)

					// Verify monotonic footer metadata (hintSess=B AND seenEmptyHint=true).
					st := s.mailAgyState(1)
					st.recMu.Lock()
					var found agyEpisodeObs
					for _, o := range st.episodeObs {
						if o.isFooter && o.rev == revF {
							found = o
						}
					}
					st.recMu.Unlock()
					if found.hintSess != sessB || !found.seenEmptyHint || found.liveSess != sessC {
						t.Fatalf("%s: expected monotonic meta hint=%q seenEmpty=true live=%q, got %+v", subName, sessB, sessC, found)
					}

					// §5 note: an unchanged 3rd rescan on the already live-confirmed
					// same rev MUST NOT relaunch the FD worker.
					var extraFDs atomic.Int32
					s.agyRecordFDHook = func() { extraFDs.Add(1) }
					s.observeVisibleAgyAsk(1, p, footerOnly, tF10, revF, secondHint)
					waitRecIdle(t, s, 1)
					s.agyRecordFDHook = nil
					if got := extraFDs.Load(); got != 0 {
						t.Fatalf("%s: unchanged rescan of live-confirmed footer relaunched FD worker %d times (R34 §5)", subName, got)
					}

					if err := os.Rename(filepath.Join(presDir, sessC+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
					paintScreen(p, strings.Join(screenB, "\n"))
					p.ReplayHistory("")
					s.observeVisibleAgyAsk(1, p, screenB, tB12, p.OutputRevision(), sessB)
					waitRecIdle(t, s, 1)

					paintScreen(p, idleScreen)
					p.ReplayHistory("")
					if tc.wantRelease {
						if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
							t.Fatalf("%s: expected B:33 (8) to release (R34 P1-2)", subName)
						}
						payload := "release-r34-p1-2\r"
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 882}); !written || werr != nil {
							t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
						}
						waitPromptCondition(t, func() bool {
							b, _ := os.ReadFile(capPath)
							return strings.Contains(string(b), payload)
						})
					} else {
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r34-p1-2\r"), msgID: 883}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
							t.Fatalf("%s: same-rev rescan dropped hintSess=B/seenEmptyHint and leaked B:34 (R34 P1-2): written=%v err=%v", subName, written, werr)
						}
						if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
							t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
						}
					}
				})
			}
		}

		// 2b. §4 direct assertions: frozenFooters monotonic merge (both orders) +
		//     liveConflict false->true transition + ReadScreenPromptSnapshotWithStateIf
		//     skipping line generation for non-agy panes.
		t.Run("meta_frozen_footers_liveConflict_and_non_agy_line_skip", func(t *testing.T) {
			st := &agyMailPaneState{
				questionStates: map[uint64]*agyQuestionGroupState{
					1: {episode: 1},
				},
			}
			now := time.Now()
			// Order 1: empty -> B on rev 10 in frozenFooters
			st.applyLateToInFlightQuestionLocked(1, 10, "", nil, agyVisualPrompt{}, now)
			st.applyLateToInFlightQuestionLocked(1, 10, "B", nil, agyVisualPrompt{}, now.Add(-time.Second))
			// Order 2: B -> empty on rev 11 in frozenFooters
			st.applyLateToInFlightQuestionLocked(1, 11, "B", nil, agyVisualPrompt{}, now)
			st.applyLateToInFlightQuestionLocked(1, 11, "", nil, agyVisualPrompt{}, now.Add(-time.Second))
			qs := st.questionStates[1]
			if len(qs.frozenFooters) != 2 {
				t.Fatalf("expected 2 merged frozenFooters, got %d", len(qs.frozenFooters))
			}
			for _, f := range qs.frozenFooters {
				if f.hintSess != "B" || !f.seenEmptyHint || f.hintConflict {
					t.Fatalf("unexpected frozenFooter meta: %+v", f)
				}
			}
			// liveConflict transition false -> true
			st.recordEpisodeFooterLiveSessionLocked(1, 10, "A")
			if qs.frozenFooters[0].liveSess != "A" || qs.frozenFooters[0].liveConflict {
				t.Fatalf("expected liveSess=A liveConflict=false, got %+v", qs.frozenFooters[0])
			}
			st.recordEpisodeFooterLiveSessionLocked(1, 10, "C")
			if !qs.frozenFooters[0].liveConflict {
				t.Fatalf("expected liveConflict=true after second distinct liveSess, got %+v", qs.frozenFooters[0])
			}
			if agyFooterIsPureOtherSession(qs.frozenFooters[0], "B") {
				t.Fatal("liveConflict footer must fail closed (never pure other)")
			}
			// hintConflict transition false -> true on two distinct non-empty hints (R35 §3)
			st.applyLateToInFlightQuestionLocked(1, 12, "A", nil, agyVisualPrompt{}, now)
			st.recordEpisodeFooterLiveSessionLocked(1, 12, "A")
			if qs.frozenFooters[2].hintConflict || !agyFooterIsPureOtherSession(qs.frozenFooters[2], "B") {
				t.Fatalf("expected pure other A before conflicting hint, got %+v", qs.frozenFooters[2])
			}
			st.applyLateToInFlightQuestionLocked(1, 12, "C", nil, agyVisualPrompt{}, now)
			if !qs.frozenFooters[2].hintConflict || agyFooterIsPureOtherSession(qs.frozenFooters[2], "B") {
				t.Fatalf("expected hintConflict=true and fail-closed after distinct non-empty hint C, got %+v", qs.frozenFooters[2])
			}

			// Non-agy ReadScreenPromptSnapshotWithStateIf skips visible/screen/expanded lines.
			teststate.Lock(t)
			s := newTestServer(t, "mail-r34-non-agy-skip")
			p, err := s.sup.SpawnWith(1, t.TempDir(), 90, 24, nil, []string{"/bin/sh", "-c", "printf READY; exec /bin/cat"})
			if err != nil {
				t.Fatal(err)
			}
			defer s.sup.KillAll()
			waitPromptCondition(t, func() bool {
				return strings.Contains(p.ScreenText(), "READY")
			})
			paintScreen(p, "hello non-agy output\n$ ")
			p.ReplayHistory("")
			_, wSkip, visSkip, scrSkip, expSkip, _, _ := p.ReadScreenPromptSnapshotWithStateIf(func(runtime.Snapshot) bool { return false })
			if wSkip != 0 || visSkip != nil || scrSkip != nil || expSkip != nil {
				t.Fatalf("expected zero width and nil lines when shouldReadLines=false, got w=%d vis=%v scr=%v exp=%v", wSkip, visSkip, scrSkip, expSkip)
			}
			_, wRead, visRead, scrRead, expRead, _, _ := p.ReadScreenPromptSnapshotWithStateIf(func(runtime.Snapshot) bool { return true })
			if wRead == 0 || len(visRead) == 0 || len(scrRead) == 0 || len(expRead) == 0 {
				t.Fatalf("expected non-zero width and non-empty lines when shouldReadLines=true, got w=%d vis=%d scr=%d exp=%d", wRead, len(visRead), len(scrRead), len(expRead))
			}
		})

		// 3. Product P2-2: A committed -> 10 B footer paused in FD hook -> 12 full B
		//    (created 8) queued -> non-empty hint=A footer observed -> Esc -> resume:
		//    queued full B MUST NOT be overwritten by the footer (releases B:33 at 8);
		//    contrast with B:34 created at 11 when the unconfirmed footer is stamped at 10
		//    (stays fail-closed 0 bytes).
		for _, tc := range []struct {
			name        string
			stepNum     int
			createdAt   time.Duration
			firstFootAt time.Duration
			footerAt    time.Duration
			wantRelease bool
		}{
			{name: "full_B_preserved_releases_B33_at_8", stepNum: 33, createdAt: 8 * time.Second, firstFootAt: 10 * time.Second, footerAt: 13 * time.Second, wantRelease: true},
			// Isolate 2nd unconfirmed footer's timestamp effect (R35 §3):
			// 1st footer is stamped AFTER B:34 creation (11.5s > 11s), so ONLY
			// the 2nd footer (10s) blocks B:34 (11s); contrast with 2nd footer at 13s releases!
			{name: "contrast_1st_footer_after_creation_2nd_after_releases_B34_at_11", stepNum: 34, createdAt: 11 * time.Second, firstFootAt: 11500 * time.Millisecond, footerAt: 13 * time.Second, wantRelease: true},
			{name: "unconfirmed_footer_at_10_still_blocks_B34_at_11", stepNum: 34, createdAt: 11 * time.Second, firstFootAt: 11500 * time.Millisecond, footerAt: 10 * time.Second, wantRelease: false},
		} {
			subName := "p2_2_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "ec333333-1111-4aaa-8111-111111111101"
				sessB := "ec333333-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tACreated := base.Add(2 * time.Second)
				tA5 := base.Add(5 * time.Second)
				tF10 := base.Add(tc.firstFootAt)
				tBCreated := base.Add(tc.createdAt)
				tB12 := base.Add(12 * time.Second)
				tFooter2 := base.Add(tc.footerAt)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tACreated, []map[string]any{
						{"question": "会話Aの確認", "options": []string{"続行", "中止"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r34-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Split(strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 会話Aの確認",
					"",
					"> 1. 続行",
					"  2. 中止",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")
				footerOnly := []string{
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenB := strings.Split(strings.Join([]string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")

				paintScreen(p, strings.Join(screenA, "\n"))
				p.ReplayHistory("")
				s.observeVisibleAgyAsk(1, p, screenA, tA5, p.OutputRevision(), sessA)
				waitRecIdle(t, s, 1)

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				paintScreen(p, strings.Join(footerOnly, "\n"))
				p.ReplayHistory("")
				revF1 := p.OutputRevision()

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordFDHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				// Pause B's 1st footer in FD hook.
				s.observeVisibleAgyAsk(1, p, footerOnly, tF10, revF1, sessB)
				waitHook(t, entered, subName+" fdHook")

				// Queue matchable full B (hint=B), then observe another footer with
				// DIFFERENT non-empty hint=A -> MUST NOT overwrite queued full B!
				s.observeVisibleAgyAsk(1, p, screenB, tB12, revF1+1, sessB)
				s.observeVisibleAgyAsk(1, p, footerOnly, tFooter2, revF1+2, sessA)

				// Esc before releasing worker.
				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				s.noteAgyAskCleared(1)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordFDHook = nil

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: hint=A footer overwrote queued full B and blocked valid B:33 (R34 P2-2)", subName)
					}
					payload := "release-r34-p2-2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 884}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r34-p2-2\r"), msgID: 885}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: unconfirmed footer at t=10 failed to block B:34 at 11 (R34 P2-2): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 4. Product P2-3: headerless single-select Q2 observed 5 times across
		//    distinct revs with ONLY tail status task-count changes MUST keep
		//    1 constraint (overflowed=false) and release cleanly; contrast with
		//    full-header r4 + ambiguous headerless r3 still staying independent & rejected.
		t.Run("p2_3_status_task_count_updates_do_not_overflow_constraints", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "ec444444-1111-4aaa-8111-111111111101"
			base := time.Now().Add(-25 * time.Second)
			tCreated := base.Add(6 * time.Second)
			tObs := base.Add(12 * time.Second)

			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v2.0に更新", "保留"}, "is_multi_select": false},
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					{"question": "最終確認", "options": []string{"送信", "取消"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r34-p2-3")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			makeHeaderless := func(tasks int) []string {
				return []string{
					"対象の確認",
					"",
					"> 1. v1....",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					fmt.Sprintf("esc to cancel · %d tasks              auto · Gemini Neon · high", tasks),
				}
			}

			entered := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			s.agyRecordBeforeReadHook = func() {
				once.Do(func() {
					close(entered)
					<-release
				})
			}
			s.observeVisibleAgyAsk(1, p, makeHeaderless(1), tObs, 1, sess)
			waitHook(t, entered, "p2_3 beforeRead")
			for i := 2; i <= 5; i++ {
				s.observeVisibleAgyAsk(1, p, makeHeaderless(i), tObs.Add(time.Duration(i)*100*time.Millisecond), uint64(i), sess)
			}

			st := s.mailAgyState(1)
			st.recMu.Lock()
			cLen := len(st.pending.constraints)
			ovf := st.pending.overflowed
			st.recMu.Unlock()
			if cLen != 1 || ovf {
				close(release)
				t.Fatalf("expected 1 deduplicated constraint and overflowed=false across 5 status updates, got len=%d overflowed=%v (R34 P2-3)", cLen, ovf)
			}

			close(release)
			waitRecIdle(t, s, 1)
			s.agyRecordBeforeReadHook = nil

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, true); blocked {
				t.Fatal("5 tail-status updates overflowed constraints and blocked valid Q2 (R34 P2-3)")
			}
			payload := "release-r34-p2-3\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 886}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed (R34 P2-3): written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})

		// 5. Layer-2 P1-1: boundary-free r3(10)+r4(12) rejected -> clear -> same-rev
		//    r4(13) retry MUST remain rejected (0 bytes) for BOTH timestamp and
		//    candidate-ambiguity rejections, while genuinely new rev r5(13) recovers!
		for _, cause := range []string{"timestamp", "ambiguity"} {
			subName := "layer2_p1_1_post_clear_same_rev_r4_blocked_new_r5_recovers_" + cause
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sess := "ec555555-1111-4aaa-8111-111111111101"
				base := time.Now().Add(-25 * time.Second)
				tR3 := base.Add(10 * time.Second)
				tCreated := base.Add(11 * time.Second)
				tR4 := base.Add(12 * time.Second)
				tRetry := base.Add(13 * time.Second)

				if cause == "timestamp" {
					writeServerAgyTranscript(t, home, sess, []string{
						agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
							{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
						}),
					})
				} else {
					writeServerAgyTranscript(t, home, sess, []string{
						agyTranscriptAskJSONAt(t, 34, base.Add(5*time.Second), []map[string]any{
							{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
							{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
							{"question": "最終確認", "options": []string{"送信", "取消"}, "is_multi_select": false},
						}),
					})
				}

				s := newTestServer(t, "mail-r34-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				var screenR3, screenR4 []string
				if cause == "timestamp" {
					screenR4 = strings.Split(strings.Join([]string{
						"────────────────────────────────────────",
						"Question 1/1: 更新対象の確認",
						"",
						"> 1. [ ] Web",
						"  2. [ ] API",
						"",
						"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n"), "\n")
					screenR3 = screenR4
				} else {
					screenR3 = strings.Split(strings.Join([]string{
						"対象の確認",
						"",
						"> 1. v1....",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n"), "\n")
					screenR4 = strings.Split(strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 2/3: 更新対象の確認",
						"",
						"> 1. v1.2に更新",
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n"), "\n")
				}

				// Both r3 and r4 run to completion without any incompatible boundary and reject.
				s.observeVisibleAgyAsk(1, p, screenR3, tR3, 3, sess)
				waitRecIdle(t, s, 1)
				s.observeVisibleAgyAsk(1, p, screenR4, tR4, 4, sess)
				waitRecIdle(t, s, 1)

				st := s.mailAgyState(1)
				st.mu.Lock()
				if st.seenActiveKey != "" {
					st.mu.Unlock()
					t.Fatalf("%s: precondition failed: initial r3+r4 must reject, got %q", subName, st.seenActiveKey)
				}
				st.mu.Unlock()

				// Clear and retry the EXACT SAME rev r4 (t=13): MUST still reject!
				s.noteAgyAskCleared(1)
				s.observeVisibleAgyAsk(1, p, screenR4, tRetry, 4, sess)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r34-l2-p1-1\r"), msgID: 887}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
					t.Fatalf("%s: post-clear same-rev r4 shed r3's evidence and leaked commit (R34 Layer-2 P1-1): written=%v err=%v", subName, written, werr)
				}
				if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
					t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
				}

				// Recovery on a genuinely new rev r5 (t=13) after clear:
				s.noteAgyAskCleared(1)
				s.observeVisibleAgyAsk(1, p, screenR4, tRetry, 5, sess)
				waitRecIdle(t, s, 1)
				if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, true); blocked {
					t.Fatalf("%s: genuinely new rev r5 failed to recover (R34 Layer-2 P1-1)", subName)
				}
				payload := "release-r34-l2-p1-1\r"
				if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 888}); !written || werr != nil {
					t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
				}
				waitPromptCondition(t, func() bool {
					b, _ := os.ReadFile(capPath)
					return strings.Contains(string(b), payload)
				})
			})
		}

		// 6. Layer-2 P1-2: B r4(12) commits -> before clear, late r3 footer (10,
		//    old hint=A) arrives:
		//    - unconfirmed hint=A footer MUST revoke B:34 (11) (0 bytes);
		//    - already live-confirmed pure-A footer (hint=A, live=A) keeps B:34
		//      and releases cleanly.
		for _, confirmedLiveA := range []bool{false, true} {
			modeLabel := "unconfirmed_hintA_revokes"
			if confirmedLiveA {
				modeLabel = "confirmed_liveA_keeps"
			}
			subName := "layer2_p1_2_" + modeLabel
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "ec666666-1111-4aaa-8111-111111111101"
				sessB := "ec666666-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tA := base.Add(2 * time.Second)
				tR2 := base.Add(6 * time.Second)
				tR3 := base.Add(10 * time.Second)
				tBCreated := base.Add(11 * time.Second)
				tR4 := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
						{"question": "別の記録A", "options": []string{"続行", "中止"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 34, tBCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r34-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := strings.Split(strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 会話Aの確認",
					"",
					"> 1. 続行",
					"  2. 中止",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")
				footerOnly := []string{
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenB := strings.Split(strings.Join([]string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")

				// Boundary r2 (unrecorded live A).
				paintScreen(p, strings.Join(screenA, "\n"))
				p.ReplayHistory("")
				revA := p.OutputRevision()
				s.observeVisibleAgyAsk(1, p, screenA, tR2, revA, sessA)
				waitRecIdle(t, s, 1)

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				var revFooter uint64
				if confirmedLiveA {
					// Pre-confirm r3 footer as liveSess=A, hintSess=A BEFORE switching to B.
					paintScreen(p, strings.Join(footerOnly, "\n"))
					p.ReplayHistory("")
					revFooter = p.OutputRevision()
					s.observeVisibleAgyAsk(1, p, footerOnly, tR3, revFooter, sessA)
					waitRecIdle(t, s, 1)
				} else {
					revFooter = revA + 1
				}

				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				paintScreen(p, strings.Join(screenB, "\n"))
				p.ReplayHistory("")
				revB := p.OutputRevision()
				if revB <= revFooter {
					revB = revFooter + 1
				}
				s.observeVisibleAgyAsk(1, p, screenB, tR4, revB, sessB)
				waitRecIdle(t, s, 1)

				st := s.mailAgyState(1)
				st.mu.Lock()
				if st.seenActiveKey != sessB+":34" {
					st.mu.Unlock()
					t.Fatalf("%s: precondition failed: expected B:34 commit, got %q", subName, st.seenActiveKey)
				}
				st.mu.Unlock()

				// Late r3 footer (10, old hint=A) arrives BEFORE clear.
				s.observeVisibleAgyAsk(1, p, footerOnly, tR3, revFooter, sessA)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if confirmedLiveA {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: confirmed pure-A footer wrongly revoked B:34 (R34 Layer-2 P1-2)", subName)
					}
					payload := "release-r34-l2-p1-2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 889}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r34-l2-p1-2\r"), msgID: 890}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: unconfirmed late hint=A footer failed to revoke B:34 (R34 Layer-2 P1-2): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 7. Layer-2 P1-3: r4 paused in beforeRead -> same-episode incompatible
		//    full screen r5 (multi-select) shifts st.pending to a new questionID ->
		//    late ambiguous r3 arrives -> r4 resumes and MUST reject (0 bytes),
		//    while unique-Q2 r3 contrast releases cleanly!
		for _, tc := range []struct {
			name        string
			q1Opt1      string
			wantRelease bool
		}{
			{name: "ambiguous_r3_blocks_r4_despite_r5_shift", q1Opt1: "v1.2に更新", wantRelease: false},
			{name: "unique_q2_r3_releases_despite_r5_shift", q1Opt1: "v2.0に更新", wantRelease: true},
		} {
			subName := "layer2_p1_3_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sess := "ec777777-1111-4aaa-8111-111111111101"
				base := time.Now().Add(-25 * time.Second)
				tCreated := base.Add(6 * time.Second)
				tR3 := base.Add(12 * time.Second)
				tR4 := base.Add(14 * time.Second)
				tR5 := base.Add(15 * time.Second)

				writeServerAgyTranscript(t, home, sess, []string{
					agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{tc.q1Opt1, "保留"}, "is_multi_select": false},
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						{"question": "最終確認", "options": []string{"送信", "取消"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r34-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenR4 := strings.Split(strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/3: 更新対象の確認",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")
				screenR5 := strings.Split(strings.Join([]string{
					"────────────────────────────────────────",
					"Question 1/1: 別の複数選択",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")
				screenR3 := strings.Split(strings.Join([]string{
					"対象の確認",
					"",
					"> 1. v1....",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordBeforeReadHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, screenR4, tR4, 4, sess)
				waitHook(t, entered, subName+" beforeRead")

				// Register incompatible r5 so st.pending switches to a different questionID.
				s.observeVisibleAgyAsk(1, p, screenR5, tR5, 5, sess)
				st := s.mailAgyState(1)
				st.recMu.Lock()
				if st.pending.questionID == st.recActiveQuestionID {
					st.recMu.Unlock()
					close(release)
					t.Fatalf("%s: precondition failed: r5 did not switch pending.questionID", subName)
				}
				st.recMu.Unlock()

				// Now deliver late r3 (compatible with in-flight r4, incompatible with r5).
				s.observeVisibleAgyAsk(1, p, screenR3, tR3, 3, sess)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordBeforeReadHook = nil

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, true); blocked {
						t.Fatalf("%s: unique Q2 contrast failed to release (R34 Layer-2 P1-3)", subName)
					}
					payload := "release-r34-l2-p1-3\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 891}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r34-l2-p1-3\r"), msgID: 892}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: ambiguous r3 failed to reach in-flight r4 after r5 shift (R34 Layer-2 P1-3): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 8. Layer-2 P2-1: r4(12) commits B:34 (11) -> clear -> new episode r6(15)
		//    registered while FD unknown -> late old r4(10) revokes old key WITHOUT
		//    rewinding new episode's screenAskFirstAt (stays 15) -> FD restored ->
		//    r6(16) releases valid B:34 (11).
		t.Run("layer2_p2_1_old_key_revocation_preserves_new_episode_firstAt", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "ec888888-1111-4aaa-8111-111111111101"
			base := time.Now().Add(-25 * time.Second)
			tR4Late := base.Add(10 * time.Second)
			tCreated := base.Add(11 * time.Second)
			tR4 := base.Add(12 * time.Second)
			tR6 := base.Add(15 * time.Second)
			tR6Retry := base.Add(16 * time.Second)

			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
				}),
			})

			s := newTestServer(t, "mail-r34-layer2-p2-1")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenB := strings.Split(strings.Join([]string{
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. [ ] Web",
				"  2. [ ] API",
				"",
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"), "\n")

			// Commit B:34 on r4(12) in episode 1.
			s.observeVisibleAgyAsk(1, p, screenB, tR4, 4, sess)
			waitRecIdle(t, s, 1)
			st := s.mailAgyState(1)
			st.mu.Lock()
			if st.seenActiveKey != sess+":34" {
				st.mu.Unlock()
				t.Fatalf("precondition failed: expected initial commit %s:34, got %q", sess, st.seenActiveKey)
			}
			st.mu.Unlock()

			// Clear and start episode 2 with r6(15) while presence FD points outside
			// presence/ (live FD unknown -> r6 returns without committing episode 2).
			s.noteAgyAskCleared(1)
			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			lockPath := filepath.Join(presDir, sess+".lock")
			tmpLock := filepath.Join(home, "tmp-presence.lock")
			if err := os.Rename(lockPath, tmpLock); err != nil {
				t.Fatal(err)
			}
			s.observeVisibleAgyAsk(1, p, screenB, tR6, 6, sess)
			waitRecIdle(t, s, 1)

			st.recMu.Lock()
			ep2Num := st.screenAskEpisode
			recEpBeforeLate := st.recRecordedBasis.episode
			st.recMu.Unlock()
			if recEpBeforeLate == ep2Num {
				t.Fatalf("precondition failed: episode 2 (%d) should remain uncommitted while FD is unknown", ep2Num)
			}

			// Late old r4(10) arrives: MUST revoke old key WITHOUT rewinding
			// episode 2's screenAskFirstAt from 15 back to 10!
			s.observeVisibleAgyAsk(1, p, screenB, tR4Late, 4, sess)
			waitRecIdle(t, s, 1)

			st.recMu.Lock()
			_, oldRevoked := st.recRevokedKeys[sess+":34"]
			ep2FirstAt := st.screenAskFirstAt
			st.recMu.Unlock()
			if !oldRevoked {
				t.Fatal("expected late r4(10) to revoke old key B:34")
			}
			if !ep2FirstAt.Equal(tR6) {
				t.Fatalf("old key revocation rewound episode 2 screenAskFirstAt: want %v, got %v (R34 Layer-2 P2-1)", tR6, ep2FirstAt)
			}

			// Restore presence FD and retry r6(16): MUST release valid B:34 (11)!
			if err := os.Rename(tmpLock, lockPath); err != nil {
				t.Fatal(err)
			}
			s.observeVisibleAgyAsk(1, p, screenB, tR6Retry, 6, sess)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, true); blocked {
				t.Fatal("new episode r6(16) failed to release valid B:34 after old key revocation (R34 Layer-2 P2-1)")
			}
			payload := "release-r34-l2-p2-1\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 893}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed (R34 Layer-2 P2-1): written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})
	})

	// (3h-6) R35 final product P2-1/P2-2, unrecorded-episode footer rescan
	// suppression, and Layer-2 P1-1..3 / P2-1..3 fixes.
	t.Run("r35_final_product_and_layer2_fixes", func(t *testing.T) {
		waitHook := func(t *testing.T, ch <-chan struct{}, label string) {
			t.Helper()
			select {
			case <-ch:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for hook: %s", label)
			}
		}

		// 1. Product P2-1: leading footer-only observation (NO prior full screen A)
		//    at t=8 followed by B:33 (created t=10) full screen at t=12:
		//    - pure A/A (both before clear and with clear during B recording) -> releases;
		//    - empty/A, A/B, unconfirmed A, B/B -> all stay fail-closed (0 bytes).
		for _, tc := range []struct {
			name        string
			hint        string // "A", "B", ""
			live        string // "A", "B", "unconfirmed"
			clearMidB   bool
			wantRelease bool
		}{
			{name: "pure_A_A_releases", hint: "A", live: "A", wantRelease: true},
			{name: "pure_A_A_clear_mid_B_releases", hint: "A", live: "A", clearMidB: true, wantRelease: true},
			{name: "empty_A_fails_closed", hint: "", live: "A", wantRelease: false},
			{name: "hintA_liveB_fails_closed", hint: "A", live: "B", wantRelease: false},
			{name: "unconfirmed_A_fails_closed", hint: "A", live: "unconfirmed", wantRelease: false},
			{name: "B_B_fails_closed", hint: "B", live: "B", wantRelease: false},
		} {
			subName := "p2_1_leading_footer_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "ed111111-1111-4aaa-8111-111111111101"
				sessB := "ed111111-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tF8 := base.Add(8 * time.Second)
				tBCreated10 := base.Add(10 * time.Second)
				tB12 := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, tBCreated10, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				initSess := sessA
				if tc.live == "B" {
					initSess = sessB
				}
				s := newTestServer(t, "mail-r35-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, initSess)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				footerOnly := []string{
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenB := strings.Split(strings.Join([]string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")

				hintVal := ""
				switch tc.hint {
				case "A":
					hintVal = sessA
				case "B":
					hintVal = sessB
				}

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				paintScreen(p, strings.Join(footerOnly, "\n"))
				p.ReplayHistory("")
				revF := p.OutputRevision()

				if tc.live == "unconfirmed" {
					// Advance rev before FD hook resumes so liveSess remains empty.
					entered := make(chan struct{})
					release := make(chan struct{})
					var once sync.Once
					s.agyRecordFDHook = func() {
						once.Do(func() {
							close(entered)
							<-release
						})
					}
					s.observeVisibleAgyAsk(1, p, footerOnly, tF8, revF, hintVal)
					waitHook(t, entered, subName+" unconfirmed fdHook")
					paintScreen(p, strings.Join(screenB, "\n"))
					p.ReplayHistory("")
					close(release)
					waitRecIdle(t, s, 1)
					s.agyRecordFDHook = nil
				} else {
					s.observeVisibleAgyAsk(1, p, footerOnly, tF8, revF, hintVal)
					waitRecIdle(t, s, 1)
				}

				if initSess != sessB {
					if err := os.Rename(filepath.Join(presDir, initSess+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
				}
				paintScreen(p, strings.Join(screenB, "\n"))
				p.ReplayHistory("")
				revB := p.OutputRevision()

				if tc.clearMidB {
					entered := make(chan struct{})
					release := make(chan struct{})
					var once sync.Once
					s.agyRecordBeforeReadHook = func() {
						once.Do(func() {
							close(entered)
							<-release
						})
					}
					s.observeVisibleAgyAsk(1, p, screenB, tB12, revB, sessB)
					waitHook(t, entered, subName+" beforeRead")
					s.noteAgyAskCleared(1)
					close(release)
					waitRecIdle(t, s, 1)
					s.agyRecordBeforeReadHook = nil
				} else {
					s.observeVisibleAgyAsk(1, p, screenB, tB12, revB, sessB)
					waitRecIdle(t, s, 1)
				}

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: leading pure A/A footer wrongly blocked B:33 (created 10) (R35 P2-1)", subName)
					}
					payload := "release-r35-p2-1\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 901}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r35-p2-1\r"), msgID: 902}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: non-pure leading footer leaked B:33 (R35 P2-1): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 2. Product P2-2: queued empty-hint full screen on same (episode, rev,
		//    parsed screen) MUST NOT be narrowed to stale hint=A on rescan;
		//    compares empty->A, A->empty, live B vs switched live C, created 8 vs 11,
		//    and standalone hint=A vs live B (still rejected).
		for _, tc := range []struct {
			name        string
			order       string // "empty_then_A", "A_then_empty", "only_A"
			switchToC   bool
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "empty_then_A_liveB_created8_releases", order: "empty_then_A", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
			{name: "empty_then_A_liveB_created11_blocked", order: "empty_then_A", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "A_then_empty_liveB_created8_releases", order: "A_then_empty", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
			{name: "A_then_empty_liveB_created11_blocked", order: "A_then_empty", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "empty_then_A_live_switches_to_C_blocked", order: "empty_then_A", switchToC: true, stepNum: 33, createdAt: 8 * time.Second, wantRelease: false},
			{name: "standalone_hintA_vs_liveB_rejected", order: "only_A", stepNum: 33, createdAt: 8 * time.Second, wantRelease: false},
		} {
			subName := "p2_2_same_rev_hint_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "ed222222-1111-4aaa-8111-111111111101"
				sessB := "ed222222-2222-4bbb-8222-222222222202"
				sessC := "ed222222-3333-4ccc-8333-333333333303"
				base := time.Now().Add(-25 * time.Second)
				tF10 := base.Add(10 * time.Second)
				tCreated := base.Add(tc.createdAt)
				tB12 := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})
				if tc.switchToC {
					writeServerAgyTranscript(t, home, sessC, []string{
						agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
							{"question": "別の会話C", "options": []string{"Web", "API"}, "is_multi_select": true},
						}),
					})
				}

				s := newTestServer(t, "mail-r35-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				footerOnly := []string{
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenB := strings.Split(strings.Join([]string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")

				paintScreen(p, strings.Join(footerOnly, "\n"))
				p.ReplayHistory("")
				revF := p.OutputRevision()

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordFDHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				// Pause unrecorded episode's 1st footer in FD hook.
				s.observeVisibleAgyAsk(1, p, footerOnly, tF10, revF, "")
				waitHook(t, entered, subName+" fdHook")

				revB := revF + 1
				switch tc.order {
				case "empty_then_A":
					s.observeVisibleAgyAsk(1, p, screenB, tB12, revB, "")
					s.observeVisibleAgyAsk(1, p, screenB, tB12, revB, sessA)
				case "A_then_empty":
					s.observeVisibleAgyAsk(1, p, screenB, tB12, revB, sessA)
					s.observeVisibleAgyAsk(1, p, screenB, tB12, revB, "")
				case "only_A":
					s.observeVisibleAgyAsk(1, p, screenB, tB12, revB, sessA)
				}

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if tc.switchToC {
					if err := os.Rename(filepath.Join(presDir, sessB+".lock"), filepath.Join(presDir, sessC+".lock")); err != nil {
						t.Fatal(err)
					}
				}

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				s.noteAgyAskCleared(1)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordFDHook = nil

				if tc.switchToC {
					if err := os.Rename(filepath.Join(presDir, sessC+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
				}

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: stale hint=A rescan dropped queued empty-hint full B (R35 P2-2)", subName)
					}
					payload := "release-r35-p2-2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 903}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r35-p2-2\r"), msgID: 904}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: expected fail-closed hold (R35 P2-2): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 3. §4 unrecorded-episode footer rescan suppression: after leading footer
		//    completes live FD attribution, rescanning the same (rev, hint) MUST NOT
		//    relaunch the FD worker (0 extra FD calls), while a metadata change
		//    (e.g. empty hint) DOES re-evaluate.
		t.Run("unrecorded_episode_footer_rescan_suppresses_redundant_fd_worker", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "ed333333-1111-4aaa-8111-111111111101"
			s := newTestServer(t, "mail-r35-rescan-suppress")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, _ := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
			defer s.sup.KillAll()

			footerOnly := []string{
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			paintScreen(p, strings.Join(footerOnly, "\n"))
			p.ReplayHistory("")
			revF := p.OutputRevision()
			t0 := time.Now().Add(-5 * time.Second)

			var fdCalls atomic.Int32
			s.agyRecordFDHook = func() { fdCalls.Add(1) }
			defer func() { s.agyRecordFDHook = nil }()

			s.observeVisibleAgyAsk(1, p, footerOnly, t0, revF, sessA)
			waitRecIdle(t, s, 1)
			if got := fdCalls.Load(); got != 1 {
				t.Fatalf("expected 1 initial FD call, got %d", got)
			}
			// Identical rescan on unrecorded episode MUST NOT relaunch FD worker.
			s.observeVisibleAgyAsk(1, p, footerOnly, t0, revF, sessA)
			waitRecIdle(t, s, 1)
			if got := fdCalls.Load(); got != 1 {
				t.Fatalf("unchanged rescan in unrecorded episode relaunched FD worker: calls=%d (R35 Pillar 1-2)", got)
			}
			// Metadata change (empty hint) DOES re-evaluate and sets seenEmptyHint=true.
			s.observeVisibleAgyAsk(1, p, footerOnly, t0, revF, "")
			waitRecIdle(t, s, 1)
			if got := fdCalls.Load(); got != 2 {
				t.Fatalf("metadata-changing rescan should re-run FD check: calls=%d", got)
			}
			st := s.mailAgyState(1)
			st.recMu.Lock()
			seenEmpty := false
			for _, o := range st.episodeObs {
				if o.isFooter && o.rev == revF {
					seenEmpty = o.seenEmptyHint
				}
			}
			st.recMu.Unlock()
			if !seenEmpty {
				t.Fatal("expected seenEmptyHint=true after empty-hint rescan")
			}
		})

		// 4 & 5. Layer-2 P1-1 & Layer-2 P2-1:
		//    Confirmed pure-A footer r3(10) -> B:34 (created 11) commits on r4(12).
		//    - Before clear: late r3(11.5) with empty hint OR conflicting hint C MUST
		//      widen r3 and revoke B:34 using r3's merged earliest timestamp 10 (0 bytes);
		//      consistent hint=A rescan keeps B:34 and releases.
		//    - After clear: consistent hint=A re-registration of confirmed r3(10) MUST
		//      keep B:34 and release (P2-1), while post-clear empty/conflicting hint
		//      at 11.5 MUST still revoke B:34 using merged timestamp 10 (0 bytes).
		for _, afterClear := range []bool{false, true} {
			for _, lateKind := range []string{"consistent_A", "empty_hint", "conflict_C"} {
				clearLbl := "before_clear"
				if afterClear {
					clearLbl = "after_clear"
				}
				subName := fmt.Sprintf("layer2_p1_1_and_p2_1_%s_%s", clearLbl, lateKind)
				t.Run(subName, func(t *testing.T) {
					teststate.Lock(t)
					home, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					t.Setenv("HOME", home)
					sessA := "ed444444-1111-4aaa-8111-111111111101"
					sessB := "ed444444-2222-4bbb-8222-222222222202"
					sessC := "ed444444-3333-4ccc-8333-333333333303"
					base := time.Now().Add(-25 * time.Second)
					tA := base.Add(2 * time.Second)
					tR2 := base.Add(6 * time.Second)
					tR3 := base.Add(10 * time.Second)
					tBCreated := base.Add(11 * time.Second)
					tLate115 := base.Add(11500 * time.Millisecond)
					tR4 := base.Add(12 * time.Second)

					writeServerAgyTranscript(t, home, sessA, []string{
						agyTranscriptAskJSONAt(t, 31, tA, []map[string]any{
							{"question": "別の記録A", "options": []string{"続行", "中止"}, "is_multi_select": false},
						}),
					})
					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, 34, tBCreated, []map[string]any{
							{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
						}),
					})

					s := newTestServer(t, "mail-r35-"+subName)
					s.mailCh = make(chan mailWrite, 4)
					s.mailInFlight = map[int64]bool{}
					s.jobInFlight = map[string]bool{}
					p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
					defer s.sup.KillAll()
					s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

					screenA := strings.Split(strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 会話Aの確認",
						"",
						"> 1. 続行",
						"  2. 中止",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n"), "\n")
					footerOnly := []string{
						"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}
					screenB := strings.Split(strings.Join([]string{
						"────────────────────────────────────────",
						"Question 1/1: 更新対象の確認",
						"",
						"> 1. [ ] Web",
						"  2. [ ] API",
						"",
						"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n"), "\n")

					// r2 unrecorded live A, r3 pure A/A footer at t=10, then r4 commits B:34 at t=12.
					paintScreen(p, strings.Join(screenA, "\n"))
					p.ReplayHistory("")
					s.observeVisibleAgyAsk(1, p, screenA, tR2, p.OutputRevision(), sessA)
					waitRecIdle(t, s, 1)

					paintScreen(p, strings.Join(footerOnly, "\n"))
					p.ReplayHistory("")
					revF := p.OutputRevision()
					s.observeVisibleAgyAsk(1, p, footerOnly, tR3, revF, sessA)
					waitRecIdle(t, s, 1)

					presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
					if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
					paintScreen(p, strings.Join(screenB, "\n"))
					p.ReplayHistory("")
					revB := p.OutputRevision()
					if revB <= revF {
						revB = revF + 1
					}
					s.observeVisibleAgyAsk(1, p, screenB, tR4, revB, sessB)
					waitRecIdle(t, s, 1)

					st := s.mailAgyState(1)
					st.mu.Lock()
					if st.seenActiveKey != sessB+":34" {
						st.mu.Unlock()
						t.Fatalf("%s: precondition failed: expected B:34 commit, got %q", subName, st.seenActiveKey)
					}
					st.mu.Unlock()

					if afterClear {
						s.noteAgyAskCleared(1)
					}

					switch lateKind {
					case "consistent_A":
						s.observeVisibleAgyAsk(1, p, footerOnly, tR3, revF, sessA)
					case "empty_hint":
						s.observeVisibleAgyAsk(1, p, footerOnly, tLate115, revF, "")
					case "conflict_C":
						s.observeVisibleAgyAsk(1, p, footerOnly, tLate115, revF, sessC)
					}
					waitRecIdle(t, s, 1)

					paintScreen(p, idleScreen)
					p.ReplayHistory("")
					if lateKind == "consistent_A" {
						if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
							t.Fatalf("%s: confirmed pure-A footer re-registration wrongly revoked B:34 (R35 Layer-2 P2-1)", subName)
						}
						payload := "release-r35-l2-p2-1\r"
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 905}); !written || werr != nil {
							t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
						}
						waitPromptCondition(t, func() bool {
							b, _ := os.ReadFile(capPath)
							return strings.Contains(string(b), payload)
						})
					} else {
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r35-l2-p1-1\r"), msgID: 906}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
							t.Fatalf("%s: widened footer at 11.5 failed to revoke B:34 using merged t=10 (R35 Layer-2 P1-1): written=%v err=%v", subName, written, werr)
						}
						if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
							t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
						}
					}
				})
			}
		}

		// 6. Layer-2 P1-2: r3(10) -> r4(12) where r4 exits early due to unknown FD
		//    OR transcript read failure -> clear -> retry SAME rev r4(13) MUST still
		//    reject B:34 (created 11, 0 bytes), while genuinely new rev r5 recovers
		//    AND a late intermediate boundary r35 (between r3 and r4) prunes r3!
		for _, failKind := range []string{"unknown_fd", "read_failure"} {
			for _, recoveryMode := range []string{"new_rev_r5", "intermediate_boundary"} {
				subName := fmt.Sprintf("layer2_p1_2_r4_early_exit_%s_%s", failKind, recoveryMode)
				t.Run(subName, func(t *testing.T) {
					teststate.Lock(t)
					home, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					t.Setenv("HOME", home)
					sess := "ed555555-1111-4aaa-8111-111111111101"
					base := time.Now().Add(-25 * time.Second)
					tR3 := base.Add(10 * time.Second)
					tCreated := base.Add(11 * time.Second)
					tR4 := base.Add(12 * time.Second)
					tRetry := base.Add(13 * time.Second)

					writeServerAgyTranscript(t, home, sess, []string{
						agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
							{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
						}),
					})

					s := newTestServer(t, "mail-r35-"+subName)
					s.mailCh = make(chan mailWrite, 4)
					s.mailInFlight = map[int64]bool{}
					s.jobInFlight = map[string]bool{}
					p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
					defer s.sup.KillAll()
					s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

					screenB := strings.Split(strings.Join([]string{
						"────────────────────────────────────────",
						"Question 1/1: 更新対象の確認",
						"",
						"> 1. [ ] Web",
						"  2. [ ] API",
						"",
						"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n"), "\n")
					screenBoundary := strings.Split(strings.Join([]string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 別の単一選択境界",
						"",
						"> 1. 続行",
						"  2. 中止",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n"), "\n")

					// r3 (rev 10, t=10) runs and is rejected by timestamp.
					s.observeVisibleAgyAsk(1, p, screenB, tR3, 10, sess)
					waitRecIdle(t, s, 1)

					presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
					lockPath := filepath.Join(presDir, sess+".lock")
					tmpLock := filepath.Join(home, "tmp-r35-l2-p1-2.lock")
					transcriptPath, okPath := session.AgyTranscriptPath(home, sess)
					if !okPath {
						t.Fatal("failed to resolve transcript path")
					}
					tmpTranscript := filepath.Join(home, "tmp-r35-l2-p1-2.jsonl")

					if failKind == "unknown_fd" {
						if err := os.Rename(lockPath, tmpLock); err != nil {
							t.Fatal(err)
						}
					} else {
						if err := os.Rename(transcriptPath, tmpTranscript); err != nil {
							t.Fatal(err)
						}
					}
					// r4 (rev 12, t=12) exits early due to unknown FD / transcript read failure!
					s.observeVisibleAgyAsk(1, p, screenB, tR4, 12, sess)
					waitRecIdle(t, s, 1)

					// Clear and restore FD/transcript, then retry SAME rev 12 at t=13.
					s.noteAgyAskCleared(1)
					if failKind == "unknown_fd" {
						if err := os.Rename(tmpLock, lockPath); err != nil {
							t.Fatal(err)
						}
					} else {
						if err := os.Rename(tmpTranscript, transcriptPath); err != nil {
							t.Fatal(err)
						}
					}
					s.observeVisibleAgyAsk(1, p, screenB, tRetry, 12, sess)
					waitRecIdle(t, s, 1)

					paintScreen(p, idleScreen)
					p.ReplayHistory("")
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r35-l2-p1-2\r"), msgID: 907}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: post-clear same-rev r4 after %s shed r3(10) and leaked B:34 (R35 Layer-2 P1-2): written=%v err=%v", subName, failKind, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}

					if recoveryMode == "new_rev_r5" {
						// Contrast A: genuinely new rev r5 (rev 15, t=13) recovers after clear!
						s.noteAgyAskCleared(1)
						s.observeVisibleAgyAsk(1, p, screenB, tRetry, 15, sess)
						waitRecIdle(t, s, 1)
					} else {
						// Contrast B: late intermediate boundary rev 11 prunes r3(10) from
						// revFloors[12], so retrying rev 12 releases B:34!
						s.observeVisibleAgyAsk(1, p, screenBoundary, base.Add(10500*time.Millisecond), 11, sess)
						waitRecIdle(t, s, 1)
						s.noteAgyAskCleared(1)
						s.observeVisibleAgyAsk(1, p, screenB, tRetry, 12, sess)
						waitRecIdle(t, s, 1)
					}
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, true); blocked {
						t.Fatalf("%s: recovery (%s) failed to release B:34", subName, recoveryMode)
					}
					payload := "release-r35-l2-p1-2-" + recoveryMode + "\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 908}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				})
			}
		}

		// 7. Layer-2 P2-2: future-side bidirectional boundary pruning:
		//    registration order r6(ambiguous, 14) -> r4(unique Q2, 12) -> r5(incompatible
		//    multi-select, 13) -> clear -> retry r4 releases created=5; without r5 stays blocked.
		for _, withBoundaryR5 := range []bool{true, false} {
			lbl := "with_boundary_r5_releases"
			if !withBoundaryR5 {
				lbl = "without_boundary_r5_blocked"
			}
			subName := "layer2_p2_2_future_boundary_" + lbl
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sess := "ed666666-1111-4aaa-8111-111111111101"
				base := time.Now().Add(-25 * time.Second)
				tCreated := base.Add(5 * time.Second)
				tR4 := base.Add(12 * time.Second)
				tR5 := base.Add(13 * time.Second)
				tR6 := base.Add(14 * time.Second)

				writeServerAgyTranscript(t, home, sess, []string{
					agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						{"question": "最終確認", "options": []string{"送信", "取消"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r35-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenR6Ambiguous := strings.Split(strings.Join([]string{
					"対象の確認",
					"",
					"> 1. v1....",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")
				screenR4UniqueQ2 := strings.Split(strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/3: 更新対象の確認",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")
				screenR5Boundary := strings.Split(strings.Join([]string{
					"────────────────────────────────────────",
					"Question 1/1: 別の複数選択境界",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")

				// Register r6 (ambiguous) -> r4 (unique Q2, rejected due to future r6).
				s.observeVisibleAgyAsk(1, p, screenR6Ambiguous, tR6, 6, sess)
				waitRecIdle(t, s, 1)
				s.observeVisibleAgyAsk(1, p, screenR4UniqueQ2, tR4, 4, sess)
				waitRecIdle(t, s, 1)

				st := s.mailAgyState(1)
				st.mu.Lock()
				if st.seenActiveKey != "" {
					st.mu.Unlock()
					t.Fatalf("%s: precondition failed: r4 before boundary r5 must be rejected, got %q", subName, st.seenActiveKey)
				}
				st.mu.Unlock()

				if withBoundaryR5 {
					s.observeVisibleAgyAsk(1, p, screenR5Boundary, tR5, 5, sess)
					waitRecIdle(t, s, 1)
				}

				s.noteAgyAskCleared(1)
				s.observeVisibleAgyAsk(1, p, screenR4UniqueQ2, tR4, 4, sess)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if withBoundaryR5 {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, true); blocked {
						t.Fatalf("%s: future-side boundary r5 failed to prune r6 from revFloors[4] (R35 Layer-2 P2-2)", subName)
					}
					payload := "release-r35-l2-p2-2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 909}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r35-l2-p2-2\r"), msgID: 910}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: without boundary r5, r4 must stay blocked (R35 Layer-2 P2-2): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 8. Layer-2 P1-3: r4(12, "v1...") in flight -> r5(13, "v1.2に更新", hint=A)
		//    strengthens the SAME questionID -> late r3(10, "v1.9に更新") splits
		//    st.pending to a NEW questionID during mergePendingObservation:
		//    - without a boundary between r3 and r4, r3 MUST still be applied to
		//      in-flight r4 so B:34 (created 11, "v1.2に更新") is rejected (0 bytes);
		//    - with a true boundary r35 between r3 and r4, r4 MUST NOT be polluted
		//      and releases cleanly!
		for _, withBoundaryBetween := range []bool{false, true} {
			lbl := "no_boundary_blocks_r4"
			if withBoundaryBetween {
				lbl = "true_boundary_releases_r4"
			}
			subName := "layer2_p1_3_split_qid_" + lbl
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "ed777777-1111-4aaa-8111-111111111101"
				sessB := "ed777777-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tR3 := base.Add(10 * time.Second)
				tCreated := base.Add(11 * time.Second)
				tR4 := base.Add(12 * time.Second)
				tR5 := base.Add(13 * time.Second)

				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r35-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenR4 := strings.Split(strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. v1...",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")
				screenR5 := strings.Split(strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")
				screenR3 := strings.Split(strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. v1.9に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")
				screenBoundary := strings.Split(strings.Join([]string{
					"────────────────────────────────────────",
					"Question 1/1: 真の境界複数選択",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")

				if withBoundaryBetween {
					// Record boundary rev 11 BEFORE r4 (rev 12) so rev 10 (r3) is separated from rev 12 (r4).
					s.observeVisibleAgyAsk(1, p, screenBoundary, base.Add(11500*time.Millisecond), 11, sessB)
					waitRecIdle(t, s, 1)
				}

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordBeforeReadHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, screenR4, tR4, 12, sessB)
				waitHook(t, entered, subName+" beforeRead")

				// Register compatible stronger r5 (rev 13, hint=A) -> SAME questionID!
				s.observeVisibleAgyAsk(1, p, screenR5, tR5, 13, sessA)
				st := s.mailAgyState(1)
				st.recMu.Lock()
				if st.pending.questionID != st.recActiveQuestionID {
					st.recMu.Unlock()
					close(release)
					t.Fatalf("%s: precondition failed: r5 should stay on same questionID as r4", subName)
				}
				st.recMu.Unlock()

				// Late r3 (rev 10, t=10, "v1.9に更新") splits st.pending to a NEW questionID!
				s.observeVisibleAgyAsk(1, p, screenR3, tR3, 10, sessB)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordBeforeReadHook = nil

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if withBoundaryBetween {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: true boundary rev 11 between r3 and r4 should allow r4 to release (R35 Layer-2 P1-3)", subName)
					}
					payload := "release-r35-l2-p1-3\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 911}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r35-l2-p1-3\r"), msgID: 912}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: late r3 splitting questionID failed to reach in-flight r4 and leaked B:34 (R35 Layer-2 P1-3): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 9. Layer-2 P2-3: r4 (Q2 "v1.2に更新", mismatches transcript) paused in
		//    beforeRead -> r5 (Q1 "v1.2に更新", matches transcript) queued -> late r3
		//    (headerless ambiguous "v1....", compatible with BOTH r4 and r5) arrives:
		//    r3 is rejected from merging into r5 by boundary r4, so r3 MUST NOT
		//    overwrite the queued r5 slot; after r4 fails, r5 runs and releases!
		t.Run("layer2_p2_3_boundary_ignored_r3_preserves_queued_r5", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "ed888888-1111-4aaa-8111-111111111101"
			base := time.Now().Add(-25 * time.Second)
			tCreated := base.Add(6 * time.Second)
			tR3 := base.Add(10 * time.Second)
			tR4 := base.Add(12 * time.Second)
			tR5 := base.Add(14 * time.Second)

			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					{"question": "更新対象の確認", "options": []string{"v1.9に更新", "保留"}, "is_multi_select": false},
					{"question": "最終確認", "options": []string{"送信", "取消"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r35-layer2-p2-3")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenR4Q2Mismatch := strings.Split(strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 2/3: 更新対象の確認",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"), "\n")
			screenR5Q1Match := strings.Split(strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/3: 更新対象の確認",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"), "\n")
			screenR3Ambiguous := strings.Split(strings.Join([]string{
				"対象の確認",
				"",
				"> 1. v1....",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"), "\n")

			entered := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			s.agyRecordBeforeReadHook = func() {
				once.Do(func() {
					close(entered)
					<-release
				})
			}
			// Pause mismatched Q2 r4 in beforeRead.
			s.observeVisibleAgyAsk(1, p, screenR4Q2Mismatch, tR4, 4, sess)
			waitHook(t, entered, "p2_3 beforeRead")

			// Queue matching Q1 r5 (incompatible with r4 due to Question 1/3 vs 2/3).
			s.observeVisibleAgyAsk(1, p, screenR5Q1Match, tR5, 5, sess)

			// Late ambiguous r3 is compatible with BOTH r4 and r5, yet separated from r5 by r4!
			s.observeVisibleAgyAsk(1, p, screenR3Ambiguous, tR3, 3, sess)
			close(release)
			waitRecIdle(t, s, 1)
			s.agyRecordBeforeReadHook = nil

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, true); blocked {
				t.Fatal("boundary-ignored older r3 overwrote queued r5 and blocked valid Q1 release (R35 Layer-2 P2-3)")
			}
			payload := "release-r35-l2-p2-3\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 913}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed (R35 Layer-2 P2-3): written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})
	})

	// (3h-7) R36 final hint-set preservation (Product P2-1) and unified
	// revFloor / questionState / recordedBasis boundary & inheritance (Layer-2 7 cases).
	t.Run("r36_final_hint_set_and_revfloor_unification", func(t *testing.T) {
		waitHook := func(t *testing.T, ch <-chan struct{}, label string) {
			t.Helper()
			select {
			case <-ch:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for hook: %s", label)
			}
		}

		// 1. Product P2-1: same (episode, rev, parsed screen) hint set preserves
		//    independent non-empty hints (B->A, A->B, empty->A) without allowing
		//    unrelated identical-wording session C (or standalone A vs live B).
		for _, tc := range []struct {
			name        string
			order       string // "B_then_A", "A_then_B", "empty_then_A", "only_A"
			liveTarget  string // "B" or "C" (identical wording transcript on C)
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "B_then_A_liveB_created8_releases", order: "B_then_A", liveTarget: "B", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
			{name: "B_then_A_liveB_created11_blocked", order: "B_then_A", liveTarget: "B", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "A_then_B_liveB_created8_releases", order: "A_then_B", liveTarget: "B", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
			{name: "A_then_B_liveB_created11_blocked", order: "A_then_B", liveTarget: "B", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "empty_then_A_liveB_created8_releases", order: "empty_then_A", liveTarget: "B", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
			{name: "B_then_A_identical_liveC_created8_blocked", order: "B_then_A", liveTarget: "C", stepNum: 33, createdAt: 8 * time.Second, wantRelease: false},
			{name: "A_then_B_identical_liveC_created8_blocked", order: "A_then_B", liveTarget: "C", stepNum: 33, createdAt: 8 * time.Second, wantRelease: false},
			{name: "only_A_identical_liveC_created8_blocked", order: "only_A", liveTarget: "C", stepNum: 33, createdAt: 8 * time.Second, wantRelease: false},
			{name: "only_A_liveB_created8_blocked", order: "only_A", liveTarget: "B", stepNum: 33, createdAt: 8 * time.Second, wantRelease: false},
		} {
			subName := "p2_1_hint_set_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "ee111111-1111-4aaa-8111-111111111101"
				sessB := "ee111111-2222-4bbb-8222-222222222202"
				sessC := "ee111111-3333-4ccc-8333-333333333303"
				base := time.Now().Add(-25 * time.Second)
				tF10 := base.Add(10 * time.Second)
				tCreated := base.Add(tc.createdAt)
				tFull1 := base.Add(12 * time.Second)
				tFull2 := base.Add(12100 * time.Millisecond)

				liveSess := sessB
				if tc.liveTarget == "C" {
					liveSess = sessC
				}
				// Write IDENTICAL wording/options to liveSess (even when liveSess == C)
				// so C's rejection proves hint-set isolation rather than wording mismatch.
				writeServerAgyTranscript(t, home, liveSess, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r36-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, liveSess)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				footerOnly := []string{
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenB := strings.Split(strings.Join([]string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")

				paintScreen(p, strings.Join(footerOnly, "\n"))
				p.ReplayHistory("")
				revF := p.OutputRevision()

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordFDHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, footerOnly, tF10, revF, "")
				waitHook(t, entered, subName+" fdHook")

				revFull := revF + 1
				switch tc.order {
				case "B_then_A":
					s.observeVisibleAgyAsk(1, p, screenB, tFull1, revFull, sessB)
					s.observeVisibleAgyAsk(1, p, screenB, tFull2, revFull, sessA)
				case "A_then_B":
					s.observeVisibleAgyAsk(1, p, screenB, tFull1, revFull, sessA)
					s.observeVisibleAgyAsk(1, p, screenB, tFull2, revFull, sessB)
				case "empty_then_A":
					s.observeVisibleAgyAsk(1, p, screenB, tFull1, revFull, "")
					s.observeVisibleAgyAsk(1, p, screenB, tFull2, revFull, sessA)
				case "only_A":
					s.observeVisibleAgyAsk(1, p, screenB, tFull1, revFull, sessA)
				}

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				s.noteAgyAskCleared(1)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordFDHook = nil

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, liveSess, true); blocked {
						t.Fatalf("%s: expected release for live=%s (R36 Product P2-1)", subName, tc.liveTarget)
					}
					payload := "release-r36-p2-1\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 920}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r36-p2-1\r"), msgID: 921}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: expected hold for live=%s (R36 Product P2-1): written=%v err=%v", subName, tc.liveTarget, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 2. Layer-2 P1-1: r4(12) paused before FD -> clear -> late r3(10) (visual OR
		//    footer) arrives -> r4 exits on unknown FD / read failure -> restored r4(13)
		//    MUST remain blocked (0 bytes), while genuinely new rev r5 recovers!
		for _, r3Kind := range []string{"visual", "footer"} {
			for _, failKind := range []string{"unknown_fd", "read_failure"} {
				subName := fmt.Sprintf("layer2_p1_1_post_clear_late_r3_%s_%s", r3Kind, failKind)
				t.Run(subName, func(t *testing.T) {
					teststate.Lock(t)
					home, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					t.Setenv("HOME", home)
					sess := "ee222222-1111-4aaa-8111-111111111101"
					base := time.Now().Add(-25 * time.Second)
					tR3 := base.Add(10 * time.Second)
					tCreated := base.Add(11 * time.Second)
					tR4 := base.Add(12 * time.Second)
					tRetry := base.Add(13 * time.Second)

					writeServerAgyTranscript(t, home, sess, []string{
						agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
							{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
						}),
					})

					s := newTestServer(t, "mail-r36-"+subName)
					s.mailCh = make(chan mailWrite, 4)
					s.mailInFlight = map[int64]bool{}
					s.jobInFlight = map[string]bool{}
					p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
					defer s.sup.KillAll()
					s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

					footerOnly := []string{
						"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}
					screenB := strings.Split(strings.Join([]string{
						"────────────────────────────────────────",
						"Question 1/1: 更新対象の確認",
						"",
						"> 1. [ ] Web",
						"  2. [ ] API",
						"",
						"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}, "\n"), "\n")

					entered := make(chan struct{})
					release := make(chan struct{})
					var once sync.Once
					if failKind == "unknown_fd" {
						s.agyRecordFDHook = func() {
							once.Do(func() {
								close(entered)
								<-release
							})
						}
					} else {
						s.agyRecordBeforeReadHook = func() {
							once.Do(func() {
								close(entered)
								<-release
							})
						}
					}

					// Start r4(12) and pause before FD / before transcript read.
					s.observeVisibleAgyAsk(1, p, screenB, tR4, 4, sess)
					waitHook(t, entered, subName+" pause")

					// Clear BEFORE r3 arrives, then deliver late r3(10).
					s.noteAgyAskCleared(1)
					if r3Kind == "visual" {
						s.observeVisibleAgyAsk(1, p, screenB, tR3, 3, sess)
					} else {
						s.observeVisibleAgyAsk(1, p, footerOnly, tR3, 3, sess)
					}

					// Force r4 to exit early on unknown FD or transcript read failure.
					presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
					lockPath := filepath.Join(presDir, sess+".lock")
					tmpLock := filepath.Join(home, "tmp-r36-l2-p1-1.lock")
					transcriptPath, okPath := session.AgyTranscriptPath(home, sess)
					if !okPath {
						t.Fatal("failed to resolve transcript path")
					}
					tmpTranscript := filepath.Join(home, "tmp-r36-l2-p1-1.jsonl")
					if failKind == "unknown_fd" {
						if err := os.Rename(lockPath, tmpLock); err != nil {
							t.Fatal(err)
						}
					} else {
						if err := os.Rename(transcriptPath, tmpTranscript); err != nil {
							t.Fatal(err)
						}
					}
					close(release)
					waitRecIdle(t, s, 1)
					s.agyRecordFDHook = nil
					s.agyRecordBeforeReadHook = nil

					// Restore FD/transcript and retry SAME rev r4(13): MUST stay blocked!
					if failKind == "unknown_fd" {
						if err := os.Rename(tmpLock, lockPath); err != nil {
							t.Fatal(err)
						}
					} else {
						if err := os.Rename(tmpTranscript, transcriptPath); err != nil {
							t.Fatal(err)
						}
					}
					s.observeVisibleAgyAsk(1, p, screenB, tRetry, 4, sess)
					waitRecIdle(t, s, 1)

					paintScreen(p, idleScreen)
					p.ReplayHistory("")
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r36-l2-p1-1\r"), msgID: 922}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: post-clear late r3 was lost on %s and leaked B:34 (R36 Layer-2 P1-1): written=%v err=%v", subName, failKind, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}

					// Contrast: genuinely new rev r5(13) after clear recovers cleanly.
					s.noteAgyAskCleared(1)
					s.observeVisibleAgyAsk(1, p, screenB, tRetry, 5, sess)
					waitRecIdle(t, s, 1)
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, true); blocked {
						t.Fatalf("%s: genuinely new rev r5 failed to recover", subName)
					}
					payload := "release-r36-l2-p1-1\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 923}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				})
			}
		}

		// 3. Layer-2 P1-2 & P2-1: r3(10, A/A) -> r4(12) FD failure -> clear ->
		//    r4(13) retry commits B:34 (created 11):
		//    - late r3(11.5) empty / conflict C MUST revoke B:34 via carried t=10 (0 bytes);
		//    - consistent pure-A r3(10, A) re-registration MUST keep B:34 and release!
		for _, lateKind := range []string{"empty_hint", "conflict_C", "consistent_A"} {
			subName := "layer2_p1_2_and_p2_1_retry_footer_" + lateKind
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "ee333333-1111-4aaa-8111-111111111101"
				sessB := "ee333333-2222-4bbb-8222-222222222202"
				sessC := "ee333333-3333-4ccc-8333-333333333303"
				base := time.Now().Add(-25 * time.Second)
				tR3 := base.Add(10 * time.Second)
				tCreated := base.Add(11 * time.Second)
				tLate115 := base.Add(11500 * time.Millisecond)
				tR4 := base.Add(12 * time.Second)
				tRetry := base.Add(13 * time.Second)

				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r36-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				footerOnly := []string{
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenB := strings.Split(strings.Join([]string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")

				// Confirm pure A/A footer on r3(10).
				paintScreen(p, strings.Join(footerOnly, "\n"))
				p.ReplayHistory("")
				revF := p.OutputRevision()
				s.observeVisibleAgyAsk(1, p, footerOnly, tR3, revF, sessA)
				waitRecIdle(t, s, 1)

				// Hide presence FD so r4(12) fails on first attempt, then clear.
				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				lockA := filepath.Join(presDir, sessA+".lock")
				lockB := filepath.Join(presDir, sessB+".lock")
				tmpLock := filepath.Join(home, "tmp-r36-l2-p1-2.lock")
				if err := os.Rename(lockA, tmpLock); err != nil {
					t.Fatal(err)
				}
				revB := revF + 1
				s.observeVisibleAgyAsk(1, p, screenB, tR4, revB, sessB)
				waitRecIdle(t, s, 1)
				s.noteAgyAskCleared(1)

				// Restore as live B and retry r4(13) -> commits B:34!
				if err := os.Rename(tmpLock, lockB); err != nil {
					t.Fatal(err)
				}
				s.observeVisibleAgyAsk(1, p, screenB, tRetry, revB, sessB)
				waitRecIdle(t, s, 1)

				st := s.mailAgyState(1)
				st.mu.Lock()
				if st.seenActiveKey != sessB+":34" {
					st.mu.Unlock()
					t.Fatalf("%s: precondition failed: retry r4(13) must commit B:34, got %q", subName, st.seenActiveKey)
				}
				st.mu.Unlock()

				switch lateKind {
				case "empty_hint":
					s.observeVisibleAgyAsk(1, p, footerOnly, tLate115, revF, "")
				case "conflict_C":
					s.observeVisibleAgyAsk(1, p, footerOnly, tLate115, revF, sessC)
				case "consistent_A":
					s.observeVisibleAgyAsk(1, p, footerOnly, tR3, revF, sessA)
				}
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if lateKind == "consistent_A" {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: consistent pure-A re-registration after retry wrongly revoked B:34 (R36 Layer-2 P2-1)", subName)
					}
					payload := "release-r36-l2-p2-1\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 924}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r36-l2-p1-2\r"), msgID: 925}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: widened footer at 11.5 after retry failed to revoke B:34 via t=10 (R36 Layer-2 P1-2): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 4. Layer-2 P1-3: r3(11.5)+r4(12) with FD unknown -> clear -> r4(13) retry
		//    commits B:34 (created 11) -> late r3(10, stale hint=A) MUST revoke B:34
		//    because visual sourceRev r3 was carried into recRecordedBasis.inheritedRevs!
		t.Run("layer2_p1_3_retry_carries_visual_inherited_rev_for_stale_hintA_revocation", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "ee444444-1111-4aaa-8111-111111111101"
			sessB := "ee444444-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-25 * time.Second)
			tR3Late := base.Add(10 * time.Second)
			tCreated := base.Add(11 * time.Second)
			tR3First := base.Add(11500 * time.Millisecond)
			tR4 := base.Add(12 * time.Second)
			tRetry := base.Add(13 * time.Second)

			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
				}),
			})

			s := newTestServer(t, "mail-r36-layer2-p1-3")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenB := strings.Split(strings.Join([]string{
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. [ ] Web",
				"  2. [ ] API",
				"",
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"), "\n")

			// Hide FD so both r3(11.5) and r4(12) remain uncommitted, then clear.
			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			lockPath := filepath.Join(presDir, sessB+".lock")
			tmpLock := filepath.Join(home, "tmp-r36-l2-p1-3.lock")
			if err := os.Rename(lockPath, tmpLock); err != nil {
				t.Fatal(err)
			}
			s.observeVisibleAgyAsk(1, p, screenB, tR3First, 3, sessB)
			s.observeVisibleAgyAsk(1, p, screenB, tR4, 4, sessB)
			waitRecIdle(t, s, 1)
			s.noteAgyAskCleared(1)

			// Restore live B and retry r4(13) -> commits B:34 while verifying r3's 11.5.
			if err := os.Rename(tmpLock, lockPath); err != nil {
				t.Fatal(err)
			}
			s.observeVisibleAgyAsk(1, p, screenB, tRetry, 4, sessB)
			waitRecIdle(t, s, 1)
			st := s.mailAgyState(1)
			st.mu.Lock()
			if st.seenActiveKey != sessB+":34" {
				st.mu.Unlock()
				t.Fatalf("precondition failed: retry r4(13) must commit B:34, got %q", st.seenActiveKey)
			}
			st.mu.Unlock()

			// Late r3(10, stale hint=A) arrives -> MUST revoke B:34 via inheritedRevs!
			s.observeVisibleAgyAsk(1, p, screenB, tR3Late, 3, sessA)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r36-l2-p1-3\r"), msgID: 926}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
				t.Fatalf("late r3(10, hint=A) failed to revoke retried B:34 (R36 Layer-2 P1-3): written=%v err=%v", written, werr)
			}
			if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("leaked PTY bytes: %q err=%v", b, err)
			}
		})

		// 5. Layer-2 P2-2: confirmed pure-A footer r3(10, A/A) -> r4(12) paused in
		//    beforeRead -> clear -> late r3(10, A) arrives -> r4 resumes & commits
		//    B:34 (created 11) -> r3(10.1, A) re-registered MUST NOT revoke B:34;
		//    contrast with late empty hint on r3 revoking B:34 (0 bytes).
		for _, secondLateEmpty := range []bool{false, true} {
			lbl := "consistent_A_keeps"
			if secondLateEmpty {
				lbl = "empty_hint_revokes"
			}
			subName := "layer2_p2_2_in_flight_pure_A_footer_" + lbl
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "ee555555-1111-4aaa-8111-111111111101"
				sessB := "ee555555-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tR3 := base.Add(10 * time.Second)
				tR3Again := base.Add(10100 * time.Millisecond)
				tCreated := base.Add(11 * time.Second)
				tR4 := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r36-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				footerOnly := []string{
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenB := strings.Split(strings.Join([]string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")

				paintScreen(p, strings.Join(footerOnly, "\n"))
				p.ReplayHistory("")
				revF := p.OutputRevision()
				s.observeVisibleAgyAsk(1, p, footerOnly, tR3, revF, sessA)
				waitRecIdle(t, s, 1)

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordBeforeReadHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				revB := revF + 1
				s.observeVisibleAgyAsk(1, p, screenB, tR4, revB, sessB)
				waitHook(t, entered, subName+" beforeRead")

				// Clear, deliver late consistent A footer during in-flight r4, then resume r4.
				s.noteAgyAskCleared(1)
				s.observeVisibleAgyAsk(1, p, footerOnly, tR3, revF, sessA)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordBeforeReadHook = nil

				st := s.mailAgyState(1)
				st.mu.Lock()
				if st.seenActiveKey != sessB+":34" {
					st.mu.Unlock()
					t.Fatalf("%s: precondition failed: r4 must commit B:34, got %q", subName, st.seenActiveKey)
				}
				st.mu.Unlock()

				// Second late r3 after commit: consistent A keeps B:34, empty hint revokes!
				secondHint := sessA
				if secondLateEmpty {
					secondHint = ""
				}
				s.observeVisibleAgyAsk(1, p, footerOnly, tR3Again, revF, secondHint)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if !secondLateEmpty {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: pure-A footer late arrival during in-flight polluted inheritedRevs and revoked B:34 (R36 Layer-2 P2-2)", subName)
					}
					payload := "release-r36-l2-p2-2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 927}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r36-l2-p2-2\r"), msgID: 928}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: empty-hint late footer failed to revoke B:34 (R36 Layer-2 P2-2): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 6. Layer-2 P2-3: r6(ambiguous, 14) -> r4(unique Q2, 12) paused in beforeRead ->
		//    r5(incompatible multi-select, 13) -> clear -> r4 resumes & rejects ->
		//    re-registering r4 MUST release created=5 (pruned r6 MUST NOT return via
		//    old worker's recordRevFloorRejectionLocked); without r5 stays blocked!
		for _, withBoundaryR5 := range []bool{true, false} {
			lbl := "with_r5_releases"
			if !withBoundaryR5 {
				lbl = "without_r5_blocked"
			}
			subName := "layer2_p2_3_in_flight_r4_boundary_r5_clear_" + lbl
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sess := "ee666666-1111-4aaa-8111-111111111101"
				base := time.Now().Add(-25 * time.Second)
				tCreated := base.Add(5 * time.Second)
				tR4 := base.Add(12 * time.Second)
				tR5 := base.Add(13 * time.Second)
				tR6 := base.Add(14 * time.Second)

				writeServerAgyTranscript(t, home, sess, []string{
					agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						{"question": "最終確認", "options": []string{"送信", "取消"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r36-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenR6Ambiguous := strings.Split(strings.Join([]string{
					"対象の確認",
					"",
					"> 1. v1....",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")
				screenR4UniqueQ2 := strings.Split(strings.Join([]string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/3: 更新対象の確認",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")
				screenR5Boundary := strings.Split(strings.Join([]string{
					"────────────────────────────────────────",
					"Question 1/1: 別の複数選択境界",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}, "\n"), "\n")

				s.observeVisibleAgyAsk(1, p, screenR6Ambiguous, tR6, 6, sess)
				waitRecIdle(t, s, 1)

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordBeforeReadHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, screenR4UniqueQ2, tR4, 4, sess)
				waitHook(t, entered, subName+" beforeRead")

				if withBoundaryR5 {
					s.observeVisibleAgyAsk(1, p, screenR5Boundary, tR5, 5, sess)
				}
				s.noteAgyAskCleared(1)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordBeforeReadHook = nil

				// Retry r4 after old worker finished rejecting post-clear.
				s.observeVisibleAgyAsk(1, p, screenR4UniqueQ2, tR4, 4, sess)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if withBoundaryR5 {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, true); blocked {
						t.Fatalf("%s: post-clear old worker re-added pruned r6 onto revFloors[4] (R36 Layer-2 P2-3)", subName)
					}
					payload := "release-r36-l2-p2-3\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 929}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r36-l2-p2-3\r"), msgID: 930}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: without boundary r5, r4 must stay blocked (R36 Layer-2 P2-3): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 7. Layer-2 P2-4: rev 10 r3(10) -> rev 12 r4(12) -> rev 11 boundary(10.5) ->
		//    clear -> rev 12(13) commits B:34 (created 11) -> late rev 10 r3(10.1, hint=B)
		//    MUST NOT falsely revoke B:34 because revFloors[12].boundaryBeforeRev=11
		//    carried into recRecordedBasis.boundaryBeforeRev!
		t.Run("layer2_p2_4_persisted_boundary_prevents_pre_boundary_r3_false_revocation", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "ee777777-1111-4aaa-8111-111111111101"
			base := time.Now().Add(-25 * time.Second)
			tR3 := base.Add(10 * time.Second)
			tR3Late := base.Add(10100 * time.Millisecond)
			tBoundary := base.Add(10500 * time.Millisecond)
			tCreated := base.Add(11 * time.Second)
			tR4 := base.Add(12 * time.Second)
			tRetry := base.Add(13 * time.Second)

			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
				}),
			})

			s := newTestServer(t, "mail-r36-layer2-p2-4")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenB := strings.Split(strings.Join([]string{
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. [ ] Web",
				"  2. [ ] API",
				"",
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"), "\n")
			screenBoundary := strings.Split(strings.Join([]string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 別の単一選択境界",
				"",
				"> 1. 続行",
				"  2. 中止",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}, "\n"), "\n")

			// rev 10 r3(10) -> rev 12 r4(12) -> rev 11 incompatible boundary(10.5) -> clear.
			s.observeVisibleAgyAsk(1, p, screenB, tR3, 10, sess)
			s.observeVisibleAgyAsk(1, p, screenB, tR4, 12, sess)
			waitRecIdle(t, s, 1)
			s.observeVisibleAgyAsk(1, p, screenBoundary, tBoundary, 11, sess)
			waitRecIdle(t, s, 1)
			s.noteAgyAskCleared(1)

			// Retry rev 12(13) -> commits B:34 (created 11) with persisted boundaryBeforeRev=11.
			s.observeVisibleAgyAsk(1, p, screenB, tRetry, 12, sess)
			waitRecIdle(t, s, 1)

			st := s.mailAgyState(1)
			st.mu.Lock()
			if st.seenActiveKey != sess+":34" {
				st.mu.Unlock()
				t.Fatalf("precondition failed: recovered rev 12 must commit B:34, got %q", st.seenActiveKey)
			}
			st.mu.Unlock()

			// Late pre-boundary rev 10 r3(10.1, hint=B) arrives -> MUST NOT falsely revoke!
			s.observeVisibleAgyAsk(1, p, screenB, tR3Late, 10, sess)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, true); blocked {
				t.Fatal("pre-boundary rev 10 falsely revoked recovered rev 12 B:34 (R36 Layer-2 P2-4)")
			}
			payload := "release-r36-l2-p2-4\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 931}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed (R36 Layer-2 P2-4): written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})
	})

	// (3h-8) R37 structural closure: bounded FIFO recPendingQueue (Product P2-1 &
	// Layer-2 P2-4) + revFloors single-source-of-truth unification (Layer-2 P1-1..3, P2-1..3).
	t.Run("r37_queue_and_revfloor_ssot_closure", func(t *testing.T) {
		waitHook := func(t *testing.T, ch <-chan struct{}, label string) {
			t.Helper()
			select {
			case <-ch:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for hook: %s", label)
			}
		}

		// 1. Product P2-1: while leading footer(10) is in-flight, complete screen
		//    r4(B) -> r5(A, trailing status row updated) queues independently:
		//    - live B, created 8 -> releases (both B->A and A->B);
		//    - live B, created 11 -> holds (0 bytes);
		//    - unrelated identical-wording live C, created 8 -> holds (0 bytes);
		//    - distinct question on r5 (r4 old Q hint B -> r5 new Q hint A):
		//      r4's hint B MUST NOT leak onto r5!
		for _, tc := range []struct {
			name        string
			order       string // "B_then_A", "A_then_B", "diff_question_r4OldB_r5NewA"
			liveTarget  string // "B" or "C"
			stepNum     int
			createdAt   time.Duration
			transcriptQ string
			wantRelease bool
		}{
			{name: "r4B_then_r5A_status_liveB_created8_releases", order: "B_then_A", liveTarget: "B", stepNum: 33, createdAt: 8 * time.Second, transcriptQ: "更新対象の確認", wantRelease: true},
			{name: "r4A_then_r5B_status_liveB_created8_releases", order: "A_then_B", liveTarget: "B", stepNum: 33, createdAt: 8 * time.Second, transcriptQ: "更新対象の確認", wantRelease: true},
			{name: "r4B_then_r5A_status_liveB_created11_blocked", order: "B_then_A", liveTarget: "B", stepNum: 34, createdAt: 11 * time.Second, transcriptQ: "更新対象の確認", wantRelease: false},
			{name: "r4B_then_r5A_status_identical_liveC_created8_blocked", order: "B_then_A", liveTarget: "C", stepNum: 33, createdAt: 8 * time.Second, transcriptQ: "更新対象の確認", wantRelease: false},
			{name: "diff_question_r4OldB_r5NewA_liveB_newQ_no_hint_leak_blocked", order: "diff_question_r4OldB_r5NewA", liveTarget: "B", stepNum: 33, createdAt: 8 * time.Second, transcriptQ: "新しい確認設問", wantRelease: false},
			{name: "diff_question_r4OldB_r5NewA_liveB_oldQ_releases", order: "diff_question_r4OldB_r5NewA", liveTarget: "B", stepNum: 33, createdAt: 8 * time.Second, transcriptQ: "更新対象の確認", wantRelease: true},
		} {
			subName := "product_p2_1_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "ef111111-1111-4aaa-8111-111111111101"
				sessB := "ef111111-2222-4bbb-8222-222222222202"
				sessC := "ef111111-3333-4ccc-8333-333333333303"
				base := time.Now().Add(-25 * time.Second)
				tF10 := base.Add(10 * time.Second)
				tCreated := base.Add(tc.createdAt)
				tFull1 := base.Add(12 * time.Second)
				tFull2 := base.Add(12100 * time.Millisecond)

				liveSess := sessB
				if tc.liveTarget == "C" {
					liveSess = sessC
				}
				writeServerAgyTranscript(t, home, liveSess, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tCreated, []map[string]any{
						{"question": tc.transcriptQ, "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r37-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, liveSess)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				footerOnly := []string{
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenR4 := []string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenR5SameQStatus := []string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel · 2 tasks               auto · Gemini Neon · high",
				}
				screenR5NewQ := []string{
					"────────────────────────────────────────",
					"Question 1/1: 新しい確認設問",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				paintScreen(p, strings.Join(footerOnly, "\n"))
				p.ReplayHistory("")
				revF := p.OutputRevision()

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordFDHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, footerOnly, tF10, revF, "")
				waitHook(t, entered, subName+" fdHook")

				rev4 := revF + 1
				rev5 := revF + 2
				switch tc.order {
				case "B_then_A":
					s.observeVisibleAgyAsk(1, p, screenR4, tFull1, rev4, sessB)
					s.observeVisibleAgyAsk(1, p, screenR5SameQStatus, tFull2, rev5, sessA)
				case "A_then_B":
					s.observeVisibleAgyAsk(1, p, screenR4, tFull1, rev4, sessA)
					s.observeVisibleAgyAsk(1, p, screenR5SameQStatus, tFull2, rev5, sessB)
				case "diff_question_r4OldB_r5NewA":
					s.observeVisibleAgyAsk(1, p, screenR4, tFull1, rev4, sessB)
					s.observeVisibleAgyAsk(1, p, screenR5NewQ, tFull2, rev5, sessA)
				}

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				s.noteAgyAskCleared(1)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordFDHook = nil

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, liveSess, true); blocked {
						t.Fatalf("%s: expected release for live=%s (R37 Product P2-1)", subName, tc.liveTarget)
					}
					payload := "release-r37-p2-1\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 940}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r37-p2-1\r"), msgID: 941}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: expected hold (R37 Product P2-1): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 2. Layer-2 P1-1 & P2-1: r3(10, A/A) confirmed -> r4(12) FD unknown ->
		//    clear -> live B restored -> r4(13) paused in beforeRead -> late r3
		//    arrives (with AND without intervening re-clear):
		//    - r3(11.5, empty / hint C) MUST synthesize with old t=10 and reject created=11 (0 bytes);
		//    - r3(10, pure A) MUST inherit liveSess=A from revFloors[r3].footerObs and release created=11!
		for _, reClear := range []bool{false, true} {
			for _, lateKind := range []string{"empty_hint", "conflict_C", "pure_A"} {
				clearLbl := "no_reclear"
				if reClear {
					clearLbl = "with_reclear"
				}
				subName := fmt.Sprintf("layer2_p1_1_and_p2_1_in_flight_retry_%s_%s", clearLbl, lateKind)
				t.Run(subName, func(t *testing.T) {
					teststate.Lock(t)
					home, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					t.Setenv("HOME", home)
					sessA := "ef222222-1111-4aaa-8111-111111111101"
					sessB := "ef222222-2222-4bbb-8222-222222222202"
					sessC := "ef222222-3333-4ccc-8333-333333333303"
					base := time.Now().Add(-25 * time.Second)
					tR3 := base.Add(10 * time.Second)
					tCreated := base.Add(11 * time.Second)
					tLate115 := base.Add(11500 * time.Millisecond)
					tR4 := base.Add(12 * time.Second)
					tRetry := base.Add(13 * time.Second)

					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
							{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
						}),
					})

					s := newTestServer(t, "mail-r37-"+subName)
					s.mailCh = make(chan mailWrite, 4)
					s.mailInFlight = map[int64]bool{}
					s.jobInFlight = map[string]bool{}
					p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
					defer s.sup.KillAll()
					s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

					footerOnly := []string{
						"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}
					screenB := []string{
						"────────────────────────────────────────",
						"Question 1/1: 更新対象の確認",
						"",
						"> 1. [ ] Web",
						"  2. [ ] API",
						"",
						"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}

					// Confirm pure A/A footer on r3(10).
					paintScreen(p, strings.Join(footerOnly, "\n"))
					p.ReplayHistory("")
					revF := p.OutputRevision()
					s.observeVisibleAgyAsk(1, p, footerOnly, tR3, revF, sessA)
					waitRecIdle(t, s, 1)

					// Advance pane past revF and hide FD so r4(12) exits unknown FD, then clear.
					paintScreen(p, strings.Join(screenB, "\n"))
					p.ReplayHistory("")
					revB := p.OutputRevision()
					if revB <= revF {
						revB = revF + 1
					}
					presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
					lockA := filepath.Join(presDir, sessA+".lock")
					lockB := filepath.Join(presDir, sessB+".lock")
					tmpLock := filepath.Join(home, "tmp-r37-l2-p1-1.lock")
					if err := os.Rename(lockA, tmpLock); err != nil {
						t.Fatal(err)
					}
					s.observeVisibleAgyAsk(1, p, screenB, tR4, revB, sessB)
					waitRecIdle(t, s, 1)
					s.noteAgyAskCleared(1)

					// Restore live B and pause retry r4(13) in beforeRead.
					if err := os.Rename(tmpLock, lockB); err != nil {
						t.Fatal(err)
					}
					entered := make(chan struct{})
					release := make(chan struct{})
					var once sync.Once
					s.agyRecordBeforeReadHook = func() {
						once.Do(func() {
							close(entered)
							<-release
						})
					}
					s.observeVisibleAgyAsk(1, p, screenB, tRetry, revB, sessB)
					waitHook(t, entered, subName+" beforeRead")

					if reClear {
						s.noteAgyAskCleared(1)
					}
					switch lateKind {
					case "empty_hint":
						s.observeVisibleAgyAsk(1, p, footerOnly, tLate115, revF, "")
					case "conflict_C":
						s.observeVisibleAgyAsk(1, p, footerOnly, tLate115, revF, sessC)
					case "pure_A":
						s.observeVisibleAgyAsk(1, p, footerOnly, tR3, revF, sessA)
					}
					close(release)
					waitRecIdle(t, s, 1)
					s.agyRecordBeforeReadHook = nil

					paintScreen(p, idleScreen)
					p.ReplayHistory("")
					if lateKind == "pure_A" {
						if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
							t.Fatalf("%s: confirmed pure-A footer re-arrival during retry wrongly blocked B:34 (R37 Layer-2 P2-1)", subName)
						}
						payload := "release-r37-l2-p2-1\r"
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 942}); !written || werr != nil {
							t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
						}
						waitPromptCondition(t, func() bool {
							b, _ := os.ReadFile(capPath)
							return strings.Contains(string(b), payload)
						})
					} else {
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r37-l2-p1-1\r"), msgID: 943}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
							t.Fatalf("%s: widened footer at 11.5 during retry failed to synthesize t=10 and reject B:34 (R37 Layer-2 P1-1): written=%v err=%v", subName, written, werr)
						}
						if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
							t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
						}
					}
				})
			}
		}

		// 3. Layer-2 P1-2: r3(11.5)+r4(12) exit on unknown FD -> clear ->
		//    r3(10) arrives late & exits -> re-clear -> live B restored -> r4(13)
		//    MUST live-lookup revFloors[r3] (earliest=10) and reject created=11 (0 bytes)!
		//    Contrasts: genuinely new rev r5 releases; intermediate boundary prunes r3 and releases;
		//    footer variant also live-looks-up revFloors[r3].footerObs!
		for _, tc := range []struct {
			name         string
			r3Footer     bool
			withBoundary bool
			retryNewRev  bool
			wantRelease  bool
		}{
			{name: "visual_same_r4_rejects_via_live_r3_floor", r3Footer: false, withBoundary: false, retryNewRev: false, wantRelease: false},
			{name: "footer_same_r4_rejects_via_live_r3_footerObs", r3Footer: true, withBoundary: false, retryNewRev: false, wantRelease: false},
			{name: "visual_new_r5_releases", r3Footer: false, withBoundary: false, retryNewRev: true, wantRelease: true},
			{name: "visual_intermediate_boundary_prunes_r3_and_releases", r3Footer: false, withBoundary: true, retryNewRev: false, wantRelease: true},
		} {
			subName := "layer2_p1_2_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessB := "ef333333-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tR3Late := base.Add(10 * time.Second)
				tBoundary := base.Add(10500 * time.Millisecond)
				tCreated := base.Add(11 * time.Second)
				tR3First := base.Add(11500 * time.Millisecond)
				tR4 := base.Add(12 * time.Second)
				tRetry := base.Add(13 * time.Second)

				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r37-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				footerOnly := []string{
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenB := []string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBoundary := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 別の中間境界設問",
					"",
					"> 1. 続行",
					"  2. 中止",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				lockPath := filepath.Join(presDir, sessB+".lock")
				tmpLock := filepath.Join(home, "tmp-r37-l2-p1-2.lock")
				if err := os.Rename(lockPath, tmpLock); err != nil {
					t.Fatal(err)
				}

				r3Lines := screenB
				if tc.r3Footer {
					r3Lines = footerOnly
				}
				// Episode 1: r3(11.5) + r4(12) both exit on unknown FD, then clear.
				s.observeVisibleAgyAsk(1, p, r3Lines, tR3First, 10, sessB)
				s.observeVisibleAgyAsk(1, p, screenB, tR4, 12, sessB)
				waitRecIdle(t, s, 1)
				s.noteAgyAskCleared(1)

				// Episode 2: late r3(10) arrives alone while FD is still unknown, then re-clear.
				s.observeVisibleAgyAsk(1, p, r3Lines, tR3Late, 10, sessB)
				if tc.withBoundary {
					s.observeVisibleAgyAsk(1, p, screenBoundary, tBoundary, 11, sessB)
				}
				waitRecIdle(t, s, 1)
				s.noteAgyAskCleared(1)

				// Restore live B and retry r4(13) (or genuinely new rev 13).
				if err := os.Rename(tmpLock, lockPath); err != nil {
					t.Fatal(err)
				}
				retryRev := uint64(12)
				if tc.retryNewRev {
					retryRev = 13
				}
				s.observeVisibleAgyAsk(1, p, screenB, tRetry, retryRev, sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: expected release (R37 Layer-2 P1-2 contrast)", subName)
					}
					payload := "release-r37-l2-p1-2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 944}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r37-l2-p1-2\r"), msgID: 945}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: r4 failed to pick up updated revFloors[r3] earliest=10 (R37 Layer-2 P1-2): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 4. Layer-2 P1-3: complete screen r4 registered with hint C -> live FD
		//    confirms A (mismatch exit) -> clear -> identical-wording live B & hint B
		//    registers SAME r4 -> MUST reject (0 bytes)!
		//    Contrasts: initial live B + stale hint A -> clear -> live B on same r4 releases;
		//    initial live A + hint C on r4 -> clear -> live B on genuinely new r5 releases!
		for _, tc := range []struct {
			name        string
			firstLive   string // "A" or "B"
			firstHint   string // "C" or "A"
			secondRev   uint64 // 4 (same) or 5 (new)
			wantRelease bool
		}{
			{name: "liveA_hintC_r4_then_clear_liveB_same_r4_blocked", firstLive: "A", firstHint: "C", secondRev: 4, wantRelease: false},
			{name: "liveB_hintA_r4_then_clear_liveB_same_r4_releases", firstLive: "B", firstHint: "A", secondRev: 4, wantRelease: true},
			{name: "liveA_hintC_r4_then_clear_liveB_new_r5_releases", firstLive: "A", firstHint: "C", secondRev: 5, wantRelease: true},
		} {
			subName := "layer2_p1_3_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "ef444444-1111-4aaa-8111-111111111101"
				sessB := "ef444444-2222-4bbb-8222-222222222202"
				sessC := "ef444444-3333-4ccc-8333-333333333303"
				base := time.Now().Add(-25 * time.Second)
				tCreated := base.Add(8 * time.Second)
				tObs1 := base.Add(12 * time.Second)
				tObs2 := base.Add(13 * time.Second)

				// Both A and B have identical wording/options already created at t=8.
				for _, sid := range []string{sessA, sessB} {
					writeServerAgyTranscript(t, home, sid, []string{
						agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
							{"question": "同文面の同一rev確認", "options": []string{"Web", "API"}, "is_multi_select": true},
						}),
					})
				}

				firstLiveSess := sessA
				if tc.firstLive == "B" {
					firstLiveSess = sessB
				}
				firstHintSess := sessC
				if tc.firstHint == "A" {
					firstHintSess = sessA
				}

				s := newTestServer(t, "mail-r37-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, firstLiveSess)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenSame := []string{
					"────────────────────────────────────────",
					"Question 1/1: 同文面の同一rev確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				// First observation: live FD confirms firstLiveSess, hint mismatches -> exits uncommitted.
				s.observeVisibleAgyAsk(1, p, screenSame, tObs1, 4, firstHintSess)
				waitRecIdle(t, s, 1)

				// Clear episode and switch live presence to B (if currently A).
				s.noteAgyAskCleared(1)
				if firstLiveSess != sessB {
					presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
					if err := os.Rename(filepath.Join(presDir, firstLiveSess+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
				}

				// Second observation under live B and hint B.
				s.observeVisibleAgyAsk(1, p, screenSame, tObs2, tc.secondRev, sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: expected release (R37 Layer-2 P1-3 contrast)", subName)
					}
					payload := "release-r37-l2-p1-3\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 946}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r37-l2-p1-3\r"), msgID: 947}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: same rev live-confirmed for A leaked to identical-wording B across clear (R37 Layer-2 P1-3): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 5. Layer-2 P2-2: persisted past AND future boundaries on revFloors MUST
		//    also block cross-boundary merging during an active same-questionID retry:
		//    - Past side: rev 10(10) -> rev 12(12) -> boundary rev 11 -> clear ->
		//      rev 12(13) paused in beforeRead -> late rev 10(10.1, B) -> resume -> created=11 releases!
		//    - Future side: r6(ambiguous) -> r4(Q2) -> boundary r5 -> clear ->
		//      r4 paused in beforeRead -> r6 re-registered -> resume -> created=5 releases!
		t.Run("layer2_p2_2_past_boundary_blocks_in_flight_retry_merge", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "ef555555-1111-4aaa-8111-111111111101"
			base := time.Now().Add(-25 * time.Second)
			tR10 := base.Add(10 * time.Second)
			tR10Late := base.Add(10100 * time.Millisecond)
			tBoundary := base.Add(10500 * time.Millisecond)
			tCreated := base.Add(11 * time.Second)
			tR12 := base.Add(12 * time.Second)
			tRetry := base.Add(13 * time.Second)

			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
				}),
			})

			s := newTestServer(t, "mail-r37-l2-p2-2-past")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenB := []string{
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. [ ] Web",
				"  2. [ ] API",
				"",
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			screenBoundary := []string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 別の単一選択境界",
				"",
				"> 1. 続行",
				"  2. 中止",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}

			s.observeVisibleAgyAsk(1, p, screenB, tR10, 10, sess)
			s.observeVisibleAgyAsk(1, p, screenB, tR12, 12, sess)
			waitRecIdle(t, s, 1)
			s.observeVisibleAgyAsk(1, p, screenBoundary, tBoundary, 11, sess)
			waitRecIdle(t, s, 1)
			s.noteAgyAskCleared(1)

			// Pause rev 12(13) retry before read, then deliver pre-boundary rev 10(10.1, B).
			entered := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			s.agyRecordBeforeReadHook = func() {
				once.Do(func() {
					close(entered)
					<-release
				})
			}
			s.observeVisibleAgyAsk(1, p, screenB, tRetry, 12, sess)
			waitHook(t, entered, "p2-2 past beforeRead")

			s.observeVisibleAgyAsk(1, p, screenB, tR10Late, 10, sess)
			close(release)
			waitRecIdle(t, s, 1)
			s.agyRecordBeforeReadHook = nil

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, true); blocked {
				t.Fatal("pre-boundary rev 10 merged into same-questionID retry of rev 12 and blocked created=11 (R37 Layer-2 P2-2 past)")
			}
			payload := "release-r37-l2-p2-2-past\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 948}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed: written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})

		t.Run("layer2_p2_2_future_boundary_blocks_in_flight_retry_merge", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "ef555555-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-25 * time.Second)
			tCreated := base.Add(5 * time.Second)
			tR4 := base.Add(12 * time.Second)
			tR5 := base.Add(13 * time.Second)
			tR6 := base.Add(14 * time.Second)

			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					{"question": "最終確認", "options": []string{"送信", "取消"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r37-l2-p2-2-future")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenR6Ambiguous := []string{
				"対象の確認",
				"",
				"> 1. v1....",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			screenR4UniqueQ2 := []string{
				"Question",
				"────────────────────────────────────────",
				"Question 2/3: 更新対象の確認",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			screenR5Boundary := []string{
				"────────────────────────────────────────",
				"Question 1/1: 別の複数選択境界",
				"",
				"> 1. [ ] Web",
				"  2. [ ] API",
				"",
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}

			// Establish future boundary r5 between r4 and r6, then clear.
			s.observeVisibleAgyAsk(1, p, screenR6Ambiguous, tR6, 6, sess)
			s.observeVisibleAgyAsk(1, p, screenR4UniqueQ2, tR4, 4, sess)
			waitRecIdle(t, s, 1)
			s.observeVisibleAgyAsk(1, p, screenR5Boundary, tR5, 5, sess)
			waitRecIdle(t, s, 1)
			s.noteAgyAskCleared(1)

			// Pause r4 retry before read, then re-register post-boundary ambiguous r6.
			entered := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			s.agyRecordBeforeReadHook = func() {
				once.Do(func() {
					close(entered)
					<-release
				})
			}
			s.observeVisibleAgyAsk(1, p, screenR4UniqueQ2, tR4, 4, sess)
			waitHook(t, entered, "p2-2 future beforeRead")

			s.observeVisibleAgyAsk(1, p, screenR6Ambiguous, tR6, 6, sess)
			close(release)
			waitRecIdle(t, s, 1)
			s.agyRecordBeforeReadHook = nil

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, true); blocked {
				t.Fatal("post-boundary ambiguous r6 merged into same-questionID retry of r4 and blocked created=5 (R37 Layer-2 P2-2 future)")
			}
			payload := "release-r37-l2-p2-2-future\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 949}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed: written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})

		// 6. Layer-2 P2-3: r1(8) -> r4(16) commits B:33 (created=6) -> clear ->
		//    incompatible boundary r2(10, hint A) -> r1(5.5, hint A) MUST NOT
		//    revoke B:33 because revFloors[r4].boundaryBeforeRev=2 is consulted
		//    before inInherited!
		t.Run("layer2_p2_3_post_clear_boundary_r2_protects_committed_B33_from_r1", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "ef666666-1111-4aaa-8111-111111111101"
			sessB := "ef666666-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-25 * time.Second)
			tR1Late := base.Add(5500 * time.Millisecond)
			tCreated := base.Add(6 * time.Second)
			tR1 := base.Add(8 * time.Second)
			tR2 := base.Add(10 * time.Second)
			tR4 := base.Add(16 * time.Second)

			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
				}),
			})

			s := newTestServer(t, "mail-r37-l2-p2-3")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenB := []string{
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. [ ] Web",
				"  2. [ ] API",
				"",
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			screenBoundaryR2 := []string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 別の単一選択境界",
				"",
				"> 1. 続行",
				"  2. 中止",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}

			// Ensure r1(8) exits uncommitted on unknown FD so r4(16) is guaranteed
			// to be the committing rev inheriting r1 (R37 audit note).
			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			lockPath := filepath.Join(presDir, sessB+".lock")
			tmpLock := filepath.Join(home, "tmp-r37-l2-p2-3.lock")
			if err := os.Rename(lockPath, tmpLock); err != nil {
				t.Fatal(err)
			}
			s.observeVisibleAgyAsk(1, p, screenB, tR1, 1, sessB)
			waitRecIdle(t, s, 1)
			if err := os.Rename(tmpLock, lockPath); err != nil {
				t.Fatal(err)
			}
			s.observeVisibleAgyAsk(1, p, screenB, tR4, 4, sessB)
			waitRecIdle(t, s, 1)

			st := s.mailAgyState(1)
			st.mu.Lock()
			if st.seenActiveKey != sessB+":33" {
				st.mu.Unlock()
				t.Fatalf("precondition failed: expected B:33 committed, got %q", st.seenActiveKey)
			}
			st.recMu.Lock()
			gotRev := st.recRecordedBasis.rev
			hasInhR1 := slices.Contains(st.recRecordedBasis.inheritedRevs, 1)
			st.recMu.Unlock()
			st.mu.Unlock()
			if gotRev != 4 || !hasInhR1 {
				t.Fatalf("precondition failed: expected rev=4 inheriting r1, got rev=%d hasInhR1=%v", gotRev, hasInhR1)
			}

			// Clear, then incompatible boundary r2(10, hint A), then r1(5.5, hint A).
			s.noteAgyAskCleared(1)
			s.observeVisibleAgyAsk(1, p, screenBoundaryR2, tR2, 2, sessA)
			waitRecIdle(t, s, 1)
			s.observeVisibleAgyAsk(1, p, screenB, tR1Late, 1, sessA)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
				t.Fatal("post-clear boundary r2 failed to shield committed B:33 from pre-boundary r1(5.5) (R37 Layer-2 P2-3)")
			}
			payload := "release-r37-l2-p2-3\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 950}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed: written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})

		// 7. Layer-2 P2-4: 5 distinct non-empty hints (A, C, D, E, B) on the same
		//    rev complete screen in both forward and reverse order MUST preserve
		//    all hints (no silent 4-hint truncation): live B releases created=8,
		//    unregistered identical-wording live F stays blocked (0 bytes)!
		for _, tc := range []struct {
			name        string
			order       []string
			liveTarget  string // "B" or "F"
			wantRelease bool
		}{
			{name: "five_hints_ACDEB_liveB_releases", order: []string{"A", "C", "D", "E", "B"}, liveTarget: "B", wantRelease: true},
			{name: "five_hints_BEDCA_liveB_releases", order: []string{"B", "E", "D", "C", "A"}, liveTarget: "B", wantRelease: true},
			{name: "five_hints_ACDEB_unregistered_liveF_blocked", order: []string{"A", "C", "D", "E", "B"}, liveTarget: "F", wantRelease: false},
		} {
			subName := "layer2_p2_4_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				hintsByKey := map[string]string{
					"A": "ef777777-1111-4aaa-8111-111111111101",
					"B": "ef777777-2222-4bbb-8222-222222222202",
					"C": "ef777777-3333-4ccc-8333-333333333303",
					"D": "ef777777-4444-4ddd-8444-444444444404",
					"E": "ef777777-5555-4eee-8555-555555555505",
					"F": "ef777777-6666-4fff-8666-666666666606",
				}
				liveSess := hintsByKey[tc.liveTarget]
				base := time.Now().Add(-25 * time.Second)
				tCreated := base.Add(8 * time.Second)
				tF10 := base.Add(10 * time.Second)
				tFull := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, liveSess, []string{
					agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
						{"question": "5ヒント保持の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r37-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, liveSess)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				footerOnly := []string{
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenFull := []string{
					"────────────────────────────────────────",
					"Question 1/1: 5ヒント保持の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				paintScreen(p, strings.Join(footerOnly, "\n"))
				p.ReplayHistory("")
				revF := p.OutputRevision()

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordFDHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, footerOnly, tF10, revF, "")
				waitHook(t, entered, subName+" fdHook")

				revFull := revF + 1
				for i, k := range tc.order {
					s.observeVisibleAgyAsk(1, p, screenFull, tFull.Add(time.Duration(i)*10*time.Millisecond), revFull, hintsByKey[k])
				}

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				s.noteAgyAskCleared(1)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordFDHook = nil

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, liveSess, true); blocked {
						t.Fatalf("%s: 5th hint was dropped based on arrival order (R37 Layer-2 P2-4)", subName)
					}
					payload := "release-r37-l2-p2-4\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 951}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r37-l2-p2-4\r"), msgID: 952}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: unregistered identical-wording live F leaked past 5 hints (R37 Layer-2 P2-4): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}
	})

	// (3h-9) R38 final closure: Product P2-1..2 + Layer-2 P1-1..2 + Layer-2 P2-1..4.
	t.Run("r38_final_closure", func(t *testing.T) {
		waitHook := func(t *testing.T, ch <-chan struct{}, label string) {
			t.Helper()
			select {
			case <-ch:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for hook: %s", label)
			}
		}

		// 1. Product P2-1: r2(A,5) paused before read -> switch to B without clear ->
		//    r4(B Q1, 12, stale hint A) -> r5(B Q2, 13, hint B) -> Esc/clear ->
		//    A resumes & mismatches:
		//    - B:33 (created=8 <= 12) MUST release;
		//    - B:34 (created=12.5, between Q1 and Q2) MUST stay blocked (0 bytes) via B's switch time 12!
		for _, tc := range []struct {
			name        string
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "created8_releases_via_B_switch_time_12", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
			{name: "created12_5_between_Q1_and_Q2_blocked_by_12", stepNum: 34, createdAt: 12500 * time.Millisecond, wantRelease: false},
		} {
			subName := "product_p2_1_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "f0111111-1111-4aaa-8111-111111111101"
				sessB := "f0111111-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tA := base.Add(5 * time.Second)
				tCreated := base.Add(tc.createdAt)
				tQ1 := base.Add(12 * time.Second)
				tQ2 := base.Add(13 * time.Second)

				// Session A has a DIFFERENT question in transcript so r2 mismatches after resume.
				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 20, base.Add(2*time.Second), []map[string]any{
						{"question": "履歴にある別の設問A", "options": []string{"旧案1", "旧案2"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tCreated, []map[string]any{
						{"question": "第1問の確認", "options": []string{"A案", "B案"}, "is_multi_select": false},
						{"question": "第2問の確認", "options": []string{"実行する", "保留する"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r38-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 画面の設問A",
					"",
					"> 1. そのまま",
					"  2. 変更",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ1 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/2: 第1問の確認",
					"",
					"> 1. A案",
					"  2. B案",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ2 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/2: 第2問の確認",
					"",
					"> 1. 実行する",
					"  2. 保留する",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Submit All · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordBeforeReadHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, screenA, tA, 2, sessA)
				waitHook(t, entered, subName+" beforeRead A")

				// Switch live presence to B without clear; Q1 arrives with stale hint A,
				// then Q2 arrives with updated hint B.
				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				s.observeVisibleAgyAsk(1, p, screenBQ1, tQ1, 4, sessA)
				s.observeVisibleAgyAsk(1, p, screenBQ2, tQ2, 5, sessB)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				s.noteAgyAskCleared(1)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordBeforeReadHook = nil

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: B Q2 wrongly inherited A's episode start time 5 instead of B's switch time 12 (R38 Product P2-1)", subName)
					}
					payload := "release-r38-p2-1\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 960}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r38-p2-1\r"), msgID: 961}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: step created between Q1(12) and Q2(13) leaked past B switch time 12 (R38 Product P2-1): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 2. Product P2-2: while leading footer(10) is paused in FD hook, enqueue
		//    r4 (unique Q1/4) + r5..r12 (8 redundant status-updated copies of
		//    ambiguous Q2/Q3) = 9 pending registrations -> r4 MUST survive eviction
		//    and release B:33 (created=8)!
		t.Run("product_p2_2_unique_q1_survives_8_redundant_q2_status_updates", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessB := "f0222222-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-25 * time.Second)
			tCreated := base.Add(8 * time.Second)
			tF10 := base.Add(10 * time.Second)
			tR4 := base.Add(12 * time.Second)

			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
					{"question": "第1問の確認", "options": []string{"A案", "B案"}, "is_multi_select": false},
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					{"question": "最終確認", "options": []string{"送信", "取消"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r38-product-p2-2")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			footerOnly := []string{
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			screenQ1Unique := []string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/4: 第1問の確認",
				"",
				"> 1. A案",
				"  2. B案",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}

			paintScreen(p, strings.Join(footerOnly, "\n"))
			p.ReplayHistory("")
			revF := p.OutputRevision()

			entered := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			s.agyRecordFDHook = func() {
				once.Do(func() {
					close(entered)
					<-release
				})
			}
			s.observeVisibleAgyAsk(1, p, footerOnly, tF10, revF, sessB)
			waitHook(t, entered, "product_p2_2 fdHook")

			s.observeVisibleAgyAsk(1, p, screenQ1Unique, tR4, revF+1, sessB)
			for k := 1; k <= 8; k++ {
				screenQ2Ambig := []string{
					"対象の確認",
					"",
					"> 1. v1....",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					fmt.Sprintf("esc to cancel · %d tasks               auto · Gemini Neon · high", k),
				}
				s.observeVisibleAgyAsk(1, p, screenQ2Ambig, tR4.Add(time.Duration(k)*100*time.Millisecond), revF+1+uint64(k), sessB)
			}

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			s.noteAgyAskCleared(1)
			close(release)
			waitRecIdle(t, s, 1)
			s.agyRecordFDHook = nil

			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
				t.Fatal("unique Q1 r4 was evicted by 8 redundant Q2 status-update jobs (R38 Product P2-2)")
			}
			payload := "release-r38-p2-2\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 962}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed: written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})

		// 3. Layer-2 P1-1: r3(10) exits on unknown FD -> clear -> live B restored ->
		//    - in_flight: r4(12) paused before read -> late r3(11.5, hint B) -> resume -> MUST reject created=11 (0 bytes) via revFloors[r3].earliestAt=10!
		//    - post_commit: r4(12) commits B:34 -> late r3(11.5, hint B) -> MUST revoke B:34 (0 bytes) via revFloors[r3].earliestAt=10!
		for _, postCommit := range []bool{false, true} {
			modeLbl := "in_flight_first_inherit"
			if postCommit {
				modeLbl = "post_commit_late_visual"
			}
			subName := "layer2_p1_1_" + modeLbl
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessB := "f0333333-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tR3Old := base.Add(10 * time.Second)
				tCreated := base.Add(11 * time.Second)
				tR3Late := base.Add(11500 * time.Millisecond)
				tR4 := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r38-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenB := []string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				lockPath := filepath.Join(presDir, sessB+".lock")
				tmpLock := filepath.Join(home, "tmp-r38-l2-p1-1.lock")
				if err := os.Rename(lockPath, tmpLock); err != nil {
					t.Fatal(err)
				}
				s.observeVisibleAgyAsk(1, p, screenB, tR3Old, 3, sessB)
				waitRecIdle(t, s, 1)
				s.noteAgyAskCleared(1)

				if err := os.Rename(tmpLock, lockPath); err != nil {
					t.Fatal(err)
				}
				if !postCommit {
					entered := make(chan struct{})
					release := make(chan struct{})
					var once sync.Once
					s.agyRecordBeforeReadHook = func() {
						once.Do(func() {
							close(entered)
							<-release
						})
					}
					s.observeVisibleAgyAsk(1, p, screenB, tR4, 4, sessB)
					waitHook(t, entered, subName+" beforeRead")

					s.observeVisibleAgyAsk(1, p, screenB, tR3Late, 3, sessB)
					close(release)
					waitRecIdle(t, s, 1)
					s.agyRecordBeforeReadHook = nil
				} else {
					s.observeVisibleAgyAsk(1, p, screenB, tR4, 4, sessB)
					waitRecIdle(t, s, 1)
					st := s.mailAgyState(1)
					st.mu.Lock()
					if st.seenActiveKey != sessB+":34" {
						st.mu.Unlock()
						t.Fatalf("%s: precondition failed: expected B:34 committed, got %q", subName, st.seenActiveKey)
					}
					st.mu.Unlock()
					s.observeVisibleAgyAsk(1, p, screenB, tR3Late, 3, sessB)
					waitRecIdle(t, s, 1)
				}

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r38-l2-p1-1\r"), msgID: 963}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
					t.Fatalf("%s: persisted revFloors[r3].earliestAt=10 failed to block/revoke B:34 (R38 Layer-2 P1-1): written=%v err=%v", subName, written, werr)
				}
				if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
					t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
				}
			})
		}

		// 4. Layer-2 P1-2: identical-wording r3(live C, hint A) -> r4(live A, hint C) ->
		//    clear -> r4(live B, hint B) MUST be blocked (0 bytes) because r4's live A
		//    was persisted directly onto revFloors[r4] before episode-level blocking;
		//    contrast: genuinely new rev r5(live B, hint B) releases!
		for _, secondRev := range []uint64{4, 5} {
			lbl := "same_r4_blocked"
			if secondRev == 5 {
				lbl = "new_r5_releases"
			}
			subName := "layer2_p1_2_prior_C_then_liveA_r4_" + lbl
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "f0444444-1111-4aaa-8111-111111111101"
				sessB := "f0444444-2222-4bbb-8222-222222222202"
				sessC := "f0444444-3333-4ccc-8333-333333333303"
				base := time.Now().Add(-25 * time.Second)
				tCreated := base.Add(8 * time.Second)

				for _, sid := range []string{sessA, sessB, sessC} {
					writeServerAgyTranscript(t, home, sid, []string{
						agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
							{"question": "同文面の先行C後r4ライブA保護", "options": []string{"Web", "API"}, "is_multi_select": true},
						}),
					})
				}

				s := newTestServer(t, "mail-r38-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessC)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenSame := []string{
					"────────────────────────────────────────",
					"Question 1/1: 同文面の先行C後r4ライブA保護",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")

				// r3: live C, hint A -> records recObservedSess=C, exits uncommitted.
				s.observeVisibleAgyAsk(1, p, screenSame, base.Add(11*time.Second), 3, sessA)
				waitRecIdle(t, s, 1)

				// r4: switch live FD to A, register with hint C -> MUST record revFloors[4].observedLiveSess=A!
				if err := os.Rename(filepath.Join(presDir, sessC+".lock"), filepath.Join(presDir, sessA+".lock")); err != nil {
					t.Fatal(err)
				}
				s.observeVisibleAgyAsk(1, p, screenSame, base.Add(12*time.Second), 4, sessC)
				waitRecIdle(t, s, 1)

				// Clear and switch live FD to B; register secondRev with hint B.
				s.noteAgyAskCleared(1)
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				s.observeVisibleAgyAsk(1, p, screenSame, base.Add(13*time.Second), secondRev, sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if secondRev == 5 {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: genuinely new rev r5 should release", subName)
					}
					payload := "release-r38-l2-p1-2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 964}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r38-l2-p1-2\r"), msgID: 965}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: r4 live-confirmed as A after prior C leaked to live B across clear (R38 Layer-2 P1-2): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 5. Layer-2 P2-1: boundary 11 persisted -> clear -> reverse order WITHOUT
		//    intervening clear: rev 10(10.1) finishes -> rev 12(13) -> created=11 MUST release!
		t.Run("layer2_p2_1_reverse_order_across_persisted_boundary_releases", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "f0555555-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-25 * time.Second)
			tR10 := base.Add(10 * time.Second)
			tR10Late := base.Add(10100 * time.Millisecond)
			tBoundary := base.Add(10500 * time.Millisecond)
			tCreated := base.Add(11 * time.Second)
			tR12 := base.Add(12 * time.Second)
			tRetry := base.Add(13 * time.Second)

			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
				}),
			})

			s := newTestServer(t, "mail-r38-l2-p2-1")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenB := []string{
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. [ ] Web",
				"  2. [ ] API",
				"",
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			screenBoundary := []string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 別の単一選択境界",
				"",
				"> 1. 続行",
				"  2. 中止",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}

			s.observeVisibleAgyAsk(1, p, screenB, tR10, 10, sess)
			s.observeVisibleAgyAsk(1, p, screenB, tR12, 12, sess)
			waitRecIdle(t, s, 1)
			s.observeVisibleAgyAsk(1, p, screenBoundary, tBoundary, 11, sess)
			waitRecIdle(t, s, 1)
			s.noteAgyAskCleared(1)

			// Reverse order without intervening clear: rev 10 first (rejected), then rev 12 (must release!).
			s.observeVisibleAgyAsk(1, p, screenB, tR10Late, 10, sess)
			waitRecIdle(t, s, 1)
			s.observeVisibleAgyAsk(1, p, screenB, tRetry, 12, sess)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, true); blocked {
				t.Fatal("pre-boundary episode start 10 leaked across boundary 11 onto rev 12 in reverse order (R38 Layer-2 P2-1)")
			}
			payload := "release-r38-l2-p2-1\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 966}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed: written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})

		// 6. Layer-2 P2-2: r1(10, B/B) -> r4(12, B, created=11) paused before FD ->
		//    clear -> incompatible r2(10.5, hint A) -> r4 resumes:
		//    - with r2: boundary 2 excludes frozen footer r1(10) -> created=11 releases!
		//    - without r2: frozen footer r1(10) stays active -> created=11 blocked (0 bytes)!
		for _, withBoundaryR2 := range []bool{true, false} {
			lbl := "with_r2_releases"
			if !withBoundaryR2 {
				lbl = "without_r2_blocked"
			}
			subName := "layer2_p2_2_post_clear_boundary_prunes_frozen_footer_" + lbl
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "f0666666-1111-4aaa-8111-111111111101"
				sessB := "f0666666-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tR1 := base.Add(10 * time.Second)
				tR2 := base.Add(10500 * time.Millisecond)
				tCreated := base.Add(11 * time.Second)
				tR4 := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r38-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				footerOnly := []string{
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenB := []string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBoundaryR2 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 別の単一選択境界",
					"",
					"> 1. 続行",
					"  2. 中止",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				paintScreen(p, strings.Join(footerOnly, "\n"))
				p.ReplayHistory("")
				revF := p.OutputRevision()
				s.observeVisibleAgyAsk(1, p, footerOnly, tR1, revF, sessB)
				waitRecIdle(t, s, 1)

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordFDHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				rev4 := revF + 3
				s.observeVisibleAgyAsk(1, p, screenB, tR4, rev4, sessB)
				waitHook(t, entered, subName+" fdHook")

				s.noteAgyAskCleared(1)
				if withBoundaryR2 {
					s.observeVisibleAgyAsk(1, p, screenBoundaryR2, tR2, revF+1, sessA)
				}
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordFDHook = nil

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if withBoundaryR2 {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: post-clear boundary r2 failed to prune frozen footer r1(10) (R38 Layer-2 P2-2)", subName)
					}
					payload := "release-r38-l2-p2-2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 967}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r38-l2-p2-2\r"), msgID: 968}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: without boundary r2, frozen footer r1(10) must hold created=11 (R38 Layer-2 P2-2): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 7. Layer-2 P2-3: r4(unique Q2, 12) paused before read -> r6(ambiguous, 14) ->
		//    r5(incompatible multi-select, 13) -> clear -> r4 resumes (NO re-registration of r4!):
		//    - with r5: in-flight qs for r4 is recomputed without r6 -> created=5 releases on FIRST attempt!
		//    - without r5: r6 ambiguity holds (0 bytes)!
		for _, withBoundaryR5 := range []bool{true, false} {
			lbl := "with_r5_first_attempt_releases"
			if !withBoundaryR5 {
				lbl = "without_r5_blocked"
			}
			subName := "layer2_p2_3_late_future_boundary_recomputes_inflight_qs_" + lbl
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sess := "f0777777-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tCreated := base.Add(5 * time.Second)
				tR4 := base.Add(12 * time.Second)
				tR5 := base.Add(13 * time.Second)
				tR6 := base.Add(14 * time.Second)

				writeServerAgyTranscript(t, home, sess, []string{
					agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						{"question": "最終確認", "options": []string{"送信", "取消"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r38-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenR4UniqueQ2 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/3: 更新対象の確認",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenR6Ambiguous := []string{
					"対象の確認",
					"",
					"> 1. v1....",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenR5Boundary := []string{
					"────────────────────────────────────────",
					"Question 1/1: 別の複数選択境界",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordBeforeReadHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, screenR4UniqueQ2, tR4, 4, sess)
				waitHook(t, entered, subName+" beforeRead")

				s.observeVisibleAgyAsk(1, p, screenR6Ambiguous, tR6, 6, sess)
				if withBoundaryR5 {
					s.observeVisibleAgyAsk(1, p, screenR5Boundary, tR5, 5, sess)
				}
				s.noteAgyAskCleared(1)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordBeforeReadHook = nil

				// NO re-registration of r4! Verify first-attempt worker outcome directly.
				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if withBoundaryR5 {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, true); blocked {
						t.Fatalf("%s: late future boundary r5 failed to prune r6 from in-flight r4 qs on first attempt (R38 Layer-2 P2-3)", subName)
					}
					payload := "release-r38-l2-p2-3\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 969}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r38-l2-p2-3\r"), msgID: 970}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: without boundary r5, ambiguous r6 must hold r4 (R38 Layer-2 P2-3): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 8. Layer-2 P2-4: incompatible boundary r2(10, hint A) observed and cleared
		//    BEFORE r4(16, B) is first created -> r4 commits B:33(created=6) -> clear ->
		//    late r1(5.5, hint B) MUST be excluded by revFloors[4].boundaryBeforeRev=2!
		t.Run("layer2_p2_4_prior_cleared_boundary_r2_shields_later_created_r4", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "f0888888-1111-4aaa-8111-111111111101"
			sessB := "f0888888-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-25 * time.Second)
			tR1Late := base.Add(5500 * time.Millisecond)
			tCreated := base.Add(6 * time.Second)
			tR2 := base.Add(10 * time.Second)
			tR4 := base.Add(16 * time.Second)

			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
				}),
			})

			s := newTestServer(t, "mail-r38-l2-p2-4")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenBoundaryR2 := []string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 別の単一選択境界",
				"",
				"> 1. 続行",
				"  2. 中止",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			screenB := []string{
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. [ ] Web",
				"  2. [ ] API",
				"",
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}

			// Step 1: Observe boundary r2 alone (hint A mismatches live B), then clear.
			s.observeVisibleAgyAsk(1, p, screenBoundaryR2, tR2, 2, sessA)
			waitRecIdle(t, s, 1)
			s.noteAgyAskCleared(1)

			// Step 2: First creation of r4(16, B) -> commits B:33 with boundaryBeforeRev=2, then clear.
			s.observeVisibleAgyAsk(1, p, screenB, tR4, 4, sessB)
			waitRecIdle(t, s, 1)

			st := s.mailAgyState(1)
			st.mu.Lock()
			if st.seenActiveKey != sessB+":33" {
				st.mu.Unlock()
				t.Fatalf("precondition failed: expected B:33 committed, got %q", st.seenActiveKey)
			}
			st.recMu.Lock()
			gotRev := st.recRecordedBasis.rev
			gotBound := st.recRecordedBasis.boundaryBeforeRev
			st.recMu.Unlock()
			st.mu.Unlock()
			if gotRev != 4 || gotBound != 2 {
				t.Fatalf("precondition failed: expected rev=4 boundaryBeforeRev=2, got rev=%d boundaryBeforeRev=%d", gotRev, gotBound)
			}

			s.noteAgyAskCleared(1)

			// Step 3: Late pre-boundary r1(5.5, hint B) MUST NOT revoke B:33!
			s.observeVisibleAgyAsk(1, p, screenB, tR1Late, 1, sessB)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
				t.Fatal("prior cleared boundary r2 failed to propagate onto newly created r4 and allowed r1(5.5) to revoke B:33 (R38 Layer-2 P2-4)")
			}
			payload := "release-r38-l2-p2-4\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 971}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed: written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})
	})

	// (3h-10) R39 final complete closure: Product P1-1..2, P2-1 + Layer-2 P1-1..2, P2-1..3.
	t.Run("r39_final_complete_closure", func(t *testing.T) {
		waitHook := func(t *testing.T, ch <-chan struct{}, label string) {
			t.Helper()
			select {
			case <-ch:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for hook: %s", label)
			}
		}

		// 1. Product P1-1: both A-match-after-clear AND A-precommitted variants x
		//    B:33 (created=8 releases) / B:34 (created=12.5 blocked 0B via B Q1's 12).
		for _, aPreCommitted := range []bool{false, true} {
			for _, tc := range []struct {
				name        string
				stepNum     int
				createdAt   time.Duration
				wantRelease bool
			}{
				{name: "created8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
				{name: "created12_5_blocked_by_12", stepNum: 34, createdAt: 12500 * time.Millisecond, wantRelease: false},
			} {
				aMode := "A_matches_after_clear"
				if aPreCommitted {
					aMode = "A_precommitted"
				}
				subName := fmt.Sprintf("product_p1_1_%s_%s", aMode, tc.name)
				t.Run(subName, func(t *testing.T) {
					teststate.Lock(t)
					home, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					t.Setenv("HOME", home)
					sessA := "f1111111-1111-4aaa-8111-111111111101"
					sessB := "f1111111-2222-4bbb-8222-222222222202"
					base := time.Now().Add(-25 * time.Second)
					tA := base.Add(5 * time.Second)
					tCreated := base.Add(tc.createdAt)
					tQ1 := base.Add(12 * time.Second)
					tQ2 := base.Add(13 * time.Second)

					// Session A matches screenA cleanly so A commits!
					writeServerAgyTranscript(t, home, sessA, []string{
						agyTranscriptAskJSONAt(t, 20, base.Add(2*time.Second), []map[string]any{
							{"question": "画面の設問A", "options": []string{"そのまま", "変更"}, "is_multi_select": false},
						}),
					})
					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, tc.stepNum, tCreated, []map[string]any{
							{"question": "第1問の確認", "options": []string{"A案", "B案"}, "is_multi_select": false},
							{"question": "第2問の確認", "options": []string{"実行する", "保留する"}, "is_multi_select": false},
						}),
					})

					s := newTestServer(t, "mail-r39-"+subName)
					s.mailCh = make(chan mailWrite, 4)
					s.mailInFlight = map[int64]bool{}
					s.jobInFlight = map[string]bool{}
					p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
					defer s.sup.KillAll()
					s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

					screenA := []string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 画面の設問A",
						"",
						"> 1. そのまま",
						"  2. 変更",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}
					screenBQ1 := []string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/2: 第1問の確認",
						"",
						"> 1. A案",
						"  2. B案",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}
					screenBQ2 := []string{
						"Question",
						"────────────────────────────────────────",
						"Question 2/2: 第2問の確認",
						"",
						"> 1. 実行する",
						"  2. 保留する",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Submit All · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}

					presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
					if aPreCommitted {
						s.observeVisibleAgyAsk(1, p, screenA, tA, 2, sessA)
						waitRecIdle(t, s, 1)
						st := s.mailAgyState(1)
						st.mu.Lock()
						if st.seenActiveKey != sessA+":20" {
							st.mu.Unlock()
							t.Fatalf("%s: precondition failed: A:20 must commit first, got %q", subName, st.seenActiveKey)
						}
						st.mu.Unlock()

						if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
							t.Fatal(err)
						}
						s.observeVisibleAgyAsk(1, p, screenBQ1, tQ1, 4, sessA)
						s.observeVisibleAgyAsk(1, p, screenBQ2, tQ2, 5, sessB)
						paintScreen(p, idleScreen)
						p.ReplayHistory("")
						s.noteAgyAskCleared(1)
						waitRecIdle(t, s, 1)
					} else {
						entered := make(chan struct{})
						release := make(chan struct{})
						var once sync.Once
						s.agyRecordBeforeReadHook = func() {
							once.Do(func() {
								close(entered)
								<-release
							})
						}
						s.observeVisibleAgyAsk(1, p, screenA, tA, 2, sessA)
						waitHook(t, entered, subName+" beforeRead A")

						if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
							t.Fatal(err)
						}
						s.observeVisibleAgyAsk(1, p, screenBQ1, tQ1, 4, sessA)
						s.observeVisibleAgyAsk(1, p, screenBQ2, tQ2, 5, sessB)

						paintScreen(p, idleScreen)
						p.ReplayHistory("")
						s.noteAgyAskCleared(1)
						close(release)
						waitRecIdle(t, s, 1)
						s.agyRecordBeforeReadHook = nil
					}

					if tc.wantRelease {
						if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
							t.Fatalf("%s: expected B:33(created=8) release (R39 Product P1-1)", subName)
						}
						payload := "release-r39-p1-1\r"
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 980}); !written || werr != nil {
							t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
						}
						waitPromptCondition(t, func() bool {
							b, _ := os.ReadFile(capPath)
							return strings.Contains(string(b), payload)
						})
					} else {
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r39-p1-1\r"), msgID: 981}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
							t.Fatalf("%s: B:34(created=12.5) leaked past B Q1 switch time 12 (R39 Product P1-1): written=%v err=%v", subName, written, werr)
						}
						if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
							t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
						}
					}
				})
			}
		}

		// 2. Product P1-2: A mismatches -> B Q1 r4(12, hint A) -> B Q2 r5(13, hint B) ->
		//    r6(14, Q1 redisplayed, hint B) triggers recomputation on queued r5 ->
		//    Esc/clear -> resume: created=12.5 MUST stay blocked (0B), created=8 releases!
		for _, tc := range []struct {
			name        string
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "created12_5_blocked_after_r6_recompute", stepNum: 34, createdAt: 12500 * time.Millisecond, wantRelease: false},
			{name: "created8_releases_after_r6_recompute", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
		} {
			subName := "product_p1_2_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "f1222222-1111-4aaa-8111-111111111101"
				sessB := "f1222222-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tA := base.Add(5 * time.Second)
				tCreated := base.Add(tc.createdAt)
				tQ1 := base.Add(12 * time.Second)
				tQ2 := base.Add(13 * time.Second)
				tQ1Again := base.Add(14 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 20, base.Add(2*time.Second), []map[string]any{
						{"question": "履歴にある別の設問A", "options": []string{"旧案1", "旧案2"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tCreated, []map[string]any{
						{"question": "第1問の確認", "options": []string{"A案", "B案"}, "is_multi_select": false},
						{"question": "第2問の確認", "options": []string{"実行する", "保留する"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r39-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 画面の設問A",
					"",
					"> 1. そのまま",
					"  2. 変更",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ1 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/2: 第1問の確認",
					"",
					"> 1. A案",
					"  2. B案",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ2 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/2: 第2問の確認",
					"",
					"> 1. 実行する",
					"  2. 保留する",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Submit All · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordBeforeReadHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, screenA, tA, 2, sessA)
				waitHook(t, entered, subName+" beforeRead A")

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				s.observeVisibleAgyAsk(1, p, screenBQ1, tQ1, 4, sessA)
				s.observeVisibleAgyAsk(1, p, screenBQ2, tQ2, 5, sessB)
				// r6 redisplays Q1, setting future boundary 6 on r5 and recomputing r5!
				s.observeVisibleAgyAsk(1, p, screenBQ1, tQ1Again, 6, sessB)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				s.noteAgyAskCleared(1)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordBeforeReadHook = nil

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: expected B:33(created=8) release (R39 Product P1-2)", subName)
					}
					payload := "release-r39-p1-2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 982}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r39-p1-2\r"), msgID: 983}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: recomputed r5 bypassed B Q1 switch time 12 and leaked B:34(12.5) (R39 Product P1-2): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 3. Product P2-1: while leading footer(10) is paused, 9 registrations arrive:
		//    X: r4 (unique Q2/5)
		//    Y: r5..r10 (6 ambiguous Q3/Q4 headerless with tasks 1..6)
		//    Z: r11 (full Q2/5) + r12 (ambiguous Q1/Q2 headerless)
		//    X(r4) MUST NOT be treated as duplicate of Z(r11) and MUST survive eviction to release B:33!
		t.Run("product_p2_1_distinct_group_X_r4_not_evicted_by_Z_r11", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessB := "f1333333-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-25 * time.Second)
			tCreated := base.Add(8 * time.Second)
			tF10 := base.Add(10 * time.Second)
			tR4 := base.Add(12 * time.Second)

			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					{"question": "転送先の確認", "options": []string{"本番", "開発"}, "is_multi_select": false},
					{"question": "転送先の確認", "options": []string{"本番", "開発"}, "is_multi_select": false},
					{"question": "最終確認", "options": []string{"送信", "取消"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r39-product-p2-1")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			footerOnly := []string{
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			screenFullQ2 := []string{
				"Question",
				"────────────────────────────────────────",
				"Question 2/5: 更新対象の確認",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			screenZAmbig := []string{
				"対象の確認",
				"",
				"> 1. v1....",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}

			paintScreen(p, strings.Join(footerOnly, "\n"))
			p.ReplayHistory("")
			revF := p.OutputRevision()

			entered := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			s.agyRecordFDHook = func() {
				once.Do(func() {
					close(entered)
					<-release
				})
			}
			s.observeVisibleAgyAsk(1, p, footerOnly, tF10, revF, sessB)
			waitHook(t, entered, "r39 product_p2_1 fdHook")

			// X: r4 (unique Q2/5)
			s.observeVisibleAgyAsk(1, p, screenFullQ2, tR4, revF+1, sessB)
			// Y: r5..r10 (6 headerless ambiguous Q3/Q4 with tasks 1..6)
			for k := 1; k <= 6; k++ {
				screenY := []string{
					"転送先の確認",
					"",
					"> 1. 本番",
					"  2. 開発",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					fmt.Sprintf("esc to cancel · %d tasks               auto · Gemini Neon · high", k),
				}
				s.observeVisibleAgyAsk(1, p, screenY, tR4.Add(time.Duration(k)*100*time.Millisecond), revF+1+uint64(k), sessB)
			}
			// Z: r11 (same full Q2/5, distinct questionID) + r12 (ambiguous Q1/Q2)
			s.observeVisibleAgyAsk(1, p, screenFullQ2, tR4.Add(700*time.Millisecond), revF+8, sessB)
			s.observeVisibleAgyAsk(1, p, screenZAmbig, tR4.Add(800*time.Millisecond), revF+9, sessB)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			s.noteAgyAskCleared(1)
			close(release)
			waitRecIdle(t, s, 1)
			s.agyRecordFDHook = nil

			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
				t.Fatal("unique section X r4 was evicted as duplicate of section Z r11 (R39 Product P2-1)")
			}
			payload := "release-r39-p2-1\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 984}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed: written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})

		// 4. Layer-2 P1-1: r2(A,5) mismatches & exits (no clear) -> r4(12, B Q1, hint A) ->
		//    late earlier r3(10, B Q1, hint A) narrows Q1's firstAt to 10 ->
		//    r5(13, B Q2, B/B): created=11 MUST be rejected (0B), created=8 releases!
		for _, tc := range []struct {
			name        string
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "created11_blocked_by_late_r3_10", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "created8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
		} {
			subName := "layer2_p1_1_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "f1444444-1111-4aaa-8111-111111111101"
				sessB := "f1444444-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tA := base.Add(5 * time.Second)
				tR3 := base.Add(10 * time.Second)
				tCreated := base.Add(tc.createdAt)
				tR4 := base.Add(12 * time.Second)
				tR5 := base.Add(13 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 20, base.Add(2*time.Second), []map[string]any{
						{"question": "履歴にある別の設問A", "options": []string{"旧案1", "旧案2"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tCreated, []map[string]any{
						{"question": "第1問の確認", "options": []string{"A案", "B案"}, "is_multi_select": false},
						{"question": "第2問の確認", "options": []string{"実行する", "保留する"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r39-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 画面の設問A",
					"",
					"> 1. そのまま",
					"  2. 変更",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ1 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/2: 第1問の確認",
					"",
					"> 1. A案",
					"  2. B案",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ2 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/2: 第2問の確認",
					"",
					"> 1. 実行する",
					"  2. 保留する",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Submit All · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				// r2(A,5) exits uncommitted (no clear).
				s.observeVisibleAgyAsk(1, p, screenA, tA, 2, sessA)
				waitRecIdle(t, s, 1)

				// Switch live presence to B; register r4(12) -> r3(10) -> r5(13).
				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				s.observeVisibleAgyAsk(1, p, screenBQ1, tR4, 4, sessA)
				waitRecIdle(t, s, 1)
				s.observeVisibleAgyAsk(1, p, screenBQ1, tR3, 3, sessA)
				waitRecIdle(t, s, 1)
				s.observeVisibleAgyAsk(1, p, screenBQ2, tR5, 5, sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: expected B:33(created=8) release (R39 Layer-2 P1-1)", subName)
					}
					payload := "release-r39-l2-p1-1\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 985}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r39-l2-p1-1\r"), msgID: 986}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: late r3(10) failed to tighten B session firstAt for Q2 r5 and leaked B:34(11) (R39 Layer-2 P1-1): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 5a. Layer-2 P1-2 (ambiguous lines on rf): r3(10, headerless ambiguous) FD unknown -> clear ->
		//     r4(12, full Q2) commits B:33(created=6) -> late r3(11.5, full Q2) MUST revoke via rf.lines!
		t.Run("layer2_p1_2_post_commit_late_r3_checks_persisted_rf_lines", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessB := "f1555555-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-25 * time.Second)
			tCreated := base.Add(6 * time.Second)
			tR3Old := base.Add(10 * time.Second)
			tR3Late := base.Add(11500 * time.Millisecond)
			tR4 := base.Add(12 * time.Second)

			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					{"question": "最終確認", "options": []string{"送信", "取消"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r39-l2-p1-2-lines")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenR3Ambig := []string{
				"更新対象の確認",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			screenFullQ2 := []string{
				"Question",
				"────────────────────────────────────────",
				"Question 2/3: 更新対象の確認",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}

			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			lockPath := filepath.Join(presDir, sessB+".lock")
			tmpLock := filepath.Join(home, "tmp-r39-l2-p1-2a.lock")
			if err := os.Rename(lockPath, tmpLock); err != nil {
				t.Fatal(err)
			}
			s.observeVisibleAgyAsk(1, p, screenR3Ambig, tR3Old, 3, sessB)
			waitRecIdle(t, s, 1)
			s.noteAgyAskCleared(1)

			if err := os.Rename(tmpLock, lockPath); err != nil {
				t.Fatal(err)
			}
			s.observeVisibleAgyAsk(1, p, screenFullQ2, tR4, 4, sessB)
			waitRecIdle(t, s, 1)

			st := s.mailAgyState(1)
			st.mu.Lock()
			if st.seenActiveKey != sessB+":33" {
				st.mu.Unlock()
				t.Fatalf("precondition failed: expected B:33 committed on r4, got %q", st.seenActiveKey)
			}
			st.mu.Unlock()

			// Late r3(11.5, full Q2) arrives -> MUST also check persisted ambiguous screenR3Ambig on revFloors[3].lines and revoke B:33!
			s.observeVisibleAgyAsk(1, p, screenFullQ2, tR3Late, 3, sessB)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r39-l2-p1-2a\r"), msgID: 987}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
				t.Fatalf("late r3 failed to revoke B:33 via persisted ambiguous rf.lines (R39 Layer-2 P1-2): written=%v err=%v", written, werr)
			}
			if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("leaked PTY bytes: %q err=%v", b, err)
			}
		})

		// 5b. Layer-2 P1-2 (evicted rev): r17(10) cleared -> r1..r16 evict r17 ->
		//     r18(12) commits B:34(created=11) -> late r17(11.5) MUST revoke via evicted detection!
		t.Run("layer2_p1_2_post_commit_late_evicted_r17_revokes", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessB := "f1555555-3333-4ccc-8333-333333333303"
			base := time.Now().Add(-35 * time.Second)
			tR17Old := base.Add(10 * time.Second)
			tCreated := base.Add(11 * time.Second)
			tR17Late := base.Add(11500 * time.Millisecond)
			tR18 := base.Add(12 * time.Second)

			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
				}),
			})

			s := newTestServer(t, "mail-r39-l2-p1-2-evicted")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenB := []string{
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. [ ] Web",
				"  2. [ ] API",
				"",
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}

			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			lockPath := filepath.Join(presDir, sessB+".lock")
			tmpLock := filepath.Join(home, "tmp-r39-l2-p1-2b.lock")
			if err := os.Rename(lockPath, tmpLock); err != nil {
				t.Fatal(err)
			}
			// Record r17(10) then evict it with 16 subsequent revs r1..r16 (all <= 16 < 17).
			s.observeVisibleAgyAsk(1, p, screenB, tR17Old, 17, sessB)
			waitRecIdle(t, s, 1)
			s.noteAgyAskCleared(1)
			for r := uint64(1); r <= 16; r++ {
				s.observeVisibleAgyAsk(1, p, screenB, base.Add(time.Duration(r)*100*time.Millisecond), r, sessB)
				waitRecIdle(t, s, 1)
				s.noteAgyAskCleared(1)
			}

			// Restore live B and commit r18(12) -> B:34.
			if err := os.Rename(tmpLock, lockPath); err != nil {
				t.Fatal(err)
			}
			s.observeVisibleAgyAsk(1, p, screenB, tR18, 18, sessB)
			waitRecIdle(t, s, 1)

			st := s.mailAgyState(1)
			st.mu.Lock()
			if st.seenActiveKey != sessB+":34" {
				st.mu.Unlock()
				t.Fatalf("precondition failed: expected B:34 committed on r18, got %q", st.seenActiveKey)
			}
			st.mu.Unlock()

			// Late evicted r17(11.5) arrives -> MUST revoke B:34 (fail closed on eviction)!
			s.observeVisibleAgyAsk(1, p, screenB, tR17Late, 17, sessB)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r39-l2-p1-2b\r"), msgID: 988}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
				t.Fatalf("late evicted r17 failed to revoke B:34 (R39 Layer-2 P1-2): written=%v err=%v", written, werr)
			}
			if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
				t.Fatalf("leaked PTY bytes: %q err=%v", b, err)
			}
		})

		// 6. Layer-2 P2-1: boundary r5 persisted & cleared -> reverse order WITHOUT
		//    clear: r6(ambiguous, 14) exits -> r4(unique Q2, 12) MUST get its own
		//    detached boundary-scoped questionState (not r6's) and release created=5!
		t.Run("layer2_p2_1_reverse_r6_then_r4_across_persisted_r5_releases", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "f1666666-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-25 * time.Second)
			tCreated := base.Add(5 * time.Second)
			tR4 := base.Add(12 * time.Second)
			tR5 := base.Add(13 * time.Second)
			tR6 := base.Add(14 * time.Second)

			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					{"question": "最終確認", "options": []string{"送信", "取消"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r39-l2-p2-1")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenR6Ambig := []string{
				"対象の確認",
				"",
				"> 1. v1....",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			screenR4UniqueQ2 := []string{
				"Question",
				"────────────────────────────────────────",
				"Question 2/3: 更新対象の確認",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			screenR5Boundary := []string{
				"────────────────────────────────────────",
				"Question 1/1: 別の複数選択境界",
				"",
				"> 1. [ ] Web",
				"  2. [ ] API",
				"",
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}

			// Persist boundary r5 between r4 and r6, then clear.
			s.observeVisibleAgyAsk(1, p, screenR6Ambig, tR6, 6, sess)
			s.observeVisibleAgyAsk(1, p, screenR4UniqueQ2, tR4, 4, sess)
			waitRecIdle(t, s, 1)
			s.observeVisibleAgyAsk(1, p, screenR5Boundary, tR5, 5, sess)
			waitRecIdle(t, s, 1)
			s.noteAgyAskCleared(1)

			// Reverse order WITHOUT clear: r6 exits ambiguous, then r4 arrives -> MUST release!
			s.observeVisibleAgyAsk(1, p, screenR6Ambig, tR6, 6, sess)
			waitRecIdle(t, s, 1)
			s.observeVisibleAgyAsk(1, p, screenR4UniqueQ2, tR4, 4, sess)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, true); blocked {
				t.Fatal("reverse r4 across persisted boundary r5 inherited r6 questionID/ambiguity and failed to release (R39 Layer-2 P2-1)")
			}
			payload := "release-r39-l2-p2-1\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 989}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed: written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})

		// 7. Layer-2 P2-2: r4(12, full Q2, B/B) inherits full r6(14, hint A) and commits
		//    B:33(created=5) -> incompatible r5(13, hint A) -> clear -> ambiguous r6(14.1, hint B):
		//    - with r5: future boundary 5 shields B:33 from r6 -> releases!
		//    - without r5: inherited r6 ambiguity revokes B:33 (0B)!
		for _, withBoundaryR5 := range []bool{true, false} {
			lbl := "with_r5_keeps_B33"
			if !withBoundaryR5 {
				lbl = "without_r5_revokes_B33"
			}
			subName := "layer2_p2_2_post_commit_future_boundary_r5_" + lbl
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "f1777777-1111-4aaa-8111-111111111101"
				sessB := "f1777777-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tCreated := base.Add(5 * time.Second)
				tR4 := base.Add(12 * time.Second)
				tR5 := base.Add(13 * time.Second)
				tR6 := base.Add(14 * time.Second)
				tR6Late := base.Add(14100 * time.Millisecond)

				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						{"question": "最終確認", "options": []string{"送信", "取消"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r39-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenFullQ2 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/3: 更新対象の確認",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenR6Ambig := []string{
					"更新対象の確認",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenR5Boundary := []string{
					"────────────────────────────────────────",
					"Question 1/1: 別の複数選択境界",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordBeforeReadHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, screenFullQ2, tR4, 4, sessB)
				waitHook(t, entered, subName+" beforeRead r4")

				// Register full r6(hint A) during r4 read, clear, then resume r4 so r4 commits inheriting r6.
				s.observeVisibleAgyAsk(1, p, screenFullQ2, tR6, 6, sessA)
				s.noteAgyAskCleared(1)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordBeforeReadHook = nil

				st := s.mailAgyState(1)
				st.mu.Lock()
				if st.seenActiveKey != sessB+":33" {
					st.mu.Unlock()
					t.Fatalf("%s: precondition failed: expected B:33 committed, got %q", subName, st.seenActiveKey)
				}
				st.recMu.Lock()
				gotRev := st.recRecordedBasis.rev
				hasInhR6 := slices.Contains(st.recRecordedBasis.inheritedRevs, 6)
				st.recMu.Unlock()
				st.mu.Unlock()
				if gotRev != 4 || !hasInhR6 {
					t.Fatalf("%s: precondition failed: expected rev=4 inheriting r6, got rev=%d hasInhR6=%v", subName, gotRev, hasInhR6)
				}

				if withBoundaryR5 {
					s.observeVisibleAgyAsk(1, p, screenR5Boundary, tR5, 5, sessA)
					waitRecIdle(t, s, 1)
					s.noteAgyAskCleared(1)
				}
				s.observeVisibleAgyAsk(1, p, screenR6Ambig, tR6Late, 6, sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if withBoundaryR5 {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: post-commit future boundary r5 failed to shield B:33 from ambiguous r6 (R39 Layer-2 P2-2)", subName)
					}
					payload := "release-r39-l2-p2-2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 990}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r39-l2-p2-2\r"), msgID: 991}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: without boundary r5, ambiguous inherited r6 must revoke B:33 (R39 Layer-2 P2-2): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 8. Layer-2 P2-3: 4 ambiguous headerless views r6..r9(14..17) fill pending constraints ->
		//    5th unique r4(12) enters FD hook with curOverflowed=true -> incompatible r5(13) ->
		//    clear -> resume:
		//    - with r5: qs recomputes to 1 constraint (epOverflowed=false, epRecomputed=true) ->
		//      stale curOverflowed is cleared -> FIRST-ATTEMPT release!
		//    - without r5: overflowed holds (0B)!
		for _, withBoundaryR5 := range []bool{true, false} {
			lbl := "with_r5_first_attempt_releases"
			if !withBoundaryR5 {
				lbl = "without_r5_blocked"
			}
			subName := "layer2_p2_3_recomputed_boundary_clears_stale_curOverflowed_" + lbl
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sess := "f1888888-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tCreated := base.Add(5 * time.Second)
				tR4 := base.Add(12 * time.Second)
				tR5 := base.Add(13 * time.Second)

				writeServerAgyTranscript(t, home, sess, []string{
					agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						{"question": "最終確認", "options": []string{"送信", "取消"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r39-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				ambigOpt1s := []string{"v1....", "v1.2...", "v1.2に...", "v1.2に更新"}
				for idx, opt1 := range ambigOpt1s {
					screenAmbig := []string{
						"対象の確認",
						"",
						"> 1. " + opt1,
						"  2. 保留",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}
					s.observeVisibleAgyAsk(1, p, screenAmbig, base.Add(time.Duration(14+idx)*time.Second), uint64(6+idx), sess)
					waitRecIdle(t, s, 1)
				}

				screenR4UniqueQ2 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/3: 更新対象の確認",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenR5Boundary := []string{
					"────────────────────────────────────────",
					"Question 1/1: 別の複数選択境界",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordFDHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, screenR4UniqueQ2, tR4, 4, sess)
				waitHook(t, entered, subName+" fdHook r4")

				if withBoundaryR5 {
					s.observeVisibleAgyAsk(1, p, screenR5Boundary, tR5, 5, sess)
				}
				s.noteAgyAskCleared(1)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordFDHook = nil

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if withBoundaryR5 {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, true); blocked {
						t.Fatalf("%s: stale curOverflowed blocked recomputed r4 after boundary r5 pruned r6..r9 (R39 Layer-2 P2-3)", subName)
					}
					payload := "release-r39-l2-p2-3\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 992}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r39-l2-p2-3\r"), msgID: 993}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: without boundary r5, overflowed constraints must hold r4 (R39 Layer-2 P2-3): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}
	})

	// R40 complete closure regression suite:
	//   1. Product P1-1: A pre-commits + r5 paused (FD / beforeRead) + r6 Q1 redraw,
	//      AND initial B-only r4 -> r5 -> r6 (created=12.5 blocked 0B, created=8 releases).
	//   2. Product P1-2: stale A r2 recommits after B r4 lagged-switch registration
	//      (created=12.5 blocked 0B, created=8 releases).
	//   3. Product P2-1: recorded 2-question A Q2 excluded from B start time (created=8 releases),
	//      vs unknown B Q1 under lagged hint A retained (created=8 blocked 0B).
	//   4. Layer-2 P1-1: late Q1 r3(10) arriving during r5 read OR post-commit (before/after clear)
	//      tightens B:34(11) to blocked 0B without falsely revoking B:33(8).
	//   5. Layer-2 P1-2: inherited future r6 turns ambiguous during r4 retry read after clear
	//      -> revFloorVer triggers pre-commit recheck and blocks 0B (complete r6 control releases).
	//   6. Layer-2 P2-1: reverse r4 arrives while r6 is active (before FD) across persisted boundary r5
	//      -> r4 enqueues independently and releases after r6 fails.
	//   7. Layer-2 P2-2: prior A observation r9 does not leak r10(10) across boundary r11 onto r12(13)
	//      -> B:34(11) releases.
	//   8. Layer-2 P2-3: revFloors[r4] evicted after future boundary r5 persisted
	//      -> recRecordedBasis.boundaryAfterRev=5 shields B:33 from ambiguous r6 (no-r5 control revokes 0B).
	t.Run("r40_complete_closure", func(t *testing.T) {
		waitHook := func(t *testing.T, ch <-chan struct{}, label string) {
			t.Helper()
			select {
			case <-ch:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for hook: %s", label)
			}
		}

		// 1a. Product P1-1 (with pre-committed A): r2(5, A/A) commits A:20 -> live B ->
		//     r4(12, B Q1, hint A) -> r5(13, B Q2, hint B) paused before FD or before Read ->
		//     r6(14, B Q1 redraw, hint B) -> Esc/clear -> r5 resumes:
		//     created=12.5 MUST stay blocked (0B), created=8 MUST release!
		for _, pauseStage := range []string{"fd", "beforeRead"} {
			for _, tc := range []struct {
				name        string
				stepNum     int
				createdAt   time.Duration
				wantRelease bool
			}{
				{name: "created12_5_blocked_0B", stepNum: 34, createdAt: 12500 * time.Millisecond, wantRelease: false},
				{name: "created8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
			} {
				subName := fmt.Sprintf("product_p1_1_prior_A_r5_%s_%s", pauseStage, tc.name)
				t.Run(subName, func(t *testing.T) {
					teststate.Lock(t)
					home, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					t.Setenv("HOME", home)
					sessA := "f2111111-1111-4aaa-8111-111111111101"
					sessB := "f2111111-2222-4bbb-8222-222222222202"
					base := time.Now().Add(-25 * time.Second)
					tA := base.Add(5 * time.Second)
					tCreated := base.Add(tc.createdAt)
					tR4 := base.Add(12 * time.Second)
					tR5 := base.Add(13 * time.Second)
					tR6 := base.Add(14 * time.Second)

					writeServerAgyTranscript(t, home, sessA, []string{
						agyTranscriptAskJSONAt(t, 20, base.Add(2*time.Second), []map[string]any{
							{"question": "画面の設問A", "options": []string{"そのまま", "変更"}, "is_multi_select": false},
						}),
					})
					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, tc.stepNum, tCreated, []map[string]any{
							{"question": "第1問の確認", "options": []string{"A案", "B案"}, "is_multi_select": false},
							{"question": "第2問の確認", "options": []string{"実行する", "保留する"}, "is_multi_select": false},
						}),
					})

					s := newTestServer(t, "mail-r40-"+subName)
					s.mailCh = make(chan mailWrite, 4)
					s.mailInFlight = map[int64]bool{}
					s.jobInFlight = map[string]bool{}
					p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
					defer s.sup.KillAll()
					s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

					screenA := []string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 画面の設問A",
						"",
						"> 1. そのまま",
						"  2. 変更",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}
					screenBQ1 := []string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/2: 第1問の確認",
						"",
						"> 1. A案",
						"  2. B案",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}
					screenBQ2 := []string{
						"Question",
						"────────────────────────────────────────",
						"Question 2/2: 第2問の確認",
						"",
						"> 1. 実行する",
						"  2. 保留する",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Submit All · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}

					s.observeVisibleAgyAsk(1, p, screenA, tA, 2, sessA)
					waitRecIdle(t, s, 1)
					st := s.mailAgyState(1)
					st.mu.Lock()
					if st.seenActiveKey != sessA+":20" {
						st.mu.Unlock()
						t.Fatalf("%s: precondition failed: A:20 must commit first, got %q", subName, st.seenActiveKey)
					}
					st.mu.Unlock()

					presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
					if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
					s.observeVisibleAgyAsk(1, p, screenBQ1, tR4, 4, sessA)

					entered := make(chan struct{})
					release := make(chan struct{})
					var once sync.Once
					hookFn := func() {
						once.Do(func() {
							close(entered)
							<-release
						})
					}
					if pauseStage == "fd" {
						s.agyRecordFDHook = hookFn
					} else {
						s.agyRecordBeforeReadHook = hookFn
					}
					s.observeVisibleAgyAsk(1, p, screenBQ2, tR5, 5, sessB)
					waitHook(t, entered, subName+" pause r5")

					s.observeVisibleAgyAsk(1, p, screenBQ1, tR6, 6, sessB)
					paintScreen(p, idleScreen)
					p.ReplayHistory("")
					s.noteAgyAskCleared(1)
					close(release)
					waitRecIdle(t, s, 1)
					s.agyRecordFDHook = nil
					s.agyRecordBeforeReadHook = nil

					if tc.wantRelease {
						if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
							t.Fatalf("%s: expected B:33(created=8) release (R40 Product P1-1)", subName)
						}
						payload := "release-r40-p1-1a\r"
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 1001}); !written || werr != nil {
							t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
						}
						waitPromptCondition(t, func() bool {
							b, _ := os.ReadFile(capPath)
							return strings.Contains(string(b), payload)
						})
					} else {
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r40-p1-1a\r"), msgID: 1002}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
							t.Fatalf("%s: recomputed r5 lost Q1 r4(12) and leaked B:34(12.5) (R40 Product P1-1): written=%v err=%v", subName, written, werr)
						}
						if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
							t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
						}
					}
				})
			}
		}

		// 1b. Product P1-1 (initial conversation B alone, no prior A):
		//     r4(12, B Q1) paused in beforeRead -> r5(13, B Q2) -> r6(14, B Q1) -> clear -> resume:
		//     created=12.5 MUST stay blocked (0B), created=8 MUST release!
		for _, tc := range []struct {
			name        string
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "created12_5_blocked_0B", stepNum: 34, createdAt: 12500 * time.Millisecond, wantRelease: false},
			{name: "created8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
		} {
			subName := "product_p1_1_initial_B_only_r4_r5_r6_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessB := "f2111111-3333-4ccc-8333-333333333303"
				base := time.Now().Add(-25 * time.Second)
				tCreated := base.Add(tc.createdAt)
				tR4 := base.Add(12 * time.Second)
				tR5 := base.Add(13 * time.Second)
				tR6 := base.Add(14 * time.Second)

				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tCreated, []map[string]any{
						{"question": "第1問の確認", "options": []string{"A案", "B案"}, "is_multi_select": false},
						{"question": "第2問の確認", "options": []string{"実行する", "保留する"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r40-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenBQ1 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/2: 第1問の確認",
					"",
					"> 1. A案",
					"  2. B案",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ2 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/2: 第2問の確認",
					"",
					"> 1. 実行する",
					"  2. 保留する",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Submit All · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordBeforeReadHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, screenBQ1, tR4, 4, sessB)
				waitHook(t, entered, subName+" beforeRead r4")

				s.observeVisibleAgyAsk(1, p, screenBQ2, tR5, 5, sessB)
				s.observeVisibleAgyAsk(1, p, screenBQ1, tR6, 6, sessB)
				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				s.noteAgyAskCleared(1)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordBeforeReadHook = nil

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: expected B:33(created=8) release (R40 Product P1-1 initial B)", subName)
					}
					payload := "release-r40-p1-1b\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 1003}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r40-p1-1b\r"), msgID: 1004}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: initial B r5 recomputed by r6 lost Q1 r4(12) and leaked B:34(12.5) (R40 Product P1-1): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 2. Product P1-2: r1(4, A/A) commits A:20 while r2(5, A/A) is queued ->
		//    r2 pauses beforeRead (live A confirmed) -> live B -> r4(12, B Q1, hint A) registered ->
		//    r2 resumes and recommits A:20 -> r5(13, B Q2, hint B) -> Esc/clear:
		//    r2's recommit MUST NOT wipe r4(12); created=12.5 blocked (0B), created=8 releases!
		for _, tc := range []struct {
			name        string
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "created12_5_blocked_0B", stepNum: 34, createdAt: 12500 * time.Millisecond, wantRelease: false},
			{name: "created8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
		} {
			subName := "product_p1_2_stale_A_r2_recommit_preserves_B_r4_time_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "f2222222-1111-4aaa-8111-111111111101"
				sessB := "f2222222-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tR1 := base.Add(4 * time.Second)
				tR2 := base.Add(5 * time.Second)
				tCreated := base.Add(tc.createdAt)
				tR4 := base.Add(12 * time.Second)
				tR5 := base.Add(13 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 20, base.Add(2*time.Second), []map[string]any{
						{"question": "画面の設問A", "options": []string{"そのまま", "変更"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tCreated, []map[string]any{
						{"question": "第1問の確認", "options": []string{"A案", "B案"}, "is_multi_select": false},
						{"question": "第2問の確認", "options": []string{"実行する", "保留する"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r40-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 画面の設問A",
					"",
					"> 1. そのまま",
					"  2. 変更",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ1 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/2: 第1問の確認",
					"",
					"> 1. A案",
					"  2. B案",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ2 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/2: 第2問の確認",
					"",
					"> 1. 実行する",
					"  2. 保留する",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Submit All · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				r1Entered := make(chan struct{})
				r1Release := make(chan struct{})
				r2Entered := make(chan struct{})
				r2Release := make(chan struct{})
				var callCount int32
				s.agyRecordBeforeReadHook = func() {
					n := atomic.AddInt32(&callCount, 1)
					switch n {
					case 1:
						close(r1Entered)
						<-r1Release
					case 2:
						close(r2Entered)
						<-r2Release
					}
				}
				s.observeVisibleAgyAsk(1, p, screenA, tR1, 1, sessA)
				waitHook(t, r1Entered, subName+" beforeRead r1")
				// Queue r2(5, A/A) while r1 is reading, then let r1 finish and commit A:20.
				s.observeVisibleAgyAsk(1, p, screenA, tR2, 2, sessA)
				close(r1Release)
				// Wait for r2 to reach beforeRead (having already obtained live A).
				// Note: r2 holds st.mu at beforeRead, so inspect recMu (released before hook).
				waitHook(t, r2Entered, subName+" beforeRead r2")

				st := s.mailAgyState(1)
				st.recMu.Lock()
				gotR1Key := st.recRecordedBasis.key
				gotR1Rev := st.recRecordedRev
				st.recMu.Unlock()
				if gotR1Key != sessA+":20" || gotR1Rev != 1 {
					close(r2Release)
					t.Fatalf("%s: precondition failed: r1 must commit A:20 (rev=1) before r2 pauses, got key=%q rev=%d", subName, gotR1Key, gotR1Rev)
				}

				// Switch live presence to B, register r4(12, B Q1, hint A), then resume r2 to recommit A:20.
				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				s.observeVisibleAgyAsk(1, p, screenBQ1, tR4, 4, sessA)
				close(r2Release)
				waitRecIdle(t, s, 1)
				s.agyRecordBeforeReadHook = nil

				st.recMu.Lock()
				gotRecRev := st.recRecordedRev
				st.recMu.Unlock()
				if gotRecRev != 2 {
					t.Fatalf("%s: precondition failed: expected r2 to recommit A:20 (recRecordedRev=2), got %d", subName, gotRecRev)
				}

				// Now B Q2 r5(13, hint B) arrives -> Esc/clear.
				s.observeVisibleAgyAsk(1, p, screenBQ2, tR5, 5, sessB)
				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				s.noteAgyAskCleared(1)
				waitRecIdle(t, s, 1)

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: expected B:33(created=8) release (R40 Product P1-2)", subName)
					}
					payload := "release-r40-p1-2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 1005}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r40-p1-2\r"), msgID: 1006}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: stale A r2 recommit wiped B r4(12) and leaked B:34(12.5) (R40 Product P1-2): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 3. Product P2-1: recorded 2-question A:20 -> r2(5, A 1/2, A/A) commits ->
		//    - r3(6, A 2/2 "保存先の選択", A/A) -> switch to B -> r4(12, B 1/2, B/B):
		//      r3 belongs to A's full step, so B:33(created=8) MUST release!
		//    - control: r3(6, B 1/2 NOT in A's step, hint A) -> r4(12, B 2/2, B/B):
		//      B:33(created=8) MUST stay blocked (0B)!
		for _, r3IsAQuestion := range []bool{true, false} {
			lbl := "r3_is_recorded_A_q2_releases"
			if !r3IsAQuestion {
				lbl = "r3_is_unknown_B_q1_blocks_0B"
			}
			subName := "product_p2_1_" + lbl
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "f2333333-1111-4aaa-8111-111111111101"
				sessB := "f2333333-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tR2 := base.Add(5 * time.Second)
				tR3 := base.Add(6 * time.Second)
				tCreated := base.Add(8 * time.Second)
				tR4 := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 20, base.Add(2*time.Second), []map[string]any{
						{"question": "画面の設問A", "options": []string{"そのまま", "変更"}, "is_multi_select": false},
						{"question": "保存先の選択", "options": []string{"ローカル", "共有"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
						{"question": "第1問の確認", "options": []string{"A案", "B案"}, "is_multi_select": false},
						{"question": "第2問の確認", "options": []string{"実行する", "保留する"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r40-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenAQ1 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/2: 画面の設問A",
					"",
					"> 1. そのまま",
					"  2. 変更",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenAQ2 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/2: 保存先の選択",
					"",
					"> 1. ローカル",
					"  2. 共有",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Submit All · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ1 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/2: 第1問の確認",
					"",
					"> 1. A案",
					"  2. B案",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ2 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/2: 第2問の確認",
					"",
					"> 1. 実行する",
					"  2. 保留する",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Submit All · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				s.observeVisibleAgyAsk(1, p, screenAQ1, tR2, 2, sessA)
				waitRecIdle(t, s, 1)
				st := s.mailAgyState(1)
				st.mu.Lock()
				if st.seenActiveKey != sessA+":20" {
					st.mu.Unlock()
					t.Fatalf("%s: precondition failed: A:20 must commit first, got %q", subName, st.seenActiveKey)
				}
				st.mu.Unlock()

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if r3IsAQuestion {
					// r3 is A's legitimate 2nd question (live A, hint A).
					s.observeVisibleAgyAsk(1, p, screenAQ2, tR3, 3, sessA)
					waitRecIdle(t, s, 1)
					if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
					s.observeVisibleAgyAsk(1, p, screenBQ1, tR4, 4, sessB)
				} else {
					// Control: live already switched to B, r3 is B's Q1 under lagged hint A at t=6.
					if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
					s.observeVisibleAgyAsk(1, p, screenBQ1, tR3, 3, sessA)
					waitRecIdle(t, s, 1)
					s.observeVisibleAgyAsk(1, p, screenBQ2, tR4, 4, sessB)
				}
				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				s.noteAgyAskCleared(1)
				waitRecIdle(t, s, 1)

				if r3IsAQuestion {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: recorded A's own Q2 r3(6) falsely pinned B's start time and blocked B:33(8) (R40 Product P2-1)", subName)
					}
					payload := "release-r40-p2-1\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 1007}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r40-p2-1\r"), msgID: 1008}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: lagged B Q1 r3(6) under hint A failed to block B:33(8) (R40 Product P2-1 control): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 4. Layer-2 P1-1: r2(5, A/A mismatch) -> live B -> r4(12, B Q1, hint A) ->
		//    r5(13, B Q2, hint B) -> late r3(10, B Q1, hint A) arrives:
		//      - during r5 read (beforeRead hook)
		//      - post-commit before clear
		//      - post-commit after clear
		//    created=11 MUST stay blocked (0B), created=8 MUST release without false option revocation!
		for _, mode := range []string{"during_r5_read", "post_commit_before_clear", "post_commit_after_clear"} {
			for _, tc := range []struct {
				name        string
				stepNum     int
				createdAt   time.Duration
				wantRelease bool
			}{
				{name: "created11_blocked_0B", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
				{name: "created8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
			} {
				subName := fmt.Sprintf("layer2_p1_1_late_r3_%s_%s", mode, tc.name)
				t.Run(subName, func(t *testing.T) {
					teststate.Lock(t)
					home, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					t.Setenv("HOME", home)
					sessA := "f2444444-1111-4aaa-8111-111111111101"
					sessB := "f2444444-2222-4bbb-8222-222222222202"
					base := time.Now().Add(-25 * time.Second)
					tA := base.Add(5 * time.Second)
					tR3 := base.Add(10 * time.Second)
					tCreated := base.Add(tc.createdAt)
					tR4 := base.Add(12 * time.Second)
					tR5 := base.Add(13 * time.Second)

					writeServerAgyTranscript(t, home, sessA, []string{
						agyTranscriptAskJSONAt(t, 20, base.Add(2*time.Second), []map[string]any{
							{"question": "別件の確認A", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
						}),
					})
					writeServerAgyTranscript(t, home, sessB, []string{
						agyTranscriptAskJSONAt(t, tc.stepNum, tCreated, []map[string]any{
							{"question": "第1問の確認", "options": []string{"A案", "B案"}, "is_multi_select": false},
							{"question": "第2問の確認", "options": []string{"実行する", "保留する"}, "is_multi_select": false},
						}),
					})

					s := newTestServer(t, "mail-r40-"+subName)
					s.mailCh = make(chan mailWrite, 4)
					s.mailInFlight = map[int64]bool{}
					s.jobInFlight = map[string]bool{}
					p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
					defer s.sup.KillAll()
					s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

					screenA := []string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/1: 画面の設問A",
						"",
						"> 1. そのまま",
						"  2. 変更",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}
					screenBQ1 := []string{
						"Question",
						"────────────────────────────────────────",
						"Question 1/2: 第1問の確認",
						"",
						"> 1. A案",
						"  2. B案",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}
					screenBQ2 := []string{
						"Question",
						"────────────────────────────────────────",
						"Question 2/2: 第2問の確認",
						"",
						"> 1. 実行する",
						"  2. 保留する",
						"  3. Write-in...",
						"",
						"  ↑/↓ Navigate · enter Submit All · esc Skip",
						"esc to cancel                         auto · Gemini Neon · high",
					}

					s.observeVisibleAgyAsk(1, p, screenA, tA, 2, sessA)
					waitRecIdle(t, s, 1)

					presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
					if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
					s.observeVisibleAgyAsk(1, p, screenBQ1, tR4, 4, sessA)
					waitRecIdle(t, s, 1)

					switch mode {
					case "during_r5_read":
						entered := make(chan struct{})
						release := make(chan struct{})
						var once sync.Once
						s.agyRecordBeforeReadHook = func() {
							once.Do(func() {
								close(entered)
								<-release
							})
						}
						s.observeVisibleAgyAsk(1, p, screenBQ2, tR5, 5, sessB)
						waitHook(t, entered, subName+" beforeRead r5")
						s.observeVisibleAgyAsk(1, p, screenBQ1, tR3, 3, sessA)
						close(release)
						waitRecIdle(t, s, 1)
						s.agyRecordBeforeReadHook = nil
						s.noteAgyAskCleared(1)
					case "post_commit_before_clear":
						s.observeVisibleAgyAsk(1, p, screenBQ2, tR5, 5, sessB)
						waitRecIdle(t, s, 1)
						st := s.mailAgyState(1)
						st.mu.Lock()
						wantKey := fmt.Sprintf("%s:%d", sessB, tc.stepNum)
						if st.seenActiveKey != wantKey {
							st.mu.Unlock()
							t.Fatalf("%s: precondition failed: r5 must commit %s before late r3, got %q", subName, wantKey, st.seenActiveKey)
						}
						st.mu.Unlock()
						s.observeVisibleAgyAsk(1, p, screenBQ1, tR3, 3, sessA)
						waitRecIdle(t, s, 1)
						s.noteAgyAskCleared(1)
					case "post_commit_after_clear":
						s.observeVisibleAgyAsk(1, p, screenBQ2, tR5, 5, sessB)
						waitRecIdle(t, s, 1)
						st := s.mailAgyState(1)
						st.mu.Lock()
						wantKey := fmt.Sprintf("%s:%d", sessB, tc.stepNum)
						if st.seenActiveKey != wantKey {
							st.mu.Unlock()
							t.Fatalf("%s: precondition failed: r5 must commit %s before clear, got %q", subName, wantKey, st.seenActiveKey)
						}
						st.mu.Unlock()
						s.noteAgyAskCleared(1)
						s.observeVisibleAgyAsk(1, p, screenBQ1, tR3, 3, sessA)
						waitRecIdle(t, s, 1)
						s.noteAgyAskCleared(1)
					}

					paintScreen(p, idleScreen)
					p.ReplayHistory("")
					if tc.wantRelease {
						if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
							t.Fatalf("%s: late Q1 r3(10) falsely revoked B:33(created=8) (R40 Layer-2 P1-1)", subName)
						}
						payload := "release-r40-l2-p1-1\r"
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 1009}); !written || werr != nil {
							t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
						}
						waitPromptCondition(t, func() bool {
							b, _ := os.ReadFile(capPath)
							return strings.Contains(string(b), payload)
						})
					} else {
						if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r40-l2-p1-1\r"), msgID: 1010}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
							t.Fatalf("%s: late Q1 r3(10) failed to block/revoke B:34(11) (R40 Layer-2 P1-1): written=%v err=%v", subName, written, werr)
						}
						if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
							t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
						}
					}
				})
			}
		}

		// 5. Layer-2 P1-2: FD unknown -> r4(12, full Q2) & r6(14, full Q2) -> clear
		//    (revFloors[4] inherits r6) -> restore live B -> retry r4(12.1, full Q2, B/B)
		//    pauses in beforeRead -> clear -> r6(14.1, ambiguous vs complete, hint A) -> r4 resumes:
		//    - ambiguous r6: revFloorVer triggers pre-commit recheck -> blocks (0B)!
		//    - complete r6 control: releases!
		for _, r6Ambiguous := range []bool{true, false} {
			lbl := "ambiguous_r6_blocks_0B"
			if !r6Ambiguous {
				lbl = "complete_r6_releases"
			}
			subName := "layer2_p1_2_inherited_future_r6_mutated_during_retry_read_" + lbl
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "f2555555-1111-4aaa-8111-111111111101"
				sessB := "f2555555-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tCreated := base.Add(5 * time.Second)
				tR4 := base.Add(12 * time.Second)
				tR4Retry := base.Add(12100 * time.Millisecond)
				tR6 := base.Add(14 * time.Second)
				tR6Late := base.Add(14100 * time.Millisecond)

				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						{"question": "最終確認", "options": []string{"送信", "取消"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r40-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenFullQ2 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/3: 更新対象の確認",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenAmbig := []string{
					"更新対象の確認",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				lockPath := filepath.Join(presDir, sessB+".lock")
				tmpLock := filepath.Join(home, "tmp-r40-l2-p1-2.lock")
				if err := os.Rename(lockPath, tmpLock); err != nil {
					t.Fatal(err)
				}
				s.observeVisibleAgyAsk(1, p, screenFullQ2, tR4, 4, sessB)
				s.observeVisibleAgyAsk(1, p, screenFullQ2, tR6, 6, sessB)
				waitRecIdle(t, s, 1)
				s.noteAgyAskCleared(1)

				// Precondition: revFloors[4] MUST have persisted inherited source 6.
				st := s.mailAgyState(1)
				st.recMu.Lock()
				hasInh6 := false
				if f4 := st.revFloors[4]; f4 != nil {
					for _, src := range f4.inheritedSources {
						if !src.isFooter && src.sourceRev == 6 {
							hasInh6 = true
							break
						}
					}
				}
				st.recMu.Unlock()
				if !hasInh6 {
					t.Fatalf("%s: precondition failed: expected revFloors[4].inheritedSources to contain r6", subName)
				}

				// Restore live B and retry r4, pausing in beforeRead.
				if err := os.Rename(tmpLock, lockPath); err != nil {
					t.Fatal(err)
				}
				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordBeforeReadHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, screenFullQ2, tR4Retry, 4, sessB)
				waitHook(t, entered, subName+" beforeRead retry r4")

				// Clear again and register late r6 (ambiguous vs complete) under hint A while r4 is paused.
				s.noteAgyAskCleared(1)
				if r6Ambiguous {
					s.observeVisibleAgyAsk(1, p, screenAmbig, tR6Late, 6, sessA)
				} else {
					s.observeVisibleAgyAsk(1, p, screenFullQ2, tR6Late, 6, sessA)
				}
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordBeforeReadHook = nil
				s.noteAgyAskCleared(1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if r6Ambiguous {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r40-l2-p1-2\r"), msgID: 1011}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: ambiguous update on inherited future r6 slipped past retry r4 pre-commit recheck (R40 Layer-2 P1-2): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				} else {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: complete r6 control must allow r4 to commit and release B:33 (R40 Layer-2 P1-2)", subName)
					}
					payload := "release-r40-l2-p1-2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 1012}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				}
			})
		}

		// 6. Layer-2 P2-1: boundary r5 persisted & cleared -> r6(14, ambiguous) paused before FD ->
		//    r4(12, unique Q2) arrives while r6 is still active -> r6 resumes (fails) -> Esc/clear:
		//    r4 MUST be enqueued independently and release B:33(created=5)!
		t.Run("layer2_p2_1_reverse_r4_while_r6_active_across_persisted_r5_releases", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "f2666666-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-25 * time.Second)
			tCreated := base.Add(5 * time.Second)
			tR4 := base.Add(12 * time.Second)
			tR5 := base.Add(13 * time.Second)
			tR6 := base.Add(14 * time.Second)

			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
					{"question": "最終確認", "options": []string{"送信", "取消"}, "is_multi_select": false},
				}),
			})

			s := newTestServer(t, "mail-r40-l2-p2-1")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenR6Ambig := []string{
				"対象の確認",
				"",
				"> 1. v1....",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			screenR4UniqueQ2 := []string{
				"Question",
				"────────────────────────────────────────",
				"Question 2/3: 更新対象の確認",
				"",
				"> 1. v1.2に更新",
				"  2. 保留",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			screenR5Boundary := []string{
				"────────────────────────────────────────",
				"Question 1/1: 別の複数選択境界",
				"",
				"> 1. [ ] Web",
				"  2. [ ] API",
				"",
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}

			// Persist boundary r5 between r4 and r6, then clear.
			s.observeVisibleAgyAsk(1, p, screenR6Ambig, tR6, 6, sess)
			s.observeVisibleAgyAsk(1, p, screenR4UniqueQ2, tR4, 4, sess)
			waitRecIdle(t, s, 1)
			s.observeVisibleAgyAsk(1, p, screenR5Boundary, tR5, 5, sess)
			waitRecIdle(t, s, 1)
			s.noteAgyAskCleared(1)

			// Pause r6 before FD lookup, register r4 while r6 is active, then resume and clear.
			entered := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			s.agyRecordFDHook = func() {
				once.Do(func() {
					close(entered)
					<-release
				})
			}
			s.observeVisibleAgyAsk(1, p, screenR6Ambig, tR6, 6, sess)
			waitHook(t, entered, "r40 l2-p2-1 fdHook r6")

			s.observeVisibleAgyAsk(1, p, screenR4UniqueQ2, tR4, 4, sess)
			close(release)
			waitRecIdle(t, s, 1)
			s.agyRecordFDHook = nil
			s.noteAgyAskCleared(1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sess, true); blocked {
				t.Fatal("reverse r4 dropped while r6 was active across persisted boundary r5 (R40 Layer-2 P2-1)")
			}
			payload := "release-r40-l2-p2-1\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 1013}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed: written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})

		// 7. Layer-2 P2-2: r10(10, B) -> r12(12, B) -> r11(10.5, incompatible single-select boundary) ->
		//    clear -> r9(5, A/A mismatch) -> live & hint B -> r10(10.1, B/B rejected) -> r12(13, B/B):
		//    r10's per-(episode, B) source is separated from r12 by true external boundary r11,
		//    so B:34(created=11) MUST release!
		t.Run("layer2_p2_2_prior_A_obs_does_not_leak_r10_across_r11_onto_r12", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessA := "f2777777-1111-4aaa-8111-111111111101"
			sessB := "f2777777-2222-4bbb-8222-222222222202"
			base := time.Now().Add(-25 * time.Second)
			tR9 := base.Add(5 * time.Second)
			tR10 := base.Add(10 * time.Second)
			tR10Late := base.Add(10100 * time.Millisecond)
			tBoundary := base.Add(10500 * time.Millisecond)
			tCreated := base.Add(11 * time.Second)
			tR12 := base.Add(12 * time.Second)
			tRetry := base.Add(13 * time.Second)

			writeServerAgyTranscript(t, home, sessA, []string{
				agyTranscriptAskJSONAt(t, 20, base.Add(2*time.Second), []map[string]any{
					{"question": "別件の確認A", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
				}),
			})
			writeServerAgyTranscript(t, home, sessB, []string{
				agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
					{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
				}),
			})

			s := newTestServer(t, "mail-r40-l2-p2-2")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
			defer s.sup.KillAll()
			s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

			screenB := []string{
				"────────────────────────────────────────",
				"Question 1/1: 更新対象の確認",
				"",
				"> 1. [ ] Web",
				"  2. [ ] API",
				"",
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			screenBoundary := []string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 別の単一選択境界",
				"",
				"> 1. 続行",
				"  2. 中止",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			screenAOther := []string{
				"Question",
				"────────────────────────────────────────",
				"Question 1/1: 画面の設問A",
				"",
				"> 1. そのまま",
				"  2. 変更",
				"  3. Write-in...",
				"",
				"  ↑/↓ Navigate · enter Select · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}

			// Persist r10, r12, and intermediate boundary r11, then clear.
			s.observeVisibleAgyAsk(1, p, screenB, tR10, 10, sessB)
			s.observeVisibleAgyAsk(1, p, screenB, tR12, 12, sessB)
			waitRecIdle(t, s, 1)
			s.observeVisibleAgyAsk(1, p, screenBoundary, tBoundary, 11, sessB)
			waitRecIdle(t, s, 1)
			s.noteAgyAskCleared(1)

			// Observe one mismatched A screen r9(5, A/A), then switch back to live & hint B.
			presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			if err := os.Rename(filepath.Join(presDir, sessB+".lock"), filepath.Join(presDir, sessA+".lock")); err != nil {
				t.Fatal(err)
			}
			s.observeVisibleAgyAsk(1, p, screenAOther, tR9, 9, sessA)
			waitRecIdle(t, s, 1)
			if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
				t.Fatal(err)
			}

			// r10(10.1, B/B) fails against created=11, then r12(13, B/B) MUST release!
			s.observeVisibleAgyAsk(1, p, screenB, tR10Late, 10, sessB)
			waitRecIdle(t, s, 1)
			s.observeVisibleAgyAsk(1, p, screenB, tRetry, 12, sessB)
			waitRecIdle(t, s, 1)

			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
				t.Fatal("r10(10) leaked across boundary r11 onto r12 after prior A obs r9 and blocked B:34(11) (R40 Layer-2 P2-2)")
			}
			payload := "release-r40-l2-p2-2\r"
			if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 1014}); !written || werr != nil {
				t.Fatalf("deliverMailWrite failed: written=%v err=%v", written, werr)
			}
			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capPath)
				return strings.Contains(string(b), payload)
			})
		})

		// 8. Layer-2 P2-3: r4(12, full Q2, B/B) inherits full r6(14, hint A) and commits B:33(5) ->
		//    (with_r5: incompatible r5(13, hint A) persisted & cleared) ->
		//    14 distinct revs r7..r20 (full Q2, hint A, live B) evict revFloors[r4] ->
		//    ambiguous r6(14.1, hint B) arrives:
		//    - with_r5: recRecordedBasis.boundaryAfterRev=5 shields B:33 -> releases!
		//    - without_r5: inherited r6 ambiguity revokes B:33 -> blocked (0B)!
		for _, withBoundaryR5 := range []bool{true, false} {
			lbl := "with_r5_keeps_B33"
			if !withBoundaryR5 {
				lbl = "without_r5_revokes_B33"
			}
			subName := "layer2_p2_3_evicted_rec_rev_preserves_boundaryAfterRev_" + lbl
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "f2888888-1111-4aaa-8111-111111111101"
				sessB := "f2888888-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-35 * time.Second)
				tCreated := base.Add(5 * time.Second)
				tR4 := base.Add(12 * time.Second)
				tR5 := base.Add(13 * time.Second)
				tR6 := base.Add(14 * time.Second)
				tR6Late := base.Add(14100 * time.Millisecond)

				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 33, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						{"question": "更新対象の確認", "options": []string{"v1.2に更新", "保留"}, "is_multi_select": false},
						{"question": "最終確認", "options": []string{"送信", "取消"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r40-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenFullQ2 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/3: 更新対象の確認",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenR6Ambig := []string{
					"更新対象の確認",
					"",
					"> 1. v1.2に更新",
					"  2. 保留",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenR5Boundary := []string{
					"────────────────────────────────────────",
					"Question 1/1: 別の複数選択境界",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordBeforeReadHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, screenFullQ2, tR4, 4, sessB)
				waitHook(t, entered, subName+" beforeRead r4")

				s.observeVisibleAgyAsk(1, p, screenFullQ2, tR6, 6, sessA)
				s.noteAgyAskCleared(1)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordBeforeReadHook = nil

				st := s.mailAgyState(1)
				st.mu.Lock()
				if st.seenActiveKey != sessB+":33" {
					st.mu.Unlock()
					t.Fatalf("%s: precondition failed: expected B:33 committed, got %q", subName, st.seenActiveKey)
				}
				st.recMu.Lock()
				gotRev := st.recRecordedBasis.rev
				hasInhR6 := slices.Contains(st.recRecordedBasis.inheritedRevs, 6)
				st.recMu.Unlock()
				st.mu.Unlock()
				if gotRev != 4 || !hasInhR6 {
					t.Fatalf("%s: precondition failed: expected rev=4 inheriting r6, got rev=%d hasInhR6=%v", subName, gotRev, hasInhR6)
				}

				if withBoundaryR5 {
					s.observeVisibleAgyAsk(1, p, screenR5Boundary, tR5, 5, sessA)
					waitRecIdle(t, s, 1)
					s.noteAgyAskCleared(1)
					st.recMu.Lock()
					gotBoundaryAfter := st.recRecordedBasis.boundaryAfterRev
					st.recMu.Unlock()
					if gotBoundaryAfter != 5 {
						t.Fatalf("%s: precondition failed: expected recRecordedBasis.boundaryAfterRev=5, got %d", subName, gotBoundaryAfter)
					}
				}

				// Evict revFloors[4] via subsequent revs (17 total entries vs cap 16; all hint A vs live B -> no new commit).
				endRev := uint64(20)
				if !withBoundaryR5 {
					endRev = 21
				}
				for r := uint64(7); r <= endRev; r++ {
					s.observeVisibleAgyAsk(1, p, screenFullQ2, base.Add(time.Duration(15+r)*time.Second), r, sessA)
					waitRecIdle(t, s, 1)
					s.noteAgyAskCleared(1)
				}
				st.recMu.Lock()
				hasFloor4 := st.revFloors[4] != nil
				hasFloor6 := st.revFloors[6] != nil
				st.recMu.Unlock()
				if hasFloor4 || !hasFloor6 {
					t.Fatalf("%s: precondition failed: expected revFloors[4] evicted and revFloors[6] retained, got has4=%v has6=%v", subName, hasFloor4, hasFloor6)
				}

				// Late ambiguous r6 arrives after revFloors[4] was evicted.
				s.observeVisibleAgyAsk(1, p, screenR6Ambig, tR6Late, 6, sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if withBoundaryR5 {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: evicted revFloors[4] lost boundaryAfterRev=5 and allowed ambiguous r6 to revoke B:33 (R40 Layer-2 P2-3)", subName)
					}
					payload := "release-r40-l2-p2-3\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 1015}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r40-l2-p2-3\r"), msgID: 1016}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: without boundary r5, ambiguous inherited r6 must revoke B:33 (R40 Layer-2 P2-3 control): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 9. HQ pre-Astra fix 1: r9(A, 5) -> r10(B, 10) -> r11(incompatible single-select boundary) ->
		//    r12(B, 12, fresh first registration, recomputed=false) WITHOUT clear in between:
		//    - with r11: r10(10) MUST NOT leak across r11 onto fresh r12 -> B:34(11) releases!
		//    - without r11 control: r10(10) stays in the same step -> B:34(11) blocked (0B)!
		for _, withBoundaryR11 := range []bool{true, false} {
			lbl := "with_r11_boundary_releases"
			if !withBoundaryR11 {
				lbl = "without_r11_boundary_blocks_0B"
			}
			subName := "pre_astra_fix1_fresh_r12_after_r9_r10_" + lbl
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "f2999999-1111-4aaa-8111-111111111101"
				sessB := "f2999999-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tR9 := base.Add(5 * time.Second)
				tR10 := base.Add(10 * time.Second)
				tR11 := base.Add(10500 * time.Millisecond)
				tCreated := base.Add(11 * time.Second)
				tR12 := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 20, base.Add(2*time.Second), []map[string]any{
						{"question": "別件の確認A", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r40-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenAOther := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 画面の設問A",
					"",
					"> 1. そのまま",
					"  2. 変更",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenB := []string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBoundary := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 別の単一選択境界",
					"",
					"> 1. 続行",
					"  2. 中止",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				// r9(A, 5, mismatch) -> switch to live & hint B -> r10(B, 10, rejected by created=11).
				s.observeVisibleAgyAsk(1, p, screenAOther, tR9, 9, sessA)
				waitRecIdle(t, s, 1)
				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				s.observeVisibleAgyAsk(1, p, screenB, tR10, 10, sessB)
				waitRecIdle(t, s, 1)

				if withBoundaryR11 {
					s.observeVisibleAgyAsk(1, p, screenBoundary, tR11, 11, sessB)
					waitRecIdle(t, s, 1)
				}
				// Fresh first registration of r12(12) in the same episode (no clear, recomputed=false).
				s.observeVisibleAgyAsk(1, p, screenB, tR12, 12, sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if withBoundaryR11 {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: r10(10) leaked across boundary r11 onto fresh r12(12) and blocked B:34(11) (R40 pre-Astra fix 1)", subName)
					}
					payload := "release-r40-fix1\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 1017}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r40-fix1\r"), msgID: 1018}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: without boundary r11, r10(10) must hold B:34(11) (R40 pre-Astra fix 1 control): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 10. HQ pre-Astra fix 2: r2(A, 5) commits A:20 -> live B -> r4(12, clipped/unmatching
		//     preview screen under lagged hint A so revMatches[4]==false) -> r5(13, B Q2, hint B)
		//     paused before FD -> Esc/clear -> r5 resumes:
		//     clearAskStateLocked MUST preserve screenAskLaggedSwitchObs for this episode so
		//     r5 still enforces r4(12): created=12.5 blocked (0B), created=8 releases!
		for _, tc := range []struct {
			name        string
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "created12_5_blocked_0B", stepNum: 34, createdAt: 12500 * time.Millisecond, wantRelease: false},
			{name: "created8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
		} {
			subName := "pre_astra_fix2_clear_preserves_laggedSwitchObs_for_resumed_r5_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "f2aaaaaa-1111-4aaa-8111-111111111101"
				sessB := "f2aaaaaa-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tA := base.Add(5 * time.Second)
				tCreated := base.Add(tc.createdAt)
				tR4 := base.Add(12 * time.Second)
				tR5 := base.Add(13 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 20, base.Add(2*time.Second), []map[string]any{
						{"question": "画面の設問A", "options": []string{"そのまま", "変更"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tCreated, []map[string]any{
						{"question": "第1問の確認", "options": []string{"A案", "B案"}, "is_multi_select": false},
						{"question": "第2問の確認", "options": []string{"実行する", "保留する"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r40-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 画面の設問A",
					"",
					"> 1. そのまま",
					"  2. 変更",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				// Clipped/unmatching distinct prompt on r4: matches NEITHER A:20 NOR B's transcript questions
				// (so revMatches[4]==false and ONLY laggedSwitchObs carries t=12 across clear).
				screenR4Unmatched := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/2: 省略見切れプレビュー",
					"",
					"> 1. 仮選択肢1",
					"  2. 仮選択肢2",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ2 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/2: 第2問の確認",
					"",
					"> 1. 実行する",
					"  2. 保留する",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Submit All · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				// Precondition check: screenR4Unmatched MUST match neither A nor B questions.
				st := s.mailAgyState(1)
				aQs, _, _, _, _, aOK := st.cache.ReadLatestSnapshotMeta(home, sessA)
				bQs, _, _, _, _, bOK := st.cache.ReadLatestSnapshotMeta(home, sessB)
				if !aOK || !bOK {
					t.Fatalf("%s: precondition failed: failed to read transcripts aOK=%v bOK=%v", subName, aOK, bOK)
				}
				if agyVisibleScreenMatchesAnyQuestion(screenR4Unmatched, aQs) || agyVisibleScreenMatchesAnyQuestion(screenR4Unmatched, bQs) {
					t.Fatalf("%s: precondition failed: screenR4Unmatched must not match A or B questions", subName)
				}

				s.observeVisibleAgyAsk(1, p, screenA, tA, 2, sessA)
				waitRecIdle(t, s, 1)
				st.mu.Lock()
				if st.seenActiveKey != sessA+":20" {
					st.mu.Unlock()
					t.Fatalf("%s: precondition failed: A:20 must commit first, got %q", subName, st.seenActiveKey)
				}
				st.mu.Unlock()

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				s.observeVisibleAgyAsk(1, p, screenR4Unmatched, tR4, 4, sessA)

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordFDHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, screenBQ2, tR5, 5, sessB)
				waitHook(t, entered, subName+" fdHook r5")

				// Clear BEFORE r5 resumes: laggedSwitchByEpisode MUST remain available for r5's episode!
				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				s.noteAgyAskCleared(1)
				st.recMu.Lock()
				laggedLenAfterClear := len(st.laggedSwitchByEpisode[st.recActiveEpisode])
				st.recMu.Unlock()
				if laggedLenAfterClear == 0 {
					close(release)
					t.Fatalf("%s: precondition failed: clearAskStateLocked wiped laggedSwitchByEpisode before r5 resumed", subName)
				}

				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordFDHook = nil

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: expected B:33(created=8) release (R40 pre-Astra fix 2)", subName)
					}
					payload := "release-r40-fix2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 1019}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r40-fix2\r"), msgID: 1020}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: clear wiped laggedSwitchObs r4(12) before r5 resumed and leaked B:34(12.5) (R40 pre-Astra fix 2): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}
	})

	// R41 complete closure regression suite:
	//   1. Product P1-1: new episode footer(s) (1 footer OR 15 footers evicting r2/r4)
	//      while old ep1 r5 is paused -> ep1 laggedSwitch & frozenStepObs survive until r5 finishes.
	//   2. Product P1-2: same-step footer r3(10, B/B heading+footer only) -> r4(12, Q1) -> r5(13, Q2)
	//      enforces t=10 on r5 too (created=11 blocked 0B, created=8 releases).
	//   3. Product P2-1: clear external boundary r11(10.5) lifts fresh r12(12) regardless of A commit
	//      or initial B-only (created=11 releases; no-r11 control blocks 0B).
	//   4. Product P2-2: clear external boundary r11 being B's first live confirmation (after FD-unknown
	//      r10 OR directly r9 -> r11 -> r12) is excluded from r12 (created=11 releases).
	//   5. Layer-2 P1-1: post-clear late r3(10) revoking r5 also prevents queued sibling r6 from
	//      re-committing B:34(11) while leaving B:33(8) released.
	//   6. Layer-2 P1-2: time-rejected Q2 r5 persists stepTimeRef(r4, 12) across clear so same-rev
	//      retry r5(13.1) still blocks B:34(12.5) (0B) while releasing B:33(8).
	//   7. Layer-2 P1-3: out-of-range evicted r6 does NOT suppress r3(10) revocation across intact
	//      r3..r5 (created=11 revoked 0B, created=8 stays released).
	//   8. Layer-2 P2-1: late boundary r11 arriving while r12 pauses beforeRead excludes r10's true
	//      sourceRev from recEpisodeSessionFirstAt (with r11 releases, without r11 blocks 0B).
	t.Run("r41_complete_closure", func(t *testing.T) {
		waitHook := func(t *testing.T, ch <-chan struct{}, label string) {
			t.Helper()
			select {
			case <-ch:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for hook: %s", label)
			}
		}

		// 1a. Product P1-1 (clipped r4 + single new-episode footer r7):
		//     r2(A:20 commit) -> live B -> r4(12, clipped unmatched, hint A) -> r5(13, B Q2, paused FD) ->
		//     clear -> new ep2 r7(14, B/B Toggle footer only) -> clear -> r5 resumes:
		//     created=12.5 blocked (0B), created=8 releases!
		for _, tc := range []struct {
			name        string
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "created12_5_blocked_0B", stepNum: 34, createdAt: 12500 * time.Millisecond, wantRelease: false},
			{name: "created8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
		} {
			subName := "product_p1_1_new_ep_single_footer_preserves_lagged_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "f3111111-1111-4aaa-8111-111111111101"
				sessB := "f3111111-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tA := base.Add(5 * time.Second)
				tCreated := base.Add(tc.createdAt)
				tR4 := base.Add(12 * time.Second)
				tR5 := base.Add(13 * time.Second)
				tR7 := base.Add(14 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 20, base.Add(2*time.Second), []map[string]any{
						{"question": "画面の設問A", "options": []string{"そのまま", "変更"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tCreated, []map[string]any{
						{"question": "第1問の確認", "options": []string{"A案", "B案"}, "is_multi_select": false},
						{"question": "第2問の確認", "options": []string{"実行する", "保留する"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r41-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 画面の設問A",
					"",
					"> 1. そのまま",
					"  2. 変更",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenR4Clipped := []string{
					"省略プレビュー...",
					"",
					"> 1. 仮候補1...",
					"  2. 仮候補2...",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ2 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/2: 第2問の確認",
					"",
					"> 1. 実行する",
					"  2. 保留する",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Submit All · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenFooterOnly := []string{
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				s.observeVisibleAgyAsk(1, p, screenA, tA, 2, sessA)
				waitRecIdle(t, s, 1)
				st := s.mailAgyState(1)
				st.mu.Lock()
				if st.seenActiveKey != sessA+":20" {
					st.mu.Unlock()
					t.Fatalf("%s: precondition failed: A:20 must commit first, got %q", subName, st.seenActiveKey)
				}
				st.mu.Unlock()

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				s.observeVisibleAgyAsk(1, p, screenR4Clipped, tR4, 4, sessA)

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordFDHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, screenBQ2, tR5, 5, sessB)
				waitHook(t, entered, subName+" fdHook r5")

				// Clear ep1, start new ep2 with footer-only r7, clear ep2, then resume r5.
				s.noteAgyAskCleared(1)
				s.observeVisibleAgyAsk(1, p, screenFooterOnly, tR7, 7, sessB)
				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				s.noteAgyAskCleared(1)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordFDHook = nil

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: expected B:33(created=8) release (R41 Product P1-1a)", subName)
					}
					payload := "release-r41-p1-1a\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 1021}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r41-p1-1a\r"), msgID: 1022}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: new episode r7 wiped ep1 laggedSwitchObs before r5 resumed and leaked B:34(12.5) (R41 Product P1-1a): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 1b. Product P1-1 (complete r4 evicted by 15 new-episode footers r7..r21):
		//     r2(A:20 commit) -> live B -> r4(12, complete Q1, hint A) -> r5(13, B Q2, paused FD) ->
		//     clear -> new ep2 r7..r21 (15 footers evicting r2 & r4 from revFloors) -> clear -> r5 resumes:
		//     frozenStepObsByEpisode[ep1] + laggedSwitchByEpisode[ep1] MUST preserve r4(12):
		//     created=12.5 blocked (0B), created=8 releases!
		for _, tc := range []struct {
			name        string
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "created12_5_blocked_0B", stepNum: 34, createdAt: 12500 * time.Millisecond, wantRelease: false},
			{name: "created8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
		} {
			subName := "product_p1_1_new_ep_15_footers_evict_r4_frozen_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "f3111111-3333-4ccc-8333-333333333303"
				sessB := "f3111111-4444-4ddd-8444-444444444404"
				base := time.Now().Add(-35 * time.Second)
				tA := base.Add(5 * time.Second)
				tCreated := base.Add(tc.createdAt)
				tR4 := base.Add(12 * time.Second)
				tR5 := base.Add(13 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 20, base.Add(2*time.Second), []map[string]any{
						{"question": "画面の設問A", "options": []string{"そのまま", "変更"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tCreated, []map[string]any{
						{"question": "第1問の確認", "options": []string{"A案", "B案"}, "is_multi_select": false},
						{"question": "第2問の確認", "options": []string{"実行する", "保留する"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r41-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 画面の設問A",
					"",
					"> 1. そのまま",
					"  2. 変更",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ1 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/2: 第1問の確認",
					"",
					"> 1. A案",
					"  2. B案",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ2 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/2: 第2問の確認",
					"",
					"> 1. 実行する",
					"  2. 保留する",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Submit All · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenFooterOnly := []string{
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				s.observeVisibleAgyAsk(1, p, screenA, tA, 2, sessA)
				waitRecIdle(t, s, 1)
				st := s.mailAgyState(1)
				st.mu.Lock()
				if st.seenActiveKey != sessA+":20" {
					st.mu.Unlock()
					t.Fatalf("%s: precondition failed: A:20 must commit first, got %q", subName, st.seenActiveKey)
				}
				st.mu.Unlock()

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				s.observeVisibleAgyAsk(1, p, screenBQ1, tR4, 4, sessA)

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordFDHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, screenBQ2, tR5, 5, sessB)
				waitHook(t, entered, subName+" fdHook r5")

				st.recMu.Lock()
				ep1 := st.recActiveEpisode
				st.recMu.Unlock()

				s.noteAgyAskCleared(1)
				for r := uint64(7); r <= 21; r++ {
					s.observeVisibleAgyAsk(1, p, screenFooterOnly, base.Add(time.Duration(14+r-7)*time.Second), r, sessB)
				}
				st.recMu.Lock()
				hasFloor2 := st.revFloors[2] != nil
				hasFloor4 := st.revFloors[4] != nil
				frozenR4 := false
				for _, fo := range st.frozenStepObsByEpisode[ep1] {
					if fo.rev == 4 {
						frozenR4 = true
						break
					}
				}
				st.recMu.Unlock()
				if hasFloor2 || hasFloor4 || !frozenR4 {
					close(release)
					t.Fatalf("%s: precondition failed: expected r2/r4 evicted and r4 frozen for ep1, got has2=%v has4=%v frozenR4=%v", subName, hasFloor2, hasFloor4, frozenR4)
				}

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				s.noteAgyAskCleared(1)
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordFDHook = nil

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: expected B:33(created=8) release (R41 Product P1-1b)", subName)
					}
					payload := "release-r41-p1-1b\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 1023}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r41-p1-1b\r"), msgID: 1024}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: 15 new-ep footers evicted r4 and leaked B:34(12.5) (R41 Product P1-1b): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 2. Product P1-2: initial B only -> r3(10, heading+Next footer only, no options) ->
		//    r4(12, complete Q1) -> r5(13, complete Q2) -> Esc/clear:
		//    r3's footer time t=10 MUST propagate across Q1 to Q2 r5:
		//    created=11 blocked (0B), created=8 releases!
		for _, tc := range []struct {
			name        string
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "created11_blocked_0B", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "created8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
		} {
			subName := "product_p1_2_step_footer_r3_applies_to_q2_r5_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessB := "f3222222-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tR3 := base.Add(10 * time.Second)
				tCreated := base.Add(tc.createdAt)
				tR4 := base.Add(12 * time.Second)
				tR5 := base.Add(13 * time.Second)

				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tCreated, []map[string]any{
						{"question": "第1問の確認", "options": []string{"A案", "B案"}, "is_multi_select": false},
						{"question": "第2問の確認", "options": []string{"実行する", "保留する"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r41-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				// Heading + Next footer + status only (zero option rows -> footer-only observation).
				screenR3FooterOnly := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/2: 第1問の確認",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ1 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/2: 第1問の確認",
					"",
					"> 1. A案",
					"  2. B案",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ2 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/2: 第2問の確認",
					"",
					"> 1. 実行する",
					"  2. 保留する",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Submit All · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				if _, v := agyAnalyzeLines(screenR3FooterOnly); v.valid() {
					t.Fatalf("%s: precondition failed: screenR3FooterOnly must be footer-only (!v.valid())", subName)
				}

				// Static rev=3 during r3 footer live-FD attribution.
				s.observeVisibleAgyAsk(1, p, screenR3FooterOnly, tR3, 3, sessB)
				waitRecIdle(t, s, 1)
				s.observeVisibleAgyAsk(1, p, screenBQ1, tR4, 4, sessB)
				waitRecIdle(t, s, 1)
				s.observeVisibleAgyAsk(1, p, screenBQ2, tR5, 5, sessB)
				waitRecIdle(t, s, 1)
				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				s.noteAgyAskCleared(1)

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: expected B:33(created=8) release (R41 Product P1-2)", subName)
					}
					payload := "release-r41-p1-2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 1025}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r41-p1-2\r"), msgID: 1026}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: same-step footer r3(10) lost on Q2 r5 and leaked B:34(11) (R41 Product P1-2): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 3. Product P2-1: clear external boundary r11(10.5) lifts fresh r12(12) for B:34(created=11)
		//    both when A:20 pre-committed AND when initial B-only; no-r11 control stays blocked (0B).
		for _, tc := range []struct {
			name            string
			withPreCommitA  bool
			withBoundaryR11 bool
			wantRelease     bool
		}{
			{name: "A_precommitted_with_r11_releases", withPreCommitA: true, withBoundaryR11: true, wantRelease: true},
			{name: "initial_B_only_with_r11_releases", withPreCommitA: false, withBoundaryR11: true, wantRelease: true},
			{name: "initial_B_only_without_r11_blocks_0B", withPreCommitA: false, withBoundaryR11: false, wantRelease: false},
		} {
			subName := "product_p2_1_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "f3333333-1111-4aaa-8111-111111111101"
				sessB := "f3333333-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tR9 := base.Add(5 * time.Second)
				tR10 := base.Add(10 * time.Second)
				tR11 := base.Add(10500 * time.Millisecond)
				tCreated := base.Add(11 * time.Second)
				tR12 := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 20, base.Add(2*time.Second), []map[string]any{
						{"question": "画面の設問A", "options": []string{"そのまま", "変更"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r41-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				startSess := sessB
				if tc.withPreCommitA {
					startSess = sessA
				}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, startSess)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 画面の設問A",
					"",
					"> 1. そのまま",
					"  2. 変更",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenB := []string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBoundary := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 別の単一選択境界",
					"",
					"> 1. 続行",
					"  2. 中止",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				if tc.withPreCommitA {
					s.observeVisibleAgyAsk(1, p, screenA, tR9, 9, sessA)
					waitRecIdle(t, s, 1)
					st := s.mailAgyState(1)
					st.mu.Lock()
					if st.seenActiveKey != sessA+":20" {
						st.mu.Unlock()
						t.Fatalf("%s: precondition failed: A:20 must commit first, got %q", subName, st.seenActiveKey)
					}
					st.mu.Unlock()
					presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
					if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
						t.Fatal(err)
					}
				}

				s.observeVisibleAgyAsk(1, p, screenB, tR10, 10, sessB)
				waitRecIdle(t, s, 1)
				if tc.withBoundaryR11 {
					s.observeVisibleAgyAsk(1, p, screenBoundary, tR11, 11, sessB)
					waitRecIdle(t, s, 1)
				}
				s.observeVisibleAgyAsk(1, p, screenB, tR12, 12, sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: clear external boundary r11 failed to lift fresh r12(12) for B:34(11) (R41 Product P2-1)", subName)
					}
					payload := "release-r41-p2-1\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 1027}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r41-p2-1\r"), msgID: 1028}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: without boundary r11, r10(10) must hold B:34(11) (R41 Product P2-1 control): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 4. Product P2-2: clear external boundary r11(10.5) is B's first live confirmation
		//    (a: after FD-unknown r10, b: directly r9 -> r11 -> r12):
		//    r11's time 10.5 MUST NOT pin B's subsequent distinct step r12(12) -> B:34(11) releases!
		for _, withFDUnknownR10 := range []bool{true, false} {
			lbl := "after_fd_unknown_r10_releases"
			if !withFDUnknownR10 {
				lbl = "direct_r9_r11_r12_releases"
			}
			subName := "product_p2_2_r11_first_live_B_" + lbl
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "f3444444-1111-4aaa-8111-111111111101"
				sessB := "f3444444-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tR9 := base.Add(5 * time.Second)
				tR10 := base.Add(10 * time.Second)
				tR11 := base.Add(10500 * time.Millisecond)
				tCreated := base.Add(11 * time.Second)
				tR12 := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 20, base.Add(2*time.Second), []map[string]any{
						{"question": "別件の確認A", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r41-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 画面の設問A",
					"",
					"> 1. そのまま",
					"  2. 変更",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenB := []string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBoundary := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 別の単一選択境界",
					"",
					"> 1. 続行",
					"  2. 中止",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				s.observeVisibleAgyAsk(1, p, screenA, tR9, 9, sessA)
				waitRecIdle(t, s, 1)

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				lockA := filepath.Join(presDir, sessA+".lock")
				lockB := filepath.Join(presDir, sessB+".lock")
				tmpLock := filepath.Join(home, "tmp-r41-p2-2.lock")
				if withFDUnknownR10 {
					if err := os.Rename(lockA, tmpLock); err != nil {
						t.Fatal(err)
					}
					s.observeVisibleAgyAsk(1, p, screenB, tR10, 10, sessB)
					waitRecIdle(t, s, 1)
					if err := os.Rename(tmpLock, lockB); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := os.Rename(lockA, lockB); err != nil {
						t.Fatal(err)
					}
				}

				// r11(10.5) is B's first live confirmation, then r12(12) arrives.
				s.observeVisibleAgyAsk(1, p, screenBoundary, tR11, 11, sessB)
				waitRecIdle(t, s, 1)
				s.observeVisibleAgyAsk(1, p, screenB, tR12, 12, sessB)
				waitRecIdle(t, s, 1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
					t.Fatalf("%s: clear external boundary r11(10.5) leaked onto distinct B step r12(12) and blocked B:34(11) (R41 Product P2-2)", subName)
				}
				payload := "release-r41-p2-2\r"
				if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 1029}); !written || werr != nil {
					t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
				}
				waitPromptCondition(t, func() bool {
					b, _ := os.ReadFile(capPath)
					return strings.Contains(string(b), payload)
				})
			})
		}

		// 5. Layer-2 P1-1: r2(A mismatch) -> live B -> r4(12, Q1, hint A) -> r5(13, Q2, paused beforeRead) ->
		//    queue r6(14, Q1 redraw, B/B) -> clear -> r5 commits -> r6 pauses before FD ->
		//    late r3(10, Q1, hint A) revokes B:34 -> r6 resumes:
		//    created=11 MUST stay blocked (0B) even after r6 finishes; created=8 MUST release!
		for _, tc := range []struct {
			name        string
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "created11_blocked_0B", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "created8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
		} {
			subName := "layer2_p1_1_post_clear_late_r3_blocks_queued_r6_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "f3555555-1111-4aaa-8111-111111111101"
				sessB := "f3555555-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tA := base.Add(5 * time.Second)
				tR3 := base.Add(10 * time.Second)
				tCreated := base.Add(tc.createdAt)
				tR4 := base.Add(12 * time.Second)
				tR5 := base.Add(13 * time.Second)
				tR6 := base.Add(14 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 20, base.Add(2*time.Second), []map[string]any{
						{"question": "別件の確認A", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tCreated, []map[string]any{
						{"question": "第1問の確認", "options": []string{"A案", "B案"}, "is_multi_select": false},
						{"question": "第2問の確認", "options": []string{"実行する", "保留する"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r41-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 画面の設問A",
					"",
					"> 1. そのまま",
					"  2. 変更",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ1 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/2: 第1問の確認",
					"",
					"> 1. A案",
					"  2. B案",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ2 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/2: 第2問の確認",
					"",
					"> 1. 実行する",
					"  2. 保留する",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Submit All · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				s.observeVisibleAgyAsk(1, p, screenA, tA, 2, sessA)
				waitRecIdle(t, s, 1)
				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				if err := os.Rename(filepath.Join(presDir, sessA+".lock"), filepath.Join(presDir, sessB+".lock")); err != nil {
					t.Fatal(err)
				}
				s.observeVisibleAgyAsk(1, p, screenBQ1, tR4, 4, sessA)
				waitRecIdle(t, s, 1)

				r5ReadEntered := make(chan struct{})
				r5ReadRelease := make(chan struct{})
				var r5Once sync.Once
				s.agyRecordBeforeReadHook = func() {
					r5Once.Do(func() {
						close(r5ReadEntered)
						<-r5ReadRelease
					})
				}
				s.observeVisibleAgyAsk(1, p, screenBQ2, tR5, 5, sessB)
				waitHook(t, r5ReadEntered, subName+" beforeRead r5")

				// Queue r6 while r5 is reading, install FD pause for r6, then clear and release r5.
				r6FDEntered := make(chan struct{})
				r6FDRelease := make(chan struct{})
				var r6Once sync.Once
				s.agyRecordFDHook = func() {
					r6Once.Do(func() {
						close(r6FDEntered)
						<-r6FDRelease
					})
				}
				s.observeVisibleAgyAsk(1, p, screenBQ1, tR6, 6, sessB)
				s.noteAgyAskCleared(1)
				close(r5ReadRelease)
				// Wait until r5 finished committing and r6 entered FD hook (r6 does not hold st.mu).
				waitHook(t, r6FDEntered, subName+" fdHook r6")

				st := s.mailAgyState(1)
				wantKey := fmt.Sprintf("%s:%d", sessB, tc.stepNum)
				st.mu.Lock()
				gotKey := st.seenActiveKey
				st.mu.Unlock()
				if gotKey != wantKey {
					close(r6FDRelease)
					t.Fatalf("%s: precondition failed: expected r5 to commit %s before late r3, got %q", subName, wantKey, gotKey)
				}

				// Late r3(10, Q1, hint A) arrives while r6 is paused before FD.
				s.observeVisibleAgyAsk(1, p, screenBQ1, tR3, 3, sessA)
				if !tc.wantRelease {
					st.recMu.Lock()
					_, revoked := st.recRevokedKeys[wantKey]
					st.recMu.Unlock()
					if !revoked {
						close(r6FDRelease)
						t.Fatalf("%s: precondition failed: expected late r3(10) to revoke %s", subName, wantKey)
					}
				}
				close(r6FDRelease)
				waitRecIdle(t, s, 1)
				s.agyRecordBeforeReadHook = nil
				s.agyRecordFDHook = nil
				s.noteAgyAskCleared(1)

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: expected B:33(created=8) release (R41 Layer-2 P1-1)", subName)
					}
					payload := "release-r41-l2-p1-1\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 1030}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r41-l2-p1-1\r"), msgID: 1031}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: queued r6 re-committed revoked B:34(11) after post-clear late r3(10) (R41 Layer-2 P1-1): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 6. Layer-2 P1-2: initial B only -> r4(12, Q1) & r5(13, Q2) both rejected on created=12.5 ->
		//    clear -> same-rev retry r5(13.1, Q2):
		//    revFloors[5].stepTimeRefs MUST preserve r4(12) across clear:
		//    created=12.5 stays blocked (0B), created=8 releases!
		for _, tc := range []struct {
			name        string
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "created12_5_blocked_0B", stepNum: 34, createdAt: 12500 * time.Millisecond, wantRelease: false},
			{name: "created8_releases", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
		} {
			subName := "layer2_p1_2_time_rejected_r5_post_clear_retry_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessB := "f3666666-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tCreated := base.Add(tc.createdAt)
				tR4 := base.Add(12 * time.Second)
				tR5 := base.Add(13 * time.Second)
				tR5Retry := base.Add(13100 * time.Millisecond)

				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tCreated, []map[string]any{
						{"question": "第1問の確認", "options": []string{"A案", "B案"}, "is_multi_select": false},
						{"question": "第2問の確認", "options": []string{"実行する", "保留する"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r41-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenBQ1 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/2: 第1問の確認",
					"",
					"> 1. A案",
					"  2. B案",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ2 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/2: 第2問の確認",
					"",
					"> 1. 実行する",
					"  2. 保留する",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Submit All · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				s.observeVisibleAgyAsk(1, p, screenBQ1, tR4, 4, sessB)
				waitRecIdle(t, s, 1)
				s.observeVisibleAgyAsk(1, p, screenBQ2, tR5, 5, sessB)
				waitRecIdle(t, s, 1)
				s.noteAgyAskCleared(1)

				// Retry r5 alone after clear in a fresh episode.
				s.observeVisibleAgyAsk(1, p, screenBQ2, tR5Retry, 5, sessB)
				waitRecIdle(t, s, 1)
				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				s.noteAgyAskCleared(1)

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: expected B:33(created=8) release (R41 Layer-2 P1-2)", subName)
					}
					payload := "release-r41-l2-p1-2\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 1032}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r41-l2-p1-2\r"), msgID: 1033}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: post-clear same-rev retry r5 lost Q1 r4(12) and leaked B:34(12.5) (R41 Layer-2 P1-2): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 7. Layer-2 P1-3: live always B -> r6(14, Q2, hint A) & clear ->
		//    r3(11.5, Q1, hint A) -> r4(12, Q1, hint A) -> r5(13, Q2, B/B) commits -> clear ->
		//    r7..r19 (13 revs, hint A, Q2) evict ONLY r6 (r3/r4/r5 intact) ->
		//    late r3(10, Q1, hint A):
		//    created=11 MUST be revoked (0B), created=8 MUST stay released!
		for _, tc := range []struct {
			name        string
			stepNum     int
			createdAt   time.Duration
			wantRelease bool
		}{
			{name: "created11_revoked_0B", stepNum: 34, createdAt: 11 * time.Second, wantRelease: false},
			{name: "created8_stays_released", stepNum: 33, createdAt: 8 * time.Second, wantRelease: true},
		} {
			subName := "layer2_p1_3_out_of_range_evicted_r6_does_not_suppress_r3_revoke_" + tc.name
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "f3777777-1111-4aaa-8111-111111111101"
				sessB := "f3777777-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-35 * time.Second)
				tR3Late := base.Add(10 * time.Second)
				tCreated := base.Add(tc.createdAt)
				tR3Init := base.Add(11500 * time.Millisecond)
				tR4 := base.Add(12 * time.Second)
				tR5 := base.Add(13 * time.Second)
				tR6 := base.Add(14 * time.Second)

				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, tc.stepNum, tCreated, []map[string]any{
						{"question": "第1問の確認", "options": []string{"A案", "B案"}, "is_multi_select": false},
						{"question": "第2問の確認", "options": []string{"実行する", "保留する"}, "is_multi_select": false},
					}),
				})

				s := newTestServer(t, "mail-r41-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessB)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenBQ1 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/2: 第1問の確認",
					"",
					"> 1. A案",
					"  2. B案",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · → Next · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBQ2 := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 2/2: 第2問の確認",
					"",
					"> 1. 実行する",
					"  2. 保留する",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Submit All · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				// First register r6(hint A) so it is at the front of revFloorsOrder.
				s.observeVisibleAgyAsk(1, p, screenBQ2, tR6, 6, sessA)
				waitRecIdle(t, s, 1)
				s.noteAgyAskCleared(1)

				// Now r3(11.5) -> r4(12) -> r5(13) commits B:34/B:33.
				s.observeVisibleAgyAsk(1, p, screenBQ1, tR3Init, 3, sessA)
				waitRecIdle(t, s, 1)
				s.observeVisibleAgyAsk(1, p, screenBQ1, tR4, 4, sessA)
				waitRecIdle(t, s, 1)
				s.observeVisibleAgyAsk(1, p, screenBQ2, tR5, 5, sessB)
				waitRecIdle(t, s, 1)

				st := s.mailAgyState(1)
				wantKey := fmt.Sprintf("%s:%d", sessB, tc.stepNum)
				st.mu.Lock()
				gotKey := st.seenActiveKey
				st.mu.Unlock()
				if gotKey != wantKey {
					t.Fatalf("%s: precondition failed: expected r5 to commit %s, got %q", subName, wantKey, gotKey)
				}
				s.noteAgyAskCleared(1)

				// Register 13 revs r7..r19 (hint A vs live B -> no new commit) so ONLY r6 is evicted (1+3+13=17 > 16).
				for r := uint64(7); r <= 19; r++ {
					s.observeVisibleAgyAsk(1, p, screenBQ2, base.Add(time.Duration(15+r-7)*time.Second), r, sessA)
					waitRecIdle(t, s, 1)
					s.noteAgyAskCleared(1)
				}
				st.recMu.Lock()
				has6 := st.revFloors[6] != nil
				has3 := st.revFloors[3] != nil
				has4 := st.revFloors[4] != nil
				has5 := st.revFloors[5] != nil
				st.recMu.Unlock()
				if has6 || !has3 || !has4 || !has5 {
					t.Fatalf("%s: precondition failed: expected ONLY r6 evicted and r3/r4/r5 intact, got has6=%v has3=%v has4=%v has5=%v", subName, has6, has3, has4, has5)
				}

				// Late r3(10, Q1, hint A) arrives.
				s.observeVisibleAgyAsk(1, p, screenBQ1, tR3Late, 3, sessA)
				waitRecIdle(t, s, 1)
				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				s.noteAgyAskCleared(1)

				if tc.wantRelease {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: expected B:33(created=8) to stay released (R41 Layer-2 P1-3)", subName)
					}
					payload := "release-r41-l2-p1-3\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 1034}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r41-l2-p1-3\r"), msgID: 1035}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: out-of-range evicted r6 suppressed r3(10) revocation of B:34(11) (R41 Layer-2 P1-3): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}

		// 8. Layer-2 P2-1: r9(5, A/A mismatch) -> r10(10, B multi-select, FD unknown) ->
		//    restore live B -> r12(12, B multi-select, paused beforeRead) ->
		//    (with_r11: r11(10.5, incompatible single-select boundary) arrives) -> r12 resumes:
		//    - with r11: r10's true sourceRev=10 is separated by r11 -> B:34(11) releases!
		//    - without r11 control: r10(10) stays active -> B:34(11) blocked (0B)!
		for _, withBoundaryR11 := range []bool{true, false} {
			lbl := "with_r11_releases"
			if !withBoundaryR11 {
				lbl = "without_r11_blocks_0B"
			}
			subName := "layer2_p2_1_late_r11_excludes_r10_source_rev_" + lbl
			t.Run(subName, func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sessA := "f3888888-1111-4aaa-8111-111111111101"
				sessB := "f3888888-2222-4bbb-8222-222222222202"
				base := time.Now().Add(-25 * time.Second)
				tR9 := base.Add(5 * time.Second)
				tR10 := base.Add(10 * time.Second)
				tR11 := base.Add(10500 * time.Millisecond)
				tCreated := base.Add(11 * time.Second)
				tR12 := base.Add(12 * time.Second)

				writeServerAgyTranscript(t, home, sessA, []string{
					agyTranscriptAskJSONAt(t, 20, base.Add(2*time.Second), []map[string]any{
						{"question": "別件の確認A", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
					}),
				})
				writeServerAgyTranscript(t, home, sessB, []string{
					agyTranscriptAskJSONAt(t, 34, tCreated, []map[string]any{
						{"question": "更新対象の確認", "options": []string{"Web", "API"}, "is_multi_select": true},
					}),
				})

				s := newTestServer(t, "mail-r41-"+subName)
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, capPath := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessA)
				defer s.sup.KillAll()
				s.sup.RestoreMailInputTimes(map[int]int64{1: 1})

				screenA := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 画面の設問A",
					"",
					"> 1. そのまま",
					"  2. 変更",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenB := []string{
					"────────────────────────────────────────",
					"Question 1/1: 更新対象の確認",
					"",
					"> 1. [ ] Web",
					"  2. [ ] API",
					"",
					"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				screenBoundary := []string{
					"Question",
					"────────────────────────────────────────",
					"Question 1/1: 別の単一選択境界",
					"",
					"> 1. 続行",
					"  2. 中止",
					"  3. Write-in...",
					"",
					"  ↑/↓ Navigate · enter Select · esc Skip",
					"esc to cancel                         auto · Gemini Neon · high",
				}

				s.observeVisibleAgyAsk(1, p, screenA, tR9, 9, sessA)
				waitRecIdle(t, s, 1)

				presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
				lockA := filepath.Join(presDir, sessA+".lock")
				lockB := filepath.Join(presDir, sessB+".lock")
				tmpLock := filepath.Join(home, "tmp-r41-l2-p2-1.lock")
				if err := os.Rename(lockA, tmpLock); err != nil {
					t.Fatal(err)
				}
				s.observeVisibleAgyAsk(1, p, screenB, tR10, 10, sessB)
				waitRecIdle(t, s, 1)

				if err := os.Rename(tmpLock, lockB); err != nil {
					t.Fatal(err)
				}
				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				s.agyRecordBeforeReadHook = func() {
					once.Do(func() {
						close(entered)
						<-release
					})
				}
				s.observeVisibleAgyAsk(1, p, screenB, tR12, 12, sessB)
				waitHook(t, entered, subName+" beforeRead r12")

				if withBoundaryR11 {
					s.observeVisibleAgyAsk(1, p, screenBoundary, tR11, 11, sessB)
				}
				close(release)
				waitRecIdle(t, s, 1)
				s.agyRecordBeforeReadHook = nil

				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				if withBoundaryR11 {
					if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, sessB, true); blocked {
						t.Fatalf("%s: late boundary r11 failed to exclude r10(10) from r12(12) because sourceRev was misattributed to r12 (R41 Layer-2 P2-1)", subName)
					}
					payload := "release-r41-l2-p2-1\r"
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte(payload), msgID: 1036}); !written || werr != nil {
						t.Fatalf("%s: deliverMailWrite failed: written=%v err=%v", subName, written, werr)
					}
					waitPromptCondition(t, func() bool {
						b, _ := os.ReadFile(capPath)
						return strings.Contains(string(b), payload)
					})
				} else {
					if written, werr := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("must-hold-r41-l2-p2-1\r"), msgID: 1037}); written || !errors.Is(werr, runtime.ErrMailInputActive) {
						t.Fatalf("%s: without boundary r11, r10(10) must hold B:34(11) (R41 Layer-2 P2-1 control): written=%v err=%v", subName, written, werr)
					}
					if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
						t.Fatalf("%s: leaked PTY bytes: %q err=%v", subName, b, err)
					}
				}
			})
		}
	})

	// (3i) R12 P1-E: while async recording is paused in agyRecordFDHook,
	//   (1) a queued complete multi-select snapshot MUST NOT be overwritten by a
	//       Toggle-footer-only partial frame (0 option rows);
	//   (2) a queued matchable snapshot recorded with empty capturedSess ("")
	//       MUST NOT be overwritten by an unmatchable options-less Write-in
	//       frame with a known capturedSess (and vice versa).
	t.Run("p1_e_matchable_pending_snapshot_survives_unmatchable_footer_and_empty_sess", func(t *testing.T) {
		// Case 1: complete multi-select queued -> Toggle-footer-only partial frame -> Esc -> records & opens!
		t.Run("multi_select_footer_only", func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sess := "daaaaaaa-eeee-4111-8111-111111111111"
			t33 := time.Now().Add(-5 * time.Second)
			writeServerAgyTranscript(t, home, sess, []string{
				agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
					{"question": "複数選択の上書き保護", "options": []string{"Web", "API"}, "is_multi_select": true},
				}),
			})
			s := newTestServer(t, "mail-r12-p1-e-multi")
			s.mailCh = make(chan mailWrite, 4)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, _ := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
			defer s.sup.KillAll()

			entered := make(chan struct{}, 1)
			release := make(chan struct{})
			var firstCall atomic.Bool
			s.agyRecordFDHook = func() {
				if firstCall.CompareAndSwap(false, true) {
					entered <- struct{}{}
					<-release
				}
			}

			// First observation (footer-only) enters hook and pauses worker.
			footerOnlyMulti := []string{
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			fullMulti := []string{
				"────────────────────────────────────────",
				"Question 1/1: 複数選択の上書き保護",
				"",
				"> 1. [ ] Web",
				"  2. [ ] API",
				"",
				"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
				"esc to cancel                         auto · Gemini Neon · high",
			}
			if agyLinesCanMatchTranscript(footerOnlyMulti) {
				t.Fatal("Toggle-footer-only partial frame must NOT be marked matchable (R12 P1-E)")
			}
			s.observeVisibleAgyAsk(1, p, footerOnlyMulti, time.Now(), 1, sess)
			<-entered

			// Queue complete multi-select snapshot, then attempt to overwrite with
			// Toggle-footer-only frame, then user Esc's to strict idle.
			s.observeVisibleAgyAsk(1, p, fullMulti, time.Now(), 2, sess)
			s.observeVisibleAgyAsk(1, p, footerOnlyMulti, time.Now(), 3, sess)
			paintScreen(p, idleScreen)
			p.ReplayHistory("")
			close(release)
			waitRecIdle(t, s, 1)

			if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
				t.Fatal("Toggle-footer-only partial frame overwrote queued complete multi-select snapshot (R12 P1-E)")
			}
		})

		// Case 2: empty capturedSess ("") queued complete snapshot -> known sess
		// options-less Write-in (and reverse order) -> MUST NOT overwrite!
		for _, emptyFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("empty_sess_first_%v", emptyFirst), func(t *testing.T) {
				teststate.Lock(t)
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", home)
				sess := "daaaaaaa-eeee-4222-8222-222222222222"
				t33 := time.Now().Add(-5 * time.Second)
				writeServerAgyTranscript(t, home, sess, []string{
					agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
						{"question": "同文面の確認質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
					}),
				})
				s := newTestServer(t, fmt.Sprintf("mail-r12-p1-e-sess-%v", emptyFirst))
				s.mailCh = make(chan mailWrite, 4)
				s.mailInFlight = map[int64]bool{}
				s.jobInFlight = map[string]bool{}
				p, _ := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sess)
				defer s.sup.KillAll()

				entered := make(chan struct{}, 1)
				release := make(chan struct{})
				var firstCall atomic.Bool
				s.agyRecordFDHook = func() {
					if firstCall.CompareAndSwap(false, true) {
						entered <- struct{}{}
						<-release
					}
				}

				noOptWriteIn := []string{
					"Your answer:",
					"入力中",
					"enter Submit · esc Back",
					"esc to cancel                         auto · Gemini Neon · high",
				}
				fullSingle := strings.Split(askScreen, "\n")
				firstSess, secondSess := "", sess
				if !emptyFirst {
					firstSess, secondSess = sess, ""
				}
				// Pause worker on an initial unmatchable frame.
				s.observeVisibleAgyAsk(1, p, noOptWriteIn, time.Now(), 1, firstSess)
				<-entered
				// Queue full single-select snapshot with firstSess, then try to
				// overwrite with unmatchable noOptWriteIn using secondSess.
				s.observeVisibleAgyAsk(1, p, fullSingle, time.Now(), 2, firstSess)
				s.observeVisibleAgyAsk(1, p, noOptWriteIn, time.Now(), 3, secondSess)
				paintScreen(p, idleScreen)
				p.ReplayHistory("")
				close(release)
				waitRecIdle(t, s, 1)

				if _, blocked := s.agyAskBlockingDeliveryBound(1, p, 0, nil, "", false); blocked {
					t.Fatalf("emptyFirst=%v: unmatchable Write-in overwrote matchable snapshot across empty/known sess (R12 P1-E)", emptyFirst)
				}
			})
		}
	})

	// (4) R9/R10 P1-2: continuous ask invariance even on narrow/clipped panes
	// where opening Write-in pushes BOTH the heading AND all numbered options
	// off the top edge (leaving only "Your answer:" + input + "enter Submit · esc Back"
	// + status), OR partial redraws while an unresolved AgyQuestion watch exists,
	// OR toggling multi-select checkboxes, MUST keep step 33's exact episode and
	// firstAt so unrendered step 34 stays 0-byte blocked; after a clear non-ask
	// screen -> real step 34 -> Esc it opens.
	t.Run("p1_1_checkbox_toggle_and_writein_open_keep_episode", func(t *testing.T) {
		teststate.Lock(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)

		// Sub-case A: narrow/clipped Write-in (BOTH heading AND options clipped
		// off top edge!) + partial redraw + returning to candidate screen keeps
		// the exact same episode/firstAt.
		sessSingle := "daaaaaaa-5555-4666-8777-888888888888"
		t33 := time.Now().Add(-5 * time.Second)
		writeServerAgyTranscript(t, home, sessSingle, []string{
			agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
				{"question": "同文面の確認質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
		})
		s1 := newTestServer(t, "mail-p1-2-clipped-writein")
		s1.mailCh = make(chan mailWrite, 4)
		s1.mailInFlight = map[int64]bool{}
		s1.jobInFlight = map[string]bool{}
		p1, cap1 := spawnAgyMailTestPaneWithPresence(t, s1, 14, home, sessSingle)
		defer s1.sup.KillAll()
		s1.app.SetReported(1, "agy", "blocked")

		paintScreen(p1, askScreen)
		lines1, capAt1, capRev1, ok := agyScreenHasAskLines(p1)
		if !ok {
			t.Fatal("expected single-select ask lines")
		}
		s1.observeVisibleAgyAsk(1, p1, lines1, capAt1, capRev1, sessSingle)
		waitRecIdle(t, s1, 1)
		st1 := s1.mailAgyState(1)
		st1.recMu.Lock()
		epBefore := st1.screenAskEpisode
		firstAtBefore := st1.screenAskFirstAt
		st1.recMu.Unlock()

		time.Sleep(15 * time.Millisecond)
		t34 := time.Now()
		writeServerAgyTranscript(t, home, sessSingle, []string{
			agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
				{"question": "同文面の確認質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
			`{"step_index":33,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
			agyTranscriptAskJSONAt(t, 34, t34, []map[string]any{
				{"question": "同文面の確認質問", "options": []string{"はい", "いいえ"}, "is_multi_select": false},
			}),
		})

		// R10 P1-2: ultra-narrow Write-in where BOTH Question heading AND all
		// numbered options ("1. ...", "3. Write-in...") scrolled off the top edge!
		// Switch to alternate screen (\x1b[?1049h) so scrollback history also
		// contains zero numbered options.
		noOptionsWriteIn := "\x1b[?1049h" + strings.Join([]string{
			"Your answer:",
			"入力テスト中",
			"enter Submit · esc Back",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")
		paintScreen(p1, noOptionsWriteIn)
		if blocked, askLines, capEdit, revEdit, _ := s1.agyMailBlockedOnLoop(1, p1); !blocked || len(askLines) == 0 {
			t.Fatalf("narrow options-less Write-in was not detected as ask (R10 P1-2): blocked=%v len=%d", blocked, len(askLines))
		} else {
			s1.observeVisibleAgyAsk(1, p1, askLines, capEdit, revEdit, sessSingle)
			waitRecIdle(t, s1, 1)
		}
		// Partial redraw without footer (ambiguous frame) MUST NOT clear episode either.
		paintScreen(p1, "\x1b[?1049hYour answer:\n入力テスト中\n")
		_, _, _, _, _ = s1.agyMailBlockedOnLoop(1, p1)
		// Backing out of Write-in restores the candidate screen -> MUST keep exact episode & firstAt!
		paintScreen(p1, "\x1b[?1049l"+askScreen)
		linesBack, capAtBack, capRevBack, _ := agyScreenHasAskLines(p1)
		s1.observeVisibleAgyAsk(1, p1, linesBack, capAtBack, capRevBack, sessSingle)
		waitRecIdle(t, s1, 1)

		st1.recMu.Lock()
		epAfter := st1.screenAskEpisode
		firstAtAfter := st1.screenAskFirstAt
		st1.recMu.Unlock()
		if epAfter != epBefore || !firstAtAfter.Equal(firstAtBefore) {
			t.Fatalf("Write-in/partial redraw advanced episode or firstAt (R10 P1-2): ep %d->%d firstAt %v->%v", epBefore, epAfter, firstAtBefore, firstAtAfter)
		}

		paintScreen(p1, idleScreen)
		p1.ReplayHistory("")
		if _, blocked := s1.agyAskBlockingDeliveryBound(1, p1, 0, nil, "", false); !blocked {
			t.Fatal("options-less Write-in open/close falsely released unrendered step 34 (R10 P1-2)")
		}
		if b, err := os.ReadFile(cap1); err != nil && !os.IsNotExist(err) || len(b) != 0 {
			t.Fatalf("expected 0 PTY bytes on blocked step 34, got %q err=%v", b, err)
		}
		// Contrast: after clear non-ask screen cleared episode, real step 34 appears -> Esc -> opens!
		paintScreen(p1, askScreen)
		p1.ReplayHistory("")
		linesReal34, capAtReal34, capRevReal34, _ := agyScreenHasAskLines(p1)
		s1.observeVisibleAgyAsk(1, p1, linesReal34, capAtReal34, capRevReal34, sessSingle)
		waitRecIdle(t, s1, 1)
		paintScreen(p1, idleScreen)
		p1.ReplayHistory("")
		if _, blocked := s1.agyAskBlockingDeliveryBound(1, p1, 0, nil, "", false); blocked {
			t.Fatal("real step 34 after clear non-ask screen failed to release on Esc")
		}

		// Sub-case B: multi-select checkbox toggle ([ ] -> [✓] -> [x]) keeps same episode.
		sessMulti := "daaaaaaa-6666-4777-8888-999999999999"
		writeServerAgyTranscript(t, home, sessMulti, []string{
			agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
				{"question": "対象を選択してください", "options": []string{"Web", "API"}, "is_multi_select": true},
			}),
		})
		s2 := newTestServer(t, "mail-p1-1-checkbox-keep-ep")
		s2.mailCh = make(chan mailWrite, 4)
		s2.mailInFlight = map[int64]bool{}
		s2.jobInFlight = map[string]bool{}
		p2, _ := spawnAgyMailTestPaneWithPresence(t, s2, 24, home, sessMulti)
		defer s2.sup.KillAll()

		multiUnchecked := strings.Join([]string{
			"────────────────────────────────────────",
			"Question 1/1: 対象を選択してください",
			"",
			"> 1. [ ] Web",
			"  2. [ ] API",
			"",
			"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")
		multiChecked := strings.Join([]string{
			"────────────────────────────────────────",
			"Question 1/1: 対象を選択してください",
			"",
			"  1. [✓] Web",
			"> 2. [x] API",
			"",
			"  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip",
			"esc to cancel                         auto · Gemini Neon · high",
		}, "\n")

		paintScreen(p2, multiUnchecked)
		linesM1, capAtM1, capRevM1, ok := agyScreenHasAskLines(p2)
		if !ok {
			t.Fatal("expected multi-select ask lines")
		}
		s2.observeVisibleAgyAsk(1, p2, linesM1, capAtM1, capRevM1, sessMulti)
		waitRecIdle(t, s2, 1)

		time.Sleep(15 * time.Millisecond)
		t34Multi := time.Now()
		writeServerAgyTranscript(t, home, sessMulti, []string{
			agyTranscriptAskJSONAt(t, 33, t33, []map[string]any{
				{"question": "対象を選択してください", "options": []string{"Web", "API"}, "is_multi_select": true},
			}),
			`{"step_index":33,"source":"USER","type":"GENERIC","status":"DONE","content":"cancelled"}`,
			agyTranscriptAskJSONAt(t, 34, t34Multi, []map[string]any{
				{"question": "対象を選択してください", "options": []string{"Web", "API"}, "is_multi_select": true},
			}),
		})

		paintScreen(p2, multiChecked)
		linesM2, capAtM2, capRevM2, ok := agyScreenHasAskLines(p2)
		if !ok {
			t.Fatal("expected toggled multi-select ask lines")
		}
		s2.observeVisibleAgyAsk(1, p2, linesM2, capAtM2, capRevM2, sessMulti)
		waitRecIdle(t, s2, 1)

		paintScreen(p2, idleScreen)
		p2.ReplayHistory("")
		if _, blocked := s2.agyAskBlockingDeliveryBound(1, p2, 0, nil, "", false); !blocked {
			t.Fatal("multi-select checkbox toggle advanced episode and falsely released unrendered step 34")
		}
	})
}

// Verifies P2-1: once beginNormalShutdown() runs (synchronized via mailDelivery
// with closing.CompareAndSwap(0,1)), buffered mailCh items, non-cooperative
// hooks returning after shutdown, and Codex session mismatch FailMessage hooks
// perform NO new PTY writes and NO DB mutations while already-accepted ACKs
// still complete cleanly.
func TestMailDeliveryNoNewPTYOrDBMutationAfterClosing(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "mail-p2-1-closing")
	s.mailCh = make(chan mailWrite, 8)
	s.mailInFlight = map[int64]bool{}
	s.jobInFlight = map[string]bool{}
	cap1 := filepath.Join(t.TempDir(), "p1-closing")
	p1, err := s.sup.SpawnWith(1, t.TempDir(), 80, 24, nil, []string{"/bin/sh", "-c", "stty raw -echo; printf READY; exec " + agentLink(t, "claude", "/bin/cat") + " > " + cap1})
	if err != nil {
		t.Fatal(err)
	}
	defer s.sup.KillAll()
	waitPromptCondition(t, func() bool { return strings.Contains(p1.ScreenText(), "READY") })
	waitForegroundAgent(t, p1, "claude")
	s.app.SetReported(1, "claude", "idle")

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	gen := s.app.State().PaneGeneration(1)
	mPreAccepted, err := store.InsertPaneMessage("default", "", "sender", "p1", "pre-accepted", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}
	mNonCoop, err := store.InsertPaneMessage("default", "", "sender", "p1", "non-coop", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}
	mCodex, err := store.InsertPaneMessage("default", "", "sender", "p1", "codex-mismatch", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}
	mBuffered, err := store.InsertPaneMessage("default", "", "sender", "p1", "buffered-after-closing", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate one already-accepted write whose completion ACK arrives AFTER
	// beginNormalShutdown() — it MUST still acknowledge cleanly in DB.
	preDone := make(chan error, 1)
	wPre := mailWrite{pane: 1, owner: p1, payload: []byte("pre-accepted\r"), msgID: mPreAccepted.ID}
	s.mailInFlight[mPreAccepted.ID] = true
	uPre := s.trackUnackedMailWithDone(wPre, preDone)
	s.mailAckWG.Add(1)
	go func() {
		defer s.mailAckWG.Done()
		cerr := <-preDone
		uPre.resolve(cerr)
		s.completeMailWrite(wPre, cerr, uPre)
	}()

	// (1) Non-cooperative before-check hook AND Codex DB-fail hook both enter
	// BEFORE shutdown, then beginNormalShutdown() runs synchronized with
	// mailDelivery, then both hooks resume -> neither writes PTY nor mutates DB.
	enteredCheck := make(chan struct{}, 1)
	releaseCheck := make(chan struct{})
	s.mailDeliverBeforeCheck = func(_ context.Context, w mailWrite) error {
		if w.msgID == mNonCoop.ID {
			select {
			case enteredCheck <- struct{}{}:
			default:
			}
			<-releaseCheck
		}
		return nil // ignores ctx cancellation deliberately
	}
	enteredDBFail := make(chan struct{}, 1)
	releaseDBFail := make(chan struct{})
	s.mailDeliverBeforeDBFailHook = func() {
		select {
		case enteredDBFail <- struct{}{}:
		default:
		}
		<-releaseDBFail
	}

	res1 := make(chan error, 1)
	go func() {
		written, err := s.deliverMailWrite(mailWrite{pane: 1, owner: p1, payload: []byte("non-coop\r"), msgID: mNonCoop.ID})
		if written || err != nil {
			res1 <- fmt.Errorf("written=%v err=%w", written, err)
			return
		}
		res1 <- nil
	}()
	res2 := make(chan error, 1)
	go func() {
		written, err := s.deliverMailWrite(mailWrite{pane: 1, owner: p1, payload: []byte("codex-mismatch\r"), msgID: mCodex.ID, codexSession: "other-codex-session"})
		if written || err != nil {
			res2 <- fmt.Errorf("codex mismatch written=%v err=%w", written, err)
			return
		}
		res2 <- nil
	}()

	select {
	case <-enteredCheck:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for before-check hook")
	}
	select {
	case <-enteredDBFail:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for codex DB-fail hook")
	}
	s.beginNormalShutdown()
	close(releaseCheck)
	close(releaseDBFail)
	if err := <-res1; err != nil {
		t.Fatalf("non-cooperative hook after beginNormalShutdown proceeded: %v", err)
	}
	if err := <-res2; err != nil {
		t.Fatalf("codex FailMessage hook after beginNormalShutdown mutated DB: %v", err)
	}

	// Already-accepted write finishes and acknowledges cleanly after closing=1.
	preDone <- nil

	// (2) Buffered mailCh item when closing=1 is set must NOT deliver.
	s.mailDeliverBeforeCheck = nil
	s.mailDeliverBeforeDBFailHook = nil
	appDone := make(chan struct{})
	go func() { s.app.Run(); close(appDone) }()
	workerDone := make(chan struct{})
	go func() { s.mailWorker(); close(workerDone) }()
	s.mailMu.Lock()
	s.mailInFlight[mBuffered.ID] = true
	s.mailMu.Unlock()
	s.mailCh <- mailWrite{pane: 1, owner: p1, payload: []byte("buffered-after-closing\r"), msgID: mBuffered.ID}
	close(s.mailCh)
	<-workerDone
	s.mailAckWG.Wait()
	s.app.Stop()
	<-appDone

	if b, err := os.ReadFile(cap1); err != nil && !os.IsNotExist(err) || len(b) != 0 {
		t.Fatalf("closing=1 leaked PTY bytes: %q err=%v", b, err)
	}
	queued := queuedIDs(t, store, "p1")
	if queued[mPreAccepted.ID] {
		t.Fatal("already-accepted write failed to acknowledge after beginNormalShutdown")
	}
	if !queued[mNonCoop.ID] || !queued[mCodex.ID] || !queued[mBuffered.ID] {
		t.Fatalf("closing=1 mutated DB queued state: %v", queued)
	}
}

// Verifies P2-2: when a multiline Codex-session mail drops with 0-byte
// ErrPTYInputStale and the pane toggles bracketed paste mode before retry
// (both enabled->disabled and disabled->enabled), the retried write re-encodes
// from rawBody against the pane's live terminal mode while preserving FIFO order.
func TestMailWorkerStaleRetryReencodesCodexTerminalModeBothDirections(t *testing.T) {
	cases := []struct {
		name      string
		initSeq   string
		afterSeq  string
		wantBytes string
	}{
		{
			name:      "bracketed_to_plain",
			initSeq:   "\x1b[?2004h",
			afterSeq:  "\x1b[?2004l",
			wantBytes: "line1 / line2\rafter-m1\r",
		},
		{
			name:      "plain_to_bracketed",
			initSeq:   "\x1b[?2004l",
			afterSeq:  "\x1b[?2004h",
			wantBytes: "\x1b[200~line1\nline2\x1b[201~\r\x1b[200~after-m1\x1b[201~\r",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, pane, _, keys := codexRolloutTerminal(t)
			startCodexMail(t, s)
			s.app.Do(func() { s.app.SetReported(1, "codex", "working") })
			paintScreen(pane, "Working (esc to interrupt)"+tc.initSeq)
			if tc.name == "bracketed_to_plain" && !pane.BracketedPasteMode() {
				t.Fatal("failed to enable bracketed paste mode")
			}
			if tc.name == "plain_to_bracketed" && pane.BracketedPasteMode() {
				t.Fatal("failed to disable bracketed paste mode")
			}

			store, err := s.db()
			if err != nil {
				t.Fatal(err)
			}
			gen := s.app.State().PaneGeneration(1)
			m1, err := store.InsertPaneMessage("default", "", "sender", "p1", "line1\nline2", nil, false, gen)
			if err != nil {
				t.Fatal(err)
			}
			m2, err := store.InsertPaneMessage("default", "", "sender", "p1", "after-m1", nil, false, gen)
			if err != nil {
				t.Fatal(err)
			}

			// Flip BracketedPasteMode AFTER valid()'s initial mode check AND
			// AFTER slow currentCodexSession() completes (R9 P2-2) so only the
			// final success-exit recheck catches the change, drops M1 at 0 bytes,
			// re-encodes M1 for the new mode, and delivers M1 strictly before M2.
			var flipped atomic.Bool
			s.mailValidAfterCodexCheckHook = func() {
				if flipped.CompareAndSwap(false, true) {
					paintScreen(pane, "Working (esc to interrupt)"+tc.afterSeq)
				}
			}

			w1 := mailWrite{pane: 1, owner: pane, rawBody: "line1\nline2", hasRawBody: true, msgID: m1.ID, codexSession: "session"}
			w1.payload = encodeMailPayload(pane, w1)
			w2 := mailWrite{pane: 1, owner: pane, rawBody: "after-m1", hasRawBody: true, msgID: m2.ID, codexSession: "session"}
			w2.payload = encodeMailPayload(pane, w2)
			s.mailMu.Lock()
			s.mailInFlight[m1.ID] = true
			s.mailInFlight[m2.ID] = true
			s.mailMu.Unlock()
			s.mailCh <- w1
			s.mailCh <- w2

			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(keys)
				return string(b) == tc.wantBytes && !queuedIDs(t, store, "p1")[m1.ID] && !queuedIDs(t, store, "p1")[m2.ID]
			})
			if !flipped.Load() {
				t.Fatal("mailValidAfterCodexCheckHook did not fire")
			}
		})
	}
}

// Verifies P2-2: when M1 and M2 are queued for the same agy pane and a single
// transient OSC/output revision tick during M1's first pre-start valid() makes
// M1 drop with 0-byte ErrPTYInputStale, M2 MUST NOT overtake M1; once the screen
// stabilizes, M1 is delivered strictly before M2 (FIFO).
func TestMailWorkerStrictFIFOOnZeroByteStaleRetry(t *testing.T) {
	teststate.Lock(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	sessionID := "dbbbbbbb-1111-4222-8333-444444444444"
	writeServerAgyTranscript(t, home, sessionID, []string{
		`{"step_index":1,"source":"MODEL","type":"GENERIC","status":"DONE","content":"ready"}`,
	})

	s := newTestServer(t, "mail-p2-2-fifo-stale")
	s.mailCh = make(chan mailWrite, 8)
	s.mailInFlight = map[int64]bool{}
	s.jobInFlight = map[string]bool{}
	p, capture := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessionID)
	defer s.sup.KillAll()
	paintScreen(p, "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n")
	s.app.SetReported(1, "agy", "idle")

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	gen := s.app.State().PaneGeneration(1)
	m1, err := store.InsertPaneMessage("default", "", "sender", "p1", "first-fifo", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.InsertPaneMessage("default", "", "sender", "p1", "second-fifo", nil, false, gen)
	if err != nil {
		t.Fatal(err)
	}

	// Bump OutputRevision ONLY on the 2nd agyAfterFinalStatHook call (which is
	// M1's post-POLLOUT pre-start valid(); the 1st call is M1's pre-enqueue check).
	var statCalls atomic.Int32
	s.agyAfterFinalStatHook = func() {
		if statCalls.Add(1) == 2 {
			p.ReplayHistory("") // advances OutputRevision without adding visible ask
		}
	}

	appDone := make(chan struct{})
	go func() { s.app.Run(); close(appDone) }()
	workerDone := make(chan struct{})
	go func() { s.mailWorker(); close(workerDone) }()

	s.mailInFlight[m1.ID] = true
	s.mailInFlight[m2.ID] = true
	s.mailCh <- mailWrite{pane: 1, owner: p, payload: []byte("first-fifo\r"), msgID: m1.ID}
	s.mailCh <- mailWrite{pane: 1, owner: p, payload: []byte("second-fifo\r"), msgID: m2.ID}

	waitPromptCondition(t, func() bool {
		b, _ := os.ReadFile(capture)
		return string(b) == "first-fifo\rsecond-fifo\r"
	})
	if statCalls.Load() < 3 {
		t.Fatalf("expected M1 pre-start stale + retry before M2, statCalls=%d", statCalls.Load())
	}

	close(s.mailCh)
	<-workerDone
	s.mailAckWG.Wait()
	s.app.Stop()
	<-appDone
}

// Verifies R10 (R9 test gap #2): for an agy mail with hasRawBody:true, toggling
// BracketedPasteMode in both directions during the slow post-POLLOUT agy
// transcript/FD check drops M1 at 0 bytes in the stale format, re-encodes M1
// against the live terminal mode, and delivers M1 once strictly before M2.
func TestMailWorkerStaleRetryReencodesAgyTerminalModeBothDirections(t *testing.T) {
	cases := []struct {
		name      string
		initSeq   string
		afterSeq  string
		wantBytes string
	}{
		{
			name:      "bracketed_to_plain",
			initSeq:   "\x1b[?2004h",
			afterSeq:  "\x1b[?2004l",
			wantBytes: "line1\nline2\rafter-m1\r",
		},
		{
			name:      "plain_to_bracketed",
			initSeq:   "\x1b[?2004l",
			afterSeq:  "\x1b[?2004h",
			wantBytes: "\x1b[200~line1\nline2\x1b[201~\r\x1b[200~after-m1\x1b[201~\r",
		},
	}
	idleBase := "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n"
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			teststate.Lock(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			sessionID := "dbbbbbbb-2222-4333-8444-555555555555"
			writeServerAgyTranscript(t, home, sessionID, []string{
				`{"step_index":1,"source":"MODEL","type":"GENERIC","status":"DONE","content":"ready"}`,
			})

			s := newTestServer(t, "mail-agy-mode-"+tc.name)
			s.mailCh = make(chan mailWrite, 8)
			s.mailInFlight = map[int64]bool{}
			s.jobInFlight = map[string]bool{}
			p, capture := spawnAgyMailTestPaneWithPresence(t, s, 24, home, sessionID)
			defer s.sup.KillAll()
			paintScreen(p, idleBase+tc.initSeq)
			if tc.name == "bracketed_to_plain" && !p.BracketedPasteMode() {
				t.Fatal("failed to enable bracketed paste mode on agy pane")
			}
			if tc.name == "plain_to_bracketed" && p.BracketedPasteMode() {
				t.Fatal("failed to disable bracketed paste mode on agy pane")
			}
			s.app.SetReported(1, "agy", "idle")

			store, err := s.db()
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			gen := s.app.State().PaneGeneration(1)
			m1, err := store.InsertPaneMessage("default", "", "sender", "p1", "line1\nline2", nil, false, gen)
			if err != nil {
				t.Fatal(err)
			}
			m2, err := store.InsertPaneMessage("default", "", "sender", "p1", "after-m1", nil, false, gen)
			if err != nil {
				t.Fatal(err)
			}

			// Flip BracketedPasteMode WITHOUT bumping OutputRevision (direct
			// emulator mode toggle) on the 2nd agyAfterFinalStatHook call (M1's
			// post-POLLOUT valid()) so the mode recheck itself drops M1 at 0 bytes
			// and re-encodes it from rawBody against the live mode before M2.
			var statCalls atomic.Int32
			var flipped atomic.Bool
			s.agyAfterFinalStatHook = func() {
				if statCalls.Add(1) == 2 && flipped.CompareAndSwap(false, true) {
					p.WithEmu(func(e *vt.Emulator) {
						_, _ = e.Write([]byte(tc.afterSeq))
					})
				}
			}

			appDone := make(chan struct{})
			go func() { s.app.Run(); close(appDone) }()
			workerDone := make(chan struct{})
			go func() { s.mailWorker(); close(workerDone) }()

			w1 := mailWrite{pane: 1, owner: p, rawBody: "line1\nline2", hasRawBody: true, msgID: m1.ID}
			w1.payload = encodeMailPayload(p, w1)
			w2 := mailWrite{pane: 1, owner: p, rawBody: "after-m1", hasRawBody: true, msgID: m2.ID}
			w2.payload = encodeMailPayload(p, w2)
			s.mailMu.Lock()
			s.mailInFlight[m1.ID] = true
			s.mailInFlight[m2.ID] = true
			s.mailMu.Unlock()
			s.mailCh <- w1
			s.mailCh <- w2

			waitPromptCondition(t, func() bool {
				b, _ := os.ReadFile(capture)
				return string(b) == tc.wantBytes && !queuedIDs(t, store, "p1")[m1.ID] && !queuedIDs(t, store, "p1")[m2.ID]
			})
			if !flipped.Load() {
				t.Fatal("agyAfterFinalStatHook did not toggle mode")
			}

			close(s.mailCh)
			<-workerDone
			s.mailAckWG.Wait()
			s.app.Stop()
			<-appDone
		})
	}
}

// Verifies R12 P2-A: when a delivery has ALREADY passed the initial in-lock
// closing==1 check inside deliverMailWriteWithStart and beginNormalShutdownWithWait
// interleaves right before WriteMailCheckedStart or Codex FailMessage, closing
// remains 0 until mailDelivery.Lock() is acquired and shutdownRequested blocks
// both new PTY registration and FailMessage (0 PTY bytes, DB rows stay queued).
func TestMailDeliveryLockCheckRaceWithBeginNormalShutdown(t *testing.T) {
	t.Run("blocks_new_pty_write_after_in_lock_closing_check", func(t *testing.T) {
		teststate.Lock(t)
		s := newTestServer(t, "mail-r12-p2-a-pty")
		s.mailCh = make(chan mailWrite, 4)
		s.mailInFlight = map[int64]bool{}
		s.jobInFlight = map[string]bool{}
		capPath := filepath.Join(t.TempDir(), "pty-p2-a")
		p, err := s.sup.SpawnWith(1, t.TempDir(), 80, 24, nil, []string{"/bin/sh", "-c", "stty raw -echo; printf READY; exec " + agentLink(t, "claude", "/bin/cat") + " > " + capPath})
		if err != nil {
			t.Fatal(err)
		}
		defer s.sup.KillAll()
		waitPromptCondition(t, func() bool { return strings.Contains(p.ScreenText(), "READY") })
		waitForegroundAgent(t, p, "claude")

		store, err := s.db()
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		m, err := store.InsertPaneMessage("default", "", "sender", "p1", "must-not-write", nil, false, s.app.State().PaneGeneration(1))
		if err != nil {
			t.Fatal(err)
		}

		enteredHook := make(chan struct{})
		releaseHook := make(chan struct{})
		var closingDuringHook uint32 = 99
		s.mailDeliverAfterLockCheckHook = func() {
			close(enteredHook)
			<-releaseHook
			closingDuringHook = s.closing.Load()
		}

		deliverDone := make(chan error, 1)
		go func() {
			_, err := s.deliverMailWrite(mailWrite{pane: 1, owner: p, rawBody: "must-not-write", hasRawBody: true, msgID: m.ID})
			deliverDone <- err
		}()
		<-enteredHook

		shutdownDone := make(chan struct{})
		go func() {
			s.beginNormalShutdownWithWait(250 * time.Millisecond)
			close(shutdownDone)
		}()
		waitPromptCondition(t, func() bool { return s.shutdownRequested.Load() })
		close(releaseHook)

		if err := <-deliverDone; err != nil {
			t.Fatalf("deliverMailWrite returned unexpected error: %v", err)
		}
		<-shutdownDone
		if closingDuringHook != 0 {
			t.Fatalf("closing flipped to %d while deliverMailWrite held mailDelivery (R12 P2-A)", closingDuringHook)
		}
		if s.closing.Load() != 1 {
			t.Fatalf("expected closing==1 after beginNormalShutdownWithWait, got %d", s.closing.Load())
		}
		if b, err := os.ReadFile(capPath); err != nil && !os.IsNotExist(err) || len(b) != 0 {
			t.Fatalf("new PTY registration slipped past shutdownRequested: %q err=%v", b, err)
		}
		if !queuedIDs(t, store, "p1")[m.ID] {
			t.Fatal("message left queued state after aborted delivery")
		}
	})

	t.Run("blocks_codex_fail_message_after_in_lock_closing_check", func(t *testing.T) {
		teststate.Lock(t)
		s := newTestServer(t, "mail-r12-p2-a-codex")
		s.mailCh = make(chan mailWrite, 4)
		s.mailInFlight = map[int64]bool{}
		s.jobInFlight = map[string]bool{}
		p, err := s.sup.SpawnWith(1, t.TempDir(), 80, 24, nil, []string{"/bin/sh", "-c", "stty raw -echo; printf READY; exec " + agentLink(t, "claude", "/bin/cat") + " > /dev/null"})
		if err != nil {
			t.Fatal(err)
		}
		defer s.sup.KillAll()
		waitPromptCondition(t, func() bool { return strings.Contains(p.ScreenText(), "READY") })
		waitForegroundAgent(t, p, "claude")

		store, err := s.db()
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		m, err := store.InsertPaneMessage("default", "", "sender", "p1", "must-not-fail", nil, false, s.app.State().PaneGeneration(1))
		if err != nil {
			t.Fatal(err)
		}

		enteredHook := make(chan struct{})
		releaseHook := make(chan struct{})
		var closingDuringHook uint32 = 99
		s.mailDeliverAfterLockCheckHook = func() {
			close(enteredHook)
			<-releaseHook
			closingDuringHook = s.closing.Load()
		}

		deliverDone := make(chan error, 1)
		go func() {
			_, err := s.deliverMailWrite(mailWrite{pane: 1, owner: p, payload: []byte("x\r"), msgID: m.ID, codexSession: "old-codex-session"})
			deliverDone <- err
		}()
		<-enteredHook

		shutdownDone := make(chan struct{})
		go func() {
			s.beginNormalShutdownWithWait(250 * time.Millisecond)
			close(shutdownDone)
		}()
		waitPromptCondition(t, func() bool { return s.shutdownRequested.Load() })
		close(releaseHook)

		if err := <-deliverDone; err != nil {
			t.Fatalf("codex deliverMailWrite returned unexpected error: %v", err)
		}
		<-shutdownDone
		if closingDuringHook != 0 {
			t.Fatalf("closing flipped to %d while codex FailMessage path held mailDelivery (R12 P2-A)", closingDuringHook)
		}
		if !queuedIDs(t, store, "p1")[m.ID] {
			t.Fatal("Codex FailMessage mutated DB after shutdownRequested (R12 P2-A)")
		}
	})
}
