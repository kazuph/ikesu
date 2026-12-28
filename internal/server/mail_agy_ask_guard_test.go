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
func TestAgyAskBlocksMailDeliveryEvenWhenStatusIsWorking(t *testing.T) {
	teststate.Lock(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	sessionID := "11111111-2222-4333-8444-555555555555"

	s := newTestServer(t, "mail-agy-ask-guard")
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
	// yet transcript has a pending ask_question, AND reported status is "working".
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

	// Case 2: even without a transcript file (unknown session), a visible agy
	// question screen (bodyless + queued status) must block deliverMailWrite directly.
	s.app.Do(func() { s.app.RecordSession(1, tui.AgentRecord{}) })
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
	// must also block deliverMailWrite directly even without transcript.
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

	// Case 3: once answered in transcript and prompt leaves screen, the queued mail delivers.
	s.app.Do(func() {
		s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessionID, Source: "observed:file"})
	})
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
	paintScreen(p, "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n")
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
		if strings.Contains(string(data), "should wait until answered\r") && len(pending) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("queued mail did not deliver after agy ask completed: data=%q pending=%d", data, len(pending))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// If a user cancels an ask_question back to agy's idle prompt ("? for shortcuts")
// without an "\nA1: " entry in the transcript, mail must not deadlock.
func TestAgyMailDoesNotDeadlockOnVisibleIdlePrompt(t *testing.T) {
	teststate.Lock(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	sessionID := "22222222-3333-4444-8555-666666666666"

	s := newTestServer(t, "mail-agy-idle-release")
	s.mailCh = make(chan mailWrite, 8)
	s.mailInFlight = map[int64]bool{}
	s.jobInFlight = map[string]bool{}
	p, capture := spawnAgyMailTestPane(t, s, 24)
	defer s.sup.KillAll()

	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Stale pending ask_question in transcript, but screen clearly shows idle prompt.
	writeServerAgyTranscript(t, home, sessionID, []string{
		agyTranscriptAskJSON(t, 10, []map[string]any{
			{
				"question":        "キャンセルされた質問",
				"options":         []string{"はい", "いいえ"},
				"is_multi_select": false,
			},
		}),
	})
	paintScreen(p, "────────────────────────────────────────\n>\n────────────────────────────────────────\n? for shortcuts   auto · Gemini Neon · high\n")
	s.app.SetReported(1, "agy", "idle")
	s.app.RecordSession(1, tui.AgentRecord{Agent: "agy", Kind: "id", Value: sessionID, Source: "observed:file"})

	gen := s.app.State().PaneGeneration(1)
	if _, err := store.InsertPaneMessage("default", "", "sender", "p1", "hello idle agy", nil, false, gen); err != nil {
		t.Fatal(err)
	}

	appDone := make(chan struct{})
	go func() { s.app.Run(); close(appDone) }()
	workerDone := make(chan struct{})
	go func() { s.mailWorker(); close(workerDone) }()
	defer func() { close(s.mailCh); <-workerDone; s.app.Stop(); <-appDone }()

	s.app.Do(func() { s.flushMailForPane(1) })
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := os.ReadFile(capture)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "hello idle agy\r") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("mail deadlocked on visible idle agy prompt: data=%q", data)
		}
		time.Sleep(20 * time.Millisecond)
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
