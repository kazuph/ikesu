package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// repoFixture is a Git repository whose HEAD is the base and whose working
// tree is the audited head.
type repoFixture struct {
	t    *testing.T
	root string
}

func newRepo(t *testing.T, files map[string]string) *repoFixture {
	t.Helper()
	r := &repoFixture{t, t.TempDir()}
	r.git("init", "-q", "-b", "main")
	for name, content := range files {
		r.write(name, content)
	}
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "base")
	return r
}

func (r *repoFixture) git(args ...string) string {
	r.t.Helper()
	out, err := git(r.root, append([]string{"-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "-c", "core.hooksPath=/dev/null", "-c", "commit.gpgsign=false"}, args...)...)
	if err != nil {
		r.t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func (r *repoFixture) write(name, content string) {
	r.t.Helper()
	full := filepath.Join(r.root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repoFixture) remove(name string) {
	r.t.Helper()
	if err := os.Remove(filepath.Join(r.root, filepath.FromSlash(name))); err != nil {
		r.t.Fatal(err)
	}
}

// replace edits a working-tree file; the old text must be present.
func (r *repoFixture) replace(name, old, next string) {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.root, filepath.FromSlash(name)))
	if err != nil {
		r.t.Fatal(err)
	}
	if !strings.Contains(string(data), old) {
		r.t.Fatalf("%s has no %q", name, old)
	}
	r.write(name, strings.Replace(string(data), old, next, 1))
}

func (r *repoFixture) open() *os.Root {
	r.t.Helper()
	root, err := os.OpenRoot(r.root)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { root.Close() })
	return root
}

// configWeak runs configWeakening against HEAD and the working tree.
func (r *repoFixture) configWeak() []string {
	r.t.Helper()
	weak, err := configWeakening(r.root, "HEAD", r.open())
	if err != nil {
		r.t.Fatal(err)
	}
	return weak
}
