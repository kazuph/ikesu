package guard

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func writeLogLines(t *testing.T, path string, records ...any) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, r := range records {
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(append(b, '\n')); err != nil {
			t.Fatal(err)
		}
	}
}

func TestQueryLogFilters(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "guard")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "decisions.jsonl")
	writeLogLines(t, path,
		Record{Epoch: 100, Decision: "ask", Rule: "rm", CommandLine: "rm -rf build", Cwd: "/w/app/sub", Repo: "/w/app", Agent: "claude", RequestReason: "ビルド成果物を消すため"},
		Record{Epoch: 200, Decision: "allow", Rule: "default", CommandLine: "ls", Cwd: "/w/other", Agent: "codex"},
		Record{Epoch: 300, Decision: "block", Rule: "reset", CommandLine: "git reset --hard", Cwd: "/w/app", Agent: "claude"},
		Record{Epoch: 400, Decision: "ask", Rule: "mv", CommandLine: "mv a b", Cwd: "/old/app/x", Agent: "claude"},
	)
	run := func(q LogQuery) string {
		t.Helper()
		var out bytes.Buffer
		if q.Lines == 0 {
			q.Lines = -1
		}
		if err := QueryLog(context.Background(), path, q, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := run(LogQuery{Grep: "成果物"}); !strings.Contains(got, "rm -rf build") || strings.Count(got, "\n") != 1 || !strings.Contains(got, `申請="ビルド成果物を消すため"`) {
		t.Fatalf("grep=%q", got)
	}
	if got := run(LogQuery{Verdicts: []string{"ask", "block"}, Agent: "claude"}); strings.Count(got, "\n") != 3 {
		t.Fatalf("verdict=%q", got)
	}
	if got := run(LogQuery{Repo: "/w/app"}); strings.Count(got, "\n") != 2 || strings.Contains(got, "mv a b") {
		t.Fatalf("repo abs=%q", got)
	}
	// repo 項目の無い古い行は cwd のフォルダ名で見る。
	if got := run(LogQuery{Repo: "app"}); strings.Count(got, "\n") != 3 {
		t.Fatalf("repo name=%q", got)
	}
	if got := run(LogQuery{SinceEpoch: 250, JSON: true}); strings.Count(got, "\n") != 2 || !strings.HasPrefix(got, "{") {
		t.Fatalf("since json=%q", got)
	}
	if got := run(LogQuery{Lines: 1, Verdicts: []string{"ask"}}); !strings.Contains(got, "mv a b") || strings.Count(got, "\n") != 1 {
		t.Fatalf("lines=%q", got)
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// --follow は追記を1行ずつすぐ出し、ログが回されても新しいファイルを読み続ける。
func TestQueryLogFollowAcrossRotation(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := appendAskWithLimit(root, AskRecord{TSEpoch: 1, Outcome: OutcomeApprove, Command: "echo first"}, 1<<20); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	out := &lockedBuffer{}
	done := make(chan error, 1)
	go func() {
		done <- QueryLog(ctx, AsksPath(root), LogQuery{Lines: 5, Asks: true, JSON: true, Follow: true, Poll: 10 * time.Millisecond, Grep: "echo"}, out)
	}()
	waitFor := func(text string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for !strings.Contains(out.String(), text) {
			if time.Now().After(deadline) {
				t.Fatalf("never saw %q in %q", text, out.String())
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitFor("echo first")
	if err := appendAskWithLimit(root, AskRecord{TSEpoch: 2, Outcome: OutcomeReject, Command: "echo second"}, 1<<20); err != nil {
		t.Fatal(err)
	}
	waitFor("echo second")
	// 上限 1 バイトで回させる。
	if err := appendAskWithLimit(root, AskRecord{TSEpoch: 3, Outcome: OutcomeApprove, Command: "echo third"}, 1); err != nil {
		t.Fatal(err)
	}
	waitFor("echo third")
	if err := appendAskWithLimit(root, AskRecord{TSEpoch: 4, Outcome: OutcomeApprove, Command: "skip me"}, 1<<20); err != nil {
		t.Fatal(err)
	}
	if err := appendAskWithLimit(root, AskRecord{TSEpoch: 5, Outcome: OutcomeApprove, Command: "echo fifth"}, 1<<20); err != nil {
		t.Fatal(err)
	}
	waitFor("echo fifth")
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if strings.Contains(got, "skip me") || strings.Count(got, "\n") != 4 {
		t.Fatalf("follow=%q", got)
	}
}
