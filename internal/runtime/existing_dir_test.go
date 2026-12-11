package runtime

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExistingDirUsesNearestExistingAncestor(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ in, want string }{
		{"", ""},
		{root, root},
		{filepath.Join(root, "gone", "deeper"), root},
		{filepath.Join(file, "child"), root},
		{file, root}, // the directory was replaced by a file of the same name
	} {
		if got := ExistingDir(c.in); got != c.want {
			t.Errorf("ExistingDir(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
