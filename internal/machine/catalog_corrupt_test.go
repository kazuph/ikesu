package machine

import (
	"os"
	"path/filepath"
	"testing"
)

// Regression for BUG-1: update used Load, which turns a JSON parse error into
// an empty list, so adding to a corrupt catalog wiped every saved machine.
func TestCorruptCatalogWriteFailsClosedAndKeepsFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "machines.json")
	corrupt := []byte(`[{"id":"m1","label":"keep","target":"host","session":"default","enabled":true},]`)
	if err := os.WriteFile(path, corrupt, 0600); err != nil {
		t.Fatal(err)
	}
	c := Catalog{Path: path}
	if _, err := c.AddVerified("other", "new", "default"); err == nil {
		t.Fatal("AddVerified on a corrupt catalog succeeded")
	}
	if _, err := c.Change("keep", "disable", "", nil); err == nil {
		t.Fatal("Change on a corrupt catalog succeeded")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(corrupt) {
		t.Fatalf("corrupt catalog was rewritten:\n%s", got)
	}
}
