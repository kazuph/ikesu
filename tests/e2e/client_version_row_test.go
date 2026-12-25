package e2e

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

// The version shares the sidebar's last row with [menu] and leaves the action
// bar under the panes.
func TestClientVersionSharesMenuRow(t *testing.T) {
	out, err := exec.Command(binPath, "--version").Output()
	if err != nil {
		t.Fatal(err)
	}
	label := "ikesu v" + strings.TrimPrefix(strings.TrimSpace(string(out)), "ikesu ")
	s := start(t)
	s.waitFor("version beside the menu", 15*time.Second, func(text string) bool {
		return strings.Contains(text, "[menu]") && strings.Contains(text, label)
	})
	menuX, menuY := s.find("[menu]")
	versionX, versionY := s.find(label)
	dividerX := versionX + len(label)
	if versionY != menuY || versionX <= menuX+len("[menu]") || strings.Count(s.text(), label) != 1 {
		t.Fatalf("menu=%d,%d version=%d,%d; screen:\n%s", menuX, menuY, versionX, versionY, s.text())
	}
	if c := s.emu.CellAt(dividerX, versionY); c == nil || c.Content != "│" {
		t.Fatalf("version does not end at the sidebar edge; screen:\n%s", s.text())
	}
	t.Logf("screen:\n%s", s.text())
}
