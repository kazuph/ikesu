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
	p := Profile(Policy{Write: []string{dir}, Protect: DefaultProtect(dir), Keep: DefaultKeep(dir)})
	if !strings.Contains(p, "(literal "+sbplString(filepath.Join(real, ".git"))+")") || !strings.Contains(p, `(literal "/dev/ptmx")`) {
		t.Errorf(".git そのものか /dev/ptmx が無い:\n%s", p)
	}
	deny := strings.LastIndex(p, "(deny file-write*")
	allow := strings.Index(p, "(allow file-write*")
	for _, want := range []string{filepath.Join(real, ".git", "hooks"), filepath.Join(real, ".git", "config"), filepath.Join(real, ".git", "config.worktree")} {
		if i := strings.Index(p, sbplString(want)); i < deny || deny < allow {
			t.Errorf("%s を許す決まりの後で止めていない:\n%s", want, p)
		}
	}
}

func TestDefaultWriteLinkedWorktree(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	common := filepath.Join(root, "main", ".git")
	gitdir := filepath.Join(common, "worktrees", "wt")
	tree := filepath.Join(root, "wt")
	outside := filepath.Join(root, "outside")
	for _, d := range []string{gitdir, filepath.Join(tree, "sub"), outside} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(tree, ".git"), "gitdir: "+gitdir+"\n")
	write(filepath.Join(gitdir, "commondir"), "../..\n")
	// 指す先が逆にこの作業ツリーを指していなければ信じない。
	if got := GitDirs(tree); got != nil {
		t.Fatalf("逆の印が無いのに信じた: %q", got)
	}
	write(filepath.Join(gitdir, "gitdir"), filepath.Join(tree, ".git")+"\n")
	w := DefaultWrite(filepath.Join(tree, "sub"))
	if len(w) < 3 || w[0] != tree || w[1] != gitdir || w[2] != common {
		t.Fatalf("DefaultWrite = %q", w)
	}
	pr := strings.Join(DefaultProtect(tree), "\n") + "\n"
	for _, want := range []string{filepath.Join(gitdir, "hooks"), filepath.Join(gitdir, "commondir"), filepath.Join(common, "config"), filepath.Join(common, "commondir"), filepath.Join(common, "modules"), filepath.Join(gitdir, "gitdir")} {
		if !strings.Contains(pr, want+"\n") {
			t.Errorf("DefaultProtect に %s が無い:\n%s", want, pr)
		}
	}
	if k := DefaultKeep(tree); len(k) != 3 || k[0] != filepath.Join(tree, ".git") {
		t.Fatalf("DefaultKeep = %q", k)
	}
	// 箱の中から .git を外のフォルダへ向け直しても、次の箱で外は書けない。
	write(filepath.Join(outside, "commondir"), "..\n")
	write(filepath.Join(tree, ".git"), "gitdir: "+outside+"\n")
	if got := GitDirs(tree); got != nil {
		t.Fatalf("書き換えた .git を信じた: %q", got)
	}
	// 共有の .git の worktrees/<名前> でない場所を指すものも信じない。
	write(filepath.Join(outside, "gitdir"), filepath.Join(tree, ".git")+"\n")
	if got := GitDirs(tree); got != nil {
		t.Fatalf("形の違う .git を信じた: %q", got)
	}
	// HOME の go build のキャッシュが symlink なら使わない（/tmp の中の symlink で外へ向けられないように）。
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(filepath.Join(home, ".cache"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(home, ".cache", "go-build")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	for _, d := range DefaultWrite(tree) {
		if strings.HasPrefix(d, home) || d == outside {
			t.Fatalf("HOME の symlink で広がった: %q", DefaultWrite(tree))
		}
	}
	// TMPDIR を外へ向けても一時フォルダは広がらない。
	t.Setenv("TMPDIR", outside)
	for _, d := range DefaultWrite(tree) {
		if d == outside {
			t.Fatalf("TMPDIR で広がった: %q", DefaultWrite(tree))
		}
	}
}

// BUG-8（2026-12-14）: git の作業ツリーの外では、cwd が / や HOME（とその上）でも、そこを書ける
// 場所にしない。HOME より下のフォルダだけ、cwd を書ける場所にする。
func TestDefaultWriteNeverGrantsRootOrHome(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "users", "me")
	sub := filepath.Join(home, "work", "notes")
	outside := filepath.Join(root, "opt", "x")
	homeRepo := filepath.Join(root, "users", "repo-home")
	for _, d := range []string{sub, outside, filepath.Join(homeRepo, ".git")} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("TMPDIR", "")
	t.Setenv("HOME", home)
	has := func(list []string, p string) bool {
		for _, d := range list {
			if d == p {
				return true
			}
		}
		return false
	}
	for _, c := range []struct {
		cwd, forbid string
	}{
		{"/", "/"},
		{home, home},
		{filepath.Dir(home), filepath.Dir(home)},
		{root, root},
		{outside, outside},
	} {
		if w := DefaultWrite(c.cwd); has(w, c.forbid) {
			t.Errorf("DefaultWrite(%q) に %q が入った: %q", c.cwd, c.forbid, w)
		}
	}
	if w := DefaultWrite(sub); !has(w, sub) {
		t.Errorf("HOME の下のフォルダを書ける場所にしていない: %q", w)
	}
	// HOME そのものが git の作業ツリーでも、HOME は書ける場所にしない。
	t.Setenv("HOME", homeRepo)
	if w := DefaultWrite(filepath.Join(homeRepo)); has(w, homeRepo) {
		t.Errorf("git の HOME を書ける場所にした: %q", w)
	}
}

func TestDarwinUserTemp(t *testing.T) {
	for p, want := range map[string]bool{
		"/private/var/folders/bd/xyz/T":         true,
		"/private/var/folders/bd/xyz/T/x":       false,
		"/private/var/folders/bd/xyz/C":         false,
		"/private/var/folders/bd/xyz/T/a/b/out": false,
		"/private/var/folders//xyz/T":           false,
		"/tmp/T":                                false,
	} {
		if got := darwinUserTemp(p); got != want {
			t.Errorf("darwinUserTemp(%q) = %v, want %v", p, got, want)
		}
	}
}
