package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/bridge/core"
	"github.com/kazuph/ikesu/internal/dispatch"
	"github.com/kazuph/ikesu/internal/guard"
	"github.com/kazuph/ikesu/internal/teststate"
	"golang.org/x/sys/unix"
)

const testBridgeEnv = "IKESU_TEST_BRIDGE_STATE"

// runTestBridge is a bridge process as the refresh sees one: its arguments,
// lock and record. IKESU_TEST_BRIDGE_NEXT is the version of the bridge that
// takes the lock the moment this one ends; "ignore" keeps this one running.
func runTestBridge(dir string) {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	version, next := os.Getenv("IKESU_TEST_BRIDGE_VERSION"), os.Getenv("IKESU_TEST_BRIDGE_NEXT")
	lock, err := os.OpenFile(filepath.Join(dir, "daemon.lock"), os.O_RDWR|os.O_CREATE, 0600)
	if err == nil {
		// Unlike the real bridge, wait: the lock is never seen free in between.
		err = unix.Flock(int(lock.Fd()), unix.LOCK_EX)
	}
	exe, exeErr := os.Executable()
	if err != nil || exeErr != nil {
		fmt.Fprintln(os.Stderr, err, exeErr)
		os.Exit(1)
	}
	if err := core.WriteDaemonInfo(dir, core.DaemonInfo{PID: os.Getpid(), Bridge: "mac-dialog", Version: version, Executable: exe, StateDir: dir, Owner: fmt.Sprint(os.Getpid(), version)}); err != nil {
		os.Exit(1)
	}
	if next != "" && next != "ignore" {
		cmd := testBridgeCommand(exe, dir, next, "")
		if err := cmd.Start(); err != nil {
			os.Exit(1)
		}
	}
	for range stop {
		if next != "ignore" {
			os.Exit(0)
		}
	}
}

func testBridgeCommand(exe, dir, version, next string) *exec.Cmd {
	cmd := exec.Command(exe, "bridge", "mac-dialog", "run")
	cmd.Env = append(os.Environ(), testBridgeEnv+"="+dir, "IKESU_TEST_BRIDGE_VERSION="+version, "IKESU_TEST_BRIDGE_NEXT="+next)
	return cmd
}

// startTestBridge returns the running bridge's record. The test ends every
// bridge that ever holds the lock.
func startTestBridge(t *testing.T, dir, version, next string) core.DaemonInfo {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		t.Fatal(err)
	}
	cmd := testBridgeCommand(exe, dir, version, next)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-done
		deadline := time.Now().Add(4 * time.Second)
		for core.LockHeld(dir) && time.Now().Before(deadline) {
			if info, ok, _ := core.ReadDaemonInfo(dir); ok && info.PID != cmd.Process.Pid {
				_ = syscall.Kill(info.PID, syscall.SIGKILL)
			}
			time.Sleep(5 * time.Millisecond)
		}
	})
	deadline := time.Now().Add(4 * time.Second)
	for {
		if info, alive := core.OwnerAlive(dir); alive && info.PID == cmd.Process.Pid {
			return info
		}
		if time.Now().After(deadline) {
			t.Fatal("test bridge did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// bridgeServer answers what the refresh asks a server: every bridge is
// registered, and a start request is counted.
func bridgeServer(t *testing.T) (*runner, *atomic.Int32) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ikesu-br-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	var starts atomic.Int32
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				var req api.Request
				if line, err := bufio.NewReader(conn).ReadBytes('\n'); err != nil || json.Unmarshal(line, &req) != nil {
					return
				}
				result := any(api.OkResult{Type: "ok"})
				var ensure api.GuardBridgeEnsureParams
				switch req.Method {
				case api.MethodGuardBridgeStatus:
					result = api.GuardBridgeStatusResult{Registered: true}
				case api.MethodGuardBridgeEnsure:
					if req.DecodeParams(&ensure) == nil && !ensure.CheckOnly {
						starts.Add(1)
					}
				}
				data, _ := json.Marshal(api.Success(req.ID, result))
				_, _ = conn.Write(append(data, '\n'))
			}()
		}
	}()
	env := map[string]string{"IKESU_SOCKET_PATH": socket, "IKESU_SOCKET_EXPLICIT": "1"}
	return &runner{o: Options{Version: "2.0.0", Getenv: func(key string) string { return env[key] }}}, &starts
}

