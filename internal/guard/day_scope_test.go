package guard

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// BUG-5（2026-12-14）: day:/ や day:$HOME のような広すぎる1日許可は、書けず、書いてあっても効かない。
func TestDayScopeRejectsRootHomeAndSharedTemp(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "users", "me")
	project := filepath.Join(home, "src", "project")
	if err := os.MkdirAll(project, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	state := filepath.Join(base, "state")
	for _, dir := range []string{"/", "/tmp", "/private/tmp", "/Users", "/opt", home, filepath.Dir(home), base, "relative/dir"} {
		if DayScopeAllowed(dir) {
			t.Errorf("DayScopeAllowed(%q) = true", dir)
		}
		if added, err := RecordDayApproval(state, dir); added || err == nil {
			t.Errorf("RecordDayApproval(%q) = %v, %v", dir, added, err)
		}
	}
	if !DayScopeAllowed(project) {
		t.Fatalf("project below HOME rejected")
	}
	// 書いてある day:/ と day:$HOME は、どのフォルダの確認にも効かない。
	file := tempApprovalFile(state)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().Add(time.Hour).Unix()
	if err := os.WriteFile(file, []byte("day:/\t"+itoa(expiry)+"\nday:"+home+"\t"+itoa(expiry)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, cwd := range []string{project, home, "/"} {
		if validApproval(file, "day:"+cwd, time.Now()) {
			t.Errorf("planted wide day approval matched %s", cwd)
		}
	}
	if err := WriteApproval(file, "day:/", time.Now().Add(time.Hour)); err == nil {
		t.Error("WriteApproval wrote day:/")
	}
	if err := WriteApproval(file, "day:"+project, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if !validApproval(file, "day:"+filepath.Join(project), time.Now()) {
		t.Error("allowed project day approval did not match")
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
