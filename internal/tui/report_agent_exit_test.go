package tui

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/runtime"
	"github.com/kazuph/ikesu/internal/teststate"
)

func waitForegroundAgentSnapshot(t *testing.T, p *runtime.Pane, agent string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		p.PollProcess()
		if p.Snapshot().ForegroundAgent == agent {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("foreground agent = %q, want %q", p.Snapshot().ForegroundAgent, agent)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// B1: once the reporting agent's process ends and a non-agent takes the
// foreground, its idle report no longer describes a live recipient.
func TestReportDroppedWhenForegroundAgentExits(t *testing.T) {
	teststate.Lock(t)
	a := specRuntimeApp(t)
	link := filepath.Join(t.TempDir(), "claude")
	if err := os.Symlink("/bin/cat", link); err != nil {
		t.Fatal(err)
	}
	r := a.innerRect(1)
	p, err := a.sup.SpawnWith(1, t.TempDir(), r.W, r.H, nil, []string{"/bin/sh"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.WriteToPTY([]byte("'" + link + "'\n")); err != nil {
		t.Fatal(err)
	}
	waitForegroundAgentSnapshot(t, p, "claude")
	a.SetReportedSource(1, "claude", "idle", "hook")
	var hooked []int
	a.SetAvailHook(func(pid int) { hooked = append(hooked, pid) })
	a.detectPane(1, false, time.Now())
	if _, _, ok := a.Reported(1); !ok {
		t.Fatal("report dropped while the agent still runs")
	}
	if _, err := p.WriteToPTY([]byte{4}); err != nil { // EOF ends the agent
		t.Fatal(err)
	}
	waitForegroundAgentSnapshot(t, p, "")
	hooked = nil
	a.detectPane(1, false, time.Now())
	if agent, state, ok := a.Reported(1); ok {
		t.Fatalf("stale report survived the agent's exit: %s %s", agent, state)
	}
	if len(hooked) == 0 {
		t.Fatal("agent exit did not re-check pending mail")
	}
}