// Another bridge takes the lock the moment the old one ends. The refresh
// must see that the old one is gone, and count the new one only when it has
// the version of the upgrade.
func TestBridgeRefreshSeesAnotherBridgeTakeOver(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r, starts := bridgeServer(t)
	old := startTestBridge(t, dir, "1.0.0", "2.0.0")
	replaced, err := r.stopBridgeForUpgrade(dir, old)
	if err != nil || !replaced {
		t.Fatalf("replaced=%v err=%v", replaced, err)
	}
	if err := r.awaitUpgradedBridge(dir, "mac-dialog", "1.0.0", "p", "2.0.0", false, 4*time.Second, io.Discard); err != nil {
		t.Fatal(err)
	}
	if n := starts.Load(); n != 0 {
		t.Fatalf("asked for %d more bridges", n)
	}
	// The same race seen a little later: the record already names the new one.
	if replaced, err := r.stopBridgeForUpgrade(dir, old); err != nil || !replaced {
		t.Fatalf("after the takeover: replaced=%v err=%v", replaced, err)
	}
	if now, alive := core.OwnerAlive(dir); !alive || now.Version != "2.0.0" {
		t.Fatalf("the new bridge was stopped: %+v %v", now, alive)
	}
}

func TestBridgeRefreshRefusesAnOlderBridgeThatTookOver(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r, _ := bridgeServer(t)
	old := startTestBridge(t, dir, "1.0.0", "1.0.0")
	replaced, err := r.stopBridgeForUpgrade(dir, old)
	if err != nil || !replaced {
		t.Fatalf("replaced=%v err=%v", replaced, err)
	}
	err = r.awaitUpgradedBridge(dir, "mac-dialog", "1.0.0", "p", "2.0.0", false, 500*time.Millisecond, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "did not register") || !strings.Contains(err.Error(), "version 1.0.0") {
		t.Fatalf("an older bridge was accepted: %v", err)
	}
}

func TestBridgeRefreshAsksAgainWhenTheOtherBridgeEnds(t *testing.T) {
	t.Parallel()
	r, starts := bridgeServer(t)
	err := r.awaitUpgradedBridge(t.TempDir(), "mac-dialog", "1.0.0", "p", "2.0.0", false, 1500*time.Millisecond, io.Discard)
	if err == nil || starts.Load() != 1 {
		t.Fatalf("starts=%d err=%v", starts.Load(), err)
	}
}

// A bridge that really does not stop stays an error, and the error says what
// it is doing.
func TestBridgeRefreshReportsABridgeThatDoesNotStop(t *testing.T) {
	teststate.Lock(t)
	wait := bridgeStopWait
	bridgeStopWait = 500 * time.Millisecond
	t.Cleanup(func() { bridgeStopWait = wait })
	teststate.Setenv(t, "IKESU_STATE_DIR", t.TempDir())
	logs := dispatch.JobLogDir("")
	if err := os.MkdirAll(logs, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logs, "j0001-mac-dialog-decisions.log"), []byte("start\nwaiting for the watch\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	r, _ := bridgeServer(t)
	old := startTestBridge(t, dir, "1.0.0", "ignore")
	replaced, err := r.stopBridgeForUpgrade(dir, old)
	if err == nil || replaced {
		t.Fatalf("replaced=%v err=%v", replaced, err)
	}
	for _, want := range []string{"did not stop", fmt.Sprintf("pid %d", old.PID), "state ", fmt.Sprintf("lock held by pid %d", old.PID), "waiting for the watch"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not say %q: %v", want, err)
		}
	}
}

// A process that got the PID of an ended bridge is not that bridge.
func TestBridgeEndedTellsAReusedPID(t *testing.T) {
	t.Parallel()
	_, start, err := guard.ApprovalProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if bridgeEnded(os.Getpid(), start) {
		t.Fatal("a running process was taken for an ended one")
	}
	if !bridgeEnded(os.Getpid(), "1:1") {
		t.Fatal("a process with another start time was taken for the bridge")
	}
	// The record names this PID, but this process is no bridge and must not
	// get the signal.
	dir := t.TempDir()
	r, _ := bridgeServer(t)
	info := core.DaemonInfo{PID: os.Getpid(), Bridge: "mac-dialog", Version: "1.0.0", Executable: "/gone", StateDir: dir, Owner: "old"}
	if err := core.WriteDaemonInfo(dir, info); err != nil {
		t.Fatal(err)
	}
	if replaced, err := r.stopBridgeForUpgrade(dir, info); err != nil || replaced {
		t.Fatalf("free lock: replaced=%v err=%v", replaced, err)
	}
	unlock, err := core.AcquireDaemonLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if replaced, err := r.stopBridgeForUpgrade(dir, info); err == nil || replaced {
		t.Fatalf("held lock: replaced=%v err=%v", replaced, err)
	}
}
