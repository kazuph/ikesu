package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProfile(t *testing.T) {
	dir := t.TempDir()
	p := Profile(Policy{Write: []string{dir, dir + "/missing"}})
	for _, want := range []string{"(deny file-write*)", "(deny network-outbound)", "(remote unix-socket)"} {
		if !strings.Contains(p, want) {
			t.Errorf("%q が無い:\n%s", want, p)
		}
	}
	if strings.Contains(p, "missing") {
		t.Errorf("無いフォルダを入れた:\n%s", p)
	}
	if strings.Contains(Profile(Policy{Network: true}), "network-outbound") {
		t.Error("--net でも通信を止めた")
	}
	if got := sbplString(`a"b\c`); got != `"a\"b\\c"` {
		t.Errorf("sbplString = %s", got)
	}
}

func TestProfileProtect(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".git", "hooks"), 0700); err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(dir)
	p := Profile(Policy{Write: []string{dir}, Protect: DefaultProtect(dir)})
	deny := strings.LastIndex(p, "(deny file-write*")
	allow := strings.Index(p, "(allow file-write*")
	for _, want := range []string{filepath.Join(real, ".git", "hooks"), filepath.Join(real, ".git", "config")} {
		if i := strings.Index(p, sbplString(want)); i < deny || deny < allow {
			t.Errorf("%s を許す決まりの後で止めていない:\n%s", want, p)
		}
	}
}

func TestDefaultWriteLinkedWorktree(t *testing.T) {
	root := t.TempDir()
	common := filepath.Join(root, "main", ".git")
	gitdir := filepath.Join(common, "worktrees", "wt")
	tree := filepath.Join(root, "wt")
	for _, d := range []string{gitdir, filepath.Join(tree, "sub")} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(tree, ".git"), []byte("gitdir: "+gitdir+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitdir, "commondir"), []byte("../..\n"), 0600); err != nil {
		t.Fatal(err)
	}
	w := DefaultWrite(filepath.Join(tree, "sub"))
	if len(w) < 3 || w[0] != tree || w[1] != gitdir || w[2] != common {
		t.Fatalf("DefaultWrite = %q", w)
	}
	pr := DefaultProtect(tree)
	if len(pr) != 4 || pr[0] != filepath.Join(gitdir, "hooks") || pr[3] != filepath.Join(common, "config") {
		t.Fatalf("DefaultProtect = %q", pr)
	}
}
