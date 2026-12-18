package config

import "testing"

// Only ⌘ keys typed without the prefix become in-place hints.
func TestCommandHintKeys(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, toml string
		digits     [9]string
		next, prev string
	}{
		{"cmd", "[keys]\nswitch_workspace='cmd+1..9'\nnext_workspace='cmd+j'\nprevious_workspace='cmd+k'\n",
			[9]string{"⌘1", "⌘2", "⌘3", "⌘4", "⌘5", "⌘6", "⌘7", "⌘8", "⌘9"}, "⌘J", "⌘K"},
		{"not cmd", "[keys]\nswitch_workspace='ctrl+1..9'\nnext_workspace='prefix+j'\nprevious_workspace='alt+k'\n", [9]string{}, "", ""},
		{"defaults", "", [9]string{}, "", ""},
		{"shift", "[keys]\nnext_workspace='cmd+shift+down'\n", [9]string{}, "⇧⌘↓", ""},
	} {
		c, err := Decode([]byte(tc.toml))
		if err != nil {
			t.Fatal(err)
		}
		got := c.CommandHintKeys()
		if got.Digits != tc.digits || got.Next != tc.next || got.Previous != tc.prev {
			t.Errorf("%s: %+v", tc.name, got)
		}
		if got.Any() != (tc.next != "" || tc.prev != "" || tc.digits != [9]string{}) {
			t.Errorf("%s: Any = %v", tc.name, got.Any())
		}
	}
}
