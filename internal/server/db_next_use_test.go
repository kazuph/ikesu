package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/dispatch"
	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/teststate"
)

// startWithClosedDatabase starts a server whose database has a job, a session
// of pane 1 and an unread message, and cannot be opened: a folder is in its place.
func startWithClosedDatabase(t *testing.T) (dir string, done chan int, path string, repair func()) {
	t.Helper()
	dir, done = startTestEndpointWithSetup(t, endpoint.Current(), wallReceiptClock{}, func() {
		path = dispatch.DBPath("test")
		store, err := dispatch.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.InsertCommand("j0007", "old", "true", "/", "", "", "none", ""); err != nil {
			t.Fatal(err)
		}
		for _, pane := range []int{1, 4} {
			if err := store.PutPaneSession(dispatch.PaneSession{Session: "test", PaneID: pane, Agent: "codex", SessionKind: "id", SessionID: "old-session"}); err != nil {
				t.Fatal(err)
			}
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path, path+".good"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
	})
	return dir, done, path, func() {
		t.Helper()
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".good", path); err != nil {
			t.Fatal(err)
		}
	}
}

func startJob(t *testing.T, dir string) api.Response {
	t.Helper()
	return apiReq(t, dir, api.MethodRunStart, api.RunStartParams{Argv: []string{"/usr/bin/true"}, Label: "new", Completion: "none", Cwd: "/"})
}

func startJobOnceOpen(t *testing.T, dir string) string {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		res := startJob(t, dir)
		if res.Err == nil {
			var started api.RunStartedResult
			if err := json.Unmarshal(res.Result, &started); err != nil {
				t.Fatal(err)
			}
			return started.Job
		}
		if time.Now().After(deadline) {
			t.Fatalf("still closed: %+v", res.Err)
		}
	}
}

func sendMail(t *testing.T, dir, to, body string) api.Response {
	t.Helper()
	return apiReq(t, dir, api.MethodMsgSend, api.MsgSendParams{Room: "room", FromAgent: "someone", To: to, Body: body})
}

func reportSession(t *testing.T, dir, pane, id string) {
	t.Helper()
	apiOK(t, dir, api.MethodPaneReportAgent, api.PaneReportAgentParams{PaneID: pane, Source: "test", Agent: "codex", State: "idle", AgentSessionID: &id}, nil)
}

// The server started while the database did not open. Once it opens again, jobs,
// sessions and mail work without a restart, and nothing is there twice. It takes
// over a second: the server does not try again earlier.
func TestDatabaseWorksAgainWithoutARestart(t *testing.T) {
	teststate.Lock(t)
	dir, done, path, repair := startWithClosedDatabase(t)
	defer stopServer(t, dir, done)
	pane := firstPaneID(t, dir)
	screen := dialClient(t, dir)
	defer screen.conn.Close()
	screen.send(t, clientMsg{Type: "hello", Cols: 120, Rows: 30})
	screen.readUntil(t, 5*time.Second, func(m clientMsg) bool { return m.Type == "snapshot" })
	// Nothing written now may look written: each one fails for whoever asked,
	// and the session, which nobody asked for, on the screen.
	reportSession(t, dir, pane, "while-closed")
	screen.readUntil(t, 5*time.Second, func(m clientMsg) bool { return strings.Contains(ansi.Strip(outputs([]clientMsg{m})), "session ledger") })
	if res := startJob(t, dir); res.Err == nil {
		t.Fatal("a job started that nobody can find again")
	}
	if res := sendMail(t, dir, pane, "lost"); res.Err == nil {
		t.Fatal("a message was accepted that nobody gets")
	}
	repair()
	if job := startJobOnceOpen(t, dir); job != "j0008" {
		t.Fatalf("the job after j0007 is %s", job)
	}
	store, err := dispatch.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sessions := func() string {
		rows, err := store.PaneSessions("test")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, row := range rows {
			out = append(out, fmt.Sprintf("p%d=%s", row.PaneID, row.SessionID))
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	if got := sessions(); got != "p1=old-session p4=old-session" {
		t.Fatalf("the sessions from before are now %s", got)
	}
	reportSession(t, dir, pane, "after-repair")
	waitPromptCondition(t, func() bool { return sessions() == "p1=after-repair p4=old-session" })
	if res := sendMail(t, dir, pane, "hello"); res.Err != nil {
		t.Fatalf("%+v", res.Err)
	}
	if messages, err := store.MessagesForInboxRecipients("room", []string{pane}, nil, nil); err != nil || len(messages) != 1 || messages[0].Body != "hello" {
		t.Fatalf("mail %+v, %v", messages, err)
	}
	workspace := "s1"
	for range 4 { // p4 is taken by a saved session
		var created api.TabCreatedResult
		apiOK(t, dir, api.MethodTabCreate, api.TabCreateParams{WorkspaceID: &workspace}, &created)
		if id := created.RootPane.PaneID; id == "p1" || id == "p4" {
			t.Fatalf("pane number %s is used twice", id)
		}
	}
	jobs, err := store.CommandRows(0)
	if err != nil || len(jobs) != 2 {
		t.Fatalf("jobs %+v, %v", jobs, err)
	}
}

// An upgrade is refused while the database does not open, with a way out: the
// damaged file is moved away and the panes stay.
func TestHandoffIsRefusedWhileTheDatabaseDoesNotOpen(t *testing.T) {
	teststate.Lock(t)
	dir, done, path, _ := startWithClosedDatabase(t)
	logs := dispatch.JobLogDir("test")
	if err := os.MkdirAll(logs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logs, "j0012-running.log.runner"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	defer stopServer(t, dir, done)
	missing := filepath.Join(t.TempDir(), "missing")
	try := func() string {
		res := apiReq(t, dir, api.MethodServerLiveHandoff, api.ServerLiveHandoffParams{ImportExe: &missing})
		if res.Err == nil {
			t.Fatal("handed off to a missing program")
		}
		return res.Err.Message
	}
	if got := try(); !strings.Contains(got, "the database does not open") || !strings.Contains(got, path) {
		t.Fatalf("refused with %q", got)
	}
	if err := os.Rename(path, path+".damaged"); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); strings.Contains(try(), "database"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("still refused with a new file")
		}
	}
	if firstPaneID(t, dir) == "" {
		t.Fatal("the pane is gone")
	}
	// A job of an earlier server may run on, without a row in the new file.
	if job := startJobOnceOpen(t, dir); job != "j0013" {
		t.Fatalf("the job after j0012 is %s", job)
	}
}
