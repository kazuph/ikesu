package platform

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
)

func TestProcSessionOwnAndDetachedChild(t *testing.T) {
	sid, _, ok := ProcSession(os.Getpid())
	if !ok || sid <= 0 {
		t.Fatalf("own session unreadable: %d %v", sid, ok)
	}
	cmd := exec.Command("/bin/sleep", "5")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	childSID, tty, ok := ProcSession(cmd.Process.Pid)
	if !ok || childSID != cmd.Process.Pid || tty {
		t.Fatalf("detached child: sid=%d tty=%v ok=%v", childSID, tty, ok)
	}
	withTTY := exec.Command("/bin/sleep", "5")
	f, err := pty.Start(withTTY)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = withTTY.Process.Kill(); _ = withTTY.Wait(); _ = f.Close() })
	if sid, tty, ok := ProcSession(withTTY.Process.Pid); !ok || sid != withTTY.Process.Pid || !tty {
		t.Fatalf("pty child: sid=%d tty=%v ok=%v", sid, tty, ok)
	}
	if _, _, ok := ProcSession(1 << 30); ok {
		t.Fatal("missing process reported as readable")
	}
}

// A session outlives its leader while any member remains (a job's grandchild
// that double-forked away keeps the job's session).
func TestLiveSessionsOutlivesLeader(t *testing.T) {
	leader := exec.Command("/bin/sh", "-c", "/bin/sleep 30 </dev/null >/dev/null 2>&1 & echo $!")
	leader.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, err := leader.Output()
	if err != nil {
		t.Fatal(err)
	}
	member, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatal(err)
	}
	sid := leader.Process.Pid
	defer func() { _ = syscall.Kill(member, syscall.SIGKILL) }()
	if got, _, ok := ProcSession(member); !ok || got != sid {
		t.Fatalf("member session = %d (%v), want %d", got, ok, sid)
	}
	live, ok := LiveSessions(map[int]bool{sid: true, 1 << 30: true})
	if !ok || !live[sid] || live[1<<30] {
		t.Fatalf("live = %v ok=%v", live, ok)
	}
	_ = syscall.Kill(member, syscall.SIGKILL)
	deadline := time.Now().Add(5 * time.Second)
	for {
		live, ok = LiveSessions(map[int]bool{sid: true})
		if ok && !live[sid] {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("session %d still live after its last member died", sid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
