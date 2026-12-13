package machine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestCatalogCRUDAndStaleRemoval(t *testing.T) {
	c := Catalog{filepath.Join(t.TempDir(), "state", "machines.json")}
	a, err := c.AddVerified("host", "first", "default")
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.AddVerified("host", "second", "other")
	if err != nil {
		t.Fatal(err)
	}
	if len(a.ID) != 13 || a.ID[0] != 'm' {
		t.Fatal(a.ID)
	}
	renamed, err := c.Change(a.ID, "rename", "new", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Change(a.ID, "remove", "", &a); err == nil {
		t.Fatal("stale removal succeeded")
	}
	if _, err = c.Change(a.ID, "disable", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err = Resolve(c.Load(), "new", true); err == nil {
		t.Fatal("disabled profile resolved")
	}
	if _, err = c.Change(a.ID, "enable", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Change(a.ID, "remove", "", &renamed); err != nil {
		t.Fatal(err)
	}
	if got := c.Load(); len(got) != 1 || got[0] != b {
		t.Fatal(got)
	}
}

func TestCatalogValidationAndAmbiguity(t *testing.T) {
	profiles := []Profile{{ID: "m1", Label: "x", Target: "host", Session: "default", Enabled: true}, {ID: "m2", Label: "x", Target: "other", Session: "default", Enabled: true}}
	for _, ref := range []string{"x", "missing"} {
		if _, err := Resolve(profiles, ref, false); err == nil {
			t.Fatal(ref)
		}
	}
	for _, v := range [][3]string{{"-bad", "a", "default"}, {"host", "", "default"}, {"host", "a", "../bad"}, {"new", "x", "default"}, {"host", "a", "default"}} {
		if ValidateAdd(profiles, v[0], v[1], v[2]) == nil {
			t.Fatal(v)
		}
	}
	c := Catalog{filepath.Join(t.TempDir(), "machines.json")}
	raw := []byte("broken")
	os.WriteFile(c.Path, raw, 0600)
	if len(c.Load()) != 0 {
		t.Fatal("corruption not empty")
	}
	if _, err := c.Change("missing", "remove", "", nil); err == nil {
		t.Fatal("unknown succeeded")
	}
	after, _ := os.ReadFile(c.Path)
	if string(after) != string(raw) {
		t.Fatal("failed update changed file")
	}
}

func TestCatalogConcurrentWritersAndSaveFailure(t *testing.T) {
	c := Catalog{filepath.Join(t.TempDir(), "machines.json")}
	var wg sync.WaitGroup
	for _, label := range []string{"a", "b", "c"} {
		wg.Add(1)
		go func(label string) {
			defer wg.Done()
			if _, err := c.AddVerified(label, label, "default"); err != nil {
				t.Error(err)
			}
		}(label)
	}
	wg.Wait()
	if len(c.Load()) != 3 {
		t.Fatal(c.Load())
	}
	bad := Catalog{filepath.Join(c.Path, "machines.json")}
	if _, err := bad.AddVerified("h", "l", "default"); err == nil {
		t.Fatal("save failure ignored")
	}
}

func TestSSHArguments(t *testing.T) {
	want := []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=15", "--", "host", "true"}
	if !reflect.DeepEqual(ProbeArgs("host"), want) {
		t.Fatal(ProbeArgs("host"))
	}
	if Probe(context.Background(), "-bad") == nil {
		t.Fatal("option target accepted")
	}
	p := Profile{Target: "host", Session: "work"}
	args := ForwardArgs(p, "/tmp/my ikesu", []string{"pane", "send-text", "p1", "a'b;$HOME"})
	if !reflect.DeepEqual(args[:6], want[:6]) || args[6] != Quote("/tmp/my ikesu") || args[len(args)-1] != Quote("a'b;$HOME") {
		t.Fatal(args)
	}
}

func TestForwardDefaultBinaryUsesRemoteHome(t *testing.T) {
	home := t.TempDir()
	entry := filepath.Join(home, ".local", "bin", "ikesu")
	if err := os.MkdirAll(filepath.Dir(entry), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/bin/echo", entry); err != nil {
		t.Fatal(err)
	}
	p := Profile{Target: "remote-test", Session: "work"}
	args := ForwardArgs(p, "ikesu", []string{"decision", "watch"})
	command := exec.Command("/bin/sh", "-c", strings.Join(args[6:], " "))
	command.Env = []string{"HOME=" + home, "PATH=/nonexistent"}
	out, err := command.CombinedOutput()
	if err != nil || string(out) != "--session work decision watch\n" {
		t.Fatalf("output %q: %v", out, err)
	}
	if err := os.Remove(entry); err != nil {
		t.Fatal(err)
	}
	command = exec.Command("/bin/sh", "-c", strings.Join(args[6:], " "))
	command.Env = []string{"HOME=" + home, "PATH=/nonexistent"}
	out, err = command.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "remote-test") || !strings.Contains(string(out), entry) {
		t.Fatalf("output %q: %v", out, err)
	}
}

func TestRecoverOnlyStartsStoppedServer(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("RECOVERY_DIR", dir)
	const ssh = `#!/bin/sh
for arg; do last="$arg"; done
case "$last" in
  *nohup*) echo start >>"$RECOVERY_DIR/started"; exit 0;;
esac
case "$RECOVERY_MODE" in
  offline) echo "permission denied" >&2; exit 255;;
  invalid) echo "invalid"; exit 0;;
esac
if ! test -f "$RECOVERY_DIR/started"; then
  echo '{"id":"cli:ping","error":{"code":"server_not_running"}}' >&2
  exit 1
fi
echo '{"id":"cli:ping","result":{"type":"pong"}}'
`
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(ssh), 0700); err != nil {
		t.Fatal(err)
	}
	c := Catalog{Path: filepath.Join(dir, "machines.json")}
	p, err := c.AddVerified("host", "test", "example")
	if err != nil {
		t.Fatal(err)
	}
	p, err = c.Change(p.ID, "disable", "", &p)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"offline", "invalid"} {
		t.Setenv("RECOVERY_MODE", mode)
		if err := c.Recover(context.Background(), p, "ikesu"); err == nil || c.Load()[0] != p {
			t.Fatal("changed profile on failed probe", mode)
		}
		if _, err := os.Stat(filepath.Join(dir, "started")); !os.IsNotExist(err) {
			t.Fatal("started without confirmed stop")
		}
	}
	t.Setenv("RECOVERY_MODE", "")
	for i := uint64(1); i <= 2; i++ {
		if err := c.Recover(context.Background(), p, "ikesu"); err != nil {
			t.Fatal(err)
		}
		p = c.Load()[0]
		if !p.Enabled || p.ConnectRevision != i {
			t.Fatal(p)
		}
		if b, err := os.ReadFile(filepath.Join(dir, "started")); err != nil || string(b) != "start\n" {
			t.Fatal("unexpected number of starts", string(b), err)
		}
	}
	if _, err = c.Change(p.ID, "rename", "new name", nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Recover(context.Background(), p, "ikesu"); err == nil {
		t.Fatal("stale menu action allowed")
	}
}
