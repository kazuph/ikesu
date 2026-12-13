package sandbox

import (
	"fmt"
	"github.com/kazuph/ikesu/internal/teststate"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// 試験の実行ファイルを箱の入口として使う: IKESU_SANDBOX_TEST_WRITE があれば、箱をかけてから
// /bin/sh -c "$IKESU_SANDBOX_TEST_SCRIPT" を走らせる。
func TestMain(m *testing.M) {
	if dir := os.Getenv("IKESU_SANDBOX_TEST_WRITE"); dir != "" {
		p := Policy{Write: []string{dir}, Network: os.Getenv("IKESU_SANDBOX_TEST_NET") == "1"}
		if port := os.Getenv("IKESU_SANDBOX_TEST_PORT"); port != "" {
			n, _ := strconv.Atoi(port)
			p.Ports = []uint16{uint16(n)}
		}
		if action := os.Getenv("IKESU_SANDBOX_TEST_ACTION"); action != "" {
			if err := Restrict(p); err != nil {
				os.Stderr.WriteString("restrict: " + err.Error() + "\n")
				os.Exit(98)
			}
			if err := boxAction(action, os.Getenv("IKESU_SANDBOX_TEST_ARG")); err != nil {
				os.Stdout.WriteString("denied: " + err.Error() + "\n")
				os.Exit(1)
			}
			os.Stdout.WriteString("done\n")
			os.Exit(0)
		}
		err := Exec(p, []string{"/bin/sh", "-c", os.Getenv("IKESU_SANDBOX_TEST_SCRIPT")}, os.Environ())
		os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(99)
	}
	os.Exit(m.Run())
}

func runBoxed(t *testing.T, dir, script string, env ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), append([]string{"IKESU_SANDBOX_TEST_WRITE=" + dir, "IKESU_SANDBOX_TEST_SCRIPT=" + script}, env...)...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestLandlockWrites(t *testing.T) {
	if ABI() < 4 || auditArch == 0 {
		t.Skip("通信を止める箱が作れない（Landlock の版 4 と seccomp が要る）")
	}
	t.Parallel()
	inside, outside := t.TempDir(), t.TempDir()
	victim := filepath.Join(outside, "victim")
	if err := os.WriteFile(victim, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := runBoxed(t, inside, "echo ok > "+inside+"/made && mkdir "+inside+"/d && echo hi > /dev/null && echo done")
	if err != nil || !strings.Contains(out, "done") {
		t.Fatalf("作業フォルダの中に書けない: %v %s", err, out)
	}
	for _, script := range []string{"echo bad > " + outside + "/new", "rm -f " + victim, "mv " + victim + " " + inside + "/moved", ": > " + victim} {
		if out, err := runBoxed(t, inside, script); err == nil {
			t.Errorf("%q が通った: %s", script, out)
		}
	}
	if b, err := os.ReadFile(victim); err != nil || string(b) != "x" {
		t.Fatalf("外のファイルが変わった: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "new")); err == nil {
		t.Fatal("外にファイルができた")
	}
	// 読むことは止めない。
	if out, err := runBoxed(t, inside, "cat "+victim); err != nil || out != "x" {
		t.Fatalf("外のファイルを読めない: %v %q", err, out)
	}
}

func TestLandlockNetwork(t *testing.T) {
	if ABI() < 4 {
		t.Skip("Landlock の通信の決まりが使えない")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash が無い")
	}
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	port := strconv.Itoa(teststate.RequireType[*net.TCPAddr](t, ln.Addr()).Port)
	connect := "bash -c 'exec 3<>/dev/tcp/127.0.0.1/" + port + "' && echo connected"
	dir := t.TempDir()
	if out, err := runBoxed(t, dir, connect); err == nil || strings.Contains(out, "connected") {
		t.Fatalf("通信が止まらない: %v %s", err, out)
	}
	if out, err := runBoxed(t, dir, connect, "IKESU_SANDBOX_TEST_NET=1"); err != nil || !strings.Contains(out, "connected") {
		t.Fatalf("--net で通信できない: %v %s", err, out)
	}
	if out, err := runBoxed(t, dir, connect, "IKESU_SANDBOX_TEST_PORT="+port); err != nil || !strings.Contains(out, "connected") {
		t.Fatalf("許したポートへ通信できない: %v %s", err, out)
	}
}

// boxAction は箱の中で1つの操作を試す。
func boxAction(action, arg string) error {
	switch action {
	case "udp":
		fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		port, _ := strconv.Atoi(arg)
		return unix.Sendto(fd, []byte("x"), 0, &unix.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}})
	case "mptcp":
		fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, unix.IPPROTO_MPTCP)
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		port, _ := strconv.Atoi(arg)
		return unix.Connect(fd, &unix.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}})
	case "uring":
		_, _, e := unix.Syscall(unix.SYS_IO_URING_SETUP, 1, 0, 0)
		if e != 0 {
			return e
		}
		return nil
	case "unix":
		fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
		if err != nil {
			return err
		}
		return unix.Close(fd)
	case "listen":
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		return ln.Close()
	case "abstract":
		fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		return unix.Connect(fd, &unix.SockaddrUnix{Name: "@" + arg})
	case "signal":
		pid, _ := strconv.Atoi(arg)
		return unix.Kill(pid, 0)
	case "tiocsti":
		f, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		c := byte('x')
		// SAFETY: 同期 ioctl に、テスト用の 1 バイト入力変数への有効なアドレスを渡す。
		_, _, e := unix.Syscall(unix.SYS_IOCTL, f.Fd(), unix.TIOCSTI, uintptr(unsafe.Pointer(&c)))
		if e != 0 {
			return e
		}
		return nil
	case "truncate":
		return unix.Truncate(arg, 0)
	}
	return fmt.Errorf("unknown action %s", action)
}

