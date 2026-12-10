package sandbox

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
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
	if ABI() < 1 {
		t.Skip("Landlock が使えない")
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
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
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
