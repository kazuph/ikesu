package server

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/dispatch"
	"github.com/kazuph/ikesu/internal/runtime"
	"github.com/kazuph/ikesu/internal/teststate"
)

// agentCatArgv returns argv for /bin/cat started through a link named like an
// agent, so the pane's foreground process is identified as that agent while it
// still echoes whatever mail is typed into it.
func agentCatArgv(t *testing.T, agent string) []string {
	t.Helper()
	return []string{agentLink(t, agent, "/bin/cat")}
}

// agentLink returns a fresh link named agent that runs target.
func agentLink(t *testing.T, agent, target string) string {
	t.Helper()
	link := filepath.Join(t.TempDir(), agent)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	return link
}

// waitForegroundAgent waits until the pane's live foreground job is identified
// as agent ("" waits for a non-agent foreground).
func waitForegroundAgent(t *testing.T, p *runtime.Pane, agent string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for foregroundAgent(p) != agent {
		if time.Now().After(deadline) {
			t.Fatalf("foreground agent = %q, want %q", foregroundAgent(p), agent)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func newMailGateServer(t *testing.T, name string, argv []string) (*Server, *runtime.Pane, *dispatch.Store) {
	t.Helper()
	teststate.Setenv(t, dispatch.DBPathEnvVar, filepath.Join(t.TempDir(), "mail.db"))
	s := newTestServer(t, name)
	s.mailCh = make(chan mailWrite, 4)
	s.mailInFlight = map[int64]bool{}
	s.jobInFlight = map[string]bool{}
	pane, err := s.sup.SpawnWith(1, t.TempDir(), 80, 24, nil, argv)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.sup.KillAll)
	store, err := s.db()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return s, pane, store
}

// B2: a job completion notice (with --completion full it carries the job's
// log tail) must never be typed into a pane that has no live agent: a shell
// would execute it.
func TestJobNoticeIsNotTypedIntoPlainShell(t *testing.T) {
	teststate.Lock(t)
	s, pane, store := newMailGateServer(t, "gate-job-shell", []string{"/bin/sh"})
	waitForegroundAgent(t, pane, "")
	gen := s.app.State().PaneGeneration(1)
	if _, err := store.InsertPaneMessage(dispatch.JobsRoom, "", dispatch.RunShellActor, "p1", "[ikesu run] exit=0\nrm -rf /tmp/should-not-run", nil, false, gen); err != nil {
		t.Fatal(err)
	}
	target := mailQueryTarget{owner: pane, generation: gen}
	s.applyPaneMailSnapshot(1, target, s.readPaneMail(1), nil)
	if len(s.mailCh) != 0 {
		t.Fatalf("job notice queued for a PTY write into a plain shell: %q", (<-s.mailCh).payload)
	}
	// Even a stale idle report must not turn the shell into a recipient.
	s.app.SetReported(1, "codex", "idle")
	s.applyPaneMailSnapshot(1, target, s.readPaneMail(1), nil)
	if len(s.mailCh) != 0 {
		t.Fatalf("job notice queued into a shell with a stale report: %q", (<-s.mailCh).payload)
	}
	pending, err := store.PendingMessagesForAgent(dispatch.JobsRoom, "p1")
	if err != nil || len(pending) != 1 {
		t.Fatalf("notice must stay queued and visible: %v err=%v", pending, err)
	}
}

// B2: an agent whose state is unknown is not ready to receive a notice.
func TestJobNoticeWaitsForReadyLiveAgent(t *testing.T) {
	teststate.Lock(t)
	s, pane, store := newMailGateServer(t, "gate-job-agent", agentCatArgv(t, "codex"))
	waitForegroundAgent(t, pane, "codex")
	gen := s.app.State().PaneGeneration(1)
	if _, err := store.InsertPaneMessage(dispatch.JobsRoom, "", dispatch.RunShellActor, "p1", "[ikesu run] exit=0", nil, false, gen); err != nil {
		t.Fatal(err)
	}
	target := mailQueryTarget{owner: pane, generation: gen}
	if status := s.app.PaneStatusKey(1); status != "unknown" {
		t.Fatalf("fixture status = %q", status)
	}
	s.applyPaneMailSnapshot(1, target, s.readPaneMail(1), nil)
	if len(s.mailCh) != 0 {
		t.Fatal("job notice queued while the agent state is unknown")
	}
	s.app.SetReported(1, "codex", "idle")
	s.applyPaneMailSnapshot(1, target, s.readPaneMail(1), nil)
	if len(s.mailCh) != 1 {
		t.Fatal("job notice was not queued for a ready live agent")
	}
}

// B2: the final write re-checks the foreground, so a notice staged while the
// agent ran is not typed after the agent was replaced by a shell.
func TestJobNoticeWriteRechecksForeground(t *testing.T) {
	teststate.Lock(t)
	s, pane, _ := newMailGateServer(t, "gate-job-write", []string{"/bin/sh"})
	waitForegroundAgent(t, pane, "")
	written, err := s.deliverMailWrite(mailWrite{pane: 1, owner: pane, payload: []byte("echo PWNED\r"), msgIDs: []int64{1}, room: dispatch.JobsRoom, toAgent: "p1"})
	if written || err == nil {
		t.Fatalf("write into a non-agent foreground: written=%v err=%v", written, err)
	}
}
