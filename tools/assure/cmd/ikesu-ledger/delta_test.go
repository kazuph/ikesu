package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBootstrapRejectsAssureInMergedSideHistory(t *testing.T) {
	root := t.TempDir()
	gitDo := func(args ...string) string {
		t.Helper()
		out, err := git(root, append([]string{"-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "-c", "core.hooksPath=/dev/null"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	gitDo("init", "-q", "-b", "main")
	gitDo("commit", "-q", "--allow-empty", "-m", "first")
	gitDo("checkout", "-q", "-b", "side")
	dir := filepath.Join(root, "tools", "assure")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "marker"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	gitDo("add", "tools/assure")
	gitDo("commit", "-q", "-m", "introduce assure on side")
	gitDo("checkout", "-q", "main")
	gitDo("commit", "-q", "--allow-empty", "-m", "main change")
	gitDo("merge", "-q", "--no-ff", "-s", "ours", "side", "-m", "merge without the assure tree")
	if history := gitDo("log", "--format=%H", "-1", "HEAD", "--", "tools/assure"); history != "" {
		t.Fatalf("the fixture does not exercise history simplification: %s", history)
	}
	fsys, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer fsys.Close()
	err = delta(options{root: root, base: "HEAD"}, fsys)
	if err == nil || !strings.Contains(err.Error(), "after previously introducing it") {
		t.Fatalf("bootstrap was allowed after a merged side branch introduced assure: %v", err)
	}
}