func runAction(t *testing.T, dir, action, arg string, env ...string) (string, error) {
	t.Helper()
	return runBoxed(t, dir, "", append([]string{"IKESU_SANDBOX_TEST_ACTION=" + action, "IKESU_SANDBOX_TEST_ARG=" + arg}, env...)...)
}

// UDP・MPTCP・io_uring・外の abstract の unix ソケット・外へのシグナルも止める。unix のソケットを作ること、
// 空いている番号での待ち受けは止めない。
func TestSeccompAndScopes(t *testing.T) {
	if ABI() < 4 || auditArch == 0 {
		t.Skip("Landlock の通信の決まりか seccomp が使えない")
	}
	t.Parallel()
	dir := t.TempDir()
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	abstract, err := net.Listen("unix", "@ikesu-sandbox-test-"+strconv.Itoa(os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	defer abstract.Close()
	sleeper := exec.Command("sleep", "30")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sleeper.Process.Kill(); _ = sleeper.Wait() }()
	udpPort := strconv.Itoa(teststate.RequireType[*net.UDPAddr](t, udp.LocalAddr()).Port)
	tcpPort := strconv.Itoa(teststate.RequireType[*net.TCPAddr](t, ln.Addr()).Port)
	denied := [][2]string{{"udp", udpPort}, {"mptcp", tcpPort}, {"uring", ""}, {"tiocsti", ""}}
	// seccomp で止めたものは EACCES になる（カーネルの設定で TIOCSTI が元から使えないときの EIO などと見分ける）。
	if ABI() >= 6 {
		denied = append(denied, [2]string{"abstract", "ikesu-sandbox-test-" + strconv.Itoa(os.Getpid())}, [2]string{"signal", strconv.Itoa(sleeper.Process.Pid)})
	}
	for _, c := range denied {
		out, err := runAction(t, dir, c[0], c[1])
		if err == nil || !strings.Contains(out, "denied") {
			t.Errorf("%s が通った: %v %s", c[0], err, out)
		} else if c[0] != "abstract" && c[0] != "signal" && !strings.Contains(out, unix.EACCES.Error()) {
			t.Errorf("%s が seccomp の EACCES で止まっていない: %s", c[0], out)
		}
	}
	for _, c := range [][2]string{{"unix", ""}, {"listen", ""}} {
		if out, err := runAction(t, dir, c[0], c[1]); err != nil {
			t.Errorf("%s が止まった: %v %s", c[0], err, out)
		}
	}
	// --net では UDP を止めない（端末への差し込みはいつも止める）。
	if out, err := runAction(t, dir, "udp", udpPort, "IKESU_SANDBOX_TEST_NET=1"); err != nil {
		t.Errorf("--net で UDP が止まった: %v %s", err, out)
	}
	if out, err := runAction(t, dir, "tiocsti", "", "IKESU_SANDBOX_TEST_NET=1"); err == nil || !strings.Contains(out, unix.EACCES.Error()) {
		t.Errorf("--net で TIOCSTI が通った: %s", out)
	}
}

// 外のファイルを truncate(2) で空にできない。
func TestLandlockTruncate(t *testing.T) {
	if ABI() < 3 {
		t.Skip("Landlock の版 3 が使えない")
	}
	t.Parallel()
	inside, outside := t.TempDir(), t.TempDir()
	victim := filepath.Join(outside, "victim")
	if err := os.WriteFile(victim, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := runAction(t, inside, "truncate", victim, "IKESU_SANDBOX_TEST_NET=1"); err == nil {
		t.Fatalf("外のファイルを空にできた: %s", out)
	}
}

func TestSeccompProgramJumps(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		arch uint32
		net  bool
	}{{unix.AUDIT_ARCH_X86_64, false}, {unix.AUDIT_ARCH_X86_64, true}, {unix.AUDIT_ARCH_AARCH64, true}} {
		net := c.net
		code, err := seccompProgram(c.arch, net)
		if err != nil || len(code) == 0 || code[len(code)-1].K != retDeny {
			t.Fatalf("net=%v: %v %v", net, err, code)
		}
	}
}
